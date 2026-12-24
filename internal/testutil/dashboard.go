package testutil

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// DashboardBackup writes a made-up database in the dashboard's shape and returns the path of its
// daily backup (VACUUM INTO, as the dashboard makes it). Besides the stock tables it holds tables the
// import must leave alone, and a third account whose rows must not come over. schema is the stocks
// schema (internal/store/schema.sql): the stock tables are defined alike in both services. drop
// makes an older dashboard: each "table" or "table.column" is dropped before the backup.
func DashboardBackup(t *testing.T, schema string, drop ...string) string {
	t.Helper()
	dir := t.TempDir()
	live := filepath.Join(dir, "dashboard.db")
	db, err := sql.Open("sqlite", live+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The dashboard's users have columns the stocks schema does not; its other features have tables of their own.
	mustExec(t, db, `CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT, google_sub TEXT NOT NULL UNIQUE, email TEXT NOT NULL,
		name TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL) STRICT`)
	mustExec(t, db, schema)
	mustExec(t, db, `ALTER TABLE stock_news ADD COLUMN url TEXT`)
	mustExec(t, db, `CREATE TABLE sessions (token_hash BLOB PRIMARY KEY, user_id INTEGER NOT NULL, expires_at INTEGER NOT NULL,
		created_at INTEGER NOT NULL DEFAULT 0) STRICT`)
	mustExec(t, db, `CREATE TABLE google_tokens (user_id INTEGER PRIMARY KEY, sealed BLOB NOT NULL) STRICT`)
	mustExec(t, db, `CREATE TABLE stock_accounts (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, name TEXT NOT NULL) STRICT`)
	mustExec(t, db, `CREATE TABLE stock_broker_links (user_id INTEGER PRIMARY KEY, sealed BLOB NOT NULL) STRICT`)

	mustExec(t, db, `INSERT INTO users (id, google_sub, email, name, created_at) VALUES
		(3, 'sub-owner', 'a@example.com', 'Owner', 100),
		(5, 'sub-other', 'c@example.com', 'Other', 200),
		(7, 'sub-second', 'b@example.com', 'Second', 300)`)
	mustExec(t, db, `INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (x'01', 3, 9, 1)`)
	mustExec(t, db, `INSERT INTO google_tokens VALUES (3, x'02')`)
	mustExec(t, db, `INSERT INTO stock_accounts VALUES (1, 3, 'made-up account')`)
	mustExec(t, db, `INSERT INTO stock_broker_links VALUES (3, x'03')`)
	for _, uid := range []int{3, 5, 7} {
		mustExec(t, db, `INSERT INTO stock_watchlist VALUES (?, 0, 'A000001'), (?, 1, 'US.FAKE')`, uid, uid)
		mustExec(t, db, `INSERT INTO stock_grades VALUES (?, 'A000001', '2026-11-27', 1, 0.7, 'peers', 1, 2, '[]')`, uid)
		mustExec(t, db, `INSERT INTO stock_grade_builds VALUES (?, 6, '{}')`, uid)
		mustExec(t, db, `INSERT INTO stock_grade_archive VALUES (?, 5, 'A000001', '2026-06-01', 2, 0.9, 'history', NULL, 250, '[]')`, uid)
	}
	mustExec(t, db, `INSERT INTO stock_daily_candles VALUES
		('stock', 'A000001', '2026-11-26', 100, 110, 90, 105, 1000),
		('stock', 'A000001', '2026-11-27', 105, 112, 101, 0.1, 1200),
		('index', 'KOSPI', '2026-11-27', 1, 2, 0.5, 1.5, 0)`)
	mustExec(t, db, `INSERT INTO stock_event_fetches VALUES ('dart', 'A000001', 1764201600, '[]')`)
	mustExec(t, db, `INSERT INTO stock_disclosure_fetches VALUES ('A000001', 1764201600, 0, '[]')`)
	mustExec(t, db, `INSERT INTO market_series VALUES ('VIXCLS', 1764201600, '[]')`)
	mustExec(t, db, `INSERT INTO market_sentiment VALUES ('VKOSPI', '2026-11-27', 20.5, 1764201600)`)
	mustExec(t, db, `INSERT INTO stock_consensus VALUES ('A000001', '2026-11-27', 'kis', 'buy', 120, NULL)`)
	mustExec(t, db, `INSERT INTO stock_consensus_brokers VALUES ('A000001', '2026-11-27', 'Broker One', 'buy', 120, NULL)`)
	mustExec(t, db, `INSERT INTO stock_consensus_changes VALUES ('A000001', '2026-11-27', '', 'target', 'up', NULL, NULL, 110, 120)`)
	mustExec(t, db, `INSERT INTO stock_fundamentals (symbol, date, currency, price, shares, eps, bps, dps, foreign_rate, period,
		quote_source, statement_source, statements_at, missing)
		VALUES ('A000001', '2026-11-27', 'KRW', 105, 10, 1, 2, 0.5, 10, '2025', 'toss', 'dart', 1, '{}')`)
	mustExec(t, db, `INSERT INTO stock_flows (symbol, date, foreign_net) VALUES ('A000001', '2026-11-27', -5)`)
	mustExec(t, db, `INSERT INTO stock_short_volume VALUES ('FAKE', '2026-11-26', 10, 100)`)
	mustExec(t, db, `INSERT INTO stock_news VALUES ('A000001', 'n1', '2026-11-28T01:00:00Z', 'Made-up headline', 'Made-up press', 'https://example.com')`)
	for _, d := range drop {
		if table, column, ok := strings.Cut(d, "."); ok {
			mustExec(t, db, `ALTER TABLE `+table+` DROP COLUMN `+column)
		} else {
			mustExec(t, db, `DROP TABLE `+table)
		}
	}

	backup := filepath.Join(dir, "dashboard-20261128.db")
	mustExec(t, db, `VACUUM INTO ?`, backup)
	return backup
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
