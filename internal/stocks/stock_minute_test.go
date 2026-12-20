package stocks

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// fakeMinutes is a fake Toss that serves one-minute candles of a few symbols, fakeMinutePage at a time.
type fakeMinutes struct {
	*fakeBroker
	mu   sync.Mutex
	bars map[string][]time.Time // newest first
}

const fakeMinutePage = 4

func (f *fakeMinutes) add(symbol string, at ...time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range at {
		f.bars[symbol] = append([]time.Time{t}, f.bars[symbol]...)
	}
}

// page answers like Toss: bars at or before before ("" is the newest), newest first, and the cursor of
// the next older bar; ok is false for a symbol it does not list.
func (f *fakeMinutes) page(symbol, before string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bars, ok := f.bars[symbol]
	if !ok {
		return "", false
	}
	var limit time.Time
	if before != "" {
		limit, _ = time.Parse(time.RFC3339, before)
	}
	var out []string
	next := "null"
	for _, t := range bars {
		if !limit.IsZero() && t.After(limit) {
			continue
		}
		if len(out) == fakeMinutePage {
			next = fmt.Sprintf("%q", t.Format(time.RFC3339))
			break
		}
		// open = minute of day, so merged bars show which minutes they took.
		m := float64(t.Hour()*60 + t.Minute())
		out = append(out, tossCandleJSON(t.Format(time.RFC3339), m, m+0.5, m-0.5, m+0.25, 10))
	}
	return `{"candles":[` + strings.Join(out, ",") + `],"nextBefore":` + next + `}`, true
}

func minuteTestServer(t *testing.T) (http.Handler, *fakeMinutes) {
	t.Helper()
	f := &fakeMinutes{bars: map[string][]time.Time{}}
	f.fakeBroker = newFakeBroker(t, func(b *fakeBroker, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprintf(w, `{"access_token":"toss-%d","expires_in":3600}`, b.issue())
			return
		}
		if !b.admit(w, r, func(n int) string { return fmt.Sprintf("Bearer toss-%d", n) }) {
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/candles" || q.Get("interval") != "1m" || q.Get("count") != "200" {
			t.Errorf("unexpected toss call %s %v", r.URL.Path, q)
			http.NotFound(w, r)
			return
		}
		page, ok := f.page(q.Get("symbol"), q.Get("before"))
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"requestId":"r","code":"not-found","message":"no"}}`)
			return
		}
		fmt.Fprintf(w, `{"result":%s}`, page)
	})
	t.Setenv("TOSS_CLIENT_ID", "tid")
	t.Setenv("TOSS_CLIENT_SECRET", "tsecret")
	t.Setenv("TOSS_BASE_URL", f.srv.URL)
	t.Setenv("KIS_APP_KEY", "")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	return h, f
}

// minutesFrom is n one-minute bars from start.
func minutesFrom(start time.Time, n int) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = start.Add(time.Duration(i) * time.Minute)
	}
	return out
}

func kst(day, hour, minute int) time.Time {
	return time.Date(2026, 11, day, hour, minute, 0, 0, time.FixedZone("KST", 9*3600))
}

func TestMinuteCandles(t *testing.T) {
	h, toss := minuteTestServer(t)
	// Two KR trading dates of ten bars, 09:00–09:09.
	toss.add("005930", minutesFrom(kst(24, 9, 0), 10)...)
	toss.add("005930", minutesFrom(kst(25, 9, 0), 10)...)

	var one []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=1m", &one)
	if len(one) != 10 || one[0].Date != "2026-11-25" || one[0].At != "2026-11-25T09:00:00+09:00" || one[9].At != "2026-11-25T09:09:00+09:00" {
		t.Fatalf("1m of one day = %+v", one)
	}
	// The newest date is complete once a bar of the day before shows up: three pages of four.
	if got := toss.callCount("/api/v1/candles"); got != 3 {
		t.Fatalf("pages for one day = %d, want 3", got)
	}

	var fives []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=5m&days=2", &fives)
	if len(fives) != 4 || fives[0].Date != "2026-11-24" || fives[3].At != "2026-11-25T09:05:00+09:00" {
		t.Fatalf("5m of two days = %+v", fives)
	}
	// 09:05–09:09: open of 09:05, close of 09:09, extremes of all five, volumes summed.
	if b := fives[3]; b.Open != 545 || b.Close != 549.25 || b.High != 549.5 || b.Low != 544.5 || b.Volume != 50 {
		t.Fatalf("merged bar = %+v", b)
	}
	// Older pages are fetched only to the start of the oldest asked date (and Toss's end).
	if got := toss.callCount("/api/v1/candles"); got != 5 {
		t.Fatalf("pages after two days = %d, want 5", got)
	}

	// Within minuteTTL a request is served from memory.
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=15m", &fives)
	if got := toss.callCount("/api/v1/candles"); got != 5 || len(fives) != 1 || fives[0].At != "2026-11-25T09:00:00+09:00" {
		t.Fatalf("cached 15m = %+v after %d pages", fives, got)
	}
}

func TestMinuteCandlesRefresh(t *testing.T) {
	_, toss := minuteTestServer(t)
	toss.add("005930", minutesFrom(kst(25, 9, 0), 10)...)
	st := newStocksService(envBrokers())
	ctx := t.Context()
	if _, err := st.minuteCandles(ctx, "005930", 1, 1); err != nil {
		t.Fatal(err)
	}
	calls := toss.callCount("/api/v1/candles")
	// A new minute and a revised last bar: one newest page reaches the cached bars again.
	toss.add("005930", kst(25, 9, 10))
	st.minutes["005930"].fetched = time.Now().Add(-minuteTTL)
	got, err := st.minuteCandles(ctx, "005930", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 11 || got[10].At != "2026-11-25T09:10:00+09:00" || got[0].At != "2026-11-25T09:00:00+09:00" {
		t.Fatalf("refreshed = %+v", got)
	}
	if n := toss.callCount("/api/v1/candles") - calls; n != 1 {
		t.Fatalf("refresh pages = %d, want 1", n)
	}

	// A gap wider than a page pages back until it meets the cached bars.
	toss.add("005930", minutesFrom(kst(25, 9, 11), 9)...)
	st.minutes["005930"].fetched = time.Now().Add(-minuteTTL)
	calls = toss.callCount("/api/v1/candles")
	got, err = st.minuteCandles(ctx, "005930", 5, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[3].At != "2026-11-25T09:15:00+09:00" || got[3].Volume != 50 {
		t.Fatalf("after gap = %+v", got)
	}
	if n := toss.callCount("/api/v1/candles") - calls; n != 3 {
		t.Fatalf("gap pages = %d, want 3", n)
	}
}

func TestMinuteCandlesUSTradingDate(t *testing.T) {
	h, toss := minuteTestServer(t)
	// 06:00 KST is 16:00 New York (the 24th's regular close); 10:30 KST is 20:30, the 25th's first minutes.
	toss.add("AAPL", kst(25, 6, 0), kst(25, 10, 30), kst(25, 10, 31))
	var got []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=AAPL&interval=1m", &got)
	if len(got) != 2 || got[0].Date != "2026-11-25" || got[0].At != "2026-11-24T20:30:00-05:00" {
		t.Fatalf("US day = %+v", got)
	}
}

func TestMinuteCandlesRequests(t *testing.T) {
	h, toss := minuteTestServer(t)
	for _, target := range []string{
		"/api/stocks/candles?symbol=005930&interval=1m&days=0",
		"/api/stocks/candles?symbol=005930&interval=1m&days=6",
		"/api/stocks/candles?symbol=005930&interval=1m&days=x",
		"/api/stocks/candles?symbol=005930&interval=30m",
	} {
		testutil.Expect(t, testutil.Do(h, http.MethodGet, target, ""), http.StatusBadRequest)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/candles?symbol=ZZZZ&interval=1m", ""), http.StatusNotFound)
	if n := toss.callCount("/api/v1/candles"); n != 1 {
		t.Fatalf("toss calls = %d", n)
	}
}
