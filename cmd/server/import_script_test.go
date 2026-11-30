package main

import (
	"crypto/sha256"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"stocks/internal/store"
	"stocks/internal/testutil"
)

// runMainEnv makes the test binary act as the server binary, so the import script under test runs
// the real import and backtest commands.
const runMainEnv = "STOCKS_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// importRig is a made-up ser8 for deploy/import-from-dashboard.sh: a dashboard backups directory,
// a stocks directory with server.env and the binary, a fake systemctl and a stand-in for the service.
type importRig struct {
	t         *testing.T
	root      string
	stocksDir string
	db        string
	tmpParent string
	calls     string
	healthy   atomic.Bool
	env       []string
}

// newImportRig builds the made-up ser8; drop makes its newest backup an older dashboard's
// (testutil.DashboardBackup).
func newImportRig(t *testing.T, drop ...string) *importRig {
	t.Helper()
	for _, tool := range []string{"bash", "curl", "awk", "cmp", "install"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("../../internal/store/schema.sql")
	if err != nil {
		t.Fatal(err)
	}

	r := &importRig{t: t, root: t.TempDir()}
	r.stocksDir = filepath.Join(r.root, "stocks")
	r.db = filepath.Join(r.stocksDir, "data", "stocks.db")
	r.tmpParent = filepath.Join(r.root, "root")
	r.calls = filepath.Join(r.root, "systemctl.log")
	backups := filepath.Join(r.root, "dashboard", "dashboard", "backups")
	for _, d := range []string{backups, filepath.Join(r.stocksDir, "data"), r.tmpParent} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	backup := testutil.DashboardBackup(t, string(schema), drop...)
	copyFile(t, backup, filepath.Join(backups, "dashboard-20261128.db"))
	// An older backup that is not a database: picking it instead of the newest fails the run.
	writeFile(t, filepath.Join(backups, "dashboard-20261127.db"), "not a database", 0o600)
	// The live database must not be opened; it is not a database either.
	writeFile(t, filepath.Join(backups, "..", "dashboard.db"), "live", 0o600)

	r.serverEnv("a@example.com")
	// IMPORT_TEST_FAULT breaks one step: the new database's backtest or the import report's counts.
	writeFile(t, filepath.Join(r.stocksDir, "stocks-linux-amd64"), `#!/bin/sh
export `+runMainEnv+`=1
bin='`+self+`'
case "$IMPORT_TEST_FAULT:$1:$3" in
backtest:backtest:*/stocks.db) "$bin" "$@" && echo changed; exit ;;
count:import:*)
	"$bin" "$@" >"$5.out" 2>&1; s=$?
	awk '$1 == "stock_watchlist" { $3 = $3 + 1 } 1' "$5.out"; exit $s ;;
esac
exec "$bin" "$@"
`, 0o700)
	writeFile(t, filepath.Join(r.root, "systemctl"), `#!/bin/sh
echo "$*" >>'`+r.calls+`'
if [ "$1" = is-active ] && [ -e '`+filepath.Join(r.root, "inactive")+`' ]; then exit 3; fi
`, 0o700)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if r.healthy.Load() {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		http.Error(w, "down", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	r.healthy.Store(true)

	r.env = append(os.Environ(),
		"IMPORT_ALLOW_NON_ROOT=1",
		"IMPORT_DASHBOARD_HOME="+filepath.Join(r.root, "dashboard"),
		"IMPORT_STOCKS_DIR="+r.stocksDir,
		"IMPORT_STOCKS_USER="+me.Username,
		"IMPORT_TMP_PARENT="+r.tmpParent,
		"IMPORT_SYSTEMCTL="+filepath.Join(r.root, "systemctl"),
		"IMPORT_STOCKS_URL="+srv.URL,
	)
	return r
}

// serverEnv writes the stocks server.env with owner as the last STOCKS_OWNER_EMAIL. The line of the
// account list the service no longer reads must not bring b@example.com over.
func (r *importRig) serverEnv(owner string) {
	writeFile(r.t, filepath.Join(r.stocksDir, "server.env"),
		"GOOGLE_CLIENT_ID=made-up\nSTOCKS_OWNER_EMAIL=nobody@example.com\nSTOCKS_OWNER_EMAIL="+owner+"\nSTOCKS_MEMBER_EMAILS=b@example.com\n", 0o600)
}

// run runs the script and returns its output and whether it succeeded.
func (r *importRig) run(extraEnv []string, args ...string) (string, bool) {
	r.t.Helper()
	cmd := exec.Command("bash", append([]string{"../../deploy/import-from-dashboard.sh"}, args...)...)
	cmd.Env = append(append([]string{}, r.env...), extraEnv...)
	out, err := cmd.CombinedOutput()
	got := string(out)
	if strings.Contains(got, "@") {
		r.t.Fatalf("output names an address:\n%s", got)
	}
	if entries, _ := os.ReadDir(r.tmpParent); len(entries) > 0 {
		r.t.Fatalf("the temporary directory was left behind:\n%s", got)
	}
	return got, err == nil
}

func (r *importRig) systemctlCalls() string {
	b, err := os.ReadFile(r.calls)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *importRig) archives() []string {
	m, err := filepath.Glob(filepath.Join(r.stocksDir, "data", "stocks-before-import-*.db"))
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// seedDB stands in for the database stocks made before the import: one account of its own.
func (r *importRig) seedDB() [32]byte {
	r.t.Helper()
	db, err := store.Open(r.db)
	if err != nil {
		r.t.Fatal(err)
	}
	testutil.AddUser(r.t, db, "sub-new", "e@example.com")
	db.Close()
	return hashFile(r.t, r.db)
}

func TestImportScriptInstallsTheBackupAndRunsAgain(t *testing.T) {
	r := newImportRig(t)

	out, ok := r.run(nil)
	if !ok {
		t.Fatalf("failed:\n%s", out)
	}
	for _, want := range []string{
		"dashboard-20261128.db",
		"account: the owner",
		"accounts: 1 (user ids 3)",
		"backtest KR: same", "backtest US: same",
		"stocks is active and answering",
		"newest daily candle: 2026-11-27",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if calls := r.systemctlCalls(); calls != "stop stocks\nstart stocks\nis-active --quiet stocks\n" {
		t.Fatalf("systemctl calls:\n%s", calls)
	}
	if fi, err := os.Stat(r.db); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("installed database: %v %v", fi, err)
	}
	if len(r.archives()) != 0 {
		t.Fatal("kept a previous database that did not exist")
	}
	db, err := sql.Open("sqlite", "file:"+r.db+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var users string
	var watchlist int
	if err := db.QueryRow(`SELECT (SELECT group_concat(id) FROM users), (SELECT count(*) FROM stock_watchlist)`).Scan(&users, &watchlist); err != nil {
		t.Fatal(err)
	}
	db.Close()
	// The owner alone, with the two symbols of its watchlist.
	if users != "3" || watchlist != 2 {
		t.Fatalf("users %s, watchlist rows %d", users, watchlist)
	}

	// Again, as in step 9: the database just installed is kept beside the new one.
	first := hashFile(t, r.db)
	if out, ok := r.run(nil); !ok {
		t.Fatalf("second run failed:\n%s", out)
	}
	kept := r.archives()
	if len(kept) != 1 || hashFile(t, kept[0]) != first {
		t.Fatalf("kept %v", kept)
	}
}

// The newest backup predates a fetch cache (stock_disclosure_fetches, dashboard #106): the import
// skips it, the checks pass on the other tables and the database is installed.
func TestImportScriptInstallsABackupOlderThanAFetchCache(t *testing.T) {
	r := newImportRig(t, "stock_disclosure_fetches")
	out, ok := r.run(nil)
	if !ok {
		t.Fatalf("failed:\n%s", out)
	}
	for _, want := range []string{
		"skipped (not in source)",
		"tables: source = target (skipped: stock_disclosure_fetches); foreign_key_check: no rows",
		"backtest KR: same", "backtest US: same",
		"stocks is active and answering",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`(?m)^  stock_disclosure_fetches +skipped \(not in source\)$`).MatchString(out) {
		t.Fatalf("the result does not show the skipped table:\n%s", out)
	}
}

func TestImportScriptStopsBeforeInstalling(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner string
		fault string
		want  string
	}{
		{"owner not in the backup", "z@example.com", "", "the owner account (STOCKS_OWNER_EMAIL) is not in the backup"},
		{"backtest differs", "a@example.com", "backtest", "backtest KR differs"},
		{"counts differ", "a@example.com", "count", "the import report does not match the backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newImportRig(t)
			r.serverEnv(tc.owner)
			before := r.seedDB()
			out, ok := r.run([]string{"IMPORT_TEST_FAULT=" + tc.fault})
			if ok || !strings.Contains(out, tc.want) || !strings.Contains(out, "nothing was installed") {
				t.Fatalf("ok=%v, want %q:\n%s", ok, tc.want, out)
			}
			if calls := r.systemctlCalls(); calls != "" {
				t.Fatalf("touched the service:\n%s", calls)
			}
			if hashFile(t, r.db) != before || len(r.archives()) != 0 {
				t.Fatal("the database changed")
			}
		})
	}
}

func TestImportScriptPutsThePreviousDatabaseBackWhenStocksDoesNotAnswer(t *testing.T) {
	r := newImportRig(t)
	before := r.seedDB()
	r.healthy.Store(false)
	writeFile(t, filepath.Join(r.root, "inactive"), "", 0o600)
	out, ok := r.run(nil)
	if ok || !strings.Contains(out, "stocks did not answer") || !strings.Contains(out, "put ") {
		t.Fatalf("ok=%v:\n%s", ok, out)
	}
	if hashFile(t, r.db) != before || len(r.archives()) != 0 {
		t.Fatal("the previous database is not back in place")
	}
	if calls := r.systemctlCalls(); !strings.HasSuffix(calls, "stop stocks\nstart stocks\n") {
		t.Fatalf("not started again:\n%s", calls)
	}
}

func TestImportScriptDryRunAndAmbiguousBackups(t *testing.T) {
	r := newImportRig(t)
	before := r.seedDB()
	out, ok := r.run(nil, "--dry-run")
	if !ok || !strings.Contains(out, "--- plan (dry run") || !strings.Contains(out, "stocks-before-import-") {
		t.Fatalf("dry run ok=%v:\n%s", ok, out)
	}
	if r.systemctlCalls() != "" || hashFile(t, r.db) != before {
		t.Fatal("the dry run changed something")
	}

	if err := os.MkdirAll(filepath.Join(r.root, "dashboard", "old", "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, ok := r.run(nil); ok || !strings.Contains(out, "more than one dashboard backups directory") {
		t.Fatalf("ok=%v:\n%s", ok, out)
	}
	from := filepath.Join(r.root, "dashboard", "dashboard", "backups", "dashboard-20261128.db")
	if out, ok := r.run(nil, "--from", from); !ok {
		t.Fatalf("--from failed:\n%s", out)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, to, string(b), 0o600)
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}
