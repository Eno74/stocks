#!/usr/bin/env bash
# ser8: hand the stocks feature over from the dashboard to the stocks service in one run
# (docs/owner-checklist.md 9). Run from a checkout of this repository:
#
#   sudo bash deploy/switch-over.sh --dry-run    print the state and the plan, change nothing
#   sudo bash deploy/switch-over.sh              switch over
#   sudo bash deploy/switch-over.sh --rollback   give the stocks feature back to the dashboard
#
#   --force                run although a regular session (KR or US) is open
#   --no-import            keep the stocks database as it is (skip step 4)
#   --dashboard-env FILE   the dashboard's environment file, when systemd does not name it
#
# Toss revokes a client's token when a new one is issued, so two servers on the same keys answer
# each other with 401. Hence the order (safe to run again: a step already done is skipped):
#   1. checks: both services active, both server.env files, which provider keys the dashboard has
#      (names only), both sites answer. Stops while a regular session is open unless --force.
#   2. summary token: when stocks has no STOCKS_SUMMARY_TOKEN, makes one (openssl rand -base64 48)
#      and puts the same value in both files (DASHBOARD_STOCKS_SUMMARY_TOKEN on the dashboard).
#   3. dashboard off: DASHBOARD_STOCKS_URL into the dashboard's server.env, restart, and its
#      /api/stocks/watchlist must answer 404 without a session (401 while it serves stocks itself).
#      From here the dashboard uses no broker key.
#   4. latest data: the dashboard snapshots its database when it starts unless that day's backup
#      exists. So an earlier backup of today is moved aside before the restart of 3, and the backup
#      the dashboard then makes holds everything it collected. import-from-dashboard.sh installs
#      it (everyone signs in again). The live dashboard.db is never opened.
#   5. provider keys: copies the keys stocks reads (deploy/server.env.example; the dashboard uses
#      the same names) from the dashboard's server.env into a marked block at the end of the stocks
#      server.env. A key stocks already has is left alone; the dashboard's file keeps its keys.
#   6. stocks: restart, wait for it to answer, GET /api/summary with the token must be 200, a
#      summary of the provider lines in its log, and the same call with the dashboard's token
#      through the public address.
# A failure after 3 undoes the switch (the same as --rollback): the marked block is removed from
# the stocks server.env and stocks restarted, then DASHBOARD_STOCKS_URL is emptied and the dashboard
# restarted. The imported database and the summary token stay. Each file is copied beside itself
# (server.env.before-switch-DATE-TIME, mode 600) before its first change and replaced atomically
# with the same owner and mode. No value of either file is ever printed.
#
# For tests: SWITCH_STOCKS_DIR, SWITCH_STOCKS_USER, SWITCH_TMP_PARENT, SWITCH_SYSTEMCTL,
# SWITCH_JOURNALCTL, SWITCH_STOCKS_URL, SWITCH_PUBLIC_URL, SWITCH_DASHBOARD_URL (the address the
# dashboard is asked at), SWITCH_WAIT, SWITCH_BACKUP_WAIT, SWITCH_LOG_WAIT (seconds), SWITCH_NOW
# (epoch seconds); SWITCH_ALLOW_NON_ROOT=1 skips the root check.
set -euo pipefail

dir=${SWITCH_STOCKS_DIR:-/home/stocks/stocks}
user=${SWITCH_STOCKS_USER:-stocks}
tmp_parent=${SWITCH_TMP_PARENT:-/root}
systemctl=${SWITCH_SYSTEMCTL:-systemctl}
journalctl=${SWITCH_JOURNALCTL:-journalctl}
stocks_url=${SWITCH_STOCKS_URL:-http://127.0.0.1:8092}
public_url=${SWITCH_PUBLIC_URL:-https://stocks.eno74.party}
dashboard_url=${SWITCH_DASHBOARD_URL:-https://dash.eno74.party}
wait_s=${SWITCH_WAIT:-60}               # for a restarted service to answer
backup_wait=${SWITCH_BACKUP_WAIT:-300}  # for the dashboard's backup after its restart
log_wait=${SWITCH_LOG_WAIT:-20}         # before the stocks log is read
stocks_env=$dir/server.env
import_script=$(dirname "$0")/import-from-dashboard.sh

# The provider keys stocks reads (deploy/server.env.example). The dashboard's server.env has them
# under the same names (its .env.example).
keys=(TOSS_CLIENT_ID TOSS_CLIENT_SECRET KIS_APP_KEY KIS_APP_SECRET DART_API_KEY
	DATA_GO_KR_API_KEY ALPHAVANTAGE_API_KEY FRED_API_KEY ECOS_API_KEY)
# With these stocks collects what cannot be fetched again (candles, consensus, flows).
broker_keys=(TOSS_CLIENT_ID TOSS_CLIENT_SECRET KIS_APP_KEY KIS_APP_SECRET)
# The copied keys sit between these two lines of the stocks server.env.
block_begin='# >>> deploy/switch-over.sh'
block_end='# <<< deploy/switch-over.sh'

mode=switch
force=0
import=1
dashboard_env=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) mode=dry ;;
	--rollback) mode=rollback ;;
	--force) force=1 ;;
	--no-import) import=0 ;;
	--dashboard-env)
		[ $# -ge 2 ] || { echo "--dashboard-env needs a file" >&2; exit 2; }
		dashboard_env=$2
		shift
		;;
	-h | --help)
		sed -n '2,41p' "$0"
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

warn() {
	echo "warning: $*" >&2
}

# --- server.env: read and edit without a value in any argument list or on the screen ---

# assignment splits a "KEY=value" line of a systemd EnvironmentFile into a_key and a_raw (the text
# after "="); a comment or blank line returns 1.
assignment() {
	[[ $1 =~ ^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)[[:space:]]*=(.*)$ ]] || return 1
	a_key=${BASH_REMATCH[1]}
	a_raw=${BASH_REMATCH[2]}
}

# env_raw FILE KEY prints the text after "=" of the last assignment of KEY (systemd: the last wins).
env_raw() {
	local line raw=""
	while IFS= read -r line || [ -n "$line" ]; do
		if assignment "$line" && [ "$a_key" = "$2" ]; then raw=$a_raw; fi
	done <"$1"
	printf '%s' "$raw"
}

# env_value FILE KEY prints that value without surrounding spaces and quotes.
env_value() {
	local v
	v=$(env_raw "$1" "$2")
	v=${v#"${v%%[![:space:]]*}"}
	v=${v%"${v##*[![:space:]]}"}
	case "$v" in
	\"*\") v=${v#\"} v=${v%\"} ;;
	\'*\') v=${v#\'} v=${v%\'} ;;
	esac
	printf '%s' "$v"
}

env_has() {
	[ -n "$(env_value "$1" "$2")" ]
}

has_block() {
	grep -q "^$block_begin" "$1"
}

stamp=$(date +%Y%m%d-%H%M%S)
declare -A copies=() # file -> its copy from before this run's first change
env_tmp=""           # a half-written replacement, removed on exit
out=()               # the lines write_env writes

# write_env FILE replaces FILE with the lines in out: a copy of the file from before the first
# change stays beside it, the new content goes to a temporary file in the same directory with the
# owner and mode of FILE and is renamed over it.
write_env() {
	local file=$1 copy
	if [ -z "${copies[$file]:-}" ]; then
		copy=$file.before-switch-$stamp
		(umask 077 && cp --preserve=ownership,timestamps "$file" "$copy") || return 1
		copies[$file]=$copy
		echo "kept $file from before as $copy (mode 600)"
	fi
	env_tmp=$(mktemp "$file.XXXXXX") || return 1
	if [ ${#out[@]} -gt 0 ]; then
		printf '%s\n' "${out[@]}" >"$env_tmp" || return 1
	fi
	chown --reference="$file" "$env_tmp" || return 1
	chmod --reference="$file" "$env_tmp" || return 1
	mv -f "$env_tmp" "$file" || return 1
	env_tmp=""
}

# env_set FILE KEY VALUE sets the last assignment of KEY in place, or adds one at the end.
env_set() {
	local file=$1 i last=-1
	mapfile -t out <"$file" || return 1
	for i in "${!out[@]}"; do
		if assignment "${out[$i]}" && [ "$a_key" = "$2" ]; then last=$i; fi
	done
	if [ "$last" -ge 0 ]; then out[last]="$2=$3"; else out+=("$2=$3"); fi
	write_env "$file"
}

# env_empty FILE KEY empties every assignment of KEY and keeps the lines.
env_empty() {
	local file=$1 i
	mapfile -t out <"$file" || return 1
	for i in "${!out[@]}"; do
		if assignment "${out[$i]}" && [ "$a_key" = "$2" ]; then out[i]="$2="; fi
	done
	write_env "$file"
}

# block_add FILE LINE... puts the lines into the marked block, which it adds at the end of FILE.
block_add() {
	local file=$1 i end=-1
	shift
	mapfile -t out <"$file" || return 1
	for i in "${!out[@]}"; do
		if [[ ${out[$i]} == "$block_end"* ]]; then end=$i; fi
	done
	if [ "$end" -ge 0 ]; then
		out=("${out[@]:0:end}" "$@" "${out[@]:end}")
	else
		out+=("$block_begin: provider keys copied from the dashboard's server.env."
			"# The last assignment of a name wins, so these override empty lines above."
			"# 'switch-over.sh --rollback' removes this block; edit a key above it, not here."
			"$@" "$block_end")
	fi
	write_env "$file"
}

# block_remove FILE takes the marked block out and leaves every other line as it is.
block_remove() {
	local file=$1 line inside=0
	local -a all
	mapfile -t all <"$file" || return 1
	out=()
	for line in "${all[@]}"; do
		if [[ $line == "$block_begin"* ]]; then inside=1; continue; fi
		if [[ $line == "$block_end"* ]]; then inside=0; continue; fi
		if [ "$inside" = 0 ]; then out+=("$line"); fi
	done
	if [ "$inside" = 1 ]; then
		echo "$file: the block '$block_begin' has no end line; edit the file by hand" >&2
		return 1
	fi
	write_env "$file"
}

# --- probes ---

# http_code URL prints the status of a GET without credentials ("000" when nothing answers).
http_code() {
	curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$1" 2>/dev/null || true
}

# summary_code ORIGIN TOKEN prints the status of GET ORIGIN/api/summary with the token. The header
# goes through stdin, so the token is in no argument list.
summary_code() {
	printf 'Authorization: Bearer %s\n' "$2" |
		curl -s -o /dev/null -w '%{http_code}' --max-time 10 -H @- "$1/api/summary" 2>/dev/null || true
}

# wait_code URL WANT polls until the GET answers WANT; the last status stays in last_code.
last_code=""
wait_code() {
	local i
	for ((i = 0; i < wait_s; i++)); do
		last_code=$(http_code "$1")
		if [ "$last_code" = "$2" ]; then return 0; fi
		sleep 1
	done
	return 1
}

# open_sessions prints the regular sessions open now: KR 09:00-15:30 Asia/Seoul and US 09:30-16:00
# America/New_York, Monday to Friday. Holidays are not known here and count as open.
open_sessions() {
	local now=${SWITCH_NOW:-$(date +%s)} t open=""
	t=$(TZ=Asia/Seoul date -d "@$now" +%u%H%M)
	if ((${t:0:1} <= 5 && 10#${t:1} >= 900 && 10#${t:1} < 1530)); then open="KR"; fi
	t=$(TZ=America/New_York date -d "@$now" +%u%H%M)
	if ((${t:0:1} <= 5 && 10#${t:1} >= 930 && 10#${t:1} < 1600)); then open="${open:+$open and }US"; fi
	printf '%s' "$open"
}

# dashboard_backups prints where the dashboard writes dashboard-YYYYMMDD.db: DASHBOARD_BACKUP_DIR,
# else backups/ beside DASHBOARD_DB, else backups/ in its working directory (where server.env is).
dashboard_backups() {
	local d
	d=$(env_value "$dashboard_env" DASHBOARD_BACKUP_DIR)
	if [ -z "$d" ]; then
		d=$(env_value "$dashboard_env" DASHBOARD_DB)
		d=$(dirname "${d:-dashboard.db}")/backups
		d=${d#./}
	fi
	case "$d" in
	/*) ;;
	*) d=$(dirname "$dashboard_env")/$d ;;
	esac
	printf '%s' "$d"
}

# newest_backup prints the newest dashboard-YYYYMMDD.db (the names sort by date).
newest_backup() {
	local -a b
	shopt -s nullglob
	b=("$backups"/dashboard-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9].db)
	shopt -u nullglob
	if [ ${#b[@]} -gt 0 ]; then printf '%s' "${b[${#b[@]} - 1]}"; fi
}

# log_summary SINCE reports what the stocks log says about the providers since the restart. It
# prints its own words and lines made of counts only: a log line is never echoed as it is.
log_summary() {
	local log p n statuses other counts
	log=$("$journalctl" -u stocks --since "@$1" --no-pager -o cat 2>/dev/null |
		sed -E 's#^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} ##' || true)
	if [ -z "$log" ]; then
		warn "no stocks log lines since the restart: read sudo journalctl -u stocks -n 50"
		return 0
	fi
	for p in toss kis; do
		if grep -qx "stocks: $p disabled" <<<"$log"; then
			echo "log: $p is off (its two keys are not both set)"
			continue
		fi
		n=$(grep -c "^$p /" <<<"$log" || true)
		if [ "$n" = 0 ]; then
			echo "log: $p is on, no failed call so far"
			continue
		fi
		statuses=$(grep "^$p /" <<<"$log" | grep -oE 'status [0-9]{3}' | sort | uniq -c |
			awk '{ printf "%s%s x%s", (NR > 1 ? ", " : ""), $3, $1 }' || true)
		echo "log: $p is on, $n failed calls so far${statuses:+ (HTTP $statuses)}"
		case "$statuses" in
		*401*) echo "     401: the key is wrong, or another server still uses it (for Toss: is the dashboard really off?)" ;;
		esac
		case "$p:$statuses" in
		toss:*403*) echo "     403: Toss does not allow this machine's public IP (WTS settings > Open API)" ;;
		esac
	done
	if grep -q '^STOCKS_SUMMARY_TOKEN is empty or shorter' <<<"$log"; then
		echo "log: GET /api/summary is off (the token is missing or too short)"
	fi
	other=$(grep -cE '^(market weather|sentiment|ecos|stock events|stock disclosures|fundamentals|consensus|flows|news|estimates)[ :]' <<<"$log" || true)
	counts=$(grep -xE '(candles (KR|US): [0-9]+ series, [0-9]+ rows written, [0-9]+ failed|grades: [0-9]+ accounts, [0-9]+ rebuilt, [0-9]+ rows written, [0-9]+ failed)' <<<"$log" || true)
	if [ -n "$counts" ]; then
		printf '%s\n' "$counts" | sed 's/^/log: /'
	else
		echo "log: the first collection round has not finished (candles and grades lines come in a few minutes)"
	fi
	echo "log: lines from the other collectors: $other (read them with sudo journalctl -u stocks --since '-10 min')"
}

# --- rollback ---

backups=""
today="" # today's backup as the dashboard names it
aside="" # where this run moved an earlier backup of today

# restore_aside puts today's earlier backup back unless the dashboard made a new one.
restore_aside() {
	if [ -n "$aside" ] && [ -e "$aside" ] && [ ! -e "$today" ]; then
		if mv "$aside" "$today"; then
			echo "put today's earlier dashboard backup back as $today"
			aside=""
		fi
	fi
}

# rollback gives the stocks feature back to the dashboard. Stocks loses the keys this script
# copied before the dashboard gets its own stocks back, so the two never use the Toss keys at once.
# It runs with errexit off (always called in a condition) and returns 1 when a step failed.
rollback() {
	local k failed=0 restart=0
	local -a left=()
	restore_aside
	if has_block "$stocks_env"; then
		if ! block_remove "$stocks_env"; then
			echo "could not edit $stocks_env: the dashboard is left as it is, so the keys are not used twice" >&2
			return 1
		fi
		echo "stocks: removed the keys this script copied from $stocks_env"
		if "$systemctl" restart stocks && wait_code "$stocks_url/api/stocks/watchlist" 401; then
			echo "stocks: restarted without them and answering"
		else
			warn "stocks did not come back after the restart: sudo journalctl -u stocks -n 50"
			failed=1
		fi
	else
		echo "stocks: $stocks_env holds no keys copied by this script"
	fi
	for k in "${broker_keys[@]}"; do
		if env_has "$stocks_env" "$k"; then left+=("$k"); fi
	done
	if [ ${#left[@]} -gt 0 ]; then
		warn "stocks still holds ${left[*]} (not copied by this script). Two servers on the same Toss keys revoke each other's token: empty them in $stocks_env and restart stocks"
	fi
	if env_has "$dashboard_env" DASHBOARD_STOCKS_URL; then
		if ! env_empty "$dashboard_env" DASHBOARD_STOCKS_URL; then
			echo "could not edit $dashboard_env: empty DASHBOARD_STOCKS_URL there and run sudo systemctl restart dashboard" >&2
			return 1
		fi
		echo "dashboard: emptied DASHBOARD_STOCKS_URL in $dashboard_env"
		restart=1
	elif [ "$(http_code "$dashboard_url/api/stocks/watchlist")" = 404 ]; then
		restart=1 # the file is without the switch, the running dashboard is not
	fi
	if [ "$restart" = 1 ]; then
		if "$systemctl" restart dashboard && wait_code "$dashboard_url/api/stocks/watchlist" 401; then
			echo "dashboard: restarted; it serves and collects stocks itself again"
		else
			warn "the dashboard did not come back with its own stocks (HTTP $last_code): sudo journalctl -u dashboard -n 50"
			failed=1
		fi
	else
		echo "dashboard: DASHBOARD_STOCKS_URL is not set and it serves stocks itself"
	fi
	return "$failed"
}

# --- 1. checks ---

echo "--- 1. checks"
if [ "$(id -u)" != 0 ] && [ "${SWITCH_ALLOW_NON_ROOT:-}" != 1 ]; then
	die "run with sudo (--dry-run too: both server.env files are readable by their owners only)"
fi
for tool in curl openssl; do
	command -v "$tool" >/dev/null || die "$tool not found"
done
[ -f "$import_script" ] || die "no $import_script: run this from a checkout of the repository"
[ -f "$stocks_env" ] || die "no $stocks_env: run deploy/install-ser8.sh first"
if [ -z "$dashboard_env" ]; then
	# "/path/server.env (ignore_errors=yes)"; one line per EnvironmentFile.
	found=$("$systemctl" show -p EnvironmentFiles --value dashboard 2>/dev/null || true)
	if [ "$(grep -c . <<<"$found")" != 1 ]; then
		die "systemd does not name one environment file for dashboard.service: pass it with --dashboard-env FILE"
	fi
	dashboard_env=${found% (ignore_errors=*}
fi
[ -f "$dashboard_env" ] || die "no such file: $dashboard_env (the dashboard's environment file)"
echo "stocks: $stocks_env"
echo "dashboard: $dashboard_env"

for unit in dashboard stocks; do
	if "$systemctl" is-active --quiet "$unit"; then
		echo "$unit.service: active"
	elif [ "$mode" = rollback ]; then
		warn "$unit.service is not active"
	else
		die "$unit.service is not active: sudo systemctl status $unit"
	fi
done

if [ "$mode" = rollback ]; then
	echo "--- rollback"
	if rollback; then
		echo "--- result"
		echo "the dashboard has the stocks feature back; stocks shows its stored data without provider keys."
		echo "the stocks database and the summary token are as they were. Switch over again: sudo bash deploy/switch-over.sh"
		exit 0
	fi
	die "the rollback did not finish (above)"
fi

moved_before=0 # 1: an earlier run already copied the keys, so stocks is the collector
if has_block "$stocks_env"; then moved_before=1; fi
to_copy=()
have=()
missing=()
for k in "${keys[@]}"; do
	if env_has "$stocks_env" "$k"; then
		have+=("$k")
	elif env_has "$dashboard_env" "$k"; then
		to_copy+=("$k")
	else
		missing+=("$k")
	fi
done
echo "provider keys, names only:"
echo "  to copy from the dashboard: ${to_copy[*]:-none}"
echo "  already in stocks (left alone): ${have[*]:-none}"
echo "  in neither file: ${missing[*]:-none}"
if [ ${#to_copy[@]} = 0 ] && [ ${#have[@]} = 0 ]; then
	die "neither file has a provider key: nothing to switch over"
fi
if ! env_has "$dashboard_env" DASHBOARD_STOCKS_EMAIL; then
	warn "DASHBOARD_STOCKS_EMAIL is empty in the dashboard's file: nobody will see the summary card"
fi

do_import=$import
if [ "$moved_before" = 1 ]; then do_import=0; fi
if [ "$do_import" = 1 ]; then
	by_hand=()
	for k in "${broker_keys[@]}"; do
		if env_has "$stocks_env" "$k"; then by_hand+=("$k"); fi
	done
	if [ ${#by_hand[@]} -gt 0 ]; then
		die "stocks already holds ${by_hand[*]} (not copied by this script), so it may be collecting already, and step 4 would replace its database with the dashboard's. Add --no-import to keep the stocks database, or empty those keys in $stocks_env to import"
	fi
	backups=$(dashboard_backups)
	[ -d "$backups" ] || die "no $backups (the dashboard's backups directory)"
fi

code=$(http_code "$stocks_url/api/stocks/watchlist")
[ "$code" = 401 ] || die "stocks answers HTTP $code at $stocks_url/api/stocks/watchlist, not 401"
code=$(http_code "$public_url/api/stocks/watchlist")
[ "$code" = 401 ] || die "$public_url/api/stocks/watchlist answers HTTP $code, not 401: the dashboard would link to a site that does not answer"
echo "stocks: answering at $stocks_url and at $public_url"
dash_code=$(http_code "$dashboard_url/api/stocks/watchlist")
case "$dash_code" in
401) echo "dashboard: serves stocks itself ($dashboard_url/api/stocks/watchlist is 401 without a session)" ;;
404) echo "dashboard: already hands stocks off ($dashboard_url/api/stocks/watchlist is 404)" ;;
*) die "the dashboard answers HTTP $dash_code at $dashboard_url/api/stocks/watchlist (401: it serves stocks, 404: handed off)" ;;
esac

open=$(open_sessions)
if [ -n "$open" ]; then
	note="the regular $open session is open now (holidays are not known here), and between steps 3 and 6 nobody collects quotes"
	if [ "$mode" = dry ]; then
		warn "$note. The real run stops here without --force"
	elif [ "$force" = 1 ]; then
		warn "$note. Running anyway (--force)"
	else
		die "$note. Run it when both markets are closed, or add --force"
	fi
else
	echo "markets: no regular KR or US session is open"
fi

token=$(env_value "$stocks_env" STOCKS_SUMMARY_TOKEN)
dash_token=$(env_value "$dashboard_env" DASHBOARD_STOCKS_SUMMARY_TOKEN)
url_now=$(env_value "$dashboard_env" DASHBOARD_STOCKS_URL)

if [ "$mode" = dry ]; then
	echo "--- plan (dry run: nothing below is done)"
	echo "+ before its first change each server.env is copied beside itself as server.env.before-switch-<date-time> (mode 600)"
	if [ ${#token} -ge 32 ]; then
		echo "+ 2. STOCKS_SUMMARY_TOKEN: already set"
	elif [ ${#dash_token} -ge 32 ]; then
		echo "+ 2. STOCKS_SUMMARY_TOKEN: the dashboard's DASHBOARD_STOCKS_SUMMARY_TOKEN copied into $stocks_env"
	else
		echo "+ 2. STOCKS_SUMMARY_TOKEN: openssl rand -base64 48 into $stocks_env and, as DASHBOARD_STOCKS_SUMMARY_TOKEN, into $dashboard_env"
	fi
	if [ "$url_now" = "$public_url" ]; then
		echo "+ 3. DASHBOARD_STOCKS_URL: already $public_url"
	else
		echo "+ 3. DASHBOARD_STOCKS_URL=$public_url into $dashboard_env"
	fi
	if [ "$do_import" = 1 ]; then
		echo "+    mv $backups/dashboard-<today>.db aside (if it exists) so that the dashboard snapshots again"
		echo "+    $systemctl restart dashboard; wait for $dashboard_url/api/stocks/watchlist to answer 404"
		echo "+ 4. wait for the new $backups/dashboard-<today>.db, then"
		echo "+    bash $import_script --from <that backup>   (replaces the stocks database; the old one stays beside it; everyone signs in again)"
	else
		echo "+    $systemctl restart dashboard only if its file changed or it still serves stocks"
		if [ "$moved_before" = 1 ]; then
			echo "+ 4. no import: an earlier run moved the keys, so stocks collects already and its data is the newer"
		else
			echo "+ 4. no import (--no-import): the stocks database stays as it is"
		fi
	fi
	echo "+ 5. copy into a marked block at the end of $stocks_env: ${to_copy[*]:-nothing}"
	echo "+ 6. $systemctl restart stocks (if its file changed); wait for 401 at $stocks_url/api/stocks/watchlist;"
	echo "+    GET /api/summary with the token must be 200; summary of the provider lines in the stocks log"
	echo "+ a failure after 3 undoes the switch: the same as --rollback"
	exit 0
fi

# --- switch over ---

tmp=""
armed=0         # 1 once this run turned the switch or copied keys: a failure rolls back
stocks_dirty=0  # the stocks server.env changed since stocks last started
dash_dirty=0    # the same for the dashboard
restarted_at="" # when this run restarted stocks

cleanup() {
	local status=$?
	trap - EXIT
	set +e
	if [ -n "$env_tmp" ]; then rm -f "$env_tmp"; fi
	if [ "$status" != 0 ]; then
		if [ "$armed" = 1 ]; then
			echo "--- failed: giving the stocks feature back to the dashboard" >&2
			if rollback; then
				echo "rolled back: the dashboard collects stocks again and stocks has no copied keys. Nothing else is lost; fix the cause above and run again" >&2
			else
				echo "the rollback did not finish. By hand, in this order: remove the block '$block_begin' from $stocks_env, sudo systemctl restart stocks, empty DASHBOARD_STOCKS_URL in $dashboard_env, sudo systemctl restart dashboard" >&2
			fi
		else
			restore_aside
		fi
	fi
	if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

tmp=$(mktemp -d "$tmp_parent/stocks-switch.XXXXXX")

echo "--- 2. summary token"
if [ ${#token} -ge 32 ]; then
	echo "STOCKS_SUMMARY_TOKEN: already set"
else
	if [ ${#dash_token} -ge 32 ]; then
		token=$dash_token
		echo "STOCKS_SUMMARY_TOKEN: taking the value of the dashboard's DASHBOARD_STOCKS_SUMMARY_TOKEN"
	else
		token=$(openssl rand -base64 48 | tr -d '\n')
		[ ${#token} -ge 32 ] || die "openssl rand did not give a token"
		echo "STOCKS_SUMMARY_TOKEN: made a new one (openssl rand -base64 48, ${#token} characters)"
	fi
	env_set "$stocks_env" STOCKS_SUMMARY_TOKEN "$token" || die "could not edit $stocks_env"
	stocks_dirty=1
fi
if [ "$dash_token" = "$token" ]; then
	echo "DASHBOARD_STOCKS_SUMMARY_TOKEN: already the same value"
else
	env_set "$dashboard_env" DASHBOARD_STOCKS_SUMMARY_TOKEN "$token" || die "could not edit $dashboard_env"
	dash_dirty=1
	echo "DASHBOARD_STOCKS_SUMMARY_TOKEN: set to the same value"
fi

echo "--- 3. dashboard: stocks off"
if [ "$url_now" = "$public_url" ]; then
	echo "DASHBOARD_STOCKS_URL: already $public_url"
else
	armed=1
	env_set "$dashboard_env" DASHBOARD_STOCKS_URL "$public_url" || die "could not edit $dashboard_env"
	dash_dirty=1
	echo "DASHBOARD_STOCKS_URL: set to $public_url"
fi
if [ "$do_import" = 1 ]; then
	# The dashboard skips its start-up snapshot when today's file exists; the service has no TZ of
	# its own, so its "today" is the machine's.
	today=$backups/dashboard-$(env -u TZ date +%Y%m%d).db
	if [ -e "$today" ]; then
		aside=$today.before-switch-${stamp#*-}
		mv "$today" "$aside"
		echo "moved today's earlier backup aside ($aside): the dashboard makes a new one when it starts"
	fi
	: >"$tmp/before-restart"
	sleep 1 # the new backup must be newer than this file
fi
if [ "$dash_dirty" = 1 ] || [ "$dash_code" != 404 ] || [ "$do_import" = 1 ]; then
	"$systemctl" restart dashboard || die "the dashboard did not restart: sudo journalctl -u dashboard -n 50"
	wait_code "$dashboard_url/api/stocks/watchlist" 404 ||
		die "the dashboard answers HTTP $last_code at /api/stocks/watchlist after the restart, not 404: sudo journalctl -u dashboard -n 50"
	"$systemctl" is-active --quiet dashboard || die "dashboard.service is not active after the restart"
	dash_dirty=0
	echo "dashboard: restarted, active, and its /api/stocks/* is gone (404). It uses no broker key from here"
	if "$journalctl" -u dashboard --since "-2 min" --no-pager -o cat 2>/dev/null | grep -q 'stocks: handed off to DASHBOARD_STOCKS_URL'; then
		echo "dashboard log: stocks handed off to DASHBOARD_STOCKS_URL"
	fi
else
	echo "dashboard: already hands stocks off; not restarted"
fi

echo "--- 4. latest data"
if [ "$do_import" = 1 ]; then
	fresh=""
	for ((i = 0; i < backup_wait; i++)); do
		newest=$(newest_backup)
		if [ -n "$newest" ] && [ "$newest" -nt "$tmp/before-restart" ]; then
			fresh=$newest
			break
		fi
		sleep 1
	done
	[ -n "$fresh" ] || die "no dashboard backup newer than the restart appeared in $backups within ${backup_wait}s: sudo journalctl -u dashboard -n 30 (look for 'backup failed')"
	echo "the dashboard's backup from after it stopped collecting: $fresh"
	IMPORT_STOCKS_DIR=$dir IMPORT_STOCKS_USER=$user IMPORT_TMP_PARENT=$tmp_parent \
		IMPORT_SYSTEMCTL=$systemctl IMPORT_STOCKS_URL=$stocks_url \
		IMPORT_ALLOW_NON_ROOT=${SWITCH_ALLOW_NON_ROOT:-} \
		bash "$import_script" --from "$fresh" 2>&1 | sed 's/^/    /' ||
		die "the import did not finish (above); the stocks database is the one from before"
	stocks_dirty=0 # the import started stocks again
	echo "imported. The new database has no sessions: everyone signs in again at $public_url"
elif [ "$moved_before" = 1 ]; then
	echo "no import: an earlier run moved the keys, so stocks collects already and its data is the newer"
else
	echo "no import (--no-import): the stocks database stays as it is"
fi

echo "--- 5. provider keys"
if [ ${#to_copy[@]} -gt 0 ]; then
	block=()
	for k in "${to_copy[@]}"; do
		block+=("$k=$(env_raw "$dashboard_env" "$k")")
	done
	armed=1
	block_add "$stocks_env" "${block[@]}" || die "could not edit $stocks_env"
	stocks_dirty=1
	echo "copied into $stocks_env: ${to_copy[*]}"
else
	echo "nothing to copy"
fi
if [ ${#have[@]} -gt 0 ]; then echo "left alone in stocks: ${have[*]}"; fi
if [ ${#missing[@]} -gt 0 ]; then echo "in neither file (their cards stay 'not configured'): ${missing[*]}"; fi
echo "the dashboard's file keeps every key: unused while DASHBOARD_STOCKS_URL is set, except ECOS_API_KEY (its economy widget)"

echo "--- 6. stocks: restart and checks"
if [ "$stocks_dirty" = 1 ]; then
	restarted_at=$(date +%s)
	"$systemctl" restart stocks || die "stocks did not restart: sudo journalctl -u stocks -n 50"
fi
wait_code "$stocks_url/api/stocks/watchlist" 401 ||
	die "stocks answers HTTP $last_code at /api/stocks/watchlist, not 401: sudo journalctl -u stocks -n 50"
"$systemctl" is-active --quiet stocks || die "stocks.service is not active"
if [ -n "$restarted_at" ]; then
	echo "stocks: restarted, active and answering"
else
	echo "stocks: active and answering; not restarted (its file did not change)"
fi
code=$(summary_code "$stocks_url" "$token")
[ "$code" = 200 ] || die "GET /api/summary with the token answers HTTP $code, not 200"
code=$(http_code "$stocks_url/api/summary")
if [ "$code" = 401 ]; then
	echo "summary: 200 with the token, 401 without"
else
	warn "GET /api/summary without a token answers HTTP $code, not 401"
fi
code=$(summary_code "$public_url" "$(env_value "$dashboard_env" DASHBOARD_STOCKS_SUMMARY_TOKEN)")
if [ "$code" = 200 ]; then
	echo "summary: the dashboard's token gets 200 at $public_url/api/summary (the call its card makes)"
else
	warn "the dashboard's token gets HTTP $code at $public_url/api/summary: the summary card will show the link only"
fi
if [ -n "$restarted_at" ]; then
	sleep "$log_wait"
	log_summary "$restarted_at"
fi
armed=0

echo "--- result"
echo "stocks collects now; the dashboard links to it and shows the summary card to the owner."
if [ "$do_import" = 1 ]; then
	echo "- sign in again at $public_url (every account)."
fi
echo "- in the browser: quotes and the live mark at $public_url, and the stocks card on the dashboard (docs/owner-checklist.md 9)."
for f in "$stocks_env" "$dashboard_env"; do
	if [ -n "${copies[$f]:-}" ]; then
		echo "- $f from before this run: ${copies[$f]} (holds secrets; sudo rm it once the switch is checked)"
	fi
done
if [ -n "$aside" ]; then
	echo "- today's earlier dashboard backup: $aside (the dashboard does not rotate it; sudo rm it when you like)"
fi
echo "- undo: sudo bash deploy/switch-over.sh --rollback"
