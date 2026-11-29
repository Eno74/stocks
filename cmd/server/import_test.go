package main

import (
	"path/filepath"
	"strings"
	"testing"

	"stocks/internal/store"
)

func TestImportCommandPrintsCountsWithoutAddresses(t *testing.T) {
	dir := t.TempDir()
	// The stock tables are defined alike in both services, so a stocks database stands in for the dashboard's.
	src, err := store.Open(filepath.Join(dir, "dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "dashboard-20261128.db")
	for _, q := range []string{
		`INSERT INTO users (id, google_sub, email, created_at) VALUES (4, 'sub-owner', 'a@example.com', 0)`,
		`INSERT INTO stock_watchlist VALUES (4, 0, 'A000001')`,
		`VACUUM INTO '` + backup + `'`,
	} {
		if _, err := src.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()

	var out strings.Builder
	if err := runImport([]string{"-from", backup, "-db", filepath.Join(dir, "stocks.db"), "-accounts", "a@example.com"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"accounts: 1 (user ids 4)", "stock_watchlist", "integrity_check: ok"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "@") {
		t.Fatalf("output names an address:\n%s", got)
	}

	if err := runImport([]string{"-from", backup}, &out); err == nil {
		t.Fatal("ran without -db and -accounts")
	}
}
