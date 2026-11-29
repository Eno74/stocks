#!/usr/bin/env bash
# ser8: everything root has to do once for the stocks service.
# Run from a checkout of this repository:
#
#   sudo bash deploy/install-ser8.sh [--ssh-key FILE]   install or bring up to date
#   bash deploy/install-ser8.sh --dry-run [...]         print the commands, change nothing (no sudo needed)
#   sudo bash deploy/install-ser8.sh --undo             remove the units and the sudoers line
#
# What it does (safe to run again; every step checks or overwrites with the same result):
#   1. the stocks user and group (its own home; no group shared with dashboard, study or contest)
#   2. /home/stocks/stocks with data/, data/backups/, web/ (owner stocks, mode 700)
#   3. --ssh-key: the deploying account's public key in ~stocks/.ssh/authorized_keys
#      (scripts/deploy.sh logs in as stocks to swap files)
#   4. server.env from deploy/server.env.example and tunnel.env, empty, mode 600, only when
#      missing. An existing file is never read or rewritten; only its owner and mode are set.
#   5. /etc/systemd/system/stocks.service and stocks-tunnel.service; stocks is enabled, not
#      started (there is no binary before the first deploy); the tunnel is neither (no token yet)
#   6. /etc/sudoers.d/stocks: the stocks user may run `systemctl restart stocks`, nothing else
#
# --undo stops and removes both units and the sudoers file. It keeps the user, its home, the
# database and both env files; removing those is a separate, deliberate step
# (docs/owner-checklist.md, "되돌리기").
set -euo pipefail

user=stocks
home=/home/$user
dir=$home/stocks
units=/etc/systemd/system
sudoers=/etc/sudoers.d/$user
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

dry=0
undo=0
key=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) dry=1 ;;
	--undo) undo=1 ;;
	--ssh-key)
		[ $# -ge 2 ] || { echo "--ssh-key needs a file" >&2; exit 2; }
		key=$2
		shift
		;;
	-h | --help)
		sed -n '2,22p' "$0"
		exit 0
		;;
	*)
		echo "unknown argument: $1 (see --help)" >&2
		exit 2
		;;
	esac
	shift
done

# run prints the command in a dry run and runs it otherwise.
run() {
	if [ "$dry" = 1 ]; then
		printf '+'
		printf ' %q' "$@"
		printf '\n'
	else
		"$@"
	fi
}

if [ "$dry" = 0 ] && [ "$(id -u)" != 0 ]; then
	echo "run with sudo (or --dry-run to see the commands)" >&2
	exit 1
fi
systemctl=$(command -v systemctl) || { echo "systemctl not found" >&2; exit 1; }

if [ "$undo" = 1 ]; then
	for unit in stocks-tunnel stocks; do
		run "$systemctl" disable --now "$unit.service" 2>/dev/null || true
		run rm -f "$units/$unit.service"
	done
	run rm -f "$sudoers"
	run "$systemctl" daemon-reload
	echo "units and sudoers line removed; user $user, $dir and its data are kept"
	exit 0
fi

for f in stocks.service stocks-tunnel.service server.env.example; do
	[ -f "$here/$f" ] || { echo "missing $here/$f: run from a checkout of the repository" >&2; exit 1; }
done
if [ -n "$key" ]; then
	[ -f "$key" ] || { echo "no such key file: $key" >&2; exit 1; }
	grep -qE '^(ssh-|ecdsa-|sk-)' "$key" || { echo "$key does not look like a public key" >&2; exit 1; }
fi

echo "--- 1. user"
if id -u "$user" >/dev/null 2>&1; then
	echo "$user exists"
else
	run useradd --create-home --user-group --shell /bin/bash "$user"
fi

echo "--- 2. directories"
run install -d -o "$user" -g "$user" -m 700 "$home" "$dir" "$dir/data" "$dir/data/backups" "$dir/web"

echo "--- 3. ssh key"
if [ -n "$key" ]; then
	auth=$home/.ssh/authorized_keys
	run install -d -o "$user" -g "$user" -m 700 "$home/.ssh"
	if [ -f "$auth" ] && grep -qxF "$(cat "$key")" "$auth"; then
		echo "key already authorized"
	elif [ "$dry" = 1 ]; then
		echo "+ append $key to $auth"
	else
		cat "$key" >>"$auth"
	fi
	run touch "$auth"
	run chown "$user:$user" "$auth"
	run chmod 600 "$auth"
else
	echo "skipped (no --ssh-key)"
fi

echo "--- 4. env files"
# Existing files are left as they are: only owner and mode are set, the contents are not read.
if [ -e "$dir/server.env" ]; then
	echo "server.env exists; keeping its contents"
	run chown "$user:$user" "$dir/server.env"
	run chmod 600 "$dir/server.env"
else
	run install -o "$user" -g "$user" -m 600 "$here/server.env.example" "$dir/server.env"
fi
if [ -e "$dir/tunnel.env" ]; then
	echo "tunnel.env exists; keeping its contents"
	run chown "$user:$user" "$dir/tunnel.env"
	run chmod 600 "$dir/tunnel.env"
elif [ "$dry" = 1 ]; then
	echo "+ write $dir/tunnel.env: TUNNEL_TOKEN= (owner $user, mode 600)"
else
	(umask 077 && printf 'TUNNEL_TOKEN=\n' >"$dir/tunnel.env")
	chown "$user:$user" "$dir/tunnel.env"
fi

echo "--- 5. units"
for unit in stocks stocks-tunnel; do
	run install -o root -g root -m 644 "$here/$unit.service" "$units/$unit.service"
done
run "$systemctl" daemon-reload
run "$systemctl" enable stocks.service

echo "--- 6. sudoers"
line="$user ALL=(root) NOPASSWD: $systemctl restart $user"
if [ "$dry" = 1 ]; then
	echo "+ write $sudoers (mode 440, checked with visudo -c): $line"
else
	tmp=$(mktemp)
	trap 'rm -f "$tmp"' EXIT
	printf '%s\n' "$line" >"$tmp"
	visudo -cqf "$tmp" || { echo "visudo rejected the line" >&2; exit 1; }
	install -o root -g root -m 440 "$tmp" "$sudoers"
fi

[ "$dry" = 1 ] && exit 0
echo "--- result"
id "$user"
stat -c '%A %U:%G %n' "$dir" "$dir/data" "$dir/web" "$dir/server.env" "$dir/tunnel.env" "$sudoers"
echo "stocks.service: $("$systemctl" is-enabled stocks.service) / $("$systemctl" is-active stocks.service || true)"
echo "stocks-tunnel.service: $("$systemctl" is-enabled stocks-tunnel.service || true) / $("$systemctl" is-active stocks-tunnel.service || true)"
echo "next: fill $dir/server.env with sudoedit, then scripts/deploy.sh (docs/owner-checklist.md)"
