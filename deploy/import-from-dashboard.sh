#!/usr/bin/env bash
# ser8: bring the dashboard's stock data into the stocks service (docs/owner-checklist.md 7, and
# again in 9). Run from a checkout of this repository:
#
#   sudo bash deploy/import-from-dashboard.sh [--from FILE]             import and install
#   sudo bash deploy/import-from-dashboard.sh --dry-run [--from FILE]   print the plan, change nothing
#
# What it does (safe to run again; every run builds a new database from one backup):
#   1. picks the newest /home/dashboard/*/backups/dashboard-YYYYMMDD.db (or --from FILE) and copies
#      it into a root-only temporary directory. The live dashboard.db and the dashboard's
#      server.env are not opened.
#   2. reads STOCKS_OWNER_EMAIL and STOCKS_MEMBER_EMAILS (those two keys only) from the stocks
#      server.env as the accounts to bring over. A member who is not in the backup is left out
#      and counted; a missing owner stops the run. Addresses are never printed.
#   3. runs `stocks-linux-amd64 import` into a new database in the temporary directory and checks
#      its report: source equals target in every copied table (an optional fetch cache the backup
#      predates is reported as skipped), foreign_key_check, integrity_check. Then
#      runs the KR and US backtests on the backup and on the new database and compares the bytes.
#      Any difference stops the run before the service is touched.
#   4. stops stocks, keeps the current data/stocks.db beside it as
#      stocks-before-import-YYYYMMDD-HHMMSS.db (never deleted), installs the new database
#      (stocks:stocks, 600), starts stocks and checks that it answers. If it does not, the kept
#      database goes back and stocks is started again.
#   5. deletes the temporary directory (also on failure) and prints the row counts.
#
# The paths can be changed for tests: IMPORT_DASHBOARD_HOME, IMPORT_STOCKS_DIR, IMPORT_STOCKS_USER,
# IMPORT_TMP_PARENT, IMPORT_SYSTEMCTL, IMPORT_STOCKS_URL; IMPORT_ALLOW_NON_ROOT=1 skips the root check.
set -euo pipefail

dashboard_home=${IMPORT_DASHBOARD_HOME:-/home/dashboard}
dir=${IMPORT_STOCKS_DIR:-/home/stocks/stocks}
user=${IMPORT_STOCKS_USER:-stocks}
tmp_parent=${IMPORT_TMP_PARENT:-/root}
systemctl=${IMPORT_SYSTEMCTL:-systemctl}
url=${IMPORT_STOCKS_URL:-http://127.0.0.1:8092}
bin=$dir/stocks-linux-amd64
env_file=$dir/server.env
data=$dir/data
db=$data/stocks.db

dry=0
from=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) dry=1 ;;
	--from)
		[ $# -ge 2 ] || { echo "--from needs a file" >&2; exit 2; }
		from=$2
		shift
		;;
	-h | --help)
		sed -n '2,26p' "$0"
		exit 0
		;;
	*)
		echo "unknown argument: $1 (see --help)" >&2
		exit 2
		;;
	esac
	shift
done

die() {
	echo "stopped: $*" >&2
	exit 1
}

if [ "$(id -u)" != 0 ] && [ "${IMPORT_ALLOW_NON_ROOT:-}" != 1 ]; then
	die "run with sudo (--dry-run too: the dashboard backups are readable by root only)"
fi
[ -x "$bin" ] || die "no $bin: deploy stocks first (scripts/deploy.sh)"
[ -f "$env_file" ] || die "no $env_file: run deploy/install-ser8.sh first"
[ -d "$data" ] || die "no $data: run deploy/install-ser8.sh first"
id -u "$user" >/dev/null 2>&1 || die "no user $user: run deploy/install-ser8.sh first"

echo "--- 1. dashboard backup"
if [ -z "$from" ]; then
	shopt -s nullglob
	dirs=("$dashboard_home"/*/backups)
	shopt -u nullglob
	if [ ${#dirs[@]} = 0 ]; then
		die "no $dashboard_home/*/backups directory; pass the backup with --from FILE"
	fi
	if [ ${#dirs[@]} -gt 1 ]; then
		printf '  %s\n' "${dirs[@]}" >&2
		die "more than one dashboard backups directory (above); pass the backup with --from FILE"
	fi
	shopt -s nullglob
	backups=("${dirs[0]}"/dashboard-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9].db)
	shopt -u nullglob
	[ ${#backups[@]} -gt 0 ] || die "no dashboard-YYYYMMDD.db in ${dirs[0]}; pass the backup with --from FILE"
	# Date-stamped names sort chronologically; the glob is sorted.
	from=${backups[${#backups[@]} - 1]}
fi
[ -f "$from" ] || die "no such file: $from"
case "$(basename "$from")" in
dashboard.db) die "$from is the live dashboard database: pass a daily backup (dashboard-YYYYMMDD.db)" ;;
esac
if [ -e "$from-wal" ]; then
	die "$from has a -wal file beside it: pass a daily backup, not a live database"
fi
echo "backup: $from"

echo "--- 2. accounts"
# env_value prints the last value of key in server.env (systemd's EnvironmentFile: the last one wins)
# without its quotes. Only the two account keys are read; their values are never printed.
env_value() {
	local line v
	line=$(grep -E "^[[:space:]]*$1[[:space:]]*=" "$env_file" | tail -n 1) || true
	v=${line#*=}
	v=${v#"${v%%[![:space:]]*}"}
	v=${v%"${v##*[![:space:]]}"}
	case "$v" in
	\"*\") v=${v#\"} v=${v%\"} ;;
	\'*\') v=${v#\'} v=${v%\'} ;;
	esac
	printf '%s' "$v"
}
owner=$(env_value STOCKS_OWNER_EMAIL)
[ -n "$owner" ] || die "STOCKS_OWNER_EMAIL is empty in $env_file (docs/owner-checklist.md 3)"
accounts=("$owner")
IFS=, read -r -a members <<<"$(env_value STOCKS_MEMBER_EMAILS)"
for m in "${members[@]}"; do
	m=${m#"${m%%[![:space:]]*}"}
	m=${m%"${m##*[![:space:]]}"}
	[ -n "$m" ] && accounts+=("$m")
done
echo "accounts: ${#accounts[@]} (the owner and $((${#accounts[@]} - 1)) members from $env_file)"

if [ "$dry" = 1 ]; then
	cat <<EOF
--- plan (dry run: nothing below is done)
+ copy $from into a new $tmp_parent/stocks-import.XXXXXX (mode 700)
+ $bin import -from <copy> -db <tmp>/stocks.db -accounts <${#accounts[@]} accounts>
  (a member not in the backup is left out and the import runs again; a missing owner stops)
+ check: source = target in every table, foreign_key_check: no rows, integrity_check: ok
+ $bin backtest -market KR|US -json on the copy and on the new database; the bytes must match
+ $systemctl stop stocks
EOF
	if [ -e "$db" ]; then
		echo "+ mv $db $data/stocks-before-import-<date-time>.db (with its -wal/-shm if any)"
	fi
	cat <<EOF
+ install -o $user -g $user -m 600 <tmp>/stocks.db $db; rm -f $db-wal $db-shm
+ $systemctl start stocks; wait for $url/api/stocks/watchlist to answer 401
  (if it does not: put the kept database back and start stocks again)
+ rm -rf <tmp>
EOF
	exit 0
fi

tmp=""
stopped=0 # 1 while stocks is stopped by this script and not yet answering again
archive=""

# restore puts the kept database back (or removes the new one when there was none) and starts stocks.
restore() {
	echo "--- restoring the database from before the import" >&2
	"$systemctl" stop stocks || true
	rm -f "$db" "$db-wal" "$db-shm"
	if [ -n "$archive" ]; then
		local s
		for s in "" -wal -shm; do
			if [ -e "$archive$s" ]; then mv "$archive$s" "$db$s"; fi
		done
		echo "put $archive back as $db" >&2
	fi
	"$systemctl" start stocks || echo "stocks did not start: sudo journalctl -u stocks -n 50" >&2
}

cleanup() {
	local status=$?
	if [ "$stopped" = 1 ]; then
		restore
	fi
	if [ -n "$tmp" ]; then
		rm -rf "$tmp"
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

tmp=$(mktemp -d "$tmp_parent/stocks-import.XXXXXX")
chmod 700 "$tmp"
src=$tmp/$(basename "$from")
cp "$from" "$src"
new=$tmp/stocks.db
out=$tmp/import.txt

echo "--- 3. import"
left_out=0
while :; do
	rm -f "$new" "$new-wal" "$new-shm"
	list=$(IFS=,; printf '%s' "${accounts[*]}")
	if "$bin" import -from "$src" -db "$new" -accounts "$list" >"$out" 2>&1; then
		break
	fi
	n=$(sed -n 's/.*account \([0-9][0-9]*\) of -accounts is not in the source.*/\1/p' "$out" | head -n 1)
	if [ -z "$n" ]; then
		cat "$out" >&2
		die "the import failed (above); nothing was installed"
	fi
	if [ "$n" = 1 ]; then
		die "the owner account (STOCKS_OWNER_EMAIL) is not in the backup; nothing was installed"
	fi
	echo "member account $((n - 1)) is not in the backup: leaving it out (it is created at its first sign-in)"
	unset "accounts[$((n - 1))]"
	accounts=("${accounts[@]}")
	left_out=$((left_out + 1))
done
cat "$out"

echo "--- 4. checks"
# A table row is "name source target added newest"; an optional fetch cache the backup does not have
# (internal/store/import.go) is "name - - - skipped (reason)" and has no counts to compare.
skipped=$(awk '
	/^ *table +source +target +added +newest/ { t = 1; next }
	t && NF == 0 { t = 0 }
	t && $5 == "skipped" && $2 == "-" && $3 == "-" { n++; s = s (s == "" ? "" : ", ") $1; next }
	t { n++; if ($2 !~ /^[0-9]+$/ || $2 != $3) { bad++; printf "%s: source %s, target %s\n", $1, $2, $3 > "/dev/stderr" } }
	END { if (n == 0) { print "no table rows in the import report" > "/dev/stderr" } print s; exit (n == 0 || bad > 0) }
' "$out") || die "the import report does not match the backup (above); nothing was installed"
grep -qx 'foreign_key_check: no rows' "$out" || die "foreign_key_check is not clean; nothing was installed"
grep -qx 'integrity_check: ok' "$out" || die "integrity_check is not ok; nothing was installed"
echo "tables: source = target${skipped:+ (skipped: $skipped)}; foreign_key_check: no rows; integrity_check: ok"
for market in KR US; do
	"$bin" backtest -db "$src" -market "$market" -json >"$tmp/backtest-$market-backup.json" ||
		die "backtest $market on the backup failed; nothing was installed"
	"$bin" backtest -db "$new" -market "$market" -json >"$tmp/backtest-$market-new.json" ||
		die "backtest $market on the new database failed; nothing was installed"
	cmp -s "$tmp/backtest-$market-backup.json" "$tmp/backtest-$market-new.json" ||
		die "backtest $market differs between the backup and the new database; nothing was installed"
	echo "backtest $market: same ($(wc -c <"$tmp/backtest-$market-new.json") bytes)"
done
if [ -s "$new-wal" ]; then
	die "the new database still has a -wal file; nothing was installed"
fi

echo "--- 5. install"
"$systemctl" stop stocks
stopped=1
if [ -e "$db" ]; then
	archive=$data/stocks-before-import-$(date +%Y%m%d-%H%M%S).db
	for s in "" -wal -shm; do
		if [ -e "$db$s" ]; then mv "$db$s" "$archive$s"; fi
	done
	echo "kept the previous database as $archive"
fi
rm -f "$db-wal" "$db-shm"
install -o "$user" -g "$(id -gn "$user")" -m 600 "$new" "$db"
"$systemctl" start stocks
code=""
for _ in $(seq 1 30); do
	code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$url/api/stocks/watchlist" || true)
	[ "$code" = 401 ] && break
	"$systemctl" is-active --quiet stocks || break
	sleep 1
done
if [ "$code" != 401 ] || ! "$systemctl" is-active --quiet stocks; then
	die "stocks did not answer after the start (HTTP ${code:-none}): see sudo journalctl -u stocks -n 50"
fi
stopped=0
echo "stocks is active and answering"

echo "--- result"
echo "backup: $(basename "$from")"
echo "accounts: ${#accounts[@]} brought over, $left_out members left out"
grep -m 1 '^accounts: .*user ids' "$out" || true
awk '
	/^ *table +source +target +added +newest/ { t = 1; next }
	t && NF == 0 { t = 0 }
	t && $5 == "skipped" { r = $5; for (i = 6; i <= NF; i++) r = r " " $i; printf "  %-28s %s\n", $1, r; next }
	t { printf "  %-28s %10s rows\n", $1, $3; if ($1 == "stock_daily_candles") newest = $5 }
	END { print "newest daily candle: " (newest == "" ? "-" : newest) }
' "$out"
if [ -n "$archive" ]; then
	echo "previous database kept: $archive (delete it once the new one is checked)"
fi
echo "next: sign in again at the stocks site and check that /api/auth/me shows the owner's user id (the first one above) (docs/owner-checklist.md 7)"
