package stocks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// TestWatchlistFiguresRoute: rows follow the watchlist, the market cap is the newest snapshot's price ×
// shares, the closes start one month before the newest close, and a symbol without stored data has a
// null cap and no closes.
func TestWatchlistFiguresRoute(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","005930"]`), http.StatusNoContent)

	for _, snap := range []FundamentalsSnapshot{
		{Date: "2026-11-20", Currency: "KRW", Price: new(60000.0), Shares: new(1000.0), QuoteSource: "kis", Missing: map[string]string{}},
		{Date: "2026-11-27", Currency: "KRW", Price: new(70000.0), Shares: new(1000.0), QuoteSource: "kis", Missing: map[string]string{}},
	} {
		if err := storeFundamentals(t.Context(), s.db, "005930", &snap); err != nil {
			t.Fatal(err)
		}
	}
	dates := tradingDays(t, "2026-10-01", "2026-11-27")
	candles := make([]gradeCandle, len(dates))
	for i, c := range risingCloses(dates) {
		candles[i] = gradeCandle{date: c.date, high: c.close, close: c.close}
	}
	insertCandles(t, s, "005930", candles)

	var got WatchlistFigures
	if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/watchlist/figures", "", http.StatusOK)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Configured || len(got.Items) != 2 || got.Items[0].Symbol != "AAPL" || got.Items[1].Symbol != "005930" {
		t.Fatalf("figures = %+v", got)
	}
	us, kr := got.Items[0], got.Items[1]
	if us.Currency != "USD" || us.MarketCap != nil || us.CapDate != nil || us.Closes == nil || len(us.Closes) != 0 {
		t.Errorf("AAPL = %+v", us)
	}
	if kr.Currency != "KRW" || kr.MarketCap == nil || *kr.MarketCap != 7e7 || kr.CapDate == nil || *kr.CapDate != "2026-11-27" {
		t.Errorf("005930 cap = %v %v", kr.MarketCap, kr.CapDate)
	}
	if len(kr.Closes) == 0 || kr.Closes[0].Date != "2026-10-27" || kr.Closes[len(kr.Closes)-1].Date != "2026-11-27" {
		t.Errorf("005930 closes = %+v", kr.Closes)
	}
}

// TestRecentFilingsRoute: the last week's filings and broker report changes of the watchlist, newest
// first, a symbol's changes of one date as one item; projected releases, older items, consensus-wide and
// EPS changes stay out, and domestic filings need the DART key.
func TestRecentFilingsRoute(t *testing.T) {
	t.Setenv("DART_API_KEY", "test-key") // made up; nothing is fetched
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC) // 09:00 in Seoul
	s.disclosures.now = func() time.Time { return now }
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","AAPL"]`), http.StatusNoContent)

	at := "2026-12-19T21:05:00Z"
	for symbol, items := range map[string][]StockDisclosure{
		"005930": {
			{ID: "new", Date: "2026-12-18", Kind: disclosurePeriodic, Title: "분기보고서", Source: "dart"},
			{ID: "eighth", Date: "2026-12-14", Kind: disclosureCurrent, Title: "여드레째 공시", Source: "dart"},
			{ID: "old", Date: "2026-12-01", Kind: disclosureCurrent, Title: "지난 공시", Source: "dart"},
			{ID: "dart:2027-01-15", Date: "2027-01-15", Kind: disclosureEarnings, Title: "실적 발표 예상", Source: "dart", Estimated: true},
		},
		"AAPL": {{ID: "0001", Date: "2026-12-19", At: &at, Kind: disclosureCurrent, Title: "8-K", Form: "8-K", Source: "edgar"}},
	} {
		if err := s.disclosures.save(t.Context(), symbol, true, items, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO stock_consensus (symbol, date, source) VALUES ('005930', '2026-12-01', 'kis'), ('005930', '2026-12-20', 'kis')`,
		`INSERT INTO stock_consensus_changes (symbol, date, broker, field, direction, from_value, to_value) VALUES
			('005930', '2026-12-20', '', 'target', 'up', 100, 105),
			('005930', '2026-12-20', '두레투자', 'target', 'up', 100, 110),
			('005930', '2026-12-20', '새벽증권', 'target', 'up', 95, 105),
			('005930', '2026-12-20', '두레투자', 'eps', 'up', 10, 11),
			('005930', '2026-12-01', '두레투자', 'target', 'down', 120, 100)`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	read := func() RecentFilings {
		t.Helper()
		var got RecentFilings
		if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/recent-filings", "", http.StatusOK)), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read()
	if !got.DART || len(got.Items) != 3 {
		t.Fatalf("recent = %+v", got)
	}
	report, us, kr := got.Items[0], got.Items[1], got.Items[2]
	if report.Symbol != "005930" || report.Date != "2026-12-20" || report.Filing != nil || report.Report == nil ||
		report.Report.Broker == nil || *report.Report.Broker != "두레투자" || report.Report.Field != "target" || report.Changes != 2 {
		t.Errorf("first = %+v", report)
	}
	if us.Symbol != "AAPL" || us.Filing == nil || us.Filing.ID != "0001" || us.Report != nil || us.Changes != 0 {
		t.Errorf("second = %+v", us)
	}
	if kr.Symbol != "005930" || kr.Filing == nil || kr.Filing.ID != "new" {
		t.Errorf("third = %+v", kr)
	}

	// A busy week is listed whole: the page counts it and shows the symbols the busiest one would push out.
	busy := []StockDisclosure{}
	for i := range 20 {
		busy = append(busy, StockDisclosure{ID: fmt.Sprint(i), Date: "2026-12-15", Kind: disclosureOther, Title: "공시", Source: "dart"})
	}
	if err := s.disclosures.save(t.Context(), "005930", true, busy, now); err != nil {
		t.Fatal(err)
	}
	if got = read(); len(got.Items) != 22 || got.Items[1].Symbol != "AAPL" || got.Items[21].Date != "2026-12-15" {
		t.Errorf("busy week: %d items", len(got.Items))
	}

	t.Setenv("DART_API_KEY", "")
	enableStocks(t, s)
	s.disclosures.now = func() time.Time { return now }
	got = read()
	if got.DART || len(got.Items) != 2 || got.Items[0].Report == nil || got.Items[1].Symbol != "AAPL" {
		t.Errorf("without DART = %+v", got)
	}
}
