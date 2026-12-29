#!/usr/bin/env bash
# Runs go test with the tests' temporary folder in memory: every test makes its own SQLite file, and
# on a disk most of the time goes into waiting for its writes.
#
#   scripts/go-test.sh [go test arguments]     e.g. scripts/go-test.sh -timeout 10m ./...
#
# It runs go test under guard when that is installed. Do not put guard around it: it must outlive the
# tests to remove the folder when guard kills them. The files count as memory of the machine but not
# against guard's -m. Without a writable /dev/shm the tests use the usual temporary folder.
set -euo pipefail

shm=/dev/shm
dir=""
trap '[ -z "$dir" ] || rm -rf "$dir"' EXIT

# stop ends the tests and waits for them, so that nothing writes to the folder while it is removed.
stop() {
	trap '' INT TERM HUP
	if [ -n "${!:-}" ]; then
		kill -TERM -- "-$!" 2>/dev/null || true
		wait "$!" || true
	fi
	exit 143
}
trap stop INT TERM HUP

# Only a SIGKILL of this script itself leaves a folder behind. Those go after a day.
find "$shm" -maxdepth 1 -name 'stocks-go-test.*' -user "$(id -u)" -mmin +1440 -exec rm -rf {} + 2>/dev/null || true

run=(go test)
if dir=$(mktemp -d "$shm/stocks-go-test.XXXXXX" 2>/dev/null); then
	# Only the test binaries get the folder. T.TempDir prefers GOTMPDIR to TMPDIR, and go itself puts
	# its build files there, which stay on the disk.
	run=(env GOTMPDIR=/tmp go test -exec "env -u GOTMPDIR TMPDIR=$dir")
fi
if command -v guard >/dev/null 2>&1; then
	run=(guard -t 1800 -m 6144 -p 400 -- "${run[@]}")
fi

# In its own process group, so that stop reaches go and the tests without guard too.
set -m
"${run[@]}" "$@" </dev/null &
wait "$!"
