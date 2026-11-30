package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stocks/internal/testutil"
)

// dashboardBackup is the made-up dashboard backup of testutil.DashboardBackup, without the tables
// and columns of drop.
func dashboardBackup(t *testing.T, drop ...string) string {
	t.Helper()
	return testutil.DashboardBackup(t, schema, drop...)
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func fileHash(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func openTarget(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "stocks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func tableReport(t *testing.T, r *ImportReport, name string) ImportTableReport {
	t.Helper()
	for _, tr := range r.Tables {
		if tr.Name == name {
			return tr
		}
	}
	t.Fatalf("no %s in the report", name)
	return ImportTableReport{}
}

func TestImportCopiesTheChosenAccountsAndTheMarketData(t *testing.T) {
	backup := dashboardBackup(t)
	before := fileHash(t, backup)
	db := openTarget(t)

	r, err := Import(context.Background(), db, backup, []string{" A@Example.com", "b@example.com"})
	if err != nil {
		t.Fatal(err)
	}

	if fileHash(t, backup) != before {
		t.Fatal("the source file changed")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(backup + suffix); err == nil {
			t.Fatalf("a %s file appeared beside the source", suffix)
		}
	}
	if r.Integrity != "ok" || len(r.Accounts) != 2 || r.Accounts[0] != 3 || r.Accounts[1] != 7 {
		t.Fatalf("report = %+v", r)
	}
	// Ids and Google subjects are kept, so per-account rows and the next sign-in line up.
	if n := count(t, db, `SELECT count(*) FROM users WHERE (id, google_sub, created_at) IN (VALUES (3, 'sub-owner', 100), (7, 'sub-second', 300))`); n != 2 {
		t.Fatalf("users kept = %d, want 2", n)
	}
	if n := count(t, db, `SELECT count(*) FROM users`); n != 2 {
		t.Fatalf("users = %d, want 2 (the third account stays behind)", n)
	}
	for _, table := range []string{"stock_watchlist", "stock_grades", "stock_grade_builds", "stock_grade_archive"} {
		if n := count(t, db, `SELECT count(*) FROM `+table+` WHERE user_id = 5`); n != 0 {
			t.Fatalf("%s has %d rows of the account not chosen", table, n)
		}
	}
	if n := count(t, db, `SELECT count(*) FROM stock_watchlist WHERE user_id = 7`); n != 2 {
		t.Fatalf("second account's watchlist = %d rows, want 2", n)
	}
	if n := count(t, db, `SELECT count(*) FROM sessions`); n != 0 {
		t.Fatalf("sessions = %d, want 0: everyone signs in anew", n)
	}
	if n := count(t, db, `SELECT count(*) FROM sqlite_schema WHERE name IN ('google_tokens', 'stock_accounts', 'stock_broker_links')`); n != 0 {
		t.Fatal("a table outside the stock data came over")
	}
	// Values arrive exactly, the odd close and NULLs included.
	if n := count(t, db, `SELECT count(*) FROM stock_daily_candles WHERE symbol = 'A000001' AND date = '2026-11-27' AND close = 0.1`); n != 1 {
		t.Fatal("candle values changed")
	}
	if c := tableReport(t, r, "stock_daily_candles"); c.Source != 3 || c.Target != 3 || c.Added != 3 || c.Newest != "2026-11-27" {
		t.Fatalf("candles report = %+v", c)
	}
	if g := tableReport(t, r, "stock_grades"); g.Source != 2 || g.Target != 2 {
		t.Fatalf("grades report = %+v", g)
	}
	if n := tableReport(t, r, "stock_news"); n.Newest != "2026-11-28" {
		t.Fatalf("news report = %+v", n)
	}
	if len(r.IgnoredColumns) != 1 || r.IgnoredColumns[0] != "stock_news.url" {
		t.Fatalf("ignored columns = %v, want stock_news.url", r.IgnoredColumns)
	}
}

func TestImportRunAgainAddsNothingAndKeepsNewRows(t *testing.T) {
	backup := dashboardBackup(t)
	db := openTarget(t)
	ctx := context.Background()
	if _, err := Import(ctx, db, backup, []string{"a@example.com"}); err != nil {
		t.Fatal(err)
	}
	// What the new service collected after the first import stays.
	mustExec(t, db, `INSERT INTO stock_daily_candles VALUES ('stock', 'A000001', '2026-11-30', 1, 1, 1, 1, 1)`)

	r, err := Import(ctx, db, backup, []string{"a@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range r.Tables {
		if tr.Added != 0 {
			t.Fatalf("%s: added %d on the second run", tr.Name, tr.Added)
		}
	}
	if c := tableReport(t, r, "stock_daily_candles"); c.Source != 3 || c.Target != 4 || c.Newest != "2026-11-30" {
		t.Fatalf("candles report = %+v", c)
	}
	if n := count(t, db, `SELECT count(*) FROM stock_watchlist`); n != 2 {
		t.Fatalf("watchlist = %d rows, want 2", n)
	}
}

func TestImportRefusesAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		emails []string
		setup  func(t *testing.T, db *sql.DB, backup string)
		want   string
	}{
		"unknown account": {emails: []string{"a@example.com", "nobody@example.com"}, want: "account 2 of -accounts is not in the source"},
		"account twice":   {emails: []string{"a@example.com", "A@example.com"}, want: "given twice"},
		"id held by another Google account": {
			emails: []string{"a@example.com"},
			setup: func(t *testing.T, db *sql.DB, _ string) {
				mustExec(t, db, `INSERT INTO users (id, google_sub, email, created_at) VALUES (3, 'sub-else', 'd@example.com', 0)`)
			},
			want: "different Google account",
		},
		"live database": {
			emails: []string{"a@example.com"},
			setup: func(t *testing.T, _ *sql.DB, backup string) {
				if err := os.WriteFile(backup+"-wal", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "not a live database",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			backup := dashboardBackup(t)
			db := openTarget(t)
			if c.setup != nil {
				c.setup(t, db, backup)
			}
			users := count(t, db, `SELECT count(*) FROM users`)
			_, err := Import(ctx, db, backup, c.emails)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "@") {
				t.Fatalf("the error names an address: %v", err)
			}
			if n := count(t, db, `SELECT count(*) FROM users`); n != users {
				t.Fatalf("users = %d after a refused import, want %d", n, users)
			}
			if n := count(t, db, `SELECT count(*) FROM stock_daily_candles`); n != 0 {
				t.Fatalf("candles = %d after a refused import", n)
			}
		})
	}
}

func TestImportRefusesADatabaseWithoutStockTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other.db")
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, other, `CREATE TABLE users (id INTEGER PRIMARY KEY, google_sub TEXT, email TEXT, created_at INTEGER)`)
	other.Close()
	if _, err := Import(context.Background(), openTarget(t), path, []string{"a@example.com"}); err == nil || !strings.Contains(err.Error(), "not a dashboard database") {
		t.Fatalf("err = %v", err)
	}
}

// A backup older than a fetch cache's dashboard release (stock_disclosure_fetches came with #106)
// imports everything else and reports the cache as skipped.
func TestImportSkipsFetchCachesAnOlderBackupLacks(t *testing.T) {
	backup := dashboardBackup(t, "stock_disclosure_fetches", "market_series.observations")
	db := openTarget(t)
	// A copy the stocks service fetched itself stays.
	mustExec(t, db, `INSERT INTO stock_disclosure_fetches VALUES ('A000002', 1764201600, 0, '[]')`)

	r, err := Import(context.Background(), db, backup, []string{"a@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if d := tableReport(t, r, "stock_disclosure_fetches"); d.Skipped != "not in source" || d.Source != 0 || d.Target != 0 {
		t.Fatalf("disclosures report = %+v", d)
	}
	if m := tableReport(t, r, "market_series"); m.Skipped != "column observations not in source" {
		t.Fatalf("market series report = %+v", m)
	}
	if n := count(t, db, `SELECT count(*) FROM stock_disclosure_fetches`); n != 1 {
		t.Fatalf("disclosure fetches = %d, want the target's own 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM market_series`); n != 0 {
		t.Fatalf("market series = %d rows, want 0", n)
	}
	for _, tr := range r.Tables {
		if tr.Name != "stock_disclosure_fetches" && tr.Name != "market_series" && (tr.Skipped != "" || tr.Source == 0 || tr.Source != tr.Target) {
			t.Fatalf("%s report = %+v", tr.Name, tr)
		}
	}
}

// A backup without a table or column of data the stocks service cannot fetch again stops.
func TestImportRefusesABackupWithoutData(t *testing.T) {
	for drop, want := range map[string]string{
		"stock_grade_archive":                 "the source has no stock_grade_archive table: not a dashboard database",
		"stock_consensus_brokers.report_date": "stock_consensus_brokers: the source has no column report_date",
	} {
		t.Run(drop, func(t *testing.T) {
			db := openTarget(t)
			if _, err := Import(context.Background(), db, dashboardBackup(t, drop), []string{"a@example.com"}); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if n := count(t, db, `SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM stock_daily_candles)`); n != 0 {
				t.Fatalf("%d rows written by a refused import", n)
			}
		})
	}
}
