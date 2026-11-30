package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"stocks/internal/store"
)

// runImport is `server import`: it copies the stock data of a dashboard backup into a stocks
// database (store.Import) and prints what arrived. Install steps: docs/migration-plan.md 2.
func runImport(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(out)
	from := fs.String("from", "", "dashboard backup file (dashboard-YYYYMMDD.db), opened read-only")
	path := fs.String("db", "", "stocks database file to write; created when missing")
	accounts := fs.String("accounts", "", "comma-separated Google account emails to bring over (the import script passes the owner's)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *from == "" || *path == "" || *accounts == "" {
		return errors.New("-from, -db and -accounts are required")
	}
	var emails []string
	for _, e := range strings.Split(*accounts, ",") {
		if e = strings.TrimSpace(e); e != "" {
			emails = append(emails, e)
		}
	}

	db, err := store.Open(*path)
	if err != nil {
		return fmt.Errorf("open target: %w", err)
	}
	defer db.Close()
	report, err := store.Import(context.Background(), db, *from, emails)
	if err != nil {
		return err
	}
	writeImportReport(out, report)
	if report.Integrity != "ok" {
		return fmt.Errorf("integrity_check: %s", report.Integrity)
	}
	return nil
}

// writeImportReport prints user ids and counts only, never an email.
func writeImportReport(out io.Writer, r *store.ImportReport) {
	ids := make([]string, len(r.Accounts))
	for i, id := range r.Accounts {
		ids[i] = fmt.Sprint(id)
	}
	fmt.Fprintf(out, "accounts: %d (user ids %s)\n\n", len(r.Accounts), strings.Join(ids, ", "))
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "table\tsource\ttarget\tadded\tnewest\t")
	for _, t := range r.Tables {
		if t.Skipped != "" {
			fmt.Fprintf(tw, "%s\t-\t-\t-\tskipped (%s)\t\n", t.Name, t.Skipped)
			continue
		}
		newest := t.Newest
		if newest == "" {
			newest = "-"
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t\n", t.Name, t.Source, t.Target, t.Added, newest)
	}
	tw.Flush()
	fmt.Fprintln(out)
	fmt.Fprintln(out, "source: rows selected in the backup (per-account tables: the accounts above only)")
	fmt.Fprintln(out, "target: rows in the stocks database in the same scope; every selected source row is there unchanged")
	for _, t := range r.Tables {
		if t.Skipped != "" {
			fmt.Fprintln(out, "skipped: fetch caches the backup predates (the table or a column); the service fetches them again (docs/migration-plan.md 2.1)")
			break
		}
	}
	if len(r.IgnoredColumns) > 0 {
		fmt.Fprintf(out, "source columns not in the stocks schema, not copied: %s\n", strings.Join(r.IgnoredColumns, ", "))
	}
	fmt.Fprintln(out, "foreign_key_check: no rows")
	fmt.Fprintf(out, "integrity_check: %s\n", r.Integrity)
}
