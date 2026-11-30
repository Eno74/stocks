package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Made-up contents of the two server.env files. No value may show up in the script's output.
const (
	switchStocksEnv = `# stocks server.env (made up)
GOOGLE_CLIENT_ID=google-id-0a1b2c
GOOGLE_CLIENT_SECRET=google-secret-3d4e5f
STOCKS_OWNER_EMAIL=a@example.com
STOCKS_MEMBER_EMAILS=b@example.com

# summary card
STOCKS_SUMMARY_TOKEN=
# provider keys
TOSS_CLIENT_ID=
TOSS_CLIENT_SECRET=
KIS_APP_KEY=
KIS_APP_SECRET=
DART_API_KEY=
DATA_GO_KR_API_KEY=
ALPHAVANTAGE_API_KEY=
FRED_API_KEY=
ECOS_API_KEY=
`
	switchDashboardEnv = `# dashboard server.env (made up)
GOOGLE_CLIENT_SECRET=dash-google-secret-6a7b
DASHBOARD_TOKEN_KEY=dash-token-key-8c9d0e
DASHBOARD_STOCKS_EMAIL=a@example.com
TOSS_CLIENT_ID=toss-id-9f3a1c
TOSS_CLIENT_SECRET="toss secret 7b2e4d"
KIS_APP_KEY=kis-key-5c6d7e
KIS_APP_SECRET=kis-secret-8f9a0b
DART_API_KEY=dart-key-1c2d3e
DATA_GO_KR_API_KEY=datagokr-key-4f5a6b
ALPHAVANTAGE_API_KEY=
FRED_API_KEY=fred-key-7c8d9e
# also read by the economy widget
ECOS_API_KEY=ecos-key-0f1a2b
`
)

// Both markets closed (Sunday noon in Seoul), and the KR session open (Monday 10:00 in Seoul).
var (
	switchClosedAt = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	switchKROpenAt = time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
)

// switchRig is a made-up ser8 for deploy/switch-over.sh on top of importRig: the dashboard's
// server.env and backups, a systemctl that "restarts" the two services the way they behave (the
// dashboard hands stocks off when DASHBOARD_STOCKS_URL is set and snapshots its database unless
// today's backup exists; stocks reads its server.env when it starts), and stand-ins for both sites.
type switchRig struct {
	*importRig
	stocksEnv string
	dashEnv   string
	today     string // today's dashboard backup; a stale one sits there before the switch
	publicURL string
	env       []string
}

func newSwitchRig(t *testing.T) *switchRig {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not found")
	}
	r := &switchRig{importRig: newImportRig(t)}
	root := r.root
	dashDir := filepath.Join(root, "dashboard", "dashboard")
	backups := filepath.Join(dashDir, "backups")
	r.stocksEnv = filepath.Join(r.stocksDir, "server.env")
	r.dashEnv = filepath.Join(dashDir, "server.env")
	writeFile(t, r.stocksEnv, switchStocksEnv, 0o600)
	writeFile(t, r.dashEnv, switchDashboardEnv, 0o600)

	// The only real backup is the one the dashboard makes when it restarts with the switch on;
	// every backup from before is not a database, so importing one of those fails the run.
	if err := os.Rename(filepath.Join(backups, "dashboard-20261128.db"), filepath.Join(root, "fresh.db")); err != nil {
		t.Fatal(err)
	}
	day, err := exec.Command("env", "-u", "TZ", "date", "+%Y%m%d").Output()
	if err != nil {
		t.Fatal(err)
	}
	r.today = filepath.Join(backups, "dashboard-"+strings.TrimSpace(string(day))+".db")
	writeFile(t, r.today, "stale", 0o600)

	writeFile(t, filepath.Join(root, "systemctl"), `#!/bin/sh
root='`+root+`'
echo "$*" >>"$root/systemctl.log"
dash_env='`+r.dashEnv+`'
stocks_env='`+r.stocksEnv+`'
is_set() { grep -q "^$2=..*" "$1"; }
case "$1 $2" in
"show -p") echo "$dash_env (ignore_errors=yes)" ;;
"is-active --quiet") [ "$(cat "$root/state-$3")" = up ] || exit 3 ;;
"restart dashboard")
	if is_set "$dash_env" DASHBOARD_STOCKS_URL; then
		if [ -e "$root/dashboard-fails-with-switch" ]; then echo down >"$root/state-dashboard"; exit 1; fi
		echo off >"$root/dashboard-stocks"
	else
		echo own >"$root/dashboard-stocks"
	fi
	echo up >"$root/state-dashboard"
	today='`+r.today+`'
	if [ ! -e "$today" ]; then cp "$root/fresh.db" "$today"; fi
	;;
"restart stocks" | "start stocks")
	if [ -e "$root/stocks-fails-with-keys" ] && is_set "$stocks_env" TOSS_CLIENT_ID; then echo down >"$root/state-stocks"; exit 1; fi
	cp "$stocks_env" "$root/stocks-running.env"
	echo up >"$root/state-stocks"
	;;
"stop stocks") echo down >"$root/state-stocks" ;;
esac
exit 0
`, 0o700)
	writeFile(t, filepath.Join(root, "journalctl"), `#!/bin/sh
cat '`+root+`'/journal-"$2".log 2>/dev/null
exit 0
`, 0o700)
	// The log names a key's value on purpose: the script must not echo log lines.
	writeFile(t, filepath.Join(root, "journal-stocks.log"), `2026/11/29 12:00:00 listening on 127.0.0.1:8092
2026/11/29 12:00:00 stocks: kis disabled
2026/11/29 12:00:01 toss /oauth2/token: status 401 toss-id-9f3a1c
2026/11/29 12:00:02 market weather DGS10: fred-key-7c8d9e refused
2026/11/29 12:00:03 candles KR: 12 series, 340 rows written, 0 failed
`, 0o600)
	writeFile(t, filepath.Join(root, "journal-dashboard.log"),
		"2026/11/29 12:00:00 stocks: handed off to DASHBOARD_STOCKS_URL; own collectors and /api/stocks are off\n", 0o600)
	writeFile(t, filepath.Join(root, "state-dashboard"), "up", 0o600)
	writeFile(t, filepath.Join(root, "state-stocks"), "up", 0o600)
	writeFile(t, filepath.Join(root, "dashboard-stocks"), "own", 0o600)
	writeFile(t, filepath.Join(root, "stocks-running.env"), switchStocksEnv, 0o600)

	stocks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.state("state-stocks") != "up" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		switch req.URL.Path {
		case "/api/stocks/watchlist":
			http.Error(w, "login required", http.StatusUnauthorized)
		case "/api/summary":
			token := envValue(t, filepath.Join(root, "stocks-running.env"), "STOCKS_SUMMARY_TOKEN")
			switch {
			case len(token) < 32:
				http.Error(w, "summary not configured", http.StatusServiceUnavailable)
			case req.Header.Get("Authorization") == "Bearer "+token:
				_, _ = w.Write([]byte("{}"))
			default:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(stocks.Close)
	dashboard := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case r.state("state-dashboard") != "up":
			http.Error(w, "down", http.StatusBadGateway)
		case req.URL.Path == "/api/stocks/watchlist" && r.state("dashboard-stocks") == "own":
			http.Error(w, "login required", http.StatusUnauthorized)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(dashboard.Close)
	r.publicURL = stocks.URL

	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "IMPORT_") && !strings.HasPrefix(kv, "SWITCH_") {
			env = append(env, kv)
		}
	}
	r.env = append(env,
		"SWITCH_ALLOW_NON_ROOT=1",
		"SWITCH_STOCKS_DIR="+r.stocksDir,
		"SWITCH_STOCKS_USER="+currentUser(t),
		"SWITCH_TMP_PARENT="+r.tmpParent,
		"SWITCH_SYSTEMCTL="+filepath.Join(root, "systemctl"),
		"SWITCH_JOURNALCTL="+filepath.Join(root, "journalctl"),
		"SWITCH_STOCKS_URL="+stocks.URL,
		"SWITCH_PUBLIC_URL="+stocks.URL,
		"SWITCH_DASHBOARD_URL="+dashboard.URL,
		"SWITCH_WAIT=2",
		"SWITCH_BACKUP_WAIT=3",
		"SWITCH_LOG_WAIT=0",
		"SWITCH_NOW="+unix(switchClosedAt),
	)
	return r
}

func currentUser(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func unix(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }

func (r *switchRig) state(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.root, name))
	return strings.TrimSpace(string(b))
}

// run runs the script and returns its output and whether it succeeded. Every run is checked for
// values of the two server.env files (before and after it) and for a left-over temporary directory.
func (r *switchRig) run(extraEnv []string, args ...string) (string, bool) {
	r.t.Helper()
	secrets := r.secrets()
	cmd := exec.Command("bash", append([]string{"../../deploy/switch-over.sh"}, args...)...)
	cmd.Env = append(append([]string{}, r.env...), extraEnv...)
	out, err := cmd.CombinedOutput()
	got := string(out)
	for _, s := range append(secrets, r.secrets()...) {
		if strings.Contains(got, s) {
			r.t.Fatalf("the output holds a value of a server.env (%d characters):\n%s", len(s), strings.ReplaceAll(got, s, "<VALUE>"))
		}
	}
	if entries, _ := os.ReadDir(r.tmpParent); len(entries) > 0 {
		r.t.Fatalf("the temporary directory was left behind:\n%s", got)
	}
	for _, f := range []string{r.stocksEnv, r.dashEnv} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			r.t.Fatalf("%s after the run: %v %v", filepath.Base(filepath.Dir(f)), fi, err)
		}
		if left, _ := filepath.Glob(f + ".??????"); len(left) > 0 {
			r.t.Fatalf("a half-written file was left behind: %v", left)
		}
	}
	return got, err == nil
}

// secrets lists every value of the two server.env files and of the copies the script keeps, but
// the hand-off address, which the script prints on purpose.
func (r *switchRig) secrets() []string {
	var all []string
	for _, f := range append(r.copies(r.stocksEnv), append(r.copies(r.dashEnv), r.stocksEnv, r.dashEnv)...) {
		b, err := os.ReadFile(f)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			name, raw, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") || name == "DASHBOARD_STOCKS_URL" {
				continue
			}
			if v := strings.Trim(strings.TrimSpace(raw), `"'`); len(v) >= 8 {
				all = append(all, v)
			}
		}
	}
	return all
}

// copies lists the copies of a server.env the script kept beside it.
func (r *switchRig) copies(env string) []string {
	m, err := filepath.Glob(env + ".before-switch-*")
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// asides lists the earlier backups of today the script moved aside.
func (r *switchRig) asides() []string {
	m, err := filepath.Glob(r.today + ".before-switch-*")
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *switchRig) restarts() string {
	var kept []string
	for _, line := range strings.Split(r.systemctlCalls(), "\n") {
		if line != "" && !strings.HasPrefix(line, "show ") && !strings.HasPrefix(line, "is-active ") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, ", ")
}

func (r *switchRig) forgetCalls() {
	if err := os.Remove(r.calls); err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
}

// importedUsers counts the two accounts of the dashboard backup in the stocks database.
func (r *switchRig) importedUsers() int {
	r.t.Helper()
	db, err := sql.Open("sqlite", "file:"+r.db+"?mode=ro")
	if err != nil {
		r.t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users WHERE id IN (3, 7)`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// envValue reads the last assignment of key the way systemd does, without its quotes.
func envValue(t *testing.T, path, key string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v := ""
	for _, line := range strings.Split(string(b), "\n") {
		if name, raw, ok := strings.Cut(line, "="); ok && strings.TrimSpace(name) == key {
			v = strings.Trim(strings.TrimSpace(raw), `"'`)
		}
	}
	return v
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

// copiedKeys is the block the script adds for the made-up dashboard file: every key the dashboard
// has, as written there (quotes included); ALPHAVANTAGE_API_KEY is empty on both sides.
const copiedKeys = `TOSS_CLIENT_ID=toss-id-9f3a1c
TOSS_CLIENT_SECRET="toss secret 7b2e4d"
KIS_APP_KEY=kis-key-5c6d7e
KIS_APP_SECRET=kis-secret-8f9a0b
DART_API_KEY=dart-key-1c2d3e
DATA_GO_KR_API_KEY=datagokr-key-4f5a6b
FRED_API_KEY=fred-key-7c8d9e
ECOS_API_KEY=ecos-key-0f1a2b
# <<< deploy/switch-over.sh
`

func TestSwitchOverMovesStocksToTheServiceAndRunsAgain(t *testing.T) {
	r := newSwitchRig(t)

	out, ok := r.run(nil)
	if !ok {
		t.Fatalf("failed:\n%s", out)
	}
	wantAll(t, out,
		"to copy from the dashboard: TOSS_CLIENT_ID TOSS_CLIENT_SECRET KIS_APP_KEY KIS_APP_SECRET DART_API_KEY DATA_GO_KR_API_KEY FRED_API_KEY ECOS_API_KEY",
		"in neither file: ALPHAVANTAGE_API_KEY",
		"STOCKS_SUMMARY_TOKEN: made a new one (openssl rand -base64 48, 64 characters)",
		"moved today's earlier backup aside",
		"its /api/stocks/* is gone (404)",
		"dashboard log: stocks handed off",
		"backup: "+r.today,
		"stocks is active and answering",
		"everyone signs in again",
		"stocks: restarted, active and answering",
		"summary: 200 with the token, 401 without",
		"summary: the dashboard's token gets 200",
		"log: toss is on, 1 failed calls so far (HTTP 401 x1)",
		"log: kis is off",
		"log: candles KR: 12 series, 340 rows written, 0 failed",
		"undo: sudo bash deploy/switch-over.sh --rollback",
	)
	// The dashboard was off before stocks was touched, and stocks started last with the keys.
	if got := r.restarts(); got != "restart dashboard, stop stocks, start stocks, restart stocks" {
		t.Fatalf("service changes: %s", got)
	}
	if r.state("dashboard-stocks") != "off" || r.importedUsers() != 2 {
		t.Fatalf("dashboard stocks %q, imported users %d", r.state("dashboard-stocks"), r.importedUsers())
	}

	token := envValue(t, r.stocksEnv, "STOCKS_SUMMARY_TOKEN")
	if len(token) != 64 {
		t.Fatalf("token of %d characters", len(token))
	}
	// Every other line stays; the token goes into its empty line and the keys into the block.
	stocksEnv := readFile(t, r.stocksEnv)
	head := strings.Replace(switchStocksEnv, "STOCKS_SUMMARY_TOKEN=\n", "STOCKS_SUMMARY_TOKEN="+token+"\n", 1)
	if !strings.HasPrefix(stocksEnv, head+"# >>> deploy/switch-over.sh") || !strings.HasSuffix(stocksEnv, "\n"+copiedKeys) {
		t.Fatalf("stocks server.env is not the old lines, the token and the block (%d bytes)", len(stocksEnv))
	}
	if envValue(t, filepath.Join(r.root, "stocks-running.env"), "TOSS_CLIENT_SECRET") != "toss secret 7b2e4d" {
		t.Fatal("stocks was not started with the copied keys")
	}
	wantDash := switchDashboardEnv + "DASHBOARD_STOCKS_SUMMARY_TOKEN=" + token + "\nDASHBOARD_STOCKS_URL=" + r.publicURL + "\n"
	if readFile(t, r.dashEnv) != wantDash {
		t.Fatal("the dashboard's server.env is not its old lines and the two new ones")
	}
	for env, before := range map[string]string{r.stocksEnv: switchStocksEnv, r.dashEnv: switchDashboardEnv} {
		copies := r.copies(env)
		if len(copies) != 1 || readFile(t, copies[0]) != before {
			t.Fatalf("copies of %s: %v", env, copies)
		}
		if fi, err := os.Stat(copies[0]); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("copy: %v %v", fi, err)
		}
	}
	if asides := r.asides(); len(asides) != 1 || readFile(t, asides[0]) != "stale" {
		t.Fatalf("today's earlier backup: %v", asides)
	}

	// Again: nothing is edited, restarted or imported.
	dbBefore := hashFile(t, r.db)
	r.forgetCalls()
	out, ok = r.run(nil)
	if !ok {
		t.Fatalf("second run failed:\n%s", out)
	}
	wantAll(t, out,
		"to copy from the dashboard: none",
		"STOCKS_SUMMARY_TOKEN: already set",
		"dashboard: already hands stocks off; not restarted",
		"no import: an earlier run moved the keys",
		"nothing to copy",
		"not restarted (its file did not change)",
		"summary: 200 with the token, 401 without",
	)
	if got := r.restarts(); got != "" {
		t.Fatalf("the second run changed a service: %s", got)
	}
	if readFile(t, r.stocksEnv) != stocksEnv || readFile(t, r.dashEnv) != wantDash || hashFile(t, r.db) != dbBefore {
		t.Fatal("the second run changed a file")
	}
	if len(r.copies(r.stocksEnv)) != 1 || len(r.copies(r.dashEnv)) != 1 || len(r.asides()) != 1 {
		t.Fatal("the second run kept more copies")
	}
}

func TestSwitchOverLeavesKeysStocksAlreadyHas(t *testing.T) {
	t.Run("a public key", func(t *testing.T) {
		r := newSwitchRig(t)
		writeFile(t, r.stocksEnv, strings.Replace(switchStocksEnv, "FRED_API_KEY=\n", "FRED_API_KEY=own-fred-3d9a7c\n", 1), 0o600)
		out, ok := r.run(nil)
		if !ok {
			t.Fatalf("failed:\n%s", out)
		}
		wantAll(t, out, "already in stocks (left alone): FRED_API_KEY", "left alone in stocks: FRED_API_KEY")
		stocksEnv := readFile(t, r.stocksEnv)
		if envValue(t, r.stocksEnv, "FRED_API_KEY") != "own-fred-3d9a7c" || strings.Count(stocksEnv, "FRED_API_KEY=") != 1 {
			t.Fatal("the key stocks had was not left alone")
		}
		if envValue(t, r.stocksEnv, "TOSS_CLIENT_ID") != "toss-id-9f3a1c" || r.importedUsers() != 2 {
			t.Fatal("the other keys and the data did not come over")
		}
	})

	// With a broker key of its own stocks may be collecting already: the script does not decide
	// between its database and the dashboard's.
	t.Run("a broker key", func(t *testing.T) {
		r := newSwitchRig(t)
		own := strings.Replace(switchStocksEnv, "TOSS_CLIENT_ID=\nTOSS_CLIENT_SECRET=\n", "TOSS_CLIENT_ID=own-toss-id-55aa\nTOSS_CLIENT_SECRET=own-toss-secret-66bb\n", 1)
		writeFile(t, r.stocksEnv, own, 0o600)
		before := r.seedDB()
		out, ok := r.run(nil)
		if ok || !strings.Contains(out, "stocks already holds TOSS_CLIENT_ID TOSS_CLIENT_SECRET") || !strings.Contains(out, "--no-import") {
			t.Fatalf("ok=%v:\n%s", ok, out)
		}
		if r.restarts() != "" || readFile(t, r.stocksEnv) != own || readFile(t, r.dashEnv) != switchDashboardEnv {
			t.Fatal("the stopped run changed something")
		}

		out, ok = r.run(nil, "--no-import")
		if !ok {
			t.Fatalf("--no-import failed:\n%s", out)
		}
		wantAll(t, out, "no import (--no-import)", "copied into "+r.stocksEnv+": KIS_APP_KEY KIS_APP_SECRET")
		if got := r.restarts(); got != "restart dashboard, restart stocks" {
			t.Fatalf("service changes: %s", got)
		}
		if hashFile(t, r.db) != before || readFile(t, r.today) != "stale" || len(r.asides()) != 0 {
			t.Fatal("--no-import touched the database or the dashboard's backups")
		}
		if envValue(t, r.stocksEnv, "TOSS_CLIENT_ID") != "own-toss-id-55aa" || envValue(t, r.stocksEnv, "KIS_APP_KEY") != "kis-key-5c6d7e" {
			t.Fatal("the keys are not stocks' own Toss pair and the dashboard's others")
		}
	})
}

func TestSwitchOverRollsBackWhenTheDashboardDoesNotRestart(t *testing.T) {
	r := newSwitchRig(t)
	before := r.seedDB()
	writeFile(t, filepath.Join(r.root, "dashboard-fails-with-switch"), "", 0o600)
	out, ok := r.run(nil)
	if ok {
		t.Fatalf("succeeded:\n%s", out)
	}
	wantAll(t, out, "the dashboard did not restart", "giving the stocks feature back to the dashboard", "rolled back")
	if got := r.restarts(); got != "restart dashboard, restart dashboard" {
		t.Fatalf("service changes: %s", got)
	}
	if r.state("state-dashboard") != "up" || r.state("dashboard-stocks") != "own" || envValue(t, r.dashEnv, "DASHBOARD_STOCKS_URL") != "" {
		t.Fatal("the dashboard does not have its stocks back")
	}
	if strings.Contains(readFile(t, r.stocksEnv), "switch-over.sh") || hashFile(t, r.db) != before {
		t.Fatal("stocks got keys or data")
	}
	// The dashboard made no new backup, so today's earlier one is back under its name.
	if readFile(t, r.today) != "stale" || len(r.asides()) != 0 {
		t.Fatal("today's earlier backup is not back in place")
	}
}

func TestSwitchOverRollsBackWhenStocksDoesNotRestart(t *testing.T) {
	r := newSwitchRig(t)
	writeFile(t, filepath.Join(r.root, "stocks-fails-with-keys"), "", 0o600)
	out, ok := r.run(nil)
	if ok {
		t.Fatalf("succeeded:\n%s", out)
	}
	wantAll(t, out, "stocks did not restart", "giving the stocks feature back to the dashboard",
		"stocks: restarted without them and answering", "it serves and collects stocks itself again", "rolled back")
	// Stocks lost the keys and restarted before the dashboard got its stocks back.
	if got := r.restarts(); got != "restart dashboard, stop stocks, start stocks, restart stocks, restart stocks, restart dashboard" {
		t.Fatalf("service changes: %s", got)
	}
	token := envValue(t, r.stocksEnv, "STOCKS_SUMMARY_TOKEN")
	if want := strings.Replace(switchStocksEnv, "STOCKS_SUMMARY_TOKEN=\n", "STOCKS_SUMMARY_TOKEN="+token+"\n", 1); len(token) != 64 || readFile(t, r.stocksEnv) != want {
		t.Fatal("stocks server.env is not its old lines with the token")
	}
	if r.state("state-stocks") != "up" || envValue(t, filepath.Join(r.root, "stocks-running.env"), "TOSS_CLIENT_ID") != "" {
		t.Fatal("stocks does not run without the keys")
	}
	if r.state("dashboard-stocks") != "own" || envValue(t, r.dashEnv, "DASHBOARD_STOCKS_URL") != "" {
		t.Fatal("the dashboard does not have its stocks back")
	}
	if got := envValue(t, r.dashEnv, "TOSS_CLIENT_ID"); got != "toss-id-9f3a1c" {
		t.Fatal("the dashboard lost a key")
	}
}

func TestSwitchOverRollbackAndSwitchingAgain(t *testing.T) {
	r := newSwitchRig(t)
	if out, ok := r.run(nil); !ok {
		t.Fatalf("failed:\n%s", out)
	}
	token := envValue(t, r.stocksEnv, "STOCKS_SUMMARY_TOKEN")
	r.forgetCalls()

	out, ok := r.run(nil, "--rollback")
	if !ok {
		t.Fatalf("--rollback failed:\n%s", out)
	}
	wantAll(t, out, "stocks: removed the keys this script copied", "dashboard: emptied DASHBOARD_STOCKS_URL", "the dashboard has the stocks feature back")
	if got := r.restarts(); got != "restart stocks, restart dashboard" {
		t.Fatalf("service changes: %s", got)
	}
	// Only what the switch added is gone: the block, and the value of the switch.
	if want := strings.Replace(switchStocksEnv, "STOCKS_SUMMARY_TOKEN=\n", "STOCKS_SUMMARY_TOKEN="+token+"\n", 1); readFile(t, r.stocksEnv) != want {
		t.Fatal("stocks server.env is not its old lines with the token")
	}
	if want := switchDashboardEnv + "DASHBOARD_STOCKS_SUMMARY_TOKEN=" + token + "\nDASHBOARD_STOCKS_URL=\n"; readFile(t, r.dashEnv) != want {
		t.Fatal("the dashboard's server.env is not its old lines, the token and the empty switch")
	}
	if r.state("dashboard-stocks") != "own" || envValue(t, filepath.Join(r.root, "stocks-running.env"), "TOSS_CLIENT_ID") != "" {
		t.Fatal("the services do not run the rolled-back files")
	}

	r.forgetCalls()
	out, ok = r.run(nil, "--rollback")
	if !ok || r.restarts() != "" {
		t.Fatalf("a second --rollback: ok=%v, %s\n%s", ok, r.restarts(), out)
	}
	wantAll(t, out, "holds no keys copied by this script", "DASHBOARD_STOCKS_URL is not set")

	// Switching again imports the backup the dashboard makes at that restart, not this morning's.
	out, ok = r.run(nil)
	if !ok {
		t.Fatalf("switching again failed:\n%s", out)
	}
	wantAll(t, out, "STOCKS_SUMMARY_TOKEN: already set", "DASHBOARD_STOCKS_SUMMARY_TOKEN: already the same value", "backup: "+r.today)
	if !strings.HasSuffix(readFile(t, r.stocksEnv), "\n"+copiedKeys) || r.state("dashboard-stocks") != "off" || len(r.asides()) != 2 {
		t.Fatal("not switched over again")
	}
}

func TestSwitchOverDryRunAndOpenMarket(t *testing.T) {
	r := newSwitchRig(t)
	dbBefore := r.seedDB()
	unchanged := func(what string) {
		t.Helper()
		if readFile(t, r.stocksEnv) != switchStocksEnv || readFile(t, r.dashEnv) != switchDashboardEnv ||
			hashFile(t, r.db) != dbBefore || readFile(t, r.today) != "stale" {
			t.Fatalf("%s changed a file", what)
		}
		if len(r.copies(r.stocksEnv))+len(r.copies(r.dashEnv))+len(r.asides()) != 0 || r.restarts() != "" {
			t.Fatalf("%s left copies or changed a service: %s", what, r.restarts())
		}
	}

	out, ok := r.run(nil, "--dry-run")
	if !ok {
		t.Fatalf("dry run failed:\n%s", out)
	}
	wantAll(t, out, "--- plan (dry run", "openssl rand -base64 48 into", "DASHBOARD_STOCKS_URL="+r.publicURL,
		"import-from-dashboard.sh --from", "markets: no regular KR or US session is open",
		"copy into a marked block at the end of "+r.stocksEnv+": TOSS_CLIENT_ID")
	unchanged("the dry run")

	open := []string{"SWITCH_NOW=" + unix(switchKROpenAt)}
	out, ok = r.run(open, "--dry-run")
	if !ok || !strings.Contains(out, "the regular KR session is open now") || !strings.Contains(out, "--- plan (dry run") {
		t.Fatalf("dry run in the KR session: ok=%v\n%s", ok, out)
	}
	out, ok = r.run(open)
	if ok || !strings.Contains(out, "stopped: the regular KR session is open now") || !strings.Contains(out, "--force") {
		t.Fatalf("a run in the KR session: ok=%v\n%s", ok, out)
	}
	unchanged("the run stopped by the open market")

	out, ok = r.run(open, "--force")
	if !ok || !strings.Contains(out, "Running anyway (--force)") || r.state("dashboard-stocks") != "off" {
		t.Fatalf("--force: ok=%v\n%s", ok, out)
	}
}
