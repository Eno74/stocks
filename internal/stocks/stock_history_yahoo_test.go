package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/shared"
)

// Made-up tickers and prices; no real quote appears.

// fakeYahoo serves the chart API from charts (Yahoo symbol → series), honoring period1 like Yahoo.
// A non-zero status answers every request with it instead.
type fakeYahoo struct {
	srv    *httptest.Server
	mu     sync.Mutex
	charts map[string]fakeChart
	status int
	calls  []fakeYahooCall
}

type fakeChart struct {
	bars      []yahooBar
	splits    []stockSplit
	dividends []stockDividend
}

type fakeYahooCall struct {
	symbol           string
	period1, period2 time.Time
}

func newFakeYahoo(t *testing.T) *fakeYahoo {
	t.Helper()
	f := &fakeYahoo{charts: map[string]fakeChart{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeYahoo) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sym, ok := strings.CutPrefix(r.URL.Path, "/v8/finance/chart/")
	q := r.URL.Query()
	p1, err := strconv.ParseInt(q.Get("period1"), 10, 64)
	p2, err2 := strconv.ParseInt(q.Get("period2"), 10, 64)
	if !ok || err != nil || err2 != nil || q.Get("interval") != "1d" || q.Get("events") != "div|splits" || r.Header.Get("User-Agent") != yahooUserAgent {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.calls = append(f.calls, fakeYahooCall{sym, time.Unix(p1, 0), time.Unix(p2, 0)})
	if f.status != 0 {
		http.Error(w, "refused", f.status)
		return
	}
	c, ok := f.charts[sym]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"chart":{"result":null,"error":{"code":"Not Found","description":"No data found"}}}`))
		return
	}
	at := func(date string) int64 {
		d, _ := time.ParseInLocation(shared.DateLayout, date, newYork)
		return d.Add(9*time.Hour + 30*time.Minute).Unix()
	}
	var ts []int64
	var open, high, low, closes, volume, adj []any
	for _, b := range c.bars {
		if at(b.date) < p1 {
			continue
		}
		ts = append(ts, at(b.date))
		open, high, low, closes = append(open, b.open), append(high, b.high), append(low, b.low), append(closes, b.close)
		volume, adj = append(volume, b.volume), append(adj, b.adjClose)
	}
	splits, dividends := map[string]any{}, map[string]any{}
	for _, sp := range c.splits {
		if at(sp.date) >= p1 {
			splits[strconv.FormatInt(at(sp.date), 10)] = map[string]any{"date": at(sp.date), "numerator": sp.numerator, "denominator": sp.denominator}
		}
	}
	for _, d := range c.dividends {
		if at(d.date) >= p1 {
			dividends[strconv.FormatInt(at(d.date), 10)] = map[string]any{"date": at(d.date), "amount": d.amount}
		}
	}
	result := map[string]any{
		"meta":       map[string]any{"symbol": sym, "exchangeTimezoneName": "America/New_York"},
		"timestamp":  ts,
		"events":     map[string]any{"splits": splits, "dividends": dividends},
		"indicators": map[string]any{"quote": []any{map[string]any{"open": open, "high": high, "low": low, "close": closes, "volume": volume}}, "adjclose": []any{map[string]any{"adjclose": adj}}},
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"chart": map[string]any{"result": []any{result}, "error": nil}})
}

func (f *fakeYahoo) set(symbol string, c fakeChart) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.charts[symbol] = c
}

func (f *fakeYahoo) setStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func (f *fakeYahoo) takeCalls() []fakeYahooCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// yahooTestServer is a stocks server without broker keys whose Yahoo collector asks fake, signed in as
// the owner a@example.com; uid is the owner's id.
func yahooTestServer(t *testing.T) (*Server, http.Handler, *fakeYahoo, int64) {
	t.Helper()
	f := newFakeYahoo(t)
	t.Setenv("YAHOO_BASE_URL", f.srv.URL)
	s, h, _, _ := stocksTestServer(t, false, false)
	s.yahoo = newYahooCollector(s)
	s.yahoo.gap = 0
	var uid int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = 'a@example.com'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return s, h, f, uid
}

// replaceWatchlist replaces uid's watchlist, as a PUT does.
func replaceWatchlist(t *testing.T, s *Server, uid int64, symbols ...string) {
	t.Helper()
	if _, err := s.db.Exec(`DELETE FROM stock_watchlist WHERE user_id = ?`, uid); err != nil {
		t.Fatal(err)
	}
	setWatchlist(t, s.db, uid, symbols...)
}

// captureLog sends the standard logger to a buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func bar(date string, close, adj float64) yahooBar {
	return yahooBar{date: date, open: close, high: close, low: close, close: close, adjClose: adj, volume: 1000}
}

func storedYahooBars(t *testing.T, s *Server, symbol string) []yahooBar {
	t.Helper()
	rows, err := s.db.Query(`SELECT date, close, adj_close FROM stock_yahoo_candles WHERE symbol = ? ORDER BY date`, symbol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []yahooBar
	for rows.Next() {
		var b yahooBar
		if err := rows.Scan(&b.date, &b.close, &b.adjClose); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func countRows(t *testing.T, s *Server, table, symbol string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM `+table+` WHERE symbol = ?`, symbol).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestYahooSymbol(t *testing.T) {
	for _, tc := range []struct{ symbol, market, want string }{
		{"Z9ZT", "", "Z9ZT"}, {"Z9.B", "NYSE", "Z9-B"}, {"0DEMO1", "KOSPI", "0DEMO1.KS"}, {"0DEMO3", "KOSDAQ", "0DEMO3.KQ"},
		{"0DEMO9", "KONEX", ""}, {"0DEMO9", "", ""},
	} {
		got, ok := yahooSymbol(tc.symbol, tc.market)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("yahooSymbol(%s, %s) = %q, %v; want %q", tc.symbol, tc.market, got, ok, tc.want)
		}
	}
}

func TestParseYahooChart(t *testing.T) {
	// 09:30 New York on 11-13 (a halted day without prices), 11-16, 11-17 and 11-18, and 15:00 on 11-17
	// (a later bar of the same day, which wins).
	data := `{"chart":{"result":[{"timestamp":[1794580200,1794839400,1794925800,1794945600,1795012200],
		"events":{"splits":{"1794925800":{"date":1794925800,"numerator":2,"denominator":1},"1795012200":{"date":1795012200,"numerator":0,"denominator":1}},
			"dividends":{"1794839400":{"date":1794839400,"amount":0.25}}},
		"indicators":{"quote":[{"open":[null,10,10.8,11,12],"high":[null,10,10.8,11.5,12],"low":[null,10,10.8,10.5,12],"close":[null,10,10.8,11,12],"volume":[null,100,50,null,300]}],
			"adjclose":[{"adjclose":[null,9.9,10.7,10.9,12]}]}}],"error":null}}`
	h, err := parseYahooChart([]byte(data), newYork)
	if err != nil {
		t.Fatal(err)
	}
	want := []yahooBar{
		{date: "2026-11-16", open: 10, high: 10, low: 10, close: 10, adjClose: 9.9, volume: 100},
		{date: "2026-11-17", open: 11, high: 11.5, low: 10.5, close: 11, adjClose: 10.9},
		{date: "2026-11-18", open: 12, high: 12, low: 12, close: 12, adjClose: 12, volume: 300},
	}
	if len(h.bars) != len(want) {
		t.Fatalf("bars = %+v", h.bars)
	}
	for i := range want {
		if h.bars[i] != want[i] {
			t.Fatalf("bar %d = %+v, want %+v", i, h.bars[i], want[i])
		}
	}
	if len(h.splits) != 1 || h.splits[0] != (stockSplit{"2026-11-17", 2, 1}) {
		t.Fatalf("splits = %+v (a zero numerator is no split)", h.splits)
	}
	if len(h.dividends) != 1 || h.dividends[0] != (stockDividend{"2026-11-16", 0.25}) {
		t.Fatalf("dividends = %+v", h.dividends)
	}

	for _, bad := range []string{
		`not json`,
		`{"chart":{"result":[],"error":null}}`,
		`{"chart":{"result":[{"timestamp":[1763303400],"indicators":{"quote":[{"open":[],"high":[],"low":[],"close":[],"volume":[]}],"adjclose":[{"adjclose":[]}]}}]}}`,
		`{"chart":{"result":[{"timestamp":[1763303400],"indicators":{"quote":[{"open":[1],"high":[1],"low":[1],"close":[1],"volume":[1]}]}}]}}`,
	} {
		if _, err := parseYahooChart([]byte(bad), newYork); err == nil {
			t.Errorf("parsed %s", bad)
		}
	}
}

func TestYahooHistorySync(t *testing.T) {
	s, _, f, uid := yahooTestServer(t)
	ctx := context.Background()
	replaceWatchlist(t, s, uid, "Z9ZT", "Z9KP", "Z9NL")
	// 11-18 is not settled at 15:00 New York; Yahoo already has its live bar.
	f.set("Z9ZT", fakeChart{
		bars:      []yahooBar{bar("2026-11-13", 108, 107), bar("2026-11-16", 110, 109), bar("2026-11-17", 56, 56), bar("2026-11-18", 57, 57)},
		splits:    []stockSplit{{"2026-11-17", 2, 1}},
		dividends: []stockDividend{{"2026-11-16", 0.5}},
	})
	f.set("Z9KP", fakeChart{bars: []yahooBar{bar("2026-11-17", 20, 20)}})
	now := time.Date(2026, 11, 18, 15, 0, 0, 0, newYork)
	s.yahoo.collect(ctx, "US", now)
	if got := storedYahooBars(t, s, "Z9ZT"); len(got) != 3 || got[2].date != "2026-11-17" || got[0].adjClose != 107 {
		t.Fatalf("first run stored %+v", got)
	}
	if countRows(t, s, "stock_splits", "Z9ZT") != 1 || countRows(t, s, "stock_dividends", "Z9ZT") != 1 || countRows(t, s, "stock_yahoo_candles", "Z9NL") != 0 {
		t.Fatal("events not stored, or rows for an unlisted symbol")
	}
	calls := f.takeCalls()
	if len(calls) != 3 || calls[0].period1.After(now.AddDate(-yahooHistoryYears, 0, 1)) {
		t.Fatalf("first run calls = %+v, want one long chart per symbol", calls)
	}

	// After the settle time an update asks for the last two weeks only and appends 11-18.
	s.yahoo.collect(ctx, "US", time.Date(2026, 11, 18, 21, 0, 0, 0, newYork))
	if got := storedYahooBars(t, s, "Z9ZT"); len(got) != 4 || got[3].date != "2026-11-18" {
		t.Fatalf("update stored %+v", got)
	}
	for _, c := range f.takeCalls() {
		if c.symbol == "Z9ZT" && c.period1.Before(time.Date(2026, 11, 1, 0, 0, 0, 0, newYork)) {
			t.Fatalf("update asked from %v", c.period1)
		}
	}

	// A dividend going ex on 11-19 re-adjusts every earlier close: the stored series is replaced whole.
	f.set("Z9ZT", fakeChart{
		bars:      []yahooBar{bar("2026-11-13", 108, 106), bar("2026-11-16", 110, 108), bar("2026-11-17", 56, 55.5), bar("2026-11-18", 57, 56.5), bar("2026-11-19", 58, 58)},
		splits:    []stockSplit{{"2026-11-17", 2, 1}},
		dividends: []stockDividend{{"2026-11-16", 0.5}, {"2026-11-19", 0.5}},
	})
	s.yahoo.collect(ctx, "US", time.Date(2026, 11, 19, 21, 0, 0, 0, newYork))
	if got := storedYahooBars(t, s, "Z9ZT"); len(got) != 5 || got[0].adjClose != 106 || got[4].date != "2026-11-19" {
		t.Fatalf("re-adjusted series stored as %+v", got)
	}
	if countRows(t, s, "stock_dividends", "Z9ZT") != 2 {
		t.Fatal("new dividend not stored")
	}

	// A symbol that leaves the watchlist (with no open thesis) loses its rows.
	replaceWatchlist(t, s, uid, "Z9KP")
	s.yahoo.collect(ctx, "US", time.Date(2026, 11, 19, 22, 0, 0, 0, newYork))
	for _, table := range []string{"stock_yahoo_candles", "stock_splits", "stock_dividends"} {
		if countRows(t, s, table, "Z9ZT") != 0 {
			t.Fatalf("%s keeps an untracked symbol", table)
		}
	}
	if countRows(t, s, "stock_yahoo_candles", "Z9KP") != 1 {
		t.Fatal("pruned a tracked symbol")
	}
}

// A symbol the trading engine reads only now (a new pick) is fetched as soon as the engine asks, once
// an hour at most, and the daily runs keep its history while the engine reads it and prune it after.
func TestBackfillOfNewTradingSymbols(t *testing.T) {
	s, _, f, uid := yahooTestServer(t)
	ctx := context.Background()
	replaceWatchlist(t, s, uid, "Z9KP")
	picks := []string{"Z9NP"}
	s.CollectAlsoOf(func() []string { return picks })
	f.set("Z9KP", fakeChart{bars: []yahooBar{bar("2026-11-17", 20, 20)}})
	f.set("Z9NP", fakeChart{bars: []yahooBar{bar("2026-11-16", 30, 30), bar("2026-11-17", 31, 31)}})
	now := time.Date(2026, 11, 18, 15, 0, 0, 0, newYork)
	s.Backfill([]string{"Z9NP"})
	s.backfill(ctx, now)
	if got := storedYahooBars(t, s, "Z9NP"); len(got) != 2 {
		t.Fatalf("backfill stored %+v", got)
	}
	if calls := f.takeCalls(); len(calls) != 1 || calls[0].symbol != "Z9NP" {
		t.Fatalf("backfill calls = %+v", calls)
	}
	// Asked again within the hour: nothing is fetched.
	s.Backfill([]string{"Z9NP"})
	s.backfill(ctx, now.Add(time.Minute))
	if calls := f.takeCalls(); len(calls) != 0 {
		t.Fatalf("calls within the hour = %+v", calls)
	}
	s.yahoo.collect(ctx, "US", now.Add(time.Hour))
	if got := storedYahooBars(t, s, "Z9NP"); len(got) != 2 {
		t.Fatalf("the daily run kept %+v of the pick", got)
	}
	picks = nil
	s.yahoo.collect(ctx, "US", now.Add(2*time.Hour))
	if countRows(t, s, "stock_yahoo_candles", "Z9NP") != 0 || countRows(t, s, "stock_yahoo_candles", "Z9KP") != 1 {
		t.Fatal("a symbol no longer read was kept, or a tracked one pruned")
	}
}

// A split that Yahoo reports only after the bars of its day, one it corrects and one it withdraws replace
// the stored series, so no split is stored twice and no bar stays on the old shares. The trading engine's
// Recollect fetches at once however recently a symbol was taken, up to the end of the market's day.
func TestSplitsThatChangeReplaceTheSeries(t *testing.T) {
	s, _, f, uid := yahooTestServer(t)
	ctx := context.Background()
	replaceWatchlist(t, s, uid, "Z9ZT")
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, newYork)
	recollect := func(at time.Time, bars []yahooBar, splits ...stockSplit) []StoredSplit {
		t.Helper()
		f.set("Z9ZT", fakeChart{bars: bars, splits: splits})
		s.Recollect([]string{"Z9ZT"})
		s.backfill(ctx, at)
		got, err := s.TradingSplits(ctx, []string{"Z9ZT"}, "2026-11-01")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	old := []yahooBar{bar("2026-11-16", 110, 110), bar("2026-11-17", 56, 56)}
	if got := recollect(now, old); len(got) != 0 {
		t.Fatalf("splits = %+v", got)
	}
	adjusted := []yahooBar{bar("2026-11-16", 55, 55), bar("2026-11-17", 56, 56)}
	if got := recollect(now.Add(time.Minute), adjusted, stockSplit{"2026-11-17", 2, 1}); len(got) != 1 ||
		got[0] != (StoredSplit{"Z9ZT", "2026-11-17", 2, 1}) {
		t.Fatalf("splits = %+v", got)
	}
	_, yahoo, err := s.SplitAdjustedCloses(ctx, "Z9ZT", "2026-11-16")
	if err != nil || len(yahoo) != 2 || yahoo[0] != (DailyClose{"2026-11-16", 55}) {
		t.Fatalf("closes = %+v (%v)", yahoo, err)
	}
	if got := recollect(now.Add(2*time.Minute), adjusted, stockSplit{"2026-11-18", 2, 1}); len(got) != 1 || got[0].Date != "2026-11-18" {
		t.Fatalf("moved: splits = %+v", got)
	}
	if got := recollect(now.Add(3*time.Minute), adjusted); len(got) != 0 {
		t.Fatalf("withdrawn: splits = %+v", got)
	}
	f.takeCalls()
	recollect(now.Add(4*time.Minute), adjusted)
	if calls := f.takeCalls(); len(calls) != 1 || !calls[0].period2.Equal(time.Date(2026, 11, 19, 0, 0, 0, 0, newYork)) {
		t.Fatalf("calls = %+v", calls)
	}
}

// insertThesis stores an open thesis of uid written at start on startDate, as postStockThesis would.
func insertThesis(t *testing.T, s *Server, uid int64, symbol, direction string, start, target float64, startDate string) int64 {
	t.Helper()
	var id int64
	if err := s.db.QueryRow(`INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price, start_date, start_at,
		target_price, deadline, note, created_at, updated_at, status) VALUES (?, ?, ?, 'USD', ?, ?, ?, 0, ?, '2026-12-31', '', 0, 0, 'open')
		RETURNING id`, uid, symbol, "예시 회사", direction, start, startDate, target).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func thesisByID(t *testing.T, h http.Handler, id int64) StockThesis {
	t.Helper()
	for _, th := range listTheses(t, h, "") {
		if th.ID == id {
			return th
		}
	}
	t.Fatalf("no thesis %d", id)
	return StockThesis{}
}

// Theses written at 110 on 11-16; the stock splits 2:1 on 11-17 and the series (Toss) took the split in
// before the first judgement. Yahoo's split keeps them on the start price's basis.
func TestThesisSplitBeforeTheFirstJudgement(t *testing.T) {
	s, h, f, uid := yahooTestServer(t)
	ctx := context.Background()
	up := insertThesis(t, s, uid, "Z9ZT", "up", 110, 130, "2026-11-16")
	down := insertThesis(t, s, uid, "Z9ZT", "down", 110, 100, "2026-11-16")
	storeCandles(t, s, "Z9ZT",
		StockCandle{Date: "2026-11-13", Open: 54, High: 54, Low: 54, Close: 54},
		StockCandle{Date: "2026-11-16", Open: 55, High: 55, Low: 55, Close: 55},
		StockCandle{Date: "2026-11-17", Open: 56, High: 56, Low: 56, Close: 56},
	)
	f.set("Z9ZT", fakeChart{
		bars:   []yahooBar{bar("2026-11-13", 54, 54), bar("2026-11-16", 55, 55), bar("2026-11-17", 56, 56)},
		splits: []stockSplit{{"2026-11-17", 2, 1}},
	})
	s.yahoo.collect(ctx, "US", time.Date(2026, 11, 17, 21, 0, 0, 0, newYork))
	// Before any judgement the newest close is already shown on the start price's basis.
	if got := thesisByID(t, h, down); got.Latest == nil || !near(&got.Latest.Close, 112) {
		t.Fatalf("before the first judgement: %+v", got.Latest)
	}
	s.judgeTheses(ctx)
	// 56 after the split is 112 before it: neither the down thesis (100) nor the up one (130) is decided.
	for _, id := range []int64{up, down} {
		if got := thesisByID(t, h, id); got.Status != thesisOpen || got.Latest == nil || !near(&got.Latest.Close, 112) {
			t.Fatalf("thesis %d after the first judgement: %+v (latest %+v)", id, got, got.Latest)
		}
	}
	storeCandles(t, s, "Z9ZT",
		StockCandle{Date: "2026-11-13", Open: 54, High: 54, Low: 54, Close: 54},
		StockCandle{Date: "2026-11-16", Open: 55, High: 55, Low: 55, Close: 55},
		StockCandle{Date: "2026-11-17", Open: 56, High: 56, Low: 56, Close: 56},
		StockCandle{Date: "2026-11-18", Open: 65, High: 65, Low: 65, Close: 65},
	)
	s.judgeTheses(ctx)
	if got := thesisByID(t, h, up); got.Status != thesisAchieved || got.ResolvedDate == nil || *got.ResolvedDate != "2026-11-18" || !near(got.ResolvedPrice, 130) {
		t.Fatalf("up thesis after 11-18: %+v", got)
	}
	if got := thesisByID(t, h, down); got.Status != thesisOpen {
		t.Fatalf("down thesis after 11-18: %+v", got)
	}
}

// Yahoo refusing requests is logged once, stops its run after the first refusal and leaves the candle
// collection and the theses' judgement working; once it answers, its split corrects the open thesis.
func TestYahooRefusalIsSkipped(t *testing.T) {
	s, h, f, uid := yahooTestServer(t)
	ctx := context.Background()
	logs := captureLog(t)
	replaceWatchlist(t, s, uid, "Z9KP")
	id := insertThesis(t, s, uid, "Z9ZT", "up", 110, 130, "2026-11-16")
	storeCandles(t, s, "Z9ZT",
		StockCandle{Date: "2026-11-16", Open: 55, High: 55, Low: 55, Close: 55},
		StockCandle{Date: "2026-11-17", Open: 56, High: 56, Low: 56, Close: 56},
	)
	f.setStatus(http.StatusTooManyRequests)
	c := &candleCollector{s: s}
	now := time.Date(2026, 11, 17, 21, 0, 0, 0, newYork)
	c.collect(ctx, "US", now)
	c.collect(ctx, "US", now.Add(time.Hour))
	// One stock per run, and after the theses the first index history of the market level.
	var asked []string
	for _, call := range f.takeCalls() {
		asked = append(asked, call.symbol)
	}
	if got := strings.Join(asked, " "); got != "Z9KP ^GSPC Z9KP ^GSPC" {
		t.Fatalf("calls = %s, want one stock and one index per run", got)
	}
	if n := strings.Count(logs.String(), "skipped until Yahoo answers again"); n != 1 || !strings.Contains(logs.String(), "status 429") {
		t.Fatalf("refusal logged %d times:\n%s", n, logs)
	}
	// Judged without the split: anchored on 56, which stays as it is.
	if got := thesisByID(t, h, id); got.Status != thesisOpen || got.Latest == nil || !near(&got.Latest.Close, 56) {
		t.Fatalf("thesis judged without Yahoo: %+v (latest %+v)", got, got.Latest)
	}

	f.setStatus(0)
	f.set("Z9ZT", fakeChart{bars: []yahooBar{bar("2026-11-16", 55, 55), bar("2026-11-17", 56, 56)}, splits: []stockSplit{{"2026-11-17", 2, 1}}})
	f.set("Z9KP", fakeChart{bars: []yahooBar{bar("2026-11-17", 20, 20)}})
	c.collect(ctx, "US", now.Add(2*time.Hour))
	if !strings.Contains(logs.String(), "yahoo: answering again") {
		t.Fatalf("recovery not logged:\n%s", logs)
	}
	if got := thesisByID(t, h, id); got.Status != thesisOpen || got.Latest == nil || !near(&got.Latest.Close, 112) {
		t.Fatalf("thesis after the late split: %+v (latest %+v)", got, got.Latest)
	}
}
