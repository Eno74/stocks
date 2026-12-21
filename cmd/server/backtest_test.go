package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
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
	// The stored spread reaches back to 2025-03 only; the file adds the readings before it.
	if _, err := tx.Exec(`INSERT INTO market_series (series, fetched_at, observations) VALUES ('BAMLH0A0HYM2', 1, ?)`,
		`[{"date":"2025-03-24","value":3.1},{"date":"2025-12-15","value":3.3}]`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for name, value := range map[string]string{"STOCKS_TRADING_SLEEVES": "", "STOCKS_TRADING_DCA_SYMBOL": "9D0001",
		"STOCKS_TRADING_CASH_SYMBOL": "9D0002", "STOCKS_TRADING_MOMENTUM_SYMBOLS": "9D0003,9D0004", "STOCKS_TRADING_DRIFT_SYMBOLS": "",
		"STOCKS_TRADING_DCA_DAY": "", "STOCKS_TRADING_DCA_MONTHS": "", "STOCKS_TRADING_DCA_START": "", "STOCKS_TRADING_JUDGMENT_SYMBOLS": "",
		"STOCKS_TRADING_MOMENTUM_CREDIT_CUT": "", "STOCKS_TRADING_MOMENTUM_CREDIT_LEVEL": "", "STOCKS_TRADING_MOMENTUM_CREDIT_RISE": "",
		"STOCKS_TRADING_MOMENTUM_FILTER": "", "STOCKS_TRADING_MOMENTUM_MA_MONTHS": ""} {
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
	// The default mix has no judgment sleeve, and the credit rule is off.
	if strings.Contains(text, "judgment") || strings.Contains(text, "credit rule") {
		t.Errorf("a run of the default mix names the judgment sleeve or the credit rule:\n%s", text)
	}

	// With the credit rule on, a FRED download adds the readings older than the stored ones (a stored
	// day keeps its value); a month end without a fresh reading and one a month before it is not read.
	csvPath := filepath.Join(dir, "fred.csv")
	if err := os.WriteFile(csvPath, []byte("observation_date,BAMLH0A0HYM2\n2024-12-20,3.0\n2024-12-25,.\n2025-01-24,6.0\n"+
		"2025-03-24,9.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STOCKS_TRADING_MOMENTUM_CREDIT_CUT", "0.5")
	out.Reset()
	credit := []string{"-db", src, "-out", filepath.Join(dir, "credit.db"), "-strategy", "momentum", "-from", "2024-12-21",
		"-to", "2025-04-30", "-hy-spread", csvPath}
	if err := runStrategyBacktest(credit, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{"above 5% or rose 1 points in 30 days; readings 2024-12-20..2025-12-15",
		"month ends under stress: 1 2025-01-31\n", "month ends without a reading (no cut): 3 2024-11-29 2024-12-31 2025-02-28\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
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

// A KRX ETF's Toss candles carry Toss's adjustment for its distributions, its Yahoo bars before them do
// not, and the run books the stored distribution as cash: held across the first Toss date and the
// ex-date, the ETF loses only the distribution's withheld tax (and the buy's costs), and held from a
// Toss date across the ex-date it does not gain the distribution twice. Every price is made up.
func TestStrategyBacktestCountsADistributionOnce(t *testing.T) {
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
	// 9E0001 trades at 10,000 until 100 goes out on 2025-04-28, then at 9,900; Toss's bars start in
	// February, those before the ex-date at 10,000 × (1 − 100 ÷ 10,000).
	for d := time.Date(2025, 1, 2, 0, 0, 0, 0, shared.Seoul); d.Month() < 7; d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		date, price, adj := d.Format(shared.DateLayout), 10_000.0, 9_900.0
		if date >= "2025-04-28" {
			price = 9_900
		}
		if _, err := tx.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
			VALUES ('9E0001', ?, ?, ?, ?, ?, ?, 1)`, date, price, price, price, price, adj); err != nil {
			t.Fatal(err)
		}
		if date >= "2025-02-03" {
			if _, err := tx.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
				VALUES ('stock', '9E0001', ?, ?, ?, ?, ?, 1)`, date, adj, adj, adj, adj); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ('9E0001', '2025-04-28', 100)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	t.Setenv("STOCKS_TRADING_CASH_SYMBOL", "9E0001")
	for name, from := range map[string]string{"seam": "2025-01-02", "toss": "2025-03-03"} {
		var out bytes.Buffer
		args := []string{"-db", src, "-out", filepath.Join(dir, name+".db"), "-strategy", "cash", "-from", from, "-to", "2025-06-30",
			"-benchmark", "9E0001", "-json"}
		if err := runStrategyBacktest(args, &out); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out.String())
		}
		var res struct {
			Benchmark struct {
				Return, MaxDrawdown float64
			}
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out.String())
		}
		// The buy costs 0.1% and the commission, the distribution's withheld tax 0.154%.
		if b := res.Benchmark; b.Return > -0.002 || b.Return < -0.003 || b.MaxDrawdown > 0.003 {
			t.Errorf("%s: benchmark return %.5f, max drawdown %.5f", name, b.Return, b.MaxDrawdown)
		}
	}
}

// The judgment sleeve's backtest takes the stored watchlist for its candidates, grades them from the
// stored candles alone among the grade universe and reads their stored filings: the stock whose
// momentum is ahead of the universe is bought, the one behind it and the one without a company's
// filings are not, and a watchlist stock without stored bars is left out. Every price and filing is
// made up, also those under the universe's codes.
func TestRunJudgmentBacktest(t *testing.T) {
	t.Setenv("STOCKS_TRADING_JUDGMENT_UNIVERSE", "watchlist")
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
	if _, err := tx.Exec(`INSERT INTO users (id, google_sub, email, created_at) VALUES (1, 'sub-a', 'a@example.com', 0)`); err != nil {
		t.Fatal(err)
	}
	// candles stores a weekday candle of symbol whose price grows by slope a day.
	candles := func(symbol string, slope float64) {
		i := 0
		for d := time.Date(2022, 6, 1, 0, 0, 0, 0, shared.Seoul); d.Year() < 2026; d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
			i++
			p := 10_000 * math.Exp(slope*float64(i))
			if _, err := tx.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
				VALUES ('stock', ?, ?, ?, ?, ?, ?, 1)`, symbol, d.Format(shared.DateLayout), p, p, p, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	for k, symbol := range []string{"005930", "000660", "373220", "207940", "005380", "000270", "068270", "005490", "035420", "035720"} {
		candles(symbol, 0.0001*float64(k-5))
	}
	fetched := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC).Unix()
	for k, c := range []struct {
		symbol string
		slope  float64
		items  string
	}{
		{"9J0001", 0.001, `[{"id":"1","date":"2025-03-14","kind":"periodic","title":"사업보고서 (2024.12)","source":"dart"}]`},
		{"9J0002", -0.001, `[{"id":"2","date":"2025-03-14","kind":"periodic","title":"사업보고서 (2024.12)","source":"dart"}]`},
		{"9J0003", 0.002, `[]`},
	} {
		if _, err := tx.Exec(`INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (1, ?, ?)`, k, c.symbol); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO stock_disclosure_fetches (symbol, fetched_at, filer, items) VALUES (?, ?, 1, ?)`,
			c.symbol, fetched, c.items); err != nil {
			t.Fatal(err)
		}
		candles(c.symbol, c.slope)
	}
	if _, err := tx.Exec(`INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (1, 3, '9J0004')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for _, name := range []string{"STOCKS_TRADING_JUDGMENT_SYMBOLS", "STOCKS_TRADING_JUDGMENT_MAX", "STOCKS_TRADING_JUDGMENT_MIN_GRADE",
		"STOCKS_TRADING_JUDGMENT_VETO_DAYS", "STOCKS_TRADING_JUDGMENT_EARNINGS_BEFORE", "STOCKS_TRADING_JUDGMENT_EARNINGS_AFTER"} {
		t.Setenv(name, "")
	}
	ledger := filepath.Join(dir, "backtest.db")
	var out bytes.Buffer
	args := []string{"-db", src, "-out", ledger, "-strategy", "judgment", "-from", "2024-12-21", "-to", "2025-12-19", "-benchmark", "-"}
	if err := runStrategyBacktest(args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	text := out.String()
	for _, want := range []string{"warning: 1 candidates of the judgment sleeve have no stored daily bars up to 2025-12-19 and are left out",
		"strategy backtest: judgment, 2024-12-23..2025-12-19", "\njudgment ", "judgment: ranked by the price-only grade", "survivorship bias"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	db, err = store.Open(ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT symbol, count(*) FROM trade_intents WHERE state = 'filled' GROUP BY symbol`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	filled := map[string]int{}
	for rows.Next() {
		var symbol string
		var n int
		if err := rows.Scan(&symbol, &n); err != nil {
			t.Fatal(err)
		}
		filled[symbol] = n
	}
	if len(filled) != 1 || filled["9J0001"] != 1 {
		t.Fatalf("filled intents by symbol = %v, want one buy of 9J0001:\n%s", filled, text)
	}
}
