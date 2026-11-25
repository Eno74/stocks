package stocks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/testutil"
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
		{"2026-11-18T20:29:00+09:00", shared.Seoul, "2026-11-17", "2026-11-18T20:30:00+09:00", "KR"},
		{"2026-11-18T20:30:00+09:00", shared.Seoul, "2026-11-18", "2026-11-19T10:30:00+09:00", "US"},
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

func storedCandles(t *testing.T, s *Server, kind, symbol string) (int, string, string) {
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
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, shared.Seoul) }
	// Eleven years of weekdays up to Wed 2026-11-18; at 15:00 that day only 11-17 is settled.
	f := &fakeSeries{bars: weekdayBars(day(2015, 11, 2), day(2026, 11, 18))}
	se := candleSeries{kind: "stock", symbol: "005930", loc: shared.Seoul, fetch: f.fetch}
	now := time.Date(2026, 11, 18, 15, 0, 0, 0, shared.Seoul)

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
	n, err = c.sync(context.Background(), se, time.Date(2026, 11, 18, 21, 0, 0, 0, shared.Seoul))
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
	later := time.Date(2026, 11, 19, 21, 0, 0, 0, shared.Seoul)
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
	s, h, _, kis := stocksTestServer(t, true, true)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","AAPL","MSFT"]`), http.StatusNoContent)
	// A manual trade stored before holdings were withdrawn no longer tracks its symbol.
	if _, err := s.db.Exec(`INSERT INTO stock_accounts (user_id, name) VALUES (1, 'a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO stock_trades (account_id, traded_on, symbol, side, quantity, price, fee) VALUES (1, '2026-11-01', 'NVDA', 'buy', 1, 100, 0)`); err != nil {
		t.Fatal(err)
	}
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
	// Only the watchlist is tracked.
	if fmt.Sprint(kr) != "[005930]" || fmt.Sprint(us) != "[AAPL MSFT]" {
		t.Fatalf("tracked KR %v US %v", kr, us)
	}

	// 12:00 Seoul is 22:00 on 11-18 in New York, past the US settle time.
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, shared.Seoul)
	c.collect(ctx, "KR", now)
	c.collect(ctx, "US", now)
	// The KIS bars are every weekday; ten years back from 2026-11-18 starts on Fri 2016-11-18.
	usDays := 0
	for d := time.Date(2016, 11, 18, 0, 0, 0, 0, time.UTC); !d.After(fakeKisLastDay); d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			usDays++
		}
	}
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
		{"index", "SPX", "2016-11-18", "2026-11-18", usDays},
		{"index", "COMP", "2016-11-18", "2026-11-18", usDays},
		{"index", "DJI", "2016-11-18", "2026-11-18", usDays},
	} {
		if n, lo, hi := storedCandles(t, s, want.kind, want.symbol); n != want.n || lo != want.lo || hi != want.hi {
			t.Errorf("%s %s: %d rows %s..%s", want.kind, want.symbol, n, lo, hi)
		}
	}
	var djiClose float64
	if err := s.db.QueryRow(`SELECT close FROM stock_daily_candles WHERE kind = 'index' AND symbol = 'DJI' AND date = '2026-11-18'`).Scan(&djiClose); err != nil {
		t.Fatal(err)
	}

	// The next run finds the stored newest close in the first page of each index and writes nothing.
	before := kis.callCount(kisIndexPath)
	c.collect(ctx, "US", now)
	if n, _, _ := storedCandles(t, s, "index", "SPX"); n != usDays || kis.callCount(kisIndexPath)-before != 3 {
		t.Fatalf("repeated run: SPX %d rows, %d calls", n, kis.callCount(kisIndexPath)-before)
	}

	value, spx := 2610.0, 5900.1
	list := []MarketIndex{{Code: "KOSPI", Value: &value, date: "2026-11-19"}, {Code: "KOSDAQ"},
		{Code: "SPX", Value: &spx, date: "2026-11-19"}, {Code: "COMP", Value: &spx}, {Code: "DJI", Value: &spx, date: "2026-11-18"}}
	out, err := s.withIndexHistory(ctx, list, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(out[0].History); got != "[{2026-11-17 2580} {2026-11-18 2600.5} {2026-11-19 2610}]" {
		t.Fatalf("KOSPI history %s", got)
	}
	if len(out[1].History) != 2 || list[0].History != nil {
		t.Fatalf("history KOSDAQ %v, shared list touched: %v", out[1].History, list[0].History)
	}
	// US sparklines: about three months of stored closes, then the current value of a newer trading date.
	spxHist, djiHist := out[2].History, out[4].History
	if len(spxHist) < 60 || spxHist[0].Date < "2026-08-19" || spxHist[len(spxHist)-2].Date != "2026-11-18" ||
		spxHist[len(spxHist)-1] != (IndexClose{Date: "2026-11-19", Close: spx}) {
		t.Fatalf("SPX history %v", spxHist)
	}
	if len(out[3].History) != len(spxHist)-1 || djiHist[len(djiHist)-1] != (IndexClose{Date: "2026-11-18", Close: djiClose}) {
		t.Fatalf("COMP %d points, DJI ends %v", len(out[3].History), djiHist[len(djiHist)-1])
	}
	// Three months later the stored closes fall out of the sparkline span.
	if out, _ := s.withIndexHistory(ctx, list, now.AddDate(0, 4, 0)); len(out[0].History) != 0 || len(out[2].History) != 0 {
		t.Fatalf("stale history %v %v", out[0].History, out[2].History)
	}

	rec := testutil.Do(h, http.MethodGet, "/api/stocks/indices", "")
	testutil.Expect(t, rec, http.StatusOK)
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

func TestKisRetriesThrottled(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/tokenP" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
			return
		}
		calls++
		if calls <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`)
			return
		}
		fmt.Fprint(w, `{"rt_cd":"0","output1":{},"output2":[{"stck_bsop_date":"20261120","ovrs_nmix_prpr":"1","ovrs_nmix_oprc":"1","ovrs_nmix_hgpr":"1","ovrs_nmix_lwpr":"1","acml_vol":"0"}]}`)
	}))
	t.Cleanup(srv.Close)
	kis := newKisClient("k", "s", srv.URL)
	kis.gap, kis.throttleWait = 0, 0
	if got, next, err := kis.indexDailyCandles(context.Background(), "SPX", "20261121"); err != nil || len(got) != 1 || next != "" || calls != 3 {
		t.Fatalf("after two EGW00201: %d bars, next %q, err %v, %d calls", len(got), next, err, calls)
	}
	calls = -10 // keep refusing
	if _, _, err := kis.indexDailyCandles(context.Background(), "SPX", "20261121"); !errors.Is(err, errStockUpstream) || calls != -7 {
		t.Fatalf("persistent EGW00201: err %v, %d calls", err, calls+10)
	}
}
