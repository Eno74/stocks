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
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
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
