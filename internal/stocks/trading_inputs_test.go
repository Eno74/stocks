package stocks

import (
	"context"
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
		if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
			VALUES ('stock', ?, ?, ?, 0, 0, ?, 0)`, row.symbol, row.date, row.open, row.close); err != nil {
			t.Fatal(err)
		}
	}
	prices, err := s.TradingPrices(ctx, []string{"9Z0001", "ZZZZ", "9Z0003"}, "2027-01-29")
	wantPrices := map[string]PriceHistory{
		"9Z0001": {"KR", "KRW", []PriceBar{{"2026-01-28", 100, 100}, {"2026-01-29", 102, 103}, {"2026-01-30", 104, 105},
			{"2027-01-29", 120, 120}}},
		"ZZZZ": {"US", "USD", []PriceBar{{"2026-01-29", 10, 11}}},
	}
	if err != nil || !reflect.DeepEqual(prices, wantPrices) {
		t.Fatalf("prices = %+v (%v)", prices, err)
	}
	for _, q := range []string{`('ZZZZ', '2026-02-10', 0.5)`, `('ZZZZ', '2027-02-10', 0.5)`, `('9Z0002', '2026-03-10', 300)`} {
		if _, err := s.db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}
	dividends, err := s.TradingDividends(ctx, []string{"ZZZZ"}, "2027-01-29")
	if err != nil || !reflect.DeepEqual(dividends, []Distribution{{"ZZZZ", "2026-02-10", 0.5}}) {
		t.Fatalf("dividends = %+v (%v)", dividends, err)
	}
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
	wantBars := map[string][]PriceBar{"KOSPI": {{"2026-12-17", 100, 101}, {"2026-12-18", 102, 103}}, "SPX": {{"2026-12-18", 500, 501}}}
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
