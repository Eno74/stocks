package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// shippedTrading are the trading tables as they shipped without sleeves, cut to a few columns.
var shippedTrading = []string{
	`CREATE TABLE trading_limits (key TEXT NOT NULL PRIMARY KEY, value REAL NOT NULL, changed_at INTEGER NOT NULL) STRICT, WITHOUT ROWID`,
	`CREATE TABLE trade_signals (id INTEGER PRIMARY KEY AUTOINCREMENT, strategy TEXT NOT NULL) STRICT`,
	`CREATE TABLE trade_intents (id INTEGER PRIMARY KEY AUTOINCREMENT, signal_id INTEGER REFERENCES trade_signals (id)) STRICT`,
	`CREATE TABLE trade_order_events (id INTEGER PRIMARY KEY AUTOINCREMENT, intent_id INTEGER NOT NULL REFERENCES trade_intents (id)) STRICT`,
	`CREATE TABLE trade_positions_daily (date TEXT NOT NULL, broker TEXT NOT NULL, symbol TEXT NOT NULL, PRIMARY KEY (date, broker, symbol)) STRICT, WITHOUT ROWID`,
	`CREATE TABLE trade_pnl_daily (date TEXT NOT NULL, broker TEXT NOT NULL, currency TEXT NOT NULL, PRIMARY KEY (date, broker, currency)) STRICT, WITHOUT ROWID`,
}

func rawExec(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func hasSleeve(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = 'sleeve'`, table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// A database whose trading tables shipped without sleeves gets them, empty as they were; a later start
// changes nothing; a shipped table with rows is refused and nothing is dropped.
func TestOpenRebuildsSleevelessTradingTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	var drops []string
	for _, table := range sleevelessTrading {
		drops = append(drops, `DROP TABLE `+table)
	}
	rawExec(t, path, append(drops, shippedTrading...)...)

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range sleevelessTrading {
		if !hasSleeve(t, db, table) {
			t.Errorf("%s has no sleeve column", table)
		}
	}
	if _, err := db.Exec(`INSERT INTO trading_limits (sleeve, key, value, changed_at) VALUES ('swing', 'daily_loss', 0.01, 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM trading_limits`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("limits after a second start = %d, %v", n, err)
	}
	db.Close()

	rawExec(t, path, `DROP TABLE trade_pnl_daily`, shippedTrading[5], `INSERT INTO trade_pnl_daily VALUES ('2026-12-21', 'paper', 'KRW')`)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "trade_pnl_daily has rows") {
		t.Fatalf("open with a filled shipped table: err = %v", err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := raw.QueryRow(`SELECT count(*) FROM trade_pnl_daily`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("shipped rows = %d, %v", n, err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM trading_limits`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("limits = %d, %v", n, err)
	}
}
