#!/usr/bin/env bash
# The ser8 half of scripts/deploy.sh, run as the stocks user over ssh:
#
#   deploy-remote.sh swap DIR BINARY UNIT ADDR      put BINARY.new and web/dist.new in place, restart,
#                                                   check, and go back to the previous version on failure
#   deploy-remote.sh rollback DIR BINARY UNIT ADDR  go back to the version before the last swap
#
# It touches the binary and web/ only, never server.env, tunnel.env or data/.
set -euo pipefail

[ $# -eq 5 ] || { echo "usage: $0 swap|rollback DIR BINARY UNIT ADDR" >&2; exit 2; }
mode=$1 dir=$2 bin=$3 unit=$4 addr=$5
cd "$dir"

# healthy waits up to 20 s for the unit to be active and answer: /api/auth/me without a session is a
# 401 from the server itself. Three more seconds of being active rule out a crash right after start.
healthy() {
	local code
	for _ in $(seq 1 20); do
		sleep 1
		systemctl is-active --quiet "$unit" || continue
		code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "http://$addr/api/auth/me" || true)
		if [ "$code" = 401 ]; then
			sleep 3
			systemctl is-active --quiet "$unit" && return 0
		fi
	done
	return 1
}

restart() {
	sudo -n systemctl restart "$unit"
}

# back moves the previous version (BINARY.prev, web/dist.prev) into place and keeps the one it
# replaces as .failed. It fails when there is no previous version.
back() {
	[ -e "$bin.prev" ] || { echo "no previous version to go back to" >&2; return 1; }
	mv -f "$bin" "$bin.failed"
	mv -f "$bin.prev" "$bin"
	if [ -d web/dist.prev ]; then
		rm -rf web/dist.failed
		mv web/dist web/dist.failed
		mv web/dist.prev web/dist
	fi
}

case "$mode" in
swap)
	if [ ! -f "$bin.new" ] || [ ! -d web/dist.new ]; then
		echo "nothing uploaded" >&2
		exit 1
	fi
	chmod 700 "$bin.new"
	rm -rf "$bin.prev" web/dist.prev
	# A hard link keeps the running binary as .prev at no cost; the rename below is atomic.
	if [ -e "$bin" ]; then ln "$bin" "$bin.prev"; fi
	if [ -d web/dist ]; then mv web/dist web/dist.prev; fi
	mv -f "$bin.new" "$bin"
	mv web/dist.new web/dist
	restart
	if healthy; then
		echo "$unit is active and answering"
		exit 0
	fi
	echo "the new version is not healthy:" >&2
	systemctl status --no-pager --lines=0 "$unit" >&2 || true
	if back; then
		restart
		if healthy; then
			echo "went back to the previous version; the failed one is $dir/$bin.failed" >&2
		else
			echo "the previous version is not healthy either: journalctl -u $unit -n 50" >&2
		fi
	fi
	exit 1
	;;
rollback)
	back
	restart
	if healthy; then
		echo "back on the previous version"
		exit 0
	fi
	echo "the previous version is not healthy: journalctl -u $unit -n 50" >&2
	exit 1
	;;
*)
	echo "unknown mode: $mode" >&2
	exit 2
	;;
esac
