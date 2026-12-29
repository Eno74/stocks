#!/usr/bin/env bash
# Builds the stocks server and page and puts them in place for the system unit stocks.service (account
# stocks). Run from the repository on ser8 (or any Linux machine that can ssh to the stocks user).
# Steps and checks: docs/deploy.md.
#
# Since the container cutover (docs/container-cutover.md) stocks runs as a rootless container of the
# apps account and is deployed with deploy/podman/deploy.sh. This script is for the system unit only
# (before the cutover, or after deploy/podman/cutover.sh --rollback) and stops when that unit is not
# active.
#
#   scripts/deploy.sh               verify, build, upload, swap, restart, check; go back on failure
#   scripts/deploy.sh --skip-checks the same without the verification (the build still runs)
#   scripts/deploy.sh --rollback    go back to the version before the last deploy
#
# Environment: STOCKS_DEPLOY_HOST (default stocks@localhost), STOCKS_DEPLOY_DIR (/home/stocks/stocks),
# STOCKS_DEPLOY_ADDR (127.0.0.1:8092, the unit's STOCKS_ADDR).
#
# It builds WITHOUT the dev tag and refuses a binary that holds dev-only code (the same check as CI).
# It never reads, copies or writes server.env, tunnel.env or data/. Builds and tests run under guard
# when it is installed, because ser8 runs other production services too.
set -euo pipefail

host=${STOCKS_DEPLOY_HOST:-stocks@localhost}
remote=${STOCKS_DEPLOY_DIR:-/home/stocks/stocks}
addr=${STOCKS_DEPLOY_ADDR:-127.0.0.1:8092}
binary=stocks-linux-amd64
unit=stocks
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# system_unit_only stops unless the system unit runs: after the cutover a restart of it would fight
# the container for 127.0.0.1:8092.
system_unit_only() {
	# shellcheck disable=SC2029 # the unit name is this script's setting
	if ! ssh "$host" systemctl is-active --quiet "$unit"; then
		echo "$unit.service is not active on $host: since the container cutover, deploy with deploy/podman/deploy.sh (docs/container-cutover.md)" >&2
		exit 1
	fi
}

checks=1
case "${1:-}" in
"") ;;
--skip-checks) checks=0 ;;
--rollback)
	system_unit_only
	ssh "$host" bash -s -- rollback "$remote" "$binary" "$unit" "$addr" <"$root/scripts/deploy-remote.sh"
	exit
	;;
-h | --help)
	sed -n '2,20p' "$0"
	exit 0
	;;
*)
	echo "unknown argument: $1 (see --help)" >&2
	exit 2
	;;
esac
system_unit_only

# g runs a build or test step under guard when it is there.
g() {
	if command -v guard >/dev/null 2>&1; then
		guard -t 1800 -m 6144 -p 400 -- "$@"
	else
		"$@"
	fi
}

cd "$root"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
rev=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)
if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
	echo "note: the working tree has uncommitted changes; they are deployed too" >&2
fi

g npm --prefix web ci
if [ "$checks" = 1 ]; then
	echo "--- verify"
	test -z "$(gofmt -l .)" || { echo "gofmt: files need formatting" >&2; exit 1; }
	g go vet ./...
	g go vet -tags dev ./...
	scripts/go-test.sh -timeout 10m ./...
	scripts/go-test.sh -timeout 10m -tags dev ./cmd/... ./internal/auth/... ./internal/stocks/...
	g npm --prefix web run compile
	g npm --prefix web test
	g npm --prefix web run lint
	node scripts/third-party-notices.mjs --check
fi

echo "--- build $rev"
g npm --prefix web run build
g env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$stage/$binary.new" ./cmd/server
for marker in "DEV BUILD" "STOCKS_DEMO" "demo@example.com"; do
	if grep -a -q "$marker" "$stage/$binary.new"; then
		echo "the binary contains dev-only code ($marker); build without -tags dev" >&2
		exit 1
	fi
done
mkdir -p "$stage/web"
cp -R web/dist "$stage/web/dist.new"

echo "--- upload to $host:$remote"
# Next to the live files first, so a failed upload leaves the running version as it is. The paths
# expand here on purpose: they are this script's settings, not the remote shell's.
# shellcheck disable=SC2029
ssh "$host" "cd '$remote' && rm -rf '$binary.new' web/dist.new && mkdir -p web"
# shellcheck disable=SC2029
tar -C "$stage" -cf - "$binary.new" web/dist.new | ssh "$host" "tar -C '$remote' -xf -"

echo "--- swap and restart"
ssh "$host" bash -s -- swap "$remote" "$binary" "$unit" "$addr" <"$root/scripts/deploy-remote.sh"
echo "deployed $rev to $host:$remote"
