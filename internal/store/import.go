package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// importTable is one stock table the dashboard import copies.
type importTable struct {
	name string
	// perAccount tables are limited to the chosen accounts' rows.
	perAccount bool
	// replace deletes the chosen accounts' rows before copying instead of merging by primary key:
	// a watchlist is saved whole, so a merge could break its (user_id, symbol) uniqueness.
	replace bool
	// newest is the SQL expression of a row's day, for the summary; empty prints nothing.
	newest string
	// optional tables hold only the last fetch of an upstream that the service asks again on its
	// own (docs/migration-plan.md 2.1): a source without the table, or without one of its columns
	// (a backup older than the table's dashboard release), skips it instead of stopping the import.
	optional bool
}

// importTables are the stock tables of the dashboard database, in foreign-key order. Nothing else
// in the source is read: not its sessions, Google tokens or other features, and not the retired
// stock_accounts, stock_trades, stock_rules and stock_broker_links (docs/migration-plan.md 2.1).
var importTables = []importTable{
	{name: "stock_watchlist", perAccount: true, replace: true},
	{name: "stock_grades", perAccount: true, newest: "date"},
	{name: "stock_grade_builds", perAccount: true},
	{name: "stock_grade_archive", perAccount: true, newest: "date"},
	{name: "stock_daily_candles", newest: "date"},
	{name: "stock_event_fetches", newest: "date(fetched_at, 'unixepoch')", optional: true},
	{name: "stock_disclosure_fetches", newest: "date(fetched_at, 'unixepoch')", optional: true},
	{name: "market_series", newest: "date(fetched_at, 'unixepoch')", optional: true},
	{name: "market_sentiment", newest: "date"},
	{name: "stock_consensus", newest: "date"},
	{name: "stock_consensus_brokers", newest: "date"},
	{name: "stock_consensus_changes", newest: "date"},
	{name: "stock_fundamentals", newest: "date"},
	{name: "stock_flows", newest: "date"},
	{name: "stock_short_volume", newest: "date"},
	{name: "stock_news", newest: "substr(at, 1, 10)"},
}

// ImportTableReport is one table of an import.
type ImportTableReport struct {
	Name   string
	Source int64  // rows selected in the source
	Target int64  // rows in the target in the same scope (the chosen accounts, or the whole table)
	Added  int64  // net change of the target's rows in that scope (0 when run again on the same source)
	Newest string // newest day in the target in that scope, "" when the table has no day column
	// Skipped is why an optional table was not copied ("not in source", "column x not in source");
	// "" when it was. A skipped table's counts are zero and its target rows are left as they were.
	Skipped string
}

// ImportReport is what an import did and the checks it ran on the result.
type ImportReport struct {
	Accounts []int64 // user ids of the chosen accounts, in the order given
	Tables   []ImportTableReport
	// IgnoredColumns are source columns the target schema does not have, as table.column.
	IgnoredColumns []string
	Integrity      string // first row of PRAGMA integrity_check, "ok" when sound
}

// Import copies the stock data of a dashboard database file into db (a database opened with Open).
//
// The source is opened read-only and immutable, so SQLite writes nothing next to it; a file with a
// -wal beside it is refused, because that is a live database, not a daily backup. users rows of the
// chosen accounts (matched by email, case-insensitively) keep their id and google_sub, so per-account
// rows still point at them and the owner's account (found by STOCKS_OWNER_EMAIL) continues them.
// Per-account tables bring only those accounts' rows, market tables every row.
//
// It is safe to run again: rows are merged by primary key (source values win, rows only the target
// has stay), and each chosen account's watchlist is replaced by the source's. Everything happens in
// one transaction that is rolled back unless every selected source row ends up in the target
// unchanged; an account whose id or google_sub is held by a different row of the target stops it.
func Import(ctx context.Context, db *sql.DB, from string, emails []string) (*ImportReport, error) {
	if len(emails) == 0 {
		return nil, errors.New("no accounts given")
	}
	abs, err := filepath.Abs(from)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", from)
	}
	if _, err := os.Stat(abs + "-wal"); err == nil {
		return nil, fmt.Errorf("%s has a -wal file beside it: pass a daily backup, not a live database", from)
	}
	var target string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&target); err != nil {
		return nil, err
	}
	if t, err := os.Stat(target); err == nil && os.SameFile(t, info) {
		return nil, errors.New("source and target are the same file")
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	src := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS src`, src.String()); err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), `DETACH DATABASE src`) //nolint:errcheck

	report, err := importInto(ctx, conn, emails)
	if err != nil {
		return nil, err
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA main.integrity_check`).Scan(&report.Integrity); err != nil {
		return nil, err
	}
	return report, nil
}

func importInto(ctx context.Context, conn *sql.Conn, emails []string) (*ImportReport, error) {
	missing := map[string]bool{}
	for _, t := range append([]importTable{{name: "users"}}, importTables...) {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM src.sqlite_schema WHERE type = 'table' AND name = ?`, t.name).Scan(&n); err != nil {
			return nil, fmt.Errorf("read source: %w", err)
		}
		if n == 0 && !t.optional {
			return nil, fmt.Errorf("the source has no %s table: not a dashboard database", t.name)
		}
		missing[t.name] = n == 0
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	report := &ImportReport{}
	users, err := importUsers(ctx, tx, emails)
	if err != nil {
		return nil, err
	}
	report.Accounts = users.ids
	report.Tables = append(report.Tables, users.ImportTableReport)

	inList := "(" + strings.TrimSuffix(strings.Repeat("?,", len(users.ids)), ",") + ")"
	idArgs := make([]any, len(users.ids))
	for i, id := range users.ids {
		idArgs[i] = id
	}
	for _, t := range importTables {
		if missing[t.name] {
			report.Tables = append(report.Tables, ImportTableReport{Name: t.name, Skipped: "not in source"})
			continue
		}
		r, ignored, err := importOne(ctx, tx, t, inList, idArgs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.name, err)
		}
		report.Tables = append(report.Tables, r)
		report.IgnoredColumns = append(report.IgnoredColumns, ignored...)
	}

	// Only the target's rows are checked; the source is read as it is.
	for _, t := range importTables {
		var broken int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check(?, 'main')`, t.name).Scan(&broken); err != nil {
			return nil, err
		}
		if broken > 0 {
			return nil, fmt.Errorf("foreign_key_check: %d rows of %s point at missing rows", broken, t.name)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return report, nil
}

type importedUsers struct {
	ImportTableReport
	ids []int64
}

// importUsers copies the users rows of the chosen accounts, keeping their id and google_sub.
func importUsers(ctx context.Context, tx *sql.Tx, emails []string) (*importedUsers, error) {
	out := &importedUsers{ImportTableReport: ImportTableReport{Name: "users"}}
	seen := map[int64]bool{}
	for i, email := range emails {
		// Errors name the position in -accounts, never the address.
		rows, err := tx.QueryContext(ctx, `SELECT id, google_sub, email, created_at FROM src.users WHERE lower(trim(email)) = lower(trim(?))`, email)
		if err != nil {
			return nil, err
		}
		var found []struct {
			id, created int64
			sub, email  string
		}
		for rows.Next() {
			var u struct {
				id, created int64
				sub, email  string
			}
			if err := rows.Scan(&u.id, &u.sub, &u.email, &u.created); err != nil {
				rows.Close()
				return nil, err
			}
			found = append(found, u)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		switch {
		case len(found) == 0:
			return nil, fmt.Errorf("account %d of -accounts is not in the source", i+1)
		case len(found) > 1:
			return nil, fmt.Errorf("account %d of -accounts matches %d source accounts", i+1, len(found))
		case seen[found[0].id]:
			return nil, fmt.Errorf("account %d of -accounts is given twice", i+1)
		}
		u := found[0]
		seen[u.id] = true

		var sub string
		err = tx.QueryRowContext(ctx, `SELECT google_sub FROM main.users WHERE id = ?`, u.id).Scan(&sub)
		switch {
		case err == nil && sub != u.sub:
			return nil, fmt.Errorf("account %d of -accounts: the target's user %d is a different Google account", i+1, u.id)
		case err == nil:
			if _, err := tx.ExecContext(ctx, `UPDATE main.users SET email = ? WHERE id = ?`, u.email, u.id); err != nil {
				return nil, err
			}
		case errors.Is(err, sql.ErrNoRows):
			var other int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM main.users WHERE google_sub = ?`, u.sub).Scan(&other)
			if err == nil {
				return nil, fmt.Errorf("account %d of -accounts is user %d in the target, %d in the source", i+1, other, u.id)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO main.users (id, google_sub, email, created_at) VALUES (?, ?, ?, ?)`, u.id, u.sub, u.email, u.created); err != nil {
				return nil, err
			}
			out.Added++
		default:
			return nil, err
		}
		out.ids = append(out.ids, u.id)
	}
	out.Source = int64(len(out.ids))
	out.Target = int64(len(out.ids))
	return out, nil
}

// importOne copies one table and checks that every selected source row is in the target.
func importOne(ctx context.Context, tx *sql.Tx, t importTable, inList string, ids []any) (ImportTableReport, []string, error) {
	r := ImportTableReport{Name: t.name}
	cols, keys, err := columnsOf(ctx, tx, "main", t.name)
	if err != nil {
		return r, nil, err
	}
	srcCols, _, err := columnsOf(ctx, tx, "src", t.name)
	if err != nil {
		return r, nil, err
	}
	have := map[string]bool{}
	for _, c := range srcCols {
		have[c] = true
	}
	copied := cols[:0:0]
	for _, c := range cols {
		if !have[c] {
			// A column added after the dashboard has nothing to copy: it stays NULL.
			if addedColumn(t.name, c) {
				continue
			}
			if t.optional {
				return ImportTableReport{Name: t.name, Skipped: "column " + c + " not in source"}, nil, nil
			}
			return r, nil, fmt.Errorf("the source has no column %s", c)
		}
		delete(have, c)
		copied = append(copied, c)
	}
	cols = copied
	var ignored []string
	for _, c := range srcCols {
		if have[c] {
			ignored = append(ignored, t.name+"."+c)
		}
	}

	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quote(c)
	}
	list := strings.Join(quoted, ", ")
	table := quote(t.name)
	where, args := "", []any(nil)
	if t.perAccount {
		where, args = " WHERE user_id IN "+inList, ids
	}
	count := func(q string) (int64, error) {
		var n int64
		err := tx.QueryRowContext(ctx, q, args...).Scan(&n)
		return n, err
	}

	if r.Source, err = count(`SELECT count(*) FROM src.` + table + where); err != nil {
		return r, nil, err
	}
	before, err := count(`SELECT count(*) FROM main.` + table + where)
	if err != nil {
		return r, nil, err
	}
	if t.replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+table+where, args...); err != nil {
			return r, nil, err
		}
	}
	// "WHERE true" keeps the upsert's ON CONFLICT from being parsed as a join constraint.
	insert := `INSERT INTO main.` + table + ` (` + list + `) SELECT ` + list + ` FROM src.` + table + where
	if where == "" {
		insert += " WHERE true"
	}
	if !t.replace {
		var sets []string
		isKey := map[string]bool{}
		for _, k := range keys {
			isKey[k] = true
		}
		for _, c := range cols {
			if !isKey[c] {
				sets = append(sets, quote(c)+" = excluded."+quote(c))
			}
		}
		keyList := make([]string, len(keys))
		for i, k := range keys {
			keyList[i] = quote(k)
		}
		insert += ` ON CONFLICT (` + strings.Join(keyList, ", ") + `) DO `
		if len(sets) == 0 {
			insert += "NOTHING"
		} else {
			insert += "UPDATE SET " + strings.Join(sets, ", ")
		}
	}
	if _, err := tx.ExecContext(ctx, insert, args...); err != nil {
		return r, nil, err
	}

	if r.Target, err = count(`SELECT count(*) FROM main.` + table + where); err != nil {
		return r, nil, err
	}
	r.Added = r.Target - before
	// A selected source row missing from the target, or stored with other values, fails the import.
	missingArgs := append(append([]any(nil), args...), args...)
	var missing int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT `+list+` FROM src.`+table+where+
		` EXCEPT SELECT `+list+` FROM main.`+table+where+`)`, missingArgs...).Scan(&missing); err != nil {
		return r, nil, err
	}
	if missing > 0 {
		return r, nil, fmt.Errorf("%d source rows did not arrive unchanged", missing)
	}
	if t.newest != "" {
		var newest sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT max(`+t.newest+`) FROM main.`+table+where, args...).Scan(&newest); err != nil {
			return r, nil, err
		}
		r.Newest = newest.String
	}
	return r, ignored, nil
}

// addedColumn reports whether column is one of addedColumns of table.
func addedColumn(table, column string) bool {
	for _, c := range addedColumns {
		if c.table == table && c.column == column {
			return true
		}
	}
	return false
}

// columnsOf lists a table's columns in schema order and its primary key columns in key order.
func columnsOf(ctx context.Context, tx *sql.Tx, schema, table string) (cols, keys []string, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT name, pk FROM pragma_table_info(?, ?) ORDER BY cid`, table, schema)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byPK := map[int]string{}
	for rows.Next() {
		var name string
		var pk int
		if err := rows.Scan(&name, &pk); err != nil {
			return nil, nil, err
		}
		cols = append(cols, name)
		if pk > 0 {
			byPK[pk] = name
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for i := 1; i <= len(byPK); i++ {
		keys = append(keys, byPK[i])
	}
	if len(cols) == 0 {
		return nil, nil, fmt.Errorf("no %s.%s table", schema, table)
	}
	return cols, keys, nil
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
