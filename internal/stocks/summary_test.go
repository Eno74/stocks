package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// setWatchlist stores uid's watchlist in the given order, as a PUT does.
func setWatchlist(t *testing.T, db *sql.DB, uid int64, symbols ...string) {
	t.Helper()
	for i, symbol := range symbols {
		if _, err := db.Exec(`INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (?, ?, ?)`, uid, i, symbol); err != nil {
			t.Fatal(err)
		}
	}
}

func addClose(t *testing.T, db *sql.DB, symbol, date string, closePrice float64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
		VALUES ('stock', ?, ?, ?, ?, ?, ?, 1)`, symbol, date, closePrice, closePrice, closePrice, closePrice); err != nil {
		t.Fatal(err)
	}
}

func addGrade(t *testing.T, db *sql.DB, uid int64, symbol, date string, grade int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO stock_grades (user_id, symbol, date, grade, score, basis, rank, count, factors)
		VALUES (?, ?, ?, ?, 0.5, 'peers', 1, 5, '[]')`, uid, symbol, date, grade); err != nil {
		t.Fatal(err)
	}
}

// summaryTestServer is a stocks server with a@example.com as owner (signed in) and no provider key.
func summaryTestServer(t *testing.T) (*Server, int64) {
	t.Helper()
	t.Setenv("TOSS_CLIENT_ID", "")
	t.Setenv("KIS_APP_KEY", "")
	s, _ := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	return s, ownerUID(t, s)
}

func ownerUID(t *testing.T, s *Server) int64 {
	t.Helper()
	var uid int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = 'a@example.com'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return uid
}

// getSummary calls the handler as the token guard would and returns the answer with its raw body.
func getSummary(t *testing.T, s *Server) (Summary, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.GetSummary(rec, httptest.NewRequest(http.MethodGet, "/api/summary", nil))
	testutil.Expect(t, rec, http.StatusOK)
	var out Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("summary: %v (%s)", err, rec.Body.String())
	}
	return out, rec.Body.String()
}

func TestSummaryFromStoredClosesIsTheOwnersOnly(t *testing.T) {
	s, owner := summaryTestServer(t)
	other := testutil.AddUser(t, s.db, "sub-b", "b@example.com") // a former owner's account, say
	setWatchlist(t, s.db, owner, "005930", "AAPL", "000660")
	setWatchlist(t, s.db, other, "TSLA", "005930")
	addClose(t, s.db, "005930", "2026-11-25", 90000)
	addClose(t, s.db, "005930", "2026-11-26", 100000)
	addClose(t, s.db, "005930", "2026-11-27", 101710)
	addClose(t, s.db, "AAPL", "2026-11-25", 200)
	addClose(t, s.db, "TSLA", "2026-11-27", 300)
	// The same symbol graded for both accounts: the other account's newer row must not show.
	addGrade(t, s.db, owner, "005930", "2026-11-26", -1)
	addGrade(t, s.db, owner, "005930", "2026-11-27", 2)
	addGrade(t, s.db, other, "005930", "2026-11-28", -2)
	addGrade(t, s.db, other, "AAPL", "2026-11-27", 1)

	out, raw := getSummary(t, s)
	// 15:30 in Seoul on the newest stored date; the older AAPL close does not move it.
	if out.AsOf == nil || *out.AsOf != "2026-11-27T06:30:00Z" {
		t.Fatalf("asOf = %v (%s)", out.AsOf, raw)
	}
	if out.Weather != nil {
		t.Fatalf("weather without stored series = %q", *out.Weather)
	}
	if len(out.Items) != 3 || out.Items[0].Symbol != "005930" || out.Items[1].Symbol != "AAPL" || out.Items[2].Symbol != "000660" {
		t.Fatalf("items = %s", raw)
	}
	kr, us, none := out.Items[0], out.Items[1], out.Items[2]
	// changeRate is in percent: 100000 to 101710 is 1.71, not 0.0171.
	if kr.Name != "005930" || kr.Currency != "KRW" || !near(kr.Price, 101710) || !near(kr.ChangeRate, 1.71) || kr.Grade == nil || *kr.Grade != 2 {
		t.Fatalf("005930 = %s", raw)
	}
	// One stored close: a price without a change, and no grade of the owner's.
	if us.Currency != "USD" || !near(us.Price, 200) || us.ChangeRate != nil || us.Grade != nil {
		t.Fatalf("AAPL = %s", raw)
	}
	if none.Price != nil || none.ChangeRate != nil || none.Grade != nil {
		t.Fatalf("000660 = %s", raw)
	}
	// Unknown values are null, not 0.
	if !strings.Contains(raw, `{"symbol":"000660","name":"000660","currency":"KRW","price":null,"changeRate":null,"grade":null}`) {
		t.Fatalf("000660 = %s", raw)
	}
	if strings.Contains(raw, "TSLA") || strings.Contains(raw, "example.com") {
		t.Fatalf("summary carries another account's data: %s", raw)
	}
}

func TestSummaryAsOfFollowsTheNewestClose(t *testing.T) {
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930", "AAPL")
	addClose(t, s.db, "005930", "2026-11-27", 100)
	addClose(t, s.db, "AAPL", "2026-11-27", 200)
	// 16:00 in New York (EST) is later than 15:30 in Seoul on the same date.
	if out, raw := getSummary(t, s); out.AsOf == nil || *out.AsOf != "2026-11-27T21:00:00Z" {
		t.Fatalf("asOf = %s", raw)
	}
}

func TestSummaryAsOfIsNeverAheadOfNow(t *testing.T) {
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930")
	addClose(t, s.db, "005930", "2026-11-27", 100)
	// 09:10 in Seoul on the day of the newest bar: its session has not closed.
	now := time.Date(2026, 11, 27, 0, 10, 0, 0, time.UTC)
	out, err := s.summaryOf(context.Background(), now)
	if err != nil || out.AsOf == nil || *out.AsOf != "2026-11-27T00:10:00Z" {
		t.Fatalf("asOf = %v (%v)", out.AsOf, err)
	}
}

func TestSummaryWithoutPricesHasNoAsOf(t *testing.T) {
	s, owner := summaryTestServer(t)
	if out, raw := getSummary(t, s); out.AsOf != nil || raw != `{"asOf":null,"weather":null,"items":[]}`+"\n" {
		t.Fatalf("empty summary = %s", raw)
	}
	setWatchlist(t, s.db, owner, "AAPL")
	if out, raw := getSummary(t, s); out.AsOf != nil || len(out.Items) != 1 || out.Items[0].Price != nil {
		t.Fatalf("summary without closes = %s", raw)
	}
}

func TestSummaryStopsAtTwentyInWatchlistOrder(t *testing.T) {
	s, owner := summaryTestServer(t)
	var symbols []string
	for i := range 25 {
		symbols = append(symbols, fmt.Sprintf("T%02d", 24-i))
	}
	setWatchlist(t, s.db, owner, symbols...)
	out, raw := getSummary(t, s)
	if len(out.Items) != summaryMaxItems {
		t.Fatalf("%d items: %s", len(out.Items), raw)
	}
	for i, item := range out.Items {
		if item.Symbol != symbols[i] {
			t.Fatalf("item %d = %s, want %s", i, item.Symbol, symbols[i])
		}
	}
}

func TestSummaryWeather(t *testing.T) {
	s, _ := summaryTestServer(t)
	// The contract's words are exactly "clear", "partly" and "rain", by the number of signals at risk
	// (here VIX above 25, then the high-yield spread above 5 too).
	for _, tc := range []struct {
		vix, highYield float64
		want           string
	}{{20, 3, "clear"}, {30, 3, "partly"}, {30, 6, "rain"}} {
		for series, value := range map[string]float64{"T10Y2Y": 1, "BAMLH0A0HYM2": tc.highYield, "VIXCLS": tc.vix, "DGS10": 4} {
			points := fmt.Sprintf(`[{"date":"2026-10-01","value":%v},{"date":"2026-11-27","value":%v}]`, value, value)
			if _, err := s.db.Exec(`INSERT OR REPLACE INTO market_series (series, fetched_at, observations) VALUES (?, 1, ?)`, series, points); err != nil {
				t.Fatal(err)
			}
		}
		if out, raw := getSummary(t, s); out.Weather == nil || *out.Weather != tc.want {
			t.Fatalf("weather = %s, want %s", raw, tc.want)
		}
	}
	// A missing signal is no weather.
	if _, err := s.db.Exec(`DELETE FROM market_series WHERE series = 'DGS10'`); err != nil {
		t.Fatal(err)
	}
	if out, raw := getSummary(t, s); out.Weather != nil || !strings.Contains(raw, `"weather":null`) {
		t.Fatalf("weather = %s", raw)
	}
	// A kind the contract does not name is not passed on.
	for in, want := range map[string]string{"clear": "clear", "partly-cloudy": "partly", "rain": "rain", "storm": "", "": ""} {
		if got := summaryWeather(in); (got == nil) != (want == "") || got != nil && *got != want {
			t.Errorf("summaryWeather(%q) = %v, want %q", in, got, want)
		}
	}
}

func TestSummaryWithoutTheOwner(t *testing.T) {
	t.Setenv("TOSS_CLIENT_ID", "")
	t.Setenv("KIS_APP_KEY", "")
	s, _ := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	// No STOCKS_OWNER_EMAIL: nothing to summarize.
	rec := httptest.NewRecorder()
	s.GetSummary(rec, httptest.NewRequest(http.MethodGet, "/api/summary", nil))
	testutil.Expect(t, rec, http.StatusServiceUnavailable)

	// An owner who has not signed in yet has no list; another account's list does not stand in.
	t.Setenv("STOCKS_OWNER_EMAIL", "o@example.com")
	s.stocks = newStocksService(envBrokers())
	setWatchlist(t, s.db, ownerUID(t, s), "AAPL")
	if _, raw := getSummary(t, s); raw != `{"asOf":null,"weather":null,"items":[]}`+"\n" {
		t.Fatalf("summary without the owner's account = %s", raw)
	}
}

func TestSummaryLiveQuotesFallBackToStoredCloses(t *testing.T) {
	s, _, toss, _ := stocksTestServer(t, true, false)
	// ZZZZ is not listed by the fake Toss: its stored closes fill in.
	setWatchlist(t, s.db, ownerUID(t, s), "005930", "ZZZZ")
	addClose(t, s.db, "ZZZZ", "2026-11-09", 40)
	addClose(t, s.db, "ZZZZ", "2026-11-10", 50)

	out, raw := getSummary(t, s)
	if len(out.Items) != 2 || out.AsOf == nil || *out.AsOf != "2026-11-18T01:00:00Z" {
		t.Fatalf("summary = %s", raw)
	}
	live, stored := out.Items[0], out.Items[1]
	if live.Name != "삼성전자" || !near(live.Price, 71200) || !near(live.ChangeRate, 1200.0/70000*100) {
		t.Fatalf("005930 = %s", raw)
	}
	if stored.Name != "ZZZZ" || !near(stored.Price, 50) || !near(stored.ChangeRate, 25) {
		t.Fatalf("ZZZZ = %s", raw)
	}
	if n := toss.callCount("/api/v1/stocks"); n != 1 {
		t.Fatalf("stock infos asked %d times, want 1", n)
	}
}

func TestSummaryUsesStoredClosesWhenTossFails(t *testing.T) {
	s, _, toss, _ := stocksTestServer(t, true, false)
	toss.failPath("/api/v1/prices")
	setWatchlist(t, s.db, ownerUID(t, s), "005930")
	addClose(t, s.db, "005930", "2026-11-09", 100)
	addClose(t, s.db, "005930", "2026-11-10", 110)
	out, raw := getSummary(t, s)
	if len(out.Items) != 1 || !near(out.Items[0].Price, 110) || !near(out.Items[0].ChangeRate, 10) ||
		out.AsOf == nil || *out.AsOf != "2026-11-10T06:30:00Z" {
		t.Fatalf("summary = %s", raw)
	}
}
