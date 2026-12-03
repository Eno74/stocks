#!/usr/bin/env bash
# One-time move of stocks from the system unit stocks.service (account stocks, /home/stocks/stocks)
# to the rootless container of the apps account (deploy/podman/stocks.container). Run as eno74 on
# ser8 from a clean checkout of main; it asks for the sudo password where root is needed. The same
# steps by hand, and the cleanup afterwards: docs/container-cutover.md.
#
#   deploy/podman/cutover.sh --dry-run    the checks and the plan; changes nothing
#   deploy/podman/cutover.sh              cut over
#   deploy/podman/cutover.sh --rollback   back to the system unit, with the container's data
#
#   --force   run although the KRX regular session is open (09:00-15:30 Asia/Seoul, Monday to
#             Friday; holidays are not known here and count as open)
#
# Steps:
#   1. checks: not root, the apps-egress rule active, apps reachable over ssh, the system unit
#      active and answering, the container unit not, the old server.env and database there.
#   2. apps home: /home/apps/stocks and data/ (700, apps), server.env (600, apps) written from the
#      old one without the names the unit sets (STOCKS_ADDR, STOCKS_DB, STOCKS_BACKUP_DIR,
#      STOCKS_WEB_DIR, STOCKS_PUBLIC_URL) and without the quotes around values: systemd's
#      EnvironmentFile removes them, podman's keeps them as part of the value.
#   3. image and unit: deploy/podman/deploy.sh --install-only. The build runs while the system unit
#      keeps serving.
#   4. system unit off (disable --now), then data/ copied to the apps home (rsync --delete), so the
#      SQLite files are from one moment.
#   5. container on (systemctl --user start stocks as apps) and checked at 127.0.0.1:8092: active,
#      / is 200, /api/auth/me is 401, still active 3 s later, GET /api/summary with the token is 200.
# A failure in 4 or 5 (or Ctrl-C) goes back: the container is stopped and its unit file removed,
# the system unit is enabled and started on its data as it was before 4, and checked. The old
# directory is never changed by a cutover.
#
# --rollback, after a cutover: stops the container, moves the old data/ aside
# (data.before-rollback-DATE-TIME), copies the container's data/ there, starts the system unit,
# and removes the container's unit file once the system unit answers (else starts the container
# again).
#
# No value of either server.env is printed or put in an argument list: the files are read by a
# root shell that writes the other file, and the summary token reaches curl through a pipe.
#
# For tests: CUTOVER_SUDO, CUTOVER_DEPLOY (the deploy script), CUTOVER_OLD_DIR, CUTOVER_OLD_USER,
# CUTOVER_OLD_GROUP, CUTOVER_APPS_HOME, CUTOVER_APPS_USER, CUTOVER_APPS_GROUP, CUTOVER_URL,
# CUTOVER_PUBLIC_URL, CUTOVER_WAIT, CUTOVER_SETTLE (seconds), CUTOVER_NOW (epoch seconds);
# DEPLOY_TARGET as in deploy.sh ("local" runs the apps part as the current user).
set -euo pipefail

old_dir=${CUTOVER_OLD_DIR:-/home/stocks/stocks}
old_user=${CUTOVER_OLD_USER:-stocks}
old_group=${CUTOVER_OLD_GROUP:-$old_user}
apps_home=${CUTOVER_APPS_HOME:-/home/apps}
apps_user=${CUTOVER_APPS_USER:-apps}
apps_group=${CUTOVER_APPS_GROUP:-$apps_user}
url=${CUTOVER_URL:-http://127.0.0.1:8092}
public_url=${CUTOVER_PUBLIC_URL:-https://stocks.eno74.party}
wait_s=${CUTOVER_WAIT:-60}
settle=${CUTOVER_SETTLE:-3}
sudo=${CUTOVER_SUDO:-sudo}
deploy=${CUTOVER_DEPLOY:-$(dirname "${BASH_SOURCE[0]}")/deploy.sh}
target=${DEPLOY_TARGET:-apps@localhost}
old_unit=stocks # the system unit (deploy/stocks.service)
unit=stocks     # the apps user unit Quadlet makes from stocks.container
quadlet=stocks.container
new_dir=$apps_home/stocks
old_env=$old_dir/server.env
new_env=$new_dir/server.env

mode=cutover
force=0
for arg in "$@"; do
	case $arg in
	--dry-run) mode=dry ;;
	--rollback) mode=rollback ;;
	--force) force=1 ;;
	-h | --help)
		sed -n '2,44p' "$0"
		exit 0
		;;
	*)
		echo "unknown argument: $arg (see --help)" >&2
		exit 2
		;;
	esac
done

die() {
	echo "stopped: $*" >&2
	exit 1
}
warn() { echo "warning: $*" >&2; }

# remote SCRIPT runs SCRIPT in the apps account.
remote() {
	if [ "$target" = local ]; then
		bash -c "$1"
	else
		ssh -o BatchMode=yes "$target" "$1"
	fi
}

# http_code URL prints the status of a GET without credentials ("000" when nothing answers).
http_code() {
	curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$1" 2>/dev/null || true
}

# active old|new: the system unit or the container unit is active.
active() {
	case $1 in
	old) systemctl is-active --quiet "$old_unit" ;;
	new) remote "systemctl --user is-active --quiet $unit" ;;
	esac
}

# healthy old|new waits for the unit to be active and / to answer 200, then wants 401 from
# /api/auth/me (the server itself, without a session) and the unit still active after $settle s.
last=""
healthy() {
	local i
	for ((i = 0; i < wait_s; i++)); do
		if active "$1"; then
			last=$(http_code "$url/")
			if [ "$last" = 200 ]; then break; fi
		else
			last="unit not active"
		fi
		sleep 1
	done
	if [ "$last" != 200 ]; then return 1; fi
	last=$(http_code "$url/api/auth/me")
	if [ "$last" != 401 ]; then
		last="/api/auth/me answers HTTP $last, not 401"
		return 1
	fi
	sleep "$settle"
	if ! active "$1"; then
		last="the unit stopped right after it answered"
		return 1
	fi
}

# summary_code prints the status of GET /api/summary with the token of the new server.env. The
# header goes through a pipe, so the token is in no argument list.
summary_code() {
	$sudo sed -n 's/^STOCKS_SUMMARY_TOKEN=/Authorization: Bearer /p' "$new_env" | tail -n 1 |
		curl -s -o /dev/null -w '%{http_code}' --max-time 10 -H @- "$url/api/summary" 2>/dev/null || true
}

# krx_open: the KRX regular session (09:00-15:30 Asia/Seoul, Monday to Friday) is open now.
krx_open() {
	local t
	t=$(TZ=Asia/Seoul date -d "@${CUTOVER_NOW:-$(date +%s)}" +%u%H%M)
	((${t:0:1} <= 5 && 10#${t:1} >= 900 && 10#${t:1} < 1530))
}

# --- run as root (through sudo): each takes its paths as arguments and prints names only ---

# convert_env OLD NEW OWNER GROUP writes NEW (600, OWNER:GROUP) from the systemd EnvironmentFile
# OLD in podman's --env-file form: KEY=VALUE with the value as systemd reads it (quotes and their
# escapes removed, spaces around it trimmed). The names the unit sets are left out.
convert_env() {
	set -euo pipefail
	# tmp is not local: the EXIT trap of the root shell removes it after this function returned.
	local old=$1 new=$2 owner=$3 group=$4 line k v n=0
	local -a names=() unquoted=() dropped=() bad=()
	local -A filled=() # name -> length of its value, for the names with one
	# unescape VALUE CHARS: a backslash before one of CHARS (any character when empty) is removed.
	unescape() {
		local s=$1 out="" c i=0
		while ((i < ${#s})); do
			c=${s:i:1}
			if [ "$c" = "\\" ] && ((i + 1 < ${#s})) && { [ -z "$2" ] || [[ $2 == *"${s:i+1:1}"* ]]; }; then
				c=${s:i+1:1}
				i=$((i + 1))
			fi
			out+=$c
			i=$((i + 1))
		done
		REPLY=$out
	}
	tmp=$(mktemp "$new.XXXXXX")
	trap 'rm -f "$tmp"' EXIT
	while IFS= read -r line || [ -n "$line" ]; do
		n=$((n + 1))
		line=${line%$'\r'}
		if [[ $line =~ ^[[:space:]]*(#.*)?$ ]]; then
			printf '%s\n' "$line" >>"$tmp"
			continue
		fi
		if [[ $line =~ ^[[:space:]]*\; ]]; then
			printf '#%s\n' "$line" >>"$tmp"
			continue
		fi
		if ! [[ $line =~ ^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)[[:space:]]*=[[:space:]]*(.*)$ ]]; then
			bad+=("line $n is not NAME=VALUE")
			continue
		fi
		k=${BASH_REMATCH[1]} v=${BASH_REMATCH[2]}
		case $k in
		STOCKS_ADDR | STOCKS_DB | STOCKS_BACKUP_DIR | STOCKS_WEB_DIR | STOCKS_PUBLIC_URL)
			dropped+=("$k")
			continue
			;;
		esac
		v=${v%"${v##*[![:space:]]}"}
		if ((${#v} >= 2)) && [[ $v == \"*\" ]]; then
			unescape "${v:1:${#v}-2}" '"\`$'
			v=$REPLY
			unquoted+=("$k")
		elif ((${#v} >= 2)) && [[ $v == \'*\' ]]; then
			v=${v:1:${#v}-2}
			unquoted+=("$k")
		elif [[ $v == *[\"\']* ]]; then
			bad+=("$k has quotes inside its value")
			continue
		else
			unescape "$v" ""
			v=$REPLY
		fi
		printf '%s=%s\n' "$k" "$v" >>"$tmp"
		names+=("$k")
		if [ -n "$v" ]; then filled[$k]=${#v}; else unset "filled[$k]"; fi
	done <"$old"
	if [ ${#bad[@]} -gt 0 ]; then
		printf 'server.env: %s\n' "${bad[@]}" >&2
		echo "fix these in $old (sudoedit) and run again; nothing was written" >&2
		return 2
	fi
	if [ -z "${filled[GOOGLE_CLIENT_ID]:-}" ] || [ -z "${filled[GOOGLE_CLIENT_SECRET]:-}" ]; then
		echo "server.env: GOOGLE_CLIENT_ID or GOOGLE_CLIENT_SECRET is empty; the server would not start" >&2
		return 3
	fi
	chown "$owner:$group" "$tmp"
	chmod 600 "$tmp"
	mv -f "$tmp" "$new"
	echo "server.env names: ${names[*]}"
	echo "quotes removed from: ${unquoted[*]:-none}"
	echo "left out (the unit sets them): ${dropped[*]:-none}"
	if [ -z "${filled[STOCKS_OWNER_EMAIL]:-}" ]; then echo "warning: STOCKS_OWNER_EMAIL is empty: nobody can sign in"; fi
	if [ "${filled[STOCKS_SUMMARY_TOKEN]:-0}" -ge 32 ]; then echo "summary token: set"; else echo "summary token: not set"; fi
}

# copy_data SRC DST OWNER GROUP makes DST (700, OWNER:GROUP) a copy of SRC and prints its size.
copy_data() {
	set -euo pipefail
	install -d -m 700 -o "$3" -g "$4" "$2"
	rsync -a --delete "$1/" "$2/"
	chown -R "$3:$4" "$2"
	chmod 700 "$2"
	if [ -e "$1/stocks.db" ]; then cmp -s "$1/stocks.db" "$2/stocks.db"; fi
	du -sh "$2" | cut -f1
}

# as_root FUNCTION ARGS... runs one of the functions above as root.
as_root() {
	local f=$1
	shift
	$sudo bash -c "$(declare -f "$f"); $f \"\$@\"" "$f" "$@"
}

# --- going back ---

# back_to_old stops the container, removes its unit file and starts the system unit on the data it
# had. errexit is off here; returns 1 when the system unit does not come back.
back_to_old() {
	echo "--- going back to the system unit"
	echo "last lines of the container's log:"
	remote "journalctl --user -u $unit -n 30 --no-pager" 2>&1 | sed 's/^/    /' || true
	remote "systemctl --user stop $unit; rm -f ~/.config/containers/systemd/$quadlet; systemctl --user daemon-reload" ||
		warn "could not stop the container or remove its unit file (as apps: systemctl --user stop $unit)"
	if $sudo systemctl enable --now "$old_unit" && healthy old; then
		echo "back on the system unit $old_unit.service with its data from before the cutover."
		echo "the container's unit file is removed; its copy of the data stays in $new_dir/data."
		return 0
	fi
	echo "the system unit does not answer ($last): sudo journalctl -u $old_unit -n 50" >&2
	return 1
}

# --- 1. checks ---

echo "--- 1. checks"
[ "$(id -u)" != 0 ] || die "run as eno74 without sudo: the script asks for it, and ssh to apps uses eno74's key"
for tool in curl rsync; do
	command -v "$tool" >/dev/null || die "$tool not found"
done
[ -x "$deploy" ] || die "no $deploy: run this from a checkout of the repository"
$sudo -v || die "sudo is needed"
if systemctl is-active --quiet apps-egress.service; then
	echo "apps-egress.service: active (no new connections from apps to private ranges)"
else
	die "apps-egress.service is not active: the container could reach the LAN and the tailnet (harness docs/study-container-cutover.md, step 1)"
fi
remote true || die "cannot run commands as apps ($target)"

old_on=0 new_on=0
if active old; then old_on=1; fi
if active new; then new_on=1; fi
echo "$old_unit.service (system): $([ "$old_on" = 1 ] && echo active || echo inactive)"
echo "$unit.service (apps): $([ "$new_on" = 1 ] && echo active || echo inactive)"
if [ "$old_on" = 1 ] && [ "$new_on" = 1 ]; then
	die "both units are active; only one can hold 127.0.0.1:8092"
fi
if [ "$mode" = rollback ]; then
	# The container may be active or have failed; the system unit must not run.
	[ "$old_on" = 0 ] || die "the system unit is active already: there is nothing to roll back"
else
	if [ "$new_on" = 1 ]; then
		echo "already cut over: the container runs and the system unit does not. Nothing to do."
		exit 0
	fi
	[ "$old_on" = 1 ] || die "the system unit is not active: sudo systemctl enable --now $old_unit, check it, and run again"
fi
$sudo test -f "$old_env" || die "no $old_env"
$sudo test -d "$old_dir/data" || die "no $old_dir/data"
if [ "$mode" != rollback ]; then
	$sudo test -f "$old_dir/data/stocks.db" || die "no $old_dir/data/stocks.db"
	echo "data to copy: $($sudo du -sh "$old_dir/data" | cut -f1) in $old_dir/data"
else
	$sudo test -f "$new_dir/data/stocks.db" || die "no $new_dir/data/stocks.db"
	echo "data to copy back: $($sudo du -sh "$new_dir/data" | cut -f1) in $new_dir/data"
fi
code=$(http_code "$url/")
if [ "$mode" = rollback ]; then
	echo "$url/ answers HTTP $code"
else
	[ "$code" = 200 ] || die "$url/ answers HTTP $code, not 200"
	echo "answering at $url"
fi

if krx_open; then
	note="the KRX regular session is open now (holidays are not known here); the service is down for the copy"
	if [ "$mode" = dry ]; then
		warn "$note. The real run stops here without --force"
	elif [ "$force" = 1 ]; then
		warn "$note. Running anyway (--force)"
	else
		die "$note. Run it after 15:30 KST or on a weekend, or add --force"
	fi
else
	echo "KRX: the regular session is closed"
fi

# --- rollback ---

if [ "$mode" = rollback ]; then
	stamp=$(date +%Y%m%d-%H%M%S)
	echo "--- rollback"
	remote "systemctl --user stop $unit" || die "could not stop the container"
	echo "container: stopped"
	if ! $sudo mv "$old_dir/data" "$old_dir/data.before-rollback-$stamp" ||
		! size=$(as_root copy_data "$new_dir/data" "$old_dir/data" "$old_user" "$old_group"); then
		echo "could not copy the data back; starting the container again" >&2
		remote "systemctl --user start $unit" || true
		die "the data copy failed (above); the old data is in $old_dir/data.before-rollback-$stamp"
	fi
	echo "data: the container's ($size) copied to $old_dir/data; the old copy is $old_dir/data.before-rollback-$stamp"
	if $sudo systemctl enable --now "$old_unit" && healthy old; then
		remote "rm -f ~/.config/containers/systemd/$quadlet && systemctl --user daemon-reload" ||
			warn "remove ~/.config/containers/systemd/$quadlet as apps, or the container starts at boot"
		echo "--- result"
		echo "back on the system unit $old_unit.service with the container's data. The container's unit file is removed."
		echo "- sudo rm -rf $old_dir/data.before-rollback-$stamp once the service is checked"
		echo "- cut over again: deploy/podman/cutover.sh"
		exit 0
	fi
	echo "the system unit does not answer ($last); starting the container again" >&2
	$sudo systemctl disable --now "$old_unit" || true
	remote "systemctl --user start $unit" || true
	die "rollback failed: sudo journalctl -u $old_unit -n 50"
fi

# --- dry run ---

if [ "$mode" = dry ]; then
	echo "--- plan (dry run: nothing below is done)"
	echo "+ 2. sudo install -d -m 700 -o $apps_user $new_dir $new_dir/data"
	echo "+    $new_env (600, $apps_user) from $old_env: names the unit sets left out, quotes removed; names are printed, values never"
	echo "+ 3. $deploy --install-only (build, move the image to $target, install $quadlet; the system unit keeps serving)"
	echo "+ 4. sudo systemctl disable --now $old_unit; sudo rsync -a --delete $old_dir/data/ $new_dir/data/; chown -R $apps_user"
	echo "+ 5. (as apps) systemctl --user start $unit; check $url (/ 200, /api/auth/me 401, /api/summary 200 with the token)"
	echo "+ a failure in 4 or 5 goes back to $old_unit.service on its data from before"
	echo "--- deploy.sh --install-only --dry-run"
	"$deploy" --install-only --dry-run || true
	exit 0
fi

# --- cut over ---

armed=0 # 1 once the system unit is told to stop: a failure goes back to it
cleanup() {
	local status=$?
	trap - EXIT
	set +e
	if [ "$status" != 0 ] && [ "$armed" = 1 ]; then
		if back_to_old; then
			echo "the cutover failed (above) and was undone; fix the cause and run again" >&2
		else
			echo "the cutover failed and the system unit did not come back. By hand: as apps systemctl --user stop $unit; sudo systemctl enable --now $old_unit; sudo journalctl -u $old_unit -n 50" >&2
		fi
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

echo "--- 2. apps home"
$sudo install -d -m 700 -o "$apps_user" -g "$apps_group" "$new_dir" "$new_dir/data"
env_report=$(as_root convert_env "$old_env" "$new_env" "$apps_user" "$apps_group") ||
	die "could not write $new_env (above)"
printf '%s\n' "$env_report"
summary=0
if grep -qx 'summary token: set' <<<"$env_report"; then summary=1; fi

echo "--- 3. image and unit (the system unit keeps serving)"
"$deploy" --install-only || die "deploy.sh --install-only failed (above); the system unit still runs"

echo "--- 4. system unit off, data copied"
armed=1
$sudo systemctl disable --now "$old_unit" || die "could not stop $old_unit.service"
if active old; then die "$old_unit.service is still active"; fi
code=$(http_code "$url/")
[ "$code" = 000 ] || die "something still answers at $url (HTTP $code)"
echo "$old_unit.service: stopped and disabled"
size=$(as_root copy_data "$old_dir/data" "$new_dir/data" "$apps_user" "$apps_group") || die "the data copy failed"
echo "data: $size copied to $new_dir/data"

echo "--- 5. container on"
remote "systemctl --user start $unit" || die "systemctl --user start $unit failed"
healthy new || die "the container does not answer at $url ($last)"
echo "$unit.service (apps): active; $url/ is 200, /api/auth/me is 401"
if [ "$summary" = 1 ]; then
	code=$(summary_code)
	[ "$code" = 200 ] || die "GET /api/summary with the token answers HTTP $code, not 200: the dashboard's card would break"
	echo "summary: 200 with the token (the dashboard's call)"
else
	warn "STOCKS_SUMMARY_TOKEN is not set: GET /api/summary stays off (503)"
fi
armed=0
code=$(http_code "$public_url/api/auth/me")
if [ "$code" = 401 ]; then
	echo "public: $public_url/api/auth/me is 401 (through the tunnel)"
else
	warn "$public_url/api/auth/me answers HTTP $code, not 401: check the tunnel"
fi

echo "--- result"
echo "stocks runs as the container $unit.service of $apps_user on $url."
echo "- in the browser: sign in at $public_url, quotes and the live mark, the stocks card on the dashboard"
echo "- deploy from now on: deploy/podman/deploy.sh (not scripts/deploy.sh)"
echo "- undo: deploy/podman/cutover.sh --rollback"
echo "- after a few days without trouble: the cleanup in docs/container-cutover.md"
