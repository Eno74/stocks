// Package store opens the stocks SQLite database and applies its schema.
package store

import (
	"database/sql"
	_ "embed"
	"fmt"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// DefaultPath is the database file used when STOCKS_DB is unset.
const DefaultPath = "stocks.db"

// Open opens the SQLite file at path and applies the embedded schema.
func Open(path string) (*sql.DB, error) {
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serializes access, so handlers need no extra locking.
	db.SetMaxOpenConns(1)
	if err := dropSleevelessTrading(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := addTradingBooks(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := addColumns(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := copyBooklessTrading(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// addedColumns are nullable columns appended to a table after it shipped; schema.sql lists them for a
// new database.
var addedColumns = []struct{ table, column, kind string }{
	{"stock_flows", "pension_net", "REAL"}, {"stock_flows", "fin_invest_net", "REAL"}, {"stock_flows", "trust_net", "REAL"},
	{"stock_flows", "private_equity_net", "REAL"}, {"stock_flows", "insurance_net", "REAL"}, {"stock_flows", "bank_net", "REAL"},
	{"stock_flows", "other_finance_net", "REAL"}, {"stock_flows", "credit_balance", "REAL"}, {"stock_flows", "credit_rate", "REAL"},
	{"stock_flows", "short_balance", "REAL"}, {"stock_flows", "short_balance_value", "REAL"},
	{"stock_flows", "short_balance_rate", "REAL"},
}

// addColumns appends each of addedColumns its table has not; a database without the table is left to the
// schema, so this runs on every start.
func addColumns(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range addedColumns {
		exists, has, err := hasColumn(tx, c.table, c.column)
		if err != nil {
			return err
		}
		if !exists || has {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.column + ` ` + c.kind); err != nil {
			return fmt.Errorf("%s: add the %s column: %w", c.table, c.column, err)
		}
	}
	return tx.Commit()
}

// The paper books (docs/trading.md 14): every trading ledger table names the book a row belongs to.
// The column came after the tables held rows, so Open upgrades them: every row written before it is
// book A's.

// bookAppended are the ledger tables that take the book column as a new last column, and bookKeyed the
// ones whose primary key gained it, with the columns they had before: those are rebuilt.
var (
	bookAppended = []string{"trade_signals", "trade_intents", "trade_order_events", "trading_audit", "trade_decisions",
		"paper_orders"}
	bookKeyed = []struct{ table, columns string }{
		{"trading_state", "mode, halt, reason, changed_at, changed_by"},
		{"trading_limits", "sleeve, key, value, changed_at"},
		{"trade_positions_daily", "date, broker, sleeve, symbol, currency, quantity, avg_price, cost, close, fx"},
		{"trade_pnl_daily", "date, broker, sleeve, realized, unrealized, fees, taxes, capital"},
	}
	// bookIndexes and bookTriggers are the indexes and triggers whose definition names the book:
	// dropped with the upgrade, the schema creates them anew.
	bookIndexes  = []string{"trade_intents_in_flight", "trade_decisions_check", "trade_decisions_sleeve"}
	bookTriggers = []string{"trade_intents_terms_fixed", "trade_order_events_sleeve"}
)

// booklessSuffix names a bookKeyed table set aside until the schema has created its successor.
const booklessSuffix = "_bookless"

// hasColumn reports whether table exists and whether it has column.
func hasColumn(tx *sql.Tx, table, column string) (exists, has bool, err error) {
	var columns, named int
	err = tx.QueryRow(`SELECT count(*), count(*) FILTER (WHERE name = ?) FROM pragma_table_info(?)`, column, table).
		Scan(&columns, &named)
	return columns > 0, named > 0, err
}

// addTradingBooks gives each ledger table that exists without its book column the column: appended
// with the default 'A' where the key does not change, and for the tables of bookKeyed by setting the
// table aside for copyBooklessTrading. A database without the tables, or with the column, is left as it
// is, so this runs on every start.
func addTradingBooks(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	upgraded := false
	for _, table := range bookAppended {
		exists, has, err := hasColumn(tx, table, "book")
		if err != nil {
			return err
		}
		if !exists || has {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN book TEXT NOT NULL DEFAULT 'A' CHECK (book IN ('A', 'B'))`); err != nil {
			return fmt.Errorf("%s: add the book column: %w", table, err)
		}
		upgraded = true
	}
	if upgraded {
		for _, name := range bookIndexes {
			if _, err := tx.Exec(`DROP INDEX IF EXISTS ` + name); err != nil {
				return err
			}
		}
		for _, name := range bookTriggers {
			if _, err := tx.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
				return err
			}
		}
	}
	for _, t := range bookKeyed {
		exists, has, err := hasColumn(tx, t.table, "book")
		if err != nil {
			return err
		}
		if !exists || has {
			continue
		}
		if aside, _, err := hasColumn(tx, t.table+booklessSuffix, "book"); err != nil {
			return err
		} else if aside {
			return fmt.Errorf("%s and %s%s both exist without a book column; upgrade them by hand (docs/trading.md 14)",
				t.table, t.table, booklessSuffix)
		}
		if _, err := tx.Exec(`ALTER TABLE ` + t.table + ` RENAME TO ` + t.table + booklessSuffix); err != nil {
			return fmt.Errorf("%s: set aside for the book column: %w", t.table, err)
		}
	}
	return tx.Commit()
}

// copyBooklessTrading copies the rows of each table addTradingBooks set aside into its successor as
// book A's and drops it. A start that stopped between the two finishes here.
func copyBooklessTrading(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range bookKeyed {
		old := t.table + booklessSuffix
		exists, _, err := hasColumn(tx, old, "book")
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ` + t.table + ` (book, ` + t.columns + `) SELECT 'A', ` + t.columns +
			` FROM ` + old); err != nil {
			return fmt.Errorf("%s: copy the rows into book A: %w", t.table, err)
		}
		if _, err := tx.Exec(`DROP TABLE ` + old); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// sleevelessTrading are the trading ledger tables that gained a sleeve column (and, for some, a new
// primary key) after they shipped, children before the tables they reference.
var sleevelessTrading = []string{"trade_order_events", "trade_intents", "trade_signals", "trading_limits",
	"trade_positions_daily", "trade_pnl_daily"}

// dropSleevelessTrading drops each of sleevelessTrading that exists without its sleeve column, so the
// schema creates it anew. Nothing wrote these tables before they had the column, so such a table is
// empty; one with rows is an error and nothing is dropped. A database without the tables, or with the
// column, is left as it is, so this runs on every start.
func dropSleevelessTrading(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range sleevelessTrading {
		var columns, sleeve int
		if err := tx.QueryRow(`SELECT count(*), count(*) FILTER (WHERE name = 'sleeve') FROM pragma_table_info(?)`, table).
			Scan(&columns, &sleeve); err != nil {
			return err
		}
		if columns == 0 || sleeve > 0 {
			continue
		}
		var rows int
		if err := tx.QueryRow(`SELECT count(*) FROM ` + table).Scan(&rows); err != nil {
			return err
		}
		if rows > 0 {
			return fmt.Errorf("%s has rows but no sleeve column; upgrade it by hand (docs/trading.md 8)", table)
		}
		if _, err := tx.Exec(`DROP TABLE ` + table); err != nil {
			return err
		}
	}
	return tx.Commit()
}
