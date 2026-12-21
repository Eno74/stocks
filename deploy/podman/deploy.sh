#!/usr/bin/env bash
# Builds the stocks image, moves it to the apps account and restarts its Quadlet unit there. Runs
# as eno74 on ser8, from anywhere in the repository. The deploy of the system unit before the
# container cutover was scripts/deploy.sh; the cutover itself is deploy/podman/cutover.sh.
#
#   deploy/podman/deploy.sh                 build, install, restart, health check
#   deploy/podman/deploy.sh --dry-run       print what would run; the read-only checks still run
#   deploy/podman/deploy.sh --install-only  build and install, do not (re)start
#   deploy/podman/deploy.sh --rollback      run the previous image again
#   --allow-dirty                           build uncommitted changes (the tag gets -dirty)
#
# Files (docs/container-cutover.md):
#   deploy/podman/Containerfile      the image; the build context is the repository root
#   deploy/podman/stocks.container   the Quadlet unit, run as stocks.service in the apps account
#
# Image tags in the apps account: localhost/stocks:current (what the unit runs) and
# localhost/stocks:previous (what --rollback goes back to). Older images are removed.
#
# This script never reads, copies or prints server.env or the data directory; it only checks that
# the paths in REQUIRED exist. Copied from the harness repository (deploy/podman/deploy.sh), for
# one service.
#
# Environment:
#   DEPLOY_TARGET  ssh destination of the apps account (default apps@localhost);
#                  "local" runs the remote part as the current user, for tests
#   DEPLOY_QUADLET, DEPLOY_IMAGE, DEPLOY_HEALTH_URL, DEPLOY_SOCKET, DEPLOY_REQUIRED, DEPLOY_REPLACES
#                  replace the settings below, for a test copy on another port and name
set -euo pipefail

usage() {
	echo "usage: deploy/podman/deploy.sh [--dry-run] [--install-only | --rollback] [--allow-dirty]" >&2
	exit 2
}

dry=0 mode=deploy allow_dirty=0
for arg in "$@"; do
	case $arg in
	--dry-run) dry=1 ;;
	--install-only) mode=install ;;
	--rollback) mode=rollback ;;
	--allow-dirty) allow_dirty=1 ;;
	-h | --help)
		sed -n '2,26p' "$0"
		exit 0
		;;
	*) usage ;;
	esac
done

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git -C "$dir" rev-parse --show-toplevel)
quadlet=${DEPLOY_QUADLET:-$dir/stocks.container}
# Image name in the apps account; this script adds the tags (commit, current, previous).
IMAGE=${DEPLOY_IMAGE:-localhost/stocks}
# The local port, which serves the summary route alone: any HTTP answer (401 without the token) means
# the server is up. The page is on the tailnet socket, which the script checks exists.
HEALTH_URL=${DEPLOY_HEALTH_URL:-http://127.0.0.1:8092/api/summary}
# The socket tailscale serve proxies the page to, under the apps home; empty skips the check.
SOCKET=${DEPLOY_SOCKET-stocks/run/stocks.sock}
# Paths under the apps home that the unit needs; this script does not create them.
REQUIRED=${DEPLOY_REQUIRED-stocks/server.env stocks/data}
# System unit this container replaces. While it is active, only --install-only runs: both would
# want 127.0.0.1:8092.
REPLACES=${DEPLOY_REPLACES-stocks.service}
[ -f "$quadlet" ] || { echo "deploy: no $quadlet" >&2; exit 2; }
name=$(basename "$quadlet")
unit=${name%.container}.service
target=${DEPLOY_TARGET:-apps@localhost}

# remote SCRIPT: runs SCRIPT in the apps account (stdin is passed on).
remote() {
	if [ "$target" = local ]; then
		bash -c "$1"
	else
		ssh -o BatchMode=yes "$target" "$1"
	fi
}

say() { printf 'deploy: %s\n' "$*" >&2; }
step() {
	if [ "$dry" = 1 ]; then
		printf '[dry-run] %s\n' "$1" >&2
		return 0
	fi
	say "$1"
	return 1
}

# Checks that change nothing; they run in --dry-run too.
# The system unit this replaces must not hold the port when the unit starts.
if [ "$mode" != install ] && [ -n "$REPLACES" ] && systemctl is-active --quiet "$REPLACES"; then
	echo "deploy: system unit $REPLACES is still active; cut over first (docs/container-cutover.md) or use --install-only" >&2
	[ "$dry" = 1 ] || exit 1
fi
if [ -n "$REQUIRED" ]; then
	remote "
		missing=0
		for p in $REQUIRED; do [ -e \"\$HOME/\$p\" ] || { echo \"deploy: missing \$HOME/\$p (in $target)\" >&2; missing=1; }; done
		exit \$missing" || [ "$dry" = 1 ] || exit 1
fi

health() {
	step "health check $HEALTH_URL (up to 60 s)" && return 0
	local i
	for i in $(seq 60); do
		code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$HEALTH_URL" || true)
		if [ "${code:-000}" != 000 ] && { [ -z "$SOCKET" ] || remote "test -S \"\$HOME/$SOCKET\""; }; then
			say "healthy after ${i} s (HTTP $code${SOCKET:+, tailnet socket present})"
			return 0
		fi
		sleep 1
	done
	say "no answer from $HEALTH_URL; last log lines:"
	remote "systemctl --user --no-pager status $unit | head -5; journalctl --user -u $unit -n 30 --no-pager" >&2 || true
	say "to go back: deploy/podman/deploy.sh --rollback"
	return 1
}

restart() {
	step "systemctl --user restart $unit (in $target)" || remote "systemctl --user restart $unit"
}

if [ "$mode" = rollback ]; then
	step "in $target: $IMAGE:previous becomes :current, :current becomes :previous" || remote "
		set -e
		podman image exists $IMAGE:previous || { echo 'deploy: no $IMAGE:previous to roll back to' >&2; exit 1; }
		podman tag $IMAGE:current $IMAGE:rollback
		podman tag $IMAGE:previous $IMAGE:current
		podman tag $IMAGE:rollback $IMAGE:previous
		podman untag $IMAGE:rollback $IMAGE:rollback"
	restart
	health
	exit
fi

# 1. Build. The tag is the commit, so the tree must be what was committed.
commit=$(git -C "$root" rev-parse --short=12 HEAD)
if [ -n "$(git -C "$root" status --porcelain)" ]; then
	if [ "$allow_dirty" != 1 ]; then
		echo "deploy: uncommitted changes; commit them or pass --allow-dirty" >&2
		[ "$dry" = 1 ] || exit 1
	fi
	commit=$commit-dirty
fi
tag=$IMAGE:$commit
build=(podman build --pull=newer -f "$dir/Containerfile" -t "$tag" "$root")
# ser8 also runs production: bound the build when guard is there.
if command -v guard >/dev/null; then build=(guard -t 1800 -m 6000 -p 300 -- "${build[@]}"); fi
step "${build[*]}" || "${build[@]}"

# 2. Move the image to the apps account and tag it current.
step "podman save $tag | (in $target) podman load" || podman save "$tag" | remote "podman load -q"
step "in $target: $IMAGE:current becomes :previous, $tag becomes :current; other versions of $IMAGE removed" || remote "
	set -e
	# Every version of $IMAGE, read before the old :previous loses its name to the retag.
	ids=\$(podman images -q --filter reference=$IMAGE | sort -u)
	if podman image exists $IMAGE:current; then podman tag $IMAGE:current $IMAGE:previous; fi
	podman tag $tag $IMAGE:current
	# The list holds every name of each matching image; untag IMAGE NAME removes
	# that one name (untag IMAGE alone would remove all of them).
	for t in \$(podman images --format '{{.Repository}}:{{.Tag}}' --filter reference=$IMAGE); do
		case \$t in $IMAGE:current | $IMAGE:previous) ;; $IMAGE:*) podman untag \$t \$t ;; esac
	done
	# Only the versions of $IMAGE left without a name; not 'podman image prune', which would also
	# remove every other unnamed image (with DEPLOY_TARGET=local, the build cache).
	for id in \$ids; do
		if [ \"\$(podman image inspect --format '{{len .RepoTags}}' \$id)\" = 0 ]; then podman rmi \$id > /dev/null; fi
	done"
# With DEPLOY_TARGET=local the image store is the same one and the tag is gone already.
[ "$target" = local ] || step "podman rmi $tag (local copy)" || podman rmi "$tag" >/dev/null

# 3. Install the unit. Quadlet generates $unit from it on daemon-reload.
step "install $name into $target:~/.config/containers/systemd/ and daemon-reload" || remote "
	set -e
	mkdir -p ~/.config/containers/systemd
	if [ -n \"$SOCKET\" ]; then mkdir -p \"\$HOME/\$(dirname $SOCKET)\" && chmod 700 \"\$HOME/\$(dirname $SOCKET)\"; fi
	cat > ~/.config/containers/systemd/$name.new
	mv -f ~/.config/containers/systemd/$name.new ~/.config/containers/systemd/$name
	systemctl --user daemon-reload
	systemctl --user cat $unit > /dev/null" <"$quadlet"

if [ "$mode" = install ]; then
	say "installed $tag as $IMAGE:current; $unit not started"
	exit 0
fi

# 4. Restart and check.
restart
health
[ "$dry" = 1 ] || say "deployed $tag ($unit in $target)"
