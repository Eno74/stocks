package main

import (
	"bytes"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
)

// -strategy picks the strategies' backtest; without it the grade backtest runs.
func TestStrategyBacktestFlag(t *testing.T) {
	for args, want := range map[string]bool{
		"-strategy all -from 2025-01-02":  true,
		"--strategy=dca":                  true,
		"-db x.db -market KR -json":       false,
		"-range -fan -earnings strategy=": false,
	} {
		if got := strategyBacktest(strings.Fields(args)); got != want {
			t.Errorf("%q: strategy backtest %v, want %v", args, got, want)
		}
	}
}

// The command reads a database without writing it, refuses to write its ledger over a file, and
// replays the configured mix into a new one. Every symbol and price is made up.
func TestRunStrategyBacktest(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "stocks.db")
	db, err := store.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for k, symbol := range []string{"9D0001", "9D0002", "9D0003", "9D0004"} {
		i := 0
		for d := time.Date(2023, 6, 1, 0, 0, 0, 0, shared.Seoul); d.Year() < 2026; d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
			i++
			p := 10_000 * float64(k+1) * (1 + 0.0004*float64(i*(2-k))) * (1 + 0.05*math.Sin(float64(i)/float64(10+k)))
			if _, err := tx.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
				VALUES (?, ?, ?, ?, ?, ?, ?, 1)`, symbol, d.Format(shared.DateLayout), p*0.998, p, p, p, p*1.0001); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ('9D0001', '2025-04-28', 60)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for name, value := range map[string]string{"STOCKS_TRADING_SLEEVES": "", "STOCKS_TRADING_DCA_SYMBOL": "9D0001",
		"STOCKS_TRADING_CASH_SYMBOL": "9D0002", "STOCKS_TRADING_MOMENTUM_SYMBOLS": "9D0003,9D0004", "STOCKS_TRADING_DRIFT_SYMBOLS": "",
		"STOCKS_TRADING_DCA_DAY": "", "STOCKS_TRADING_DCA_MONTHS": "", "STOCKS_TRADING_DCA_START": ""} {
		t.Setenv(name, value)
	}
	ledger := filepath.Join(dir, "backtest.db")
	args := []string{"-db", src, "-out", ledger, "-strategy", "all", "-from", "2024-12-21", "-to", "2025-12-19"}
	var out bytes.Buffer
	if err := runStrategyBacktest(args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	text := out.String()
	for _, want := range []string{"strategy backtest: all, 2024-12-23..2025-12-19", "benchmark: 9D0001", "\ndca ", "\ncash ",
		"\nmomentum ", "\ndrift ", "none on 9D0001,9D0002,9D0003,9D0004"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}

	out.Reset()
	if err := runStrategyBacktest(args, &out); err == nil || !strings.Contains(err.Error(), "new file") {
		t.Fatalf("a second run over the same ledger file: %v", err)
	}

	for path, want := range map[string]bool{ledger: true, src: false} {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM trade_intents WHERE state = 'filled'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if (n > 0) != want {
			t.Errorf("%s holds %d filled intents", filepath.Base(path), n)
		}
	}
}
