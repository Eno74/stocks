package stocks

import (
	"context"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// The symbols the strategies read join the daily collections of their market, and the readers answer
// the stored total-return closes and the reported Alpha Vantage quarters with the estimates stored
// before each release. Every value is made up.
func TestTradingInputs(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	s.CollectAlso([]string{"9Z0001", "ZZZZ"})
	s.CollectAlso([]string{"9Z0001"})
	for market, want := range map[string]string{"KR": "9Z0001", "US": "ZZZZ"} {
		candles, err := s.candleSymbols(ctx, market)
		if err != nil || !reflect.DeepEqual(candles, []string{want}) {
			t.Fatalf("%s candle symbols = %v (%v)", market, candles, err)
		}
		history, err := s.historySymbols(ctx, market)
		if err != nil || !slices.Equal(history, []string{want}) {
			t.Fatalf("%s history symbols = %v (%v)", market, history, err)
		}
	}

	for _, row := range []struct {
		symbol, date string
		close, adj   float64
	}{
		{"9Z0001", "2026-01-28", 100, 90}, {"9Z0001", "2026-01-29", 101, 91}, {"9Z0001", "2027-01-29", 120, 118},
		{"9Z0002", "2026-01-29", 50, 50},
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1)`, row.symbol, row.date, row.close, row.close, row.close, row.close, row.adj); err != nil {
			t.Fatal(err)
		}
	}
	closes, err := s.TotalReturnCloses(ctx, []string{"9Z0001", "9Z0003"}, "2026-01-29")
	want := map[string][]DailyClose{"9Z0001": {{"2026-01-29", 91}, {"2027-01-29", 118}}}
	if err != nil || !reflect.DeepEqual(closes, want) {
		t.Fatalf("closes = %v (%v)", closes, err)
	}

	for _, q := range []string{
		`('ZZZZ', 'alphavantage', '2026-12-31', '2027-01-26', 'post', 1.0, 1.1, 0)`,
		`('ZZZZ', 'alphavantage', '2026-09-30', '2026-10-27', NULL, 0.9, 0.8, 0)`,
		`('ZZZZ', 'alphavantage', '2026-06-30', '2026-07-28', 'pre', NULL, 0.8, 0)`,
		`('ZZZZ', 'edgar', '2026-12-31', '2027-02-10', NULL, NULL, 1.0, 0)`,
		`('YYYY', 'alphavantage', '2026-12-31', '2027-01-21', 'pre', 2.0, 1.9, 0)`,
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_quarterly_eps (symbol, source, period_end, date, timing, estimate, eps, derived) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}
	ny := func(s string) time.Time {
		at, err := time.ParseInLocation(time.DateTime, s, shared.NewYork)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, r := range []struct {
		symbol, periodEnd, source, fetched, release string
		eps                                         float64
	}{
		// The fourth quarter: the newest row before the release day, of one fetch time the four-decimal one.
		{"ZZZZ", "2026-12-31", "calendar", "2027-01-24 16:30:00", "2027-01-26", 1.02},
		{"ZZZZ", "2026-12-31", "calendar", "2027-01-25 16:30:00", "2027-01-26", 1.03},
		{"ZZZZ", "2026-12-31", "estimates", "2027-01-25 16:30:00", "2027-01-26", 1.0312},
		// Fetched on the release day (written here directly; the collector keeps a day ahead): not used.
		{"ZZZZ", "2026-12-31", "calendar", "2027-01-26 06:00:00", "2027-01-27", 1.5},
		// Another quarter's row is not this quarter's estimate.
		{"ZZZZ", "2027-03-31", "estimates", "2027-01-25 16:30:00", "2027-04-28", 1.2},
		// The third quarter: the calendar announced the 26th, so a row fetched that day is after its release
		// day though Alpha Vantage reports the 27th; the one before stands.
		{"ZZZZ", "2026-09-30", "calendar", "2026-10-25 16:30:00", "2026-10-27", 0.85},
		{"ZZZZ", "2026-09-30", "calendar", "2026-10-26 16:30:00", "2026-10-26", 0.95},
		{"ZZZZ", "2026-09-30", "calendar", "2026-10-20 16:30:00", "2026-10-27", 0.8},
		{"YYYY", "2026-12-31", "calendar", "2027-01-20 16:30:00", "2027-01-21", 2.0}, // not asked
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_release_estimates (symbol, period_end, source, fetched_at, release_date, eps)
			VALUES (?, ?, ?, ?, ?, ?)`, r.symbol, r.periodEnd, r.source, ny(r.fetched).Unix(), r.release, r.eps); err != nil {
			t.Fatal(err)
		}
	}
	reports, err := s.EarningsReports(ctx, []string{"ZZZZ"})
	// The second quarter has neither an Alpha Vantage nor a stored estimate: no estimate, still a report.
	wantReports := []EarningsReport{
		{Symbol: "ZZZZ", Date: "2026-07-28", Timing: "pre", EPS: 0.8},
		{Symbol: "ZZZZ", Date: "2026-10-27", Estimate: 0.85, EstimateAt: ny("2026-10-25 16:30:00"), EPS: 0.8},
		{Symbol: "ZZZZ", Date: "2027-01-26", Timing: "post", Estimate: 1.0312, EstimateAt: ny("2027-01-25 16:30:00"), EPS: 1.1},
	}
	if err != nil || len(reports) != len(wantReports) {
		t.Fatalf("reports = %+v (%v)", reports, err)
	}
	for i, r := range reports {
		w := wantReports[i]
		if r.Symbol != w.Symbol || r.Date != w.Date || r.Timing != w.Timing || r.Estimate != w.Estimate || !r.EstimateAt.Equal(w.EstimateAt) ||
			r.EPS != w.EPS {
			t.Fatalf("report %d = %+v, want %+v", i, r, w)
		}
	}

	// A backtest's bars: Toss's where it has the date, Yahoo's split-adjusted ones before, none after to.
	for _, row := range []struct {
		symbol, date string
		open, close  float64
	}{
		{"9Z0001", "2026-01-29", 102, 103}, {"9Z0001", "2026-01-30", 104, 105}, {"9Z0001", "2027-02-01", 130, 131},
		{"ZZZZ", "2026-01-29", 10, 11},
	} {
		// The day's low goes with the bar: a backtest's stop reads it.
		if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
			VALUES ('stock', ?, ?, ?, 0, ?, ?, 0)`, row.symbol, row.date, row.open, row.open-1, row.close); err != nil {
			t.Fatal(err)
		}
	}
	prices, err := s.TradingPrices(ctx, []string{"9Z0001", "ZZZZ", "9Z0003"}, "2027-01-29")
	wantPrices := map[string]PriceHistory{
		"9Z0001": {"KR", "KRW", []PriceBar{{"2026-01-28", 100, 100, 1, 100}, {"2026-01-29", 102, 103, 0, 101}, {"2026-01-30", 104, 105, 0, 103},
			{"2027-01-29", 120, 120, 1, 120}}},
		"ZZZZ": {"US", "USD", []PriceBar{{"2026-01-29", 10, 11, 0, 9}}},
	}
	if err != nil || !reflect.DeepEqual(prices, wantPrices) {
		t.Fatalf("prices = %+v (%v)", prices, err)
	}
	for _, q := range []string{`('ZZZZ', '2026-02-10', 0.5)`, `('ZZZZ', '2027-02-10', 0.5)`, `('9Z0002', '2026-03-10', 300)`} {
		if _, err := s.db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}
	dividends, err := s.TradingDividends(ctx, []string{"ZZZZ"}, "", "2027-01-29")
	if err != nil || !reflect.DeepEqual(dividends, []Distribution{{"ZZZZ", "2026-02-10", 0.5}}) {
		t.Fatalf("dividends = %+v (%v)", dividends, err)
	}
	dividends, err = s.TradingDividends(ctx, []string{"ZZZZ", "9Z0002"}, "2026-03-10", "")
	if err != nil || !reflect.DeepEqual(dividends, []Distribution{{"9Z0002", "2026-03-10", 300}, {"ZZZZ", "2027-02-10", 0.5}}) {
		t.Fatalf("dividends since a date = %+v (%v)", dividends, err)
	}
}

// Toss adjusts a KRX ETF's daily candles for its distributions (every bar before an ex-date times 1 −
// amount ÷ the close before it, rounded to the won) and a stock's for splits only. A backtest books the
// stored distributions as cash, so its bars come back adjusted for splits only either way: an ETF's
// meet Yahoo's split-adjusted ones on the first Toss date and on the dates Toss misses, fall by the
// distribution on its ex-date and not before it, and still drop the factor of a distribution after to,
// which Toss has adjusted the bars up to to for, but not of one after Toss's newest bar. Every value is
// made up.
func TestTradingPricesSplitAdjusted(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	type bar struct {
		date        string
		open, close float64
	}
	insert := func(table, symbol string, bars []bar) {
		t.Helper()
		for _, b := range bars {
			q := `INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume) VALUES (?, ?, ?, 0, 0, ?, 0, 0)`
			if table == "toss" {
				q = `INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume) VALUES ('stock', ?, ?, ?, 0, 0, ?, 0)`
			}
			if _, err := s.db.Exec(q, symbol, b.date, b.open, b.close); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The ETF's prices as traded; 100 goes out on 03-06, 50 on 03-10 (after to) and 10 on 03-11 (after
	// Toss's newest bar). Toss's bars before 03-10 carry 1 − 50 ÷ 9950, those before 03-06 also 1 − 100 ÷
	// 10000, and Toss has no bar of 03-04.
	etf := []bar{{"2026-03-02", 9950, 10000}, {"2026-03-03", 10000, 10000}, {"2026-03-04", 10050, 10100},
		{"2026-03-05", 10100, 10000}, {"2026-03-06", 9900, 9900}, {"2026-03-09", 9900, 9950}, {"2026-03-10", 9900, 9900},
		{"2026-03-11", 9890, 9890}}
	insert("yahoo", "9E0001", etf)
	insert("toss", "9E0001", []bar{{"2026-03-03", 9850, 9850}, {"2026-03-05", 9949, 9850}, {"2026-03-06", 9850, 9850},
		{"2026-03-09", 9850, 9900}, {"2026-03-10", 9900, 9900}})
	// The stock's Toss bars are its prices; Yahoo's close of 03-05 is off by a little.
	stock := []bar{{"2026-03-03", 20000, 20100}, {"2026-03-05", 20100, 20000}, {"2026-03-06", 19500, 19400}, {"2026-03-09", 19400, 19500}}
	insert("toss", "9Z0005", stock)
	insert("yahoo", "9Z0005", []bar{{"2026-03-02", 20000, 20000}, {"2026-03-03", 20000, 20100}, {"2026-03-05", 20100, 20100},
		{"2026-03-06", 19500, 19400}, {"2026-03-09", 19400, 19500}})
	for _, q := range []string{`('9E0001', '2026-03-06', 100)`, `('9E0001', '2026-03-10', 50)`, `('9E0001', '2026-03-11', 10)`,
		`('9Z0005', '2026-03-06', 600)`} {
		if _, err := s.db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}

	prices, err := s.TradingPrices(ctx, []string{"9E0001", "9Z0005"}, "2026-03-09")
	if err != nil {
		t.Fatal(err)
	}
	check := func(symbol string, want []bar, tolerance float64) {
		t.Helper()
		got := prices[symbol].Bars
		if len(got) != len(want) {
			t.Fatalf("%s bars = %+v, want %+v", symbol, got, want)
		}
		for i, w := range want {
			if g := got[i]; g.Date != w.date || math.Abs(g.Open-w.open) > tolerance || math.Abs(g.Close-w.close) > tolerance {
				t.Errorf("%s bar %d = %+v, want %+v", symbol, i, g, w)
			}
		}
	}
	check("9E0001", etf[:6], 1)
	check("9Z0005", append([]bar{{"2026-03-02", 20000, 20000}}, stock...), 0)
}

// The engine's data checks read the newest stored bar of each source, and a backtest every stored index.
func TestTradingCollectedAndIndexBars(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	for _, q := range []string{
		`('stock', '9Z0001', '2026-12-17', 1, 0, 0, 2, 0)`, `('stock', '9Z0001', '2026-12-18', 1, 0, 0, 2, 0)`,
		`('stock', '9Z0002', '2026-12-16', 1, 0, 0, 2, 0)`, `('index', 'KOSPI', '2026-12-17', 100, 0, 0, 101, 0)`,
		`('index', 'KOSPI', '2026-12-18', 102, 0, 0, 103, 0)`, `('index', 'SPX', '2026-12-18', 500, 0, 0, 501, 0)`,
		`('index', 'SPX', '2026-12-21', 510, 0, 0, 511, 0)`,
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
		VALUES ('9Z0001', '2026-12-17', 1, 1, 1, 1, 1, 1), ('9Z0003', '2026-12-18', 1, 1, 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	got, err := s.CollectedThrough(ctx, []string{"9Z0001", "9Z0002", "9Z0003", "9Z0004"})
	want := map[string]CollectedDates{"9Z0001": {"2026-12-18", "2026-12-17"}, "9Z0002": {"2026-12-16", ""}, "9Z0003": {"", "2026-12-18"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("collected = %+v (%v)", got, err)
	}
	bars, err := s.TradingIndexBars(ctx, "2026-12-18")
	wantBars := map[string][]PriceBar{"KOSPI": {{"2026-12-17", 100, 101, 0, 0}, {"2026-12-18", 102, 103, 0, 0}},
		"SPX": {{"2026-12-18", 500, 501, 0, 0}}}
	if err != nil || !reflect.DeepEqual(bars, wantBars) {
		t.Fatalf("index bars = %+v (%v)", bars, err)
	}
}

// SymbolStatus reads the designations of KIS's current price quotation, one call per symbol.
func TestSymbolStatus(t *testing.T) {
	s, _, _, kis := stocksTestServer(t, false, true)
	if !s.HasKIS() {
		t.Fatal("no KIS")
	}
	got, err := s.SymbolStatus(context.Background(), []string{"005930", "000660", "035720"})
	want := map[string]KRXState{
		"005930": {Warning: "00"},
		"000660": {Managed: true, Overheated: true, Warning: "02"},
		"035720": {},
	}
	if err != nil || !reflect.DeepEqual(got, want) || kis.callCount(kisapi.DomesticPricePath) != 3 {
		t.Fatalf("status = %+v (%v), %d calls", got, err, kis.callCount(kisapi.DomesticPricePath))
	}
	none, _, _, _ := stocksTestServer(t, false, false)
	if _, err := none.SymbolStatus(context.Background(), []string{"005930"}); none.HasKIS() || err == nil {
		t.Fatalf("without KIS: %v", err)
	}
}
