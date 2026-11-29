#!/usr/bin/env bash
# Builds the stocks server and page and puts them in place on ser8. Run from the repository on ser8
# (or any Linux machine that can ssh to the stocks user). Steps and checks: docs/deploy.md.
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
# when it is installed, because ser8 runs the dashboard and vaultwarden too.
set -euo pipefail

host=${STOCKS_DEPLOY_HOST:-stocks@localhost}
remote=${STOCKS_DEPLOY_DIR:-/home/stocks/stocks}
addr=${STOCKS_DEPLOY_ADDR:-127.0.0.1:8092}
binary=stocks-linux-amd64
unit=stocks
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

checks=1
case "${1:-}" in
"") ;;
--skip-checks) checks=0 ;;
--rollback)
	ssh "$host" bash -s -- rollback "$remote" "$binary" "$unit" "$addr" <"$root/scripts/deploy-remote.sh"
	exit
	;;
-h | --help)
	sed -n '2,15p' "$0"
	exit 0
	;;
*)
	echo "unknown argument: $1 (see --help)" >&2
	exit 2
	;;
esac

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
	g go test -timeout 10m ./...
	g go test -timeout 10m -tags dev ./cmd/... ./internal/auth/... ./internal/stocks/...
	g npm --prefix web run compile
	g npm --prefix web test
	g npm --prefix web run lint
	node scripts/third-party-notices.mjs --check
fi

echo "--- build $rev"
g npm --prefix web run build
g env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$stage/$binary.new" ./cmd/server
for marker in "api/dev/login" "STOCKS_DEMO" "demo@example.com"; do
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
