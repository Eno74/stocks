package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The made-up server.env of the system unit, written the way systemd reads it: quotes, escapes
// inside double quotes, spaces around a value, and a host path the container unit sets itself.
const cutoverOldEnv = `# stocks server.env (made up)
GOOGLE_CLIENT_ID=made-up-client-id
GOOGLE_CLIENT_SECRET="made up client secret"
STOCKS_OWNER_EMAIL=a@example.com
STOCKS_DB=/home/stocks/stocks/data/stocks.db

; a systemd comment
STOCKS_SUMMARY_TOKEN="made-up-summary-token-of-forty-characters"
TOSS_CLIENT_SECRET='made up "toss" value'
KIS_APP_KEY=   made-up-kis-value   
DART_API_KEY="made\"up\\dart\$value"
`

// What podman must read: every value as systemd had it, without the line the unit sets.
const cutoverNewEnv = `# stocks server.env (made up)
GOOGLE_CLIENT_ID=made-up-client-id
GOOGLE_CLIENT_SECRET=made up client secret
STOCKS_OWNER_EMAIL=a@example.com

#; a systemd comment
STOCKS_SUMMARY_TOKEN=made-up-summary-token-of-forty-characters
TOSS_CLIENT_SECRET=made up "toss" value
KIS_APP_KEY=made-up-kis-value
DART_API_KEY=made"up\dart$value
`

// Monday 10:00 in Seoul (the KRX session is open) and Sunday noon in Seoul (closed).
var (
	cutoverKRXOpenAt = time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	cutoverClosedAt  = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
)

// cutoverRig is a made-up ser8 for deploy/podman/cutover.sh: the system unit's directory, the apps
// home, a sudo that runs the command as the current user, a systemctl for both the system unit and
// the apps user unit, a deploy.sh that installs the unit file, and a stand-in for 127.0.0.1:8092
// that answers while one of the two units is up.
type cutoverRig struct {
	t       *testing.T
	root    string
	oldDir  string
	newDir  string
	quadlet string
	env     []string
}

func newCutoverRig(t *testing.T) *cutoverRig {
	t.Helper()
	for _, tool := range []string{"bash", "curl", "rsync", "install", "cmp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	root := t.TempDir()
	r := &cutoverRig{t: t, root: root,
		oldDir:  filepath.Join(root, "stocks", "stocks"),
		newDir:  filepath.Join(root, "apps", "stocks"),
		quadlet: filepath.Join(root, "home", ".config", "containers", "systemd", "stocks.container"),
	}
	for _, d := range []string{"bin", "home", "apps", "stocks/stocks/data/backups"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(r.oldDir, "server.env"), cutoverOldEnv, 0o600)
	writeFile(t, filepath.Join(r.oldDir, "data", "stocks.db"), "database before the cutover", 0o600)
	writeFile(t, filepath.Join(r.oldDir, "data", "backups", "stocks-20261128.db"), "backup", 0o600)
	for name, state := range map[string]string{"state-old": "up", "state-new": "down", "state-egress": "up"} {
		writeFile(t, filepath.Join(root, name), state, 0o600)
	}
	bin := filepath.Join(root, "bin")
	writeFile(t, filepath.Join(bin, "sudo"), `#!/bin/sh
echo "sudo $*" >>'`+root+`/calls.log'
[ "$1" = -v ] && exit 0
exec "$@"
`, 0o700)
	writeFile(t, filepath.Join(bin, "systemctl"), `#!/bin/sh
root='`+root+`'
echo "systemctl $*" >>"$root/calls.log"
scope=system
if [ "$1" = --user ]; then scope=user; shift; fi
if [ "$1" = --quiet ]; then shift; fi
case "$scope $1" in
"system is-active")
	[ "$2" = --quiet ] && shift
	case "$2" in apps-egress.service) f=egress ;; *) f=old ;; esac
	[ "$(cat "$root/state-$f")" = up ] ;;
"user is-active") [ "$(cat "$root/state-new")" = up ] ;;
"system disable") echo down >"$root/state-old" ;;
"system enable")
	if [ -e "$root/old-fails" ]; then exit 1; fi
	echo up >"$root/state-old" ;;
"user start")
	[ -f "$HOME/.config/containers/systemd/stocks.container" ] || exit 5
	echo up >"$root/state-new" ;;
"user stop") echo down >"$root/state-new" ;;
esac
`, 0o700)
	writeFile(t, filepath.Join(bin, "journalctl"), `#!/bin/sh
echo "listening on [::]:8092"
`, 0o700)
	writeFile(t, filepath.Join(bin, "deploy.sh"), `#!/bin/sh
root='`+root+`'
echo "deploy $*" >>"$root/calls.log"
[ -e "$root/deploy-fails" ] && exit 1
case " $* " in *" --dry-run "*) exit 0 ;; esac
cp "$root/state-old" "$root/old-at-deploy"
mkdir -p "$HOME/.config/containers/systemd"
echo unit >"$HOME/.config/containers/systemd/stocks.container"
`, 0o700)

	// 127.0.0.1:8092. With neither unit up nothing listens: the connection is closed unanswered.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		serving := ""
		if r.state("state-old") == "up" {
			serving = "old"
		} else if r.state("state-new") == "up" {
			serving = "new"
		}
		if serving == "" {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		if serving == "new" {
			if _, err := os.Stat(filepath.Join(root, "new-broken")); err == nil {
				http.Error(w, "starting", http.StatusServiceUnavailable)
				return
			}
		}
		switch req.URL.Path {
		case "/":
			_, _ = w.Write([]byte("<!doctype html>"))
		case "/api/summary":
			if req.Header.Get("Authorization") == "Bearer made-up-summary-token-of-forty-characters" {
				_, _ = w.Write([]byte("{}"))
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		default:
			http.Error(w, "login required", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)

	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CUTOVER_") && !strings.HasPrefix(kv, "DEPLOY_") &&
			!strings.HasPrefix(kv, "PATH=") && !strings.HasPrefix(kv, "HOME=") {
			env = append(env, kv)
		}
	}
	group, err := exec.Command("id", "-gn").Output()
	if err != nil {
		t.Fatal(err)
	}
	me := currentUser(t)
	r.env = append(env,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+filepath.Join(root, "home"),
		"DEPLOY_TARGET=local",
		"CUTOVER_SUDO="+filepath.Join(bin, "sudo"),
		"CUTOVER_DEPLOY="+filepath.Join(bin, "deploy.sh"),
		"CUTOVER_OLD_DIR="+r.oldDir,
		"CUTOVER_OLD_USER="+me,
		"CUTOVER_OLD_GROUP="+strings.TrimSpace(string(group)),
		"CUTOVER_APPS_HOME="+filepath.Join(root, "apps"),
		"CUTOVER_APPS_USER="+me,
		"CUTOVER_APPS_GROUP="+strings.TrimSpace(string(group)),
		"CUTOVER_URL="+srv.URL,
		"CUTOVER_PUBLIC_URL="+srv.URL,
		"CUTOVER_WAIT=2",
		"CUTOVER_SETTLE=0",
		"CUTOVER_NOW="+unix(cutoverClosedAt),
	)
	return r
}

func (r *cutoverRig) state(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.root, name))
	return strings.TrimSpace(string(b))
}

func (r *cutoverRig) calls() string {
	b, _ := os.ReadFile(filepath.Join(r.root, "calls.log"))
	return string(b)
}

// run runs the script and returns its output and whether it succeeded. No run may print a value
// of either server.env, the owner's address included.
func (r *cutoverRig) run(extraEnv []string, args ...string) (string, bool) {
	r.t.Helper()
	cmd := exec.Command("bash", append([]string{"../../deploy/podman/cutover.sh"}, args...)...)
	cmd.Env = append(append([]string{}, r.env...), extraEnv...)
	out, err := cmd.CombinedOutput()
	got := string(out)
	for _, env := range []string{cutoverOldEnv, cutoverNewEnv} {
		for _, line := range strings.Split(env, "\n") {
			name, raw, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") || name == "STOCKS_DB" {
				continue
			}
			if v := strings.TrimSpace(raw); len(v) >= 8 && strings.Contains(got, v) {
				r.t.Fatalf("the output holds the value of %s:\n%s", name, got)
			}
		}
	}
	if strings.Contains(got, "@") {
		r.t.Fatalf("the output names an address:\n%s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(r.newDir, "server.env.*")); len(left) > 0 {
		r.t.Fatalf("a half-written server.env was left behind: %v\n%s", left, got)
	}
	return got, err == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestCutoverMovesStocksToTheContainerAndBack(t *testing.T) {
	r := newCutoverRig(t)

	out, ok := r.run(nil)
	if !ok {
		t.Fatalf("failed:\n%s", out)
	}
	wantAll(t, out,
		"apps-egress.service: active",
		"KRX: the regular session is closed",
		"server.env names: GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET STOCKS_OWNER_EMAIL STOCKS_SUMMARY_TOKEN TOSS_CLIENT_SECRET KIS_APP_KEY DART_API_KEY",
		"quotes removed from: GOOGLE_CLIENT_SECRET STOCKS_SUMMARY_TOKEN TOSS_CLIENT_SECRET DART_API_KEY",
		"left out (the unit sets them): STOCKS_DB",
		"stocks.service: stopped and disabled",
		"stocks.service (apps): active",
		"summary: 200 with the token",
		"public: ",
		"undo: deploy/podman/cutover.sh --rollback",
	)
	// The image was built while the system unit still served; it stopped only after that.
	calls := r.calls()
	if r.state("old-at-deploy") != "up" || strings.Index(calls, "deploy --install-only") > strings.Index(calls, "systemctl disable --now stocks") {
		t.Fatalf("the system unit stopped before the build:\n%s", calls)
	}
	if r.state("state-old") != "down" || r.state("state-new") != "up" {
		t.Fatalf("old %s, new %s", r.state("state-old"), r.state("state-new"))
	}
	newEnv := filepath.Join(r.newDir, "server.env")
	if got := readFile(t, newEnv); got != cutoverNewEnv {
		t.Fatalf("new server.env:\n%s", got)
	}
	for path, mode := range map[string]os.FileMode{newEnv: 0o600, r.newDir: 0o700, filepath.Join(r.newDir, "data"): 0o700} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", path, fi, err)
		}
	}
	if readFile(t, filepath.Join(r.newDir, "data", "stocks.db")) != "database before the cutover" ||
		readFile(t, filepath.Join(r.newDir, "data", "backups", "stocks-20261128.db")) != "backup" {
		t.Fatal("the data was not copied")
	}

	// Again: nothing to do.
	out, ok = r.run(nil)
	if !ok || !strings.Contains(out, "already cut over") {
		t.Fatalf("second run (ok %v):\n%s", ok, out)
	}

	// Back, with what the container wrote, although it no longer answers.
	writeFile(t, filepath.Join(r.newDir, "data", "stocks.db"), "database of the container", 0o600)
	writeFile(t, filepath.Join(r.root, "new-broken"), "", 0o600)
	out, ok = r.run(nil, "--rollback")
	if !ok {
		t.Fatalf("rollback failed:\n%s", out)
	}
	wantAll(t, out, "container: stopped", "back on the system unit stocks.service with the container's data")
	if r.state("state-old") != "up" || r.state("state-new") != "down" || exists(r.quadlet) {
		t.Fatalf("after the rollback: old %s, new %s, unit file there %v", r.state("state-old"), r.state("state-new"), exists(r.quadlet))
	}
	if readFile(t, filepath.Join(r.oldDir, "data", "stocks.db")) != "database of the container" {
		t.Fatal("the container's data was not copied back")
	}
	aside, _ := filepath.Glob(filepath.Join(r.oldDir, "data.before-rollback-*", "stocks.db"))
	if len(aside) != 1 || readFile(t, aside[0]) != "database before the cutover" {
		t.Fatalf("the old data was not kept aside: %v", aside)
	}
}

func TestCutoverGoesBackWhenTheContainerDoesNotAnswer(t *testing.T) {
	r := newCutoverRig(t)
	writeFile(t, filepath.Join(r.root, "new-broken"), "", 0o600)

	out, ok := r.run(nil)
	if ok {
		t.Fatalf("succeeded:\n%s", out)
	}
	wantAll(t, out,
		"the container does not answer",
		"going back to the system unit",
		"listening on [::]:8092",
		"back on the system unit stocks.service with its data from before the cutover",
	)
	if r.state("state-old") != "up" || r.state("state-new") != "down" || exists(r.quadlet) {
		t.Fatalf("old %s, new %s, unit file there %v", r.state("state-old"), r.state("state-new"), exists(r.quadlet))
	}
	if !strings.Contains(r.calls(), "systemctl enable --now stocks") {
		t.Fatalf("the system unit was not enabled again:\n%s", r.calls())
	}
	if readFile(t, filepath.Join(r.oldDir, "data", "stocks.db")) != "database before the cutover" {
		t.Fatal("the old data changed")
	}
}

func TestCutoverKeepsTheSystemUnitWhenTheBuildFails(t *testing.T) {
	r := newCutoverRig(t)
	writeFile(t, filepath.Join(r.root, "deploy-fails"), "", 0o600)

	out, ok := r.run(nil)
	if ok || !strings.Contains(out, "the system unit still runs") {
		t.Fatalf("ok %v:\n%s", ok, out)
	}
	if r.state("state-old") != "up" || strings.Contains(r.calls(), "disable") || strings.Contains(out, "going back") {
		t.Fatalf("the system unit was touched:\n%s\n%s", r.calls(), out)
	}
}

func TestCutoverWritesNothingForAnEnvLineItCannotRead(t *testing.T) {
	r := newCutoverRig(t)
	writeFile(t, filepath.Join(r.oldDir, "server.env"), cutoverOldEnv+"export FRED_API_KEY=made-up-fred-value\n", 0o600)

	out, ok := r.run(nil)
	if ok || !strings.Contains(out, "server.env: line 12 is not NAME=VALUE") {
		t.Fatalf("ok %v:\n%s", ok, out)
	}
	if exists(filepath.Join(r.newDir, "server.env")) || strings.Contains(r.calls(), "deploy ") {
		t.Fatalf("went on:\n%s", r.calls())
	}
}

func TestCutoverStaysOutOfTheKRXSession(t *testing.T) {
	r := newCutoverRig(t)
	open := []string{"CUTOVER_NOW=" + unix(cutoverKRXOpenAt)}

	out, ok := r.run(open)
	if ok || !strings.Contains(out, "the KRX regular session is open now") {
		t.Fatalf("ok %v:\n%s", ok, out)
	}
	if r.state("state-old") != "up" || strings.Contains(r.calls(), "deploy ") || exists(filepath.Join(r.newDir, "server.env")) {
		t.Fatalf("went on during the session:\n%s", r.calls())
	}

	// 09:00 opens the session, 15:30 closes it.
	for at, want := range map[time.Time]string{
		time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC):  "The real run stops here without --force",
		time.Date(2026, 11, 30, 6, 29, 0, 0, time.UTC): "The real run stops here without --force",
		time.Date(2026, 11, 30, 6, 30, 0, 0, time.UTC): "KRX: the regular session is closed",
	} {
		out, ok := r.run([]string{"CUTOVER_NOW=" + unix(at)}, "--dry-run")
		if !ok || !strings.Contains(out, want) {
			t.Fatalf("%v: ok %v, want %q:\n%s", at, ok, want, out)
		}
	}

	out, ok = r.run(open, "--force")
	if !ok || !strings.Contains(out, "Running anyway (--force)") || r.state("state-new") != "up" {
		t.Fatalf("--force: ok %v:\n%s", ok, out)
	}
}

func TestCutoverDryRunChangesNothing(t *testing.T) {
	r := newCutoverRig(t)

	out, ok := r.run(nil, "--dry-run")
	if !ok {
		t.Fatalf("failed:\n%s", out)
	}
	wantAll(t, out, "--- plan (dry run: nothing below is done)", "a failure in 4 or 5 goes back")
	calls := r.calls()
	for _, changed := range []string{"disable", "enable", "start", "install -d", "bash -c", "deploy --install-only\n"} {
		if strings.Contains(calls, changed) {
			t.Fatalf("the dry run ran %q:\n%s", changed, calls)
		}
	}
	if !strings.Contains(calls, "deploy --install-only --dry-run") || exists(r.newDir) {
		t.Fatalf("calls:\n%s", calls)
	}
}
