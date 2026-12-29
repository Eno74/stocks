package store

import (
	"database/sql"
	_ "embed"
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

// A stock_flows table as it shipped keeps its rows and gains the columns added after it; a later start
// changes nothing.
func TestOpenAddsColumnsToShippedTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	rawExec(t, path, `CREATE TABLE stock_flows (symbol TEXT NOT NULL, date TEXT NOT NULL, individual_net REAL, foreign_net REAL,
		institution_net REAL, traded_value REAL, volume REAL, short_volume REAL, lending_balance REAL, lending_value REAL,
		PRIMARY KEY (symbol, date)) STRICT, WITHOUT ROWID`,
		`INSERT INTO stock_flows (symbol, date, foreign_net) VALUES ('A000001', '2026-11-27', -5)`)
	for range 2 {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var foreign float64
		var pension, short sql.NullFloat64
		if err := db.QueryRow(`SELECT foreign_net, pension_net, short_balance_rate FROM stock_flows`).Scan(&foreign, &pension, &short); err != nil {
			t.Fatal(err)
		}
		if foreign != -5 || pension.Valid || short.Valid {
			t.Fatalf("upgraded row %v %v %v", foreign, pension, short)
		}
		if _, err := db.Exec(`UPDATE stock_flows SET credit_rate = 0.4`); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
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

//go:embed testdata/trading_bookless.sql
var booklessTrading string

// A database whose trading ledger was written before the paper books keeps every row as book A's, and
// then holds book B's rows beside them under the same keys.
func TestOpenGivesTheLedgerBooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	tables := append(append([]string{}, bookAppended...), "trading_state", "trading_limits", "trade_positions_daily", "trade_pnl_daily")
	var stmts []string
	for _, table := range []string{"trade_order_events", "trade_intents", "trade_signals", "trading_audit", "trade_decisions",
		"paper_orders", "trading_state", "trading_limits", "trade_positions_daily", "trade_pnl_daily"} {
		stmts = append(stmts, `DROP TABLE `+table)
	}
	stmts = append(stmts, booklessTrading,
		`INSERT INTO trading_state VALUES (1, 'paper', 'active', '', 5, 'web')`,
		`INSERT INTO trading_limits VALUES ('', 'daily_loss', 0.02, 5), ('dca', 'daily_loss', 0.01, 6)`,
		`INSERT INTO trade_signals (sleeve, strategy, version, mode, as_of, symbol, target_kind, target, evidence, created_at)
			VALUES ('dca', 'accumulate', 1, 'paper', 1, 'A000001', 'quantity', 3, '{}', 1)`,
		`INSERT INTO trade_intents (client_order_id, sleeve, signal_id, broker, mode, symbol, market, currency, side, order_type,
				quantity, expected_amount, risk_passed, risk, state, created_at, updated_at)
			VALUES ('c-1', 'dca', 1, 'paper', 'paper', 'A000001', 'KR', 'KRW', 'buy', 'market', 3, 300, 1, '{}', 'submitting', 2, 2)`,
		`INSERT INTO trade_order_events (intent_id, sleeve, at, kind) VALUES (1, 'dca', 3, 'sent')`,
		`INSERT INTO trade_positions_daily VALUES ('2026-12-18', 'paper', 'dca', 'A000001', 'KRW', 3, 100, 300, 101, 1)`,
		`INSERT INTO trade_pnl_daily VALUES ('2026-12-18', 'paper', 'dca', 0, 3, 0, 0, 1000)`,
		`INSERT INTO trading_audit (at, actor, action, detail) VALUES (5, 'auto', 'mode', '{}')`,
		`INSERT INTO paper_orders (client_order_id, symbol, market, currency, side, order_type, quantity, state, created_at)
			VALUES ('c-1', 'A000001', 'KR', 'KRW', 'buy', 'market', 3, 'open', 2)`)
	rawExec(t, path, stmts...)

	for start := range 2 {
		db, err = Open(path)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		for _, table := range tables {
			var rows, a int
			if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE book = 'A') FROM `+table).Scan(&rows, &a); err != nil {
				t.Fatalf("start %d: %s: %v", start, table, err)
			}
			want := 1
			if table == "trading_limits" {
				want = 2
			}
			if table == "trade_decisions" {
				want = 0
			}
			if rows != want || a != want {
				t.Errorf("start %d: %s has %d rows, %d of book A, want %d", start, table, rows, a, want)
			}
		}
		var left int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE '%` + booklessSuffix + `'`).Scan(&left); err != nil || left != 0 {
			t.Errorf("start %d: %d tables set aside are left, %v", start, left, err)
		}
		db.Close()
	}

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode, halt string
	var value float64
	if err := db.QueryRow(`SELECT mode, halt FROM trading_state WHERE book = 'A'`).Scan(&mode, &halt); err != nil || mode != "paper" || halt != "active" {
		t.Errorf("book A's state = %s %s, %v", mode, halt, err)
	}
	if err := db.QueryRow(`SELECT value FROM trading_limits WHERE book = 'A' AND sleeve = 'dca'`).Scan(&value); err != nil || value != 0.01 {
		t.Errorf("book A's sleeve limit = %v, %v", value, err)
	}
	// Book B's rows take the keys book A's hold: a state, a limit, a day's rows and an intent in flight
	// of the same symbol.
	for _, q := range []string{
		`INSERT INTO trading_state VALUES ('B', 'paper', 'halted', '', 7, 'auto')`,
		`INSERT INTO trading_limits VALUES ('B', '', 'daily_loss', 0.02, 7)`,
		`INSERT INTO trade_positions_daily VALUES ('2026-12-18', 'B', 'paper', 'dca', 'A000001', 'KRW', 2, 100, 200, 101, 1)`,
		`INSERT INTO trade_pnl_daily VALUES ('2026-12-18', 'B', 'paper', 'dca', 0, 2, 0, 0, 1000)`,
		`INSERT INTO trade_intents (client_order_id, sleeve, broker, mode, symbol, market, currency, side, order_type,
				quantity, expected_amount, risk_passed, risk, state, created_at, updated_at, book)
			VALUES ('c-2', 'dca', 'paper', 'paper', 'A000001', 'KR', 'KRW', 'buy', 'market', 2, 200, 1, '{}', 'submitting', 8, 8, 'B')`,
		`INSERT INTO trade_order_events (intent_id, sleeve, at, kind, book) VALUES (2, 'dca', 9, 'sent', 'B')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	// Within a book the keys still hold, and an event is of its intent's book.
	for _, q := range []string{
		`INSERT INTO trade_intents (client_order_id, sleeve, broker, mode, symbol, market, currency, side, order_type,
				quantity, expected_amount, risk_passed, risk, state, created_at, updated_at)
			VALUES ('c-3', 'cash', 'paper', 'paper', 'A000001', 'KR', 'KRW', 'buy', 'market', 1, 100, 1, '{}', 'submitting', 8, 8)`,
		`INSERT INTO trade_order_events (intent_id, sleeve, at, kind, book) VALUES (1, 'dca', 9, 'accepted', 'B')`,
		`INSERT INTO trading_state VALUES ('C', 'paper', 'halted', '', 7, 'auto')`,
		`UPDATE trade_intents SET book = 'B' WHERE id = 1`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Errorf("%s: no error", q)
		}
	}
}

// The judgment sleeve's ledger rows go on as the stocks sleeve's: its sleeve and strategy columns and
// the id quoted in the JSON columns, filled and append-only rows included. A later start changes
// nothing, and the append-only rules hold again.
func TestOpenRenamesTheJudgmentSleeve(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO trading_limits VALUES ('B', 'judgment', 'daily_loss', 0.01, 5)`,
		`INSERT INTO trade_signals (sleeve, strategy, version, mode, as_of, symbol, target_kind, target, evidence, created_at)
			VALUES ('judgment', 'judgment', 2, 'paper', 1, 'A000001', 'quantity', 3, '{"rank":1}', 1)`,
		`INSERT INTO trade_intents (client_order_id, sleeve, signal_id, broker, mode, symbol, market, currency, side, order_type,
				quantity, expected_amount, risk_passed, risk, state, created_at, updated_at)
			VALUES ('c-1', 'judgment', 1, 'paper', 'paper', 'A000001', 'KR', 'KRW', 'buy', 'market', 3, 300, 1,
				'{"sleeve":"judgment"}', 'submitting', 2, 2)`,
		`INSERT INTO trade_order_events (intent_id, sleeve, at, kind, filled_quantity, avg_price, fx) VALUES (1, 'judgment', 3, 'filled', 3, 100, 1)`,
		`UPDATE trade_intents SET state = 'filled' WHERE id = 1`,
		`INSERT INTO trade_positions_daily VALUES ('2026-12-18', 'A', 'paper', 'judgment', 'A000001', 'KRW', 3, 100, 300, 101, 1)`,
		`INSERT INTO trade_pnl_daily VALUES ('2026-12-18', 'A', 'paper', 'judgment', 0, 3, 0, 0, 1000)`,
		`INSERT INTO trading_audit (at, actor, action, detail) VALUES (5, 'auto', 'limit', '{"sleeve":"judgment"}')`,
		`INSERT INTO trade_dividends (book, broker, sleeve, symbol, market, currency, ex_date, pay_date, shares, amount, rate, fx, net, at)
			VALUES ('A', 'paper', 'judgment', 'A000001', 'KR', 'KRW', '2026-12-01', '2026-12-05', 3, 100, 0.154, 1, 253.8, 4)`,
		`INSERT INTO trade_splits (symbol, ex_date, effective, numerator, denominator, price, fx, priced_at, at)
			VALUES ('A000001', '2026-12-01', '2026-12-01', 2, 1, 100, 1, 4, 4)`,
		`INSERT INTO trade_decision_configs VALUES ('h', '{"sleeves":[{"id":"judgment","strategy":"judgment"},{"id":"dca"}]}', 'e', 1, 1)`,
		`INSERT INTO trade_decision_inputs VALUES ('i', '{}', 2, 1)`,
		`INSERT INTO trade_decisions (at, now, broker, mode, sleeve, strategy, version, config, inputs, multiplier, adjust_source,
				intents, snapshot, output, bytes) VALUES (2, 1, 'paper', 'paper', 'judgment', 'judgment', 2, 'h', 'i', 1, '', 1,
				'{"leftovers":{"judgment":5}}', '{"note":"judgment of the month"}', 10)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	for start := range 2 {
		db, err = Open(path)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		for _, c := range judgmentColumns {
			var stocks, judgment int
			if err := db.QueryRow(`SELECT count(*) FILTER (WHERE `+c.column+` = 'stocks'), count(*) FILTER (WHERE `+
				c.column+` = 'judgment') FROM `+c.table).Scan(&stocks, &judgment); err != nil {
				t.Fatalf("start %d: %s.%s: %v", start, c.table, c.column, err)
			}
			if stocks != 1 || judgment != 0 {
				t.Errorf("start %d: %s.%s has %d stocks and %d judgment rows", start, c.table, c.column, stocks, judgment)
			}
		}
		for q, want := range map[string]string{
			`SELECT risk FROM trade_intents`:                 `{"sleeve":"stocks"}`,
			`SELECT detail FROM trading_audit`:               `{"sleeve":"stocks"}`,
			`SELECT config FROM trade_decision_configs`:      `{"sleeves":[{"id":"stocks","strategy":"stocks"},{"id":"dca"}]}`,
			`SELECT snapshot || output FROM trade_decisions`: `{"leftovers":{"stocks":5}}{"note":"judgment of the month"}`,
			`SELECT state FROM trade_intents`:                `filled`,
		} {
			var got string
			if err := db.QueryRow(q).Scan(&got); err != nil || got != want {
				t.Errorf("start %d: %s = %s, %v; want %s", start, q, got, err, want)
			}
		}
		for _, q := range []string{
			`UPDATE trade_signals SET sleeve = 'dca'`, `UPDATE trade_intents SET sleeve = 'dca'`,
			`UPDATE trade_order_events SET sleeve = 'dca'`, `UPDATE trade_decisions SET sleeve = 'dca'`,
			`UPDATE trading_audit SET detail = '{}'`, `UPDATE trade_dividends SET sleeve = 'dca'`,
			`UPDATE trade_splits SET numerator = 3`, `DELETE FROM trade_splits`,
		} {
			if _, err := db.Exec(q); err == nil {
				t.Errorf("start %d: %s: no error", start, q)
			}
		}
		db.Close()
	}
}
