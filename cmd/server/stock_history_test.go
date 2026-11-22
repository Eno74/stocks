package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestSettledDateAndNextRun(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		now      string
		loc      *time.Location
		want     string
		wantNext string
		market   string
	}{
		// 20:29 Seoul: today's KR candle is not final yet; the next run is KR at 20:30.
		{"2026-11-18T20:29:00+09:00", seoul, "2026-11-17", "2026-11-18T20:30:00+09:00", "KR"},
		{"2026-11-18T20:30:00+09:00", seoul, "2026-11-18", "2026-11-19T10:30:00+09:00", "US"},
		// 21:00 New York (EST) is past the US settle time; the next run is KR at 20:30 Seoul.
		{"2026-11-18T21:00:00-05:00", newYork, "2026-11-18", "2026-11-19T20:30:00+09:00", "KR"},
		// Daylight saving: 20:30 EDT is 09:30 KST.
		{"2026-07-01T08:00:00+09:00", newYork, "2026-06-29", "2026-07-01T09:30:00+09:00", "US"},
	} {
		now := at(c.now)
		if got := settledDate(c.loc, now); got != c.want {
			t.Errorf("settledDate(%s, %s) = %s, want %s", c.loc, c.now, got, c.want)
		}
		next, market := nextCandleRun(now)
		if !next.Equal(at(c.wantNext)) || market != c.market {
			t.Errorf("nextCandleRun(%s) = %s %s, want %s %s", c.now, next, market, c.wantNext, c.market)
		}
	}
}

// fakeSeries pages through bars (newest first) the way Toss does: at most candlePageSize bars at or
// before `before`, and the next older timestamp as the cursor.
type fakeSeries struct {
	bars  []tossCandle
	calls int
	fail  int // the call number that fails; 0 never
}

func (f *fakeSeries) fetch(_ context.Context, before string) ([]tossCandle, string, error) {
	f.calls++
	if f.calls == f.fail {
		return nil, "", errStockUpstream
	}
	i := 0
	if before != "" {
		b, err := time.Parse(time.RFC3339, before)
		if err != nil {
			return nil, "", err
		}
		for i < len(f.bars) && f.bars[i].At.After(b) {
			i++
		}
	}
	end := min(i+candlePageSize, len(f.bars))
	next := ""
	if end < len(f.bars) {
		next = f.bars[end].At.Format(time.RFC3339)
	}
	return f.bars[i:end], next, nil
}

// weekdayBars makes one bar per weekday from `from` to `to` (Seoul midnights), newest first, with close = day number.
func weekdayBars(from, to time.Time) []tossCandle {
	var out []tossCandle
	n := 0
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		n++
		v := float64(n)
		out = append([]tossCandle{{At: d, Open: v, High: v + 1, Low: v - 1, Close: v, Volume: 10}}, out...)
	}
	return out
}

func storedCandles(t *testing.T, s *server, kind, symbol string) (int, string, string) {
	t.Helper()
	var n int
	var lo, hi string
	if err := s.db.QueryRow(`SELECT count(*), coalesce(min(date), ''), coalesce(max(date), '') FROM stock_daily_candles
		WHERE kind = ? AND symbol = ?`, kind, symbol).Scan(&n, &lo, &hi); err != nil {
		t.Fatal(err)
	}
	return n, lo, hi
}

func TestCandleSyncBackfillAppendAndRebuild(t *testing.T) {
	s, _ := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	c := &candleCollector{s: s}
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, seoul) }
	// Eleven years of weekdays up to Wed 2026-11-18; at 15:00 that day only 11-17 is settled.
	f := &fakeSeries{bars: weekdayBars(day(2015, 11, 2), day(2026, 11, 18))}
	se := candleSeries{kind: "stock", symbol: "005930", loc: seoul, fetch: f.fetch}
	now := time.Date(2026, 11, 18, 15, 0, 0, 0, seoul)

	n, err := c.sync(context.Background(), se, now)
	if err != nil {
		t.Fatal(err)
	}
	count, lo, hi := storedCandles(t, s, "stock", "005930")
	// 2016-11-18 (Fri) is the first weekday on or after the ten-year cutoff.
	if n != count || lo != "2016-11-18" || hi != "2026-11-17" || f.calls < 13 {
		t.Fatalf("backfill wrote %d, stored %d %s..%s in %d calls", n, count, lo, hi, f.calls)
	}

	// After the settle time the 11-18 bar is final; one page is enough to append it.
	f.calls = 0
	n, err = c.sync(context.Background(), se, time.Date(2026, 11, 18, 21, 0, 0, 0, seoul))
	if err != nil || n != 1 || f.calls != 1 {
		t.Fatalf("append wrote %d in %d calls: %v", n, f.calls, err)
	}
	if c2, _, hi := storedCandles(t, s, "stock", "005930"); c2 != count+1 || hi != "2026-11-18" {
		t.Fatalf("after append %d rows up to %s", c2, hi)
	}

	// A split re-adjusts the whole history: the stored newest close no longer matches, so the series is replaced.
	for i := range f.bars {
		f.bars[i].Close /= 2
	}
	f.bars = append([]tossCandle{{At: day(2026, 11, 19), Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}}, f.bars...)
	later := time.Date(2026, 11, 19, 21, 0, 0, 0, seoul)
	if _, err := c.sync(context.Background(), se, later); err != nil {
		t.Fatal(err)
	}
	var mismatched int
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_daily_candles WHERE kind = 'stock' AND symbol = '005930' AND close * 2 != open`).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if c3, lo, hi := storedCandles(t, s, "stock", "005930"); lo != "2016-11-21" || hi != "2026-11-19" || mismatched != 1 || c3 < count {
		t.Fatalf("after rebuild %d rows %s..%s, %d bars not re-adjusted", c3, lo, hi, mismatched)
	}

	// A failure during a rebuild keeps the stored series untouched.
	f.bars[0].Close = 12345
	f.calls, f.fail = 0, 2
	before, _, _ := storedCandles(t, s, "stock", "005930")
	if _, err := c.sync(context.Background(), se, later); !errors.Is(err, errStockUpstream) {
		t.Fatalf("failed rebuild err = %v", err)
	}
	if after, _, _ := storedCandles(t, s, "stock", "005930"); after != before {
		t.Fatalf("failed rebuild changed rows %d -> %d", before, after)
	}
}

func TestCandleCollectTrackedSymbolsAndIndexHistory(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, true, false)
	expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","MSFT"]`), http.StatusNoContent)
	c := &candleCollector{s: s}
	ctx := context.Background()

	kr, err := s.trackedSymbols(ctx, "KR")
	if err != nil {
		t.Fatal(err)
	}
	us, err := s.trackedSymbols(ctx, "US")
	if err != nil {
		t.Fatal(err)
	}
	// AAPL comes from the Toss holdings, MSFT from the watchlist.
	if fmt.Sprint(kr) != "[005930]" || fmt.Sprint(us) != "[AAPL MSFT]" {
		t.Fatalf("tracked KR %v US %v", kr, us)
	}

	now := time.Date(2026, 11, 19, 12, 0, 0, 0, seoul)
	c.collect(ctx, "KR", now)
	c.collect(ctx, "US", now)
	for _, want := range []struct {
		kind, symbol, lo, hi string
		n                    int
	}{
		{"stock", "005930", "2026-11-02", "2026-11-13", 10},
		{"index", "KOSPI", "2026-11-17", "2026-11-18", 2},
		{"index", "KOSDAQ", "2026-11-17", "2026-11-18", 2},
		// The 14:00 KST timestamps are New York midnights.
		{"stock", "AAPL", "2026-11-13", "2026-11-16", 2},
		{"stock", "MSFT", "", "", 0},
	} {
		if n, lo, hi := storedCandles(t, s, want.kind, want.symbol); n != want.n || lo != want.lo || hi != want.hi {
			t.Errorf("%s %s: %d rows %s..%s", want.kind, want.symbol, n, lo, hi)
		}
	}

	value := 2610.0
	at := "2026-11-19T10:00:00+09:00"
	list := []MarketIndex{{Code: "KOSPI", Value: &value, At: &at}, {Code: "KOSDAQ"}, {Code: "SPX", Value: &value, At: &at}}
	out, err := s.withIndexHistory(ctx, list, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(out[0].History); got != "[{2026-11-17 2580} {2026-11-18 2600.5} {2026-11-19 2610}]" {
		t.Fatalf("KOSPI history %s", got)
	}
	if len(out[1].History) != 2 || out[2].History == nil || len(out[2].History) != 0 || list[0].History != nil {
		t.Fatalf("history KOSDAQ %v SPX %v, shared list touched: %v", out[1].History, out[2].History, list[0].History)
	}
	// Three months later the stored closes fall out of the sparkline span.
	if out, _ := s.withIndexHistory(ctx, list, now.AddDate(0, 4, 0)); len(out[0].History) != 0 {
		t.Fatalf("stale history %v", out[0].History)
	}

	rec := do(h, http.MethodGet, "/api/stocks/indices", "")
	expect(t, rec, http.StatusOK)
}

func TestTossRetriesRateLimited(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
			return
		}
		calls++
		if calls <= 2 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"code":"rate-limit-exceeded"}}`)
			return
		}
		fmt.Fprint(w, `{"result":{"candles":[],"nextBefore":null}}`)
	}))
	t.Cleanup(srv.Close)
	toss := newTossClient("id", "secret", srv.URL)
	if _, _, err := toss.dailyCandles(context.Background(), "005930", 1, ""); err != nil || calls != 3 {
		t.Fatalf("after two 429s: err %v, %d calls", err, calls)
	}
	calls = 0
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if _, _, err := toss.dailyCandles(context.Background(), "005930", 1, ""); !errors.Is(err, errStockUpstream) || calls != 3 {
		t.Fatalf("persistent 429: err %v, %d calls", err, calls)
	}
	if got := retryAfter("", time.Minute); got != time.Second {
		t.Fatalf("missing Retry-After waits %v", got)
	}
	if got := retryAfter("30", tossRetryWait); got != tossRetryWait {
		t.Fatalf("Retry-After 30 waits %v", got)
	}
}
