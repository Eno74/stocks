package stocks

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// Made-up tickers, chains and prices; no real quote appears.

// chainQuotes prices calls and puts on forward f, t years out, at strikes from lo to hi by step, with
// the volatility vol gives for a strike; bid and ask sit 2% around the model price.
func chainQuotes(f, t, lo, hi, step float64, vol func(k float64) float64) (calls, puts []optionQuote) {
	for k := lo; k <= hi+1e-9; k += step {
		c, _ := black76(f, k, t, vol(k), true)
		p, _ := black76(f, k, t, vol(k), false)
		calls = append(calls, optionQuote{k, c * 0.98, c * 1.02})
		puts = append(puts, optionQuote{k, p * 0.98, p * 1.02})
	}
	return calls, puts
}

func within(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestImpliedVol(t *testing.T) {
	for _, call := range []bool{true, false} {
		for _, k := range []float64{80, 100, 125} {
			price, _ := black76(100, k, 0.1, 0.42, call)
			if iv, ok := impliedVol(price, 100, k, 0.1, call); !ok || !within(iv, 0.42, 1e-5) {
				t.Errorf("impliedVol(call %v, %v) = %v, %v", call, k, iv, ok)
			}
		}
	}
	// Below intrinsic value or above the forward no volatility prices it.
	for _, price := range []float64{0, 9, 101} {
		if iv, ok := impliedVol(price, 110, 100, 0.1, true); ok {
			t.Errorf("impliedVol(%v) = %v", price, iv)
		}
	}
}

func TestSmileOf(t *testing.T) {
	// A forward of 101.5 (not on a strike) and a smile that falls with the strike: puts dearer than calls.
	f, tt := 101.5, 30.0/365
	vol := func(k float64) float64 { return 0.3 - 0.5*math.Log(k/f) }
	calls, puts := chainQuotes(f, tt, 60, 150, 2.5, vol)
	// One-sided and crossed quotes are left out.
	calls = append(calls, optionQuote{101, 0, 3})
	puts = append(puts, optionQuote{99, 2, 1})
	sm, ok := smileOf(calls, puts, tt)
	if !ok || !within(sm.forward, f, 1e-6) || !within(sm.atm, 0.3, 0.002) || sm.skew == nil {
		t.Fatalf("smile = %+v, %v", sm, ok)
	}
	// The strikes of call delta 0.75 (put delta -0.25) and 0.25 on this smile, found by bisection over
	// the strikes where it stays positive, and the skew they give.
	at := func(delta float64) float64 {
		lo, hi := 50.0, 150.0
		for range 200 {
			k := (lo + hi) / 2
			// The call delta falls as the strike rises.
			if _, d := black76(f, k, tt, vol(k), true); d > delta {
				lo = k
			} else {
				hi = k
			}
		}
		return vol((lo + hi) / 2)
	}
	if want := at(0.75) - at(0.25); !within(*sm.skew, want, 0.003) || want < 0.05 {
		t.Errorf("skew = %v, want %v", *sm.skew, want)
	}

	// Calls only: no forward.
	if _, ok := smileOf(calls, nil, tt); ok {
		t.Error("smile without puts")
	}
	// Nothing priced above the forward.
	var low []optionQuote
	for _, q := range calls {
		if q.strike < 95 {
			low = append(low, q)
		}
	}
	if _, ok := smileOf(low, puts, tt); ok {
		t.Error("smile without calls above the forward")
	}
}

func TestConstantMaturity(t *testing.T) {
	skew := func(v float64) *float64 { return &v }
	a := &optionSmile{t: 20.0 / 365, atm: 0.30, skew: skew(0.02)}
	b := &optionSmile{t: 40.0 / 365, atm: 0.40, skew: skew(0.06)}
	iv, sk, ok := constantMaturity(a, b)
	// Total variance halfway: (0.09*20 + 0.16*40) / 2 over 30 days.
	if want := math.Sqrt((0.09*20 + 0.16*40) / 2 / 30); !ok || !within(iv, want, 1e-12) || sk == nil || !within(*sk, 0.04, 1e-12) {
		t.Errorf("constantMaturity = %v, %v, %v; want %v", iv, sk, ok, want)
	}
	b.skew = nil
	if _, sk, _ := constantMaturity(a, b); sk != nil {
		t.Errorf("skew with one wing = %v", *sk)
	}
	// One expiry stands for 30 days only from 20 to 45 days out.
	for _, tc := range []struct {
		days float64
		ok   bool
	}{{19, false}, {20, true}, {45, true}, {46, false}} {
		s := &optionSmile{t: tc.days / 365, atm: 0.5}
		if iv, _, ok := constantMaturity(nil, s); ok != tc.ok || ok && iv != 0.5 {
			t.Errorf("%v days alone: %v, %v", tc.days, iv, ok)
		}
		if _, _, ok := constantMaturity(s, nil); ok != tc.ok {
			t.Errorf("%v days alone (near): %v", tc.days, ok)
		}
	}
}

func TestStraddleMove(t *testing.T) {
	calls, puts := chainQuotes(100, 0.1, 80, 120, 5, func(float64) float64 { return 0.4 })
	c, _ := black76(100, 100, 0.1, 0.4, true)
	p, _ := black76(100, 100, 0.1, 0.4, false)
	if move, ok := straddleMove(calls, puts); !ok || !within(move, (c+p)/100, 1e-9) {
		t.Errorf("move = %v, %v; want %v", move, ok, (c+p)/100)
	}
	if _, ok := straddleMove(calls, nil); ok {
		t.Error("move without puts")
	}
}

// fakeOptions serves Yahoo's cookie host, crumb and option chains. Each symbol has a close at
// marketTime, expiries and one chain per expiry; the first call without a date answers the nearest.
type fakeOptions struct {
	srv    *httptest.Server
	mu     sync.Mutex
	crumb  string
	books  map[string]fakeBook
	status int
	calls  []string // "cookie", "crumb", "<symbol> <date>"
}

type fakeBook struct {
	price      float64
	marketTime time.Time
	earnings   time.Time
	estimated  bool
	expiries   []string
	chains     map[string][2][]optionQuote // expiry → calls, puts
}

const fakeOptionCookie = "A3=made-up-session"

func newFakeOptions(t *testing.T) *fakeOptions {
	t.Helper()
	f := &fakeOptions{crumb: "crumb-1", books: map[string]fakeBook{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func expiryUnix(date string) int64 {
	d, _ := time.Parse(shared.DateLayout, date)
	return d.Unix()
}

func (f *fakeOptions) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("User-Agent") != yahooUserAgent {
		http.Error(w, "bad agent", http.StatusTooManyRequests)
		return
	}
	switch {
	case r.URL.Path == "/cookie":
		f.calls = append(f.calls, "cookie")
		w.Header().Add("Set-Cookie", fakeOptionCookie+"; Path=/; Secure")
		w.WriteHeader(http.StatusNotFound)
		return
	case r.URL.Path == "/v1/test/getcrumb":
		f.calls = append(f.calls, "crumb")
		if r.Header.Get("Cookie") != fakeOptionCookie {
			http.Error(w, "no cookie", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(f.crumb))
		return
	}
	sym, ok := strings.CutPrefix(r.URL.Path, "/v7/finance/options/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	date := ""
	if v := r.URL.Query().Get("date"); v != "" {
		n, _ := strconv.ParseInt(v, 10, 64)
		date = time.Unix(n, 0).UTC().Format(shared.DateLayout)
	}
	f.calls = append(f.calls, sym+" "+date)
	if r.Header.Get("Cookie") != fakeOptionCookie || r.URL.Query().Get("crumb") != f.crumb {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"finance":{"result":null,"error":{"code":"Unauthorized","description":"Invalid Crumb"}}}`))
		return
	}
	if f.status != 0 {
		http.Error(w, "refused", f.status)
		return
	}
	b, ok := f.books[sym]
	if !ok {
		_, _ = w.Write([]byte(`{"optionChain":{"result":[],"error":null}}`))
		return
	}
	if date == "" {
		date = b.expiries[0]
	}
	contracts := func(qs []optionQuote) []any {
		var out []any
		for _, q := range qs {
			out = append(out, map[string]any{"strike": q.strike, "bid": q.bid, "ask": q.ask, "impliedVolatility": 9.9})
		}
		return out
	}
	var expiries []int64
	for _, e := range b.expiries {
		expiries = append(expiries, expiryUnix(e))
	}
	ch := b.chains[date]
	result := map[string]any{
		"underlyingSymbol": sym, "expirationDates": expiries,
		"quote": map[string]any{"regularMarketPrice": b.price, "regularMarketTime": b.marketTime.Unix(),
			"earningsTimestamp": b.earnings.Add(-91 * 24 * time.Hour).Unix(), "earningsTimestampStart": b.earnings.Unix(),
			"isEarningsDateEstimate": b.estimated},
		"options": []any{map[string]any{"expirationDate": expiryUnix(date), "calls": contracts(ch[0]), "puts": contracts(ch[1])}},
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"optionChain": map[string]any{"result": []any{result}, "error": nil}})
}

func (f *fakeOptions) set(symbol string, b fakeBook) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.books[symbol] = b
}

func (f *fakeOptions) update(fn func(f *fakeOptions)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeOptions) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// flatBook is a symbol at 100 closing on day at 16:00 New York with a flat 30% smile on every expiry,
// and earnings on the given date after the close.
func flatBook(day string, earnings string, expiries ...string) fakeBook {
	at, _ := time.ParseInLocation(shared.DateLayout, day, newYork)
	release, _ := time.ParseInLocation(shared.DateLayout, earnings, newYork)
	b := fakeBook{price: 100, marketTime: at.Add(16 * time.Hour), earnings: release.Add(16*time.Hour + 5*time.Minute),
		expiries: expiries, chains: map[string][2][]optionQuote{}}
	for _, e := range expiries {
		calls, puts := chainQuotes(100, float64(dayDiff(day, e))/365, 50, 150, 5, func(float64) float64 { return 0.3 })
		b.chains[e] = [2][]optionQuote{calls, puts}
	}
	return b
}

func optionsTestServer(t *testing.T) (*Server, http.Handler, *fakeOptions, int64) {
	t.Helper()
	f := newFakeOptions(t)
	t.Setenv("YAHOO_BASE_URL", f.srv.URL)
	s, h, _, _ := stocksTestServer(t, false, false)
	s.options = newOptionCollector(s)
	s.options.cookieURL, s.options.gap = f.srv.URL+"/cookie", 0
	var uid int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = 'a@example.com'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return s, h, f, uid
}

func TestOptionCollector(t *testing.T) {
	s, h, f, uid := optionsTestServer(t)
	ctx := context.Background()
	buf := captureLog(t)
	// Z9NL has no options listed; the domestic code is not asked for.
	replaceWatchlist(t, s, uid, "Z9ZT", "Z9.B", "Z9NL", "0DEMO1")
	day := "2026-11-18" // a Wednesday
	expiries := []string{"2026-11-20", "2026-12-04", "2026-12-11", "2026-12-24", "2027-01-15"}
	f.set("Z9ZT", flatBook(day, "2026-12-15", expiries...))
	// Earnings after the last listed expiry: a date but no move.
	f.set("Z9-B", flatBook(day, "2027-01-20", expiries...))
	now := time.Date(2026, 11, 18, 21, 0, 0, 0, newYork)
	s.options.collect(ctx, now)

	// In symbol order, each the first chain, then 12-11 and 12-24 around 30 days; for Z9ZT 12-24 is also
	// the first expiry after its earnings.
	calls := f.takeCalls()
	want := []string{"cookie", "crumb", "Z9-B ", "Z9-B 2026-12-11", "Z9-B 2026-12-24", "Z9NL ", "Z9ZT ", "Z9ZT 2026-12-11", "Z9ZT 2026-12-24"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	var got StockOptions
	getStocksJSON(t, h, "/api/stocks/options?symbol=Z9ZT", &got)
	if !got.Covered || !got.Tracked || len(got.Snapshots) != 1 {
		t.Fatalf("options = %+v", got)
	}
	o := got.Snapshots[0]
	c, _ := black76(100, 100, 36.0/365, 0.3, true)
	p, _ := black76(100, 100, 36.0/365, 0.3, false)
	if o.Date != day || o.Price != 100 || !within(o.IV, 0.3, 0.001) || o.Skew == nil || !within(*o.Skew, 0, 0.001) ||
		o.EarningsDate == nil || *o.EarningsDate != "2026-12-15" || o.EarningsEstimated ||
		o.MoveExpiry == nil || *o.MoveExpiry != "2026-12-24" || o.Move == nil || !within(*o.Move, (c+p)/100, 1e-6) {
		t.Fatalf("snapshot = %+v", o)
	}
	getStocksJSON(t, h, "/api/stocks/options?symbol=Z9.B", &got)
	if len(got.Snapshots) != 1 || got.Snapshots[0].EarningsDate == nil || got.Snapshots[0].Move != nil || got.Snapshots[0].MoveExpiry != nil {
		t.Fatalf("Z9.B = %+v", got)
	}
	if !strings.Contains(buf.String(), "options 2026-11-18: 3 symbols, 2 stored, 1 skipped") || strings.Contains(buf.String(), "Z9ZT") {
		t.Errorf("log = %q", buf.String())
	}

	// The same day again (a restart): nothing asked but the listing-less symbol.
	s.options.collect(ctx, now.Add(time.Hour))
	if calls := f.takeCalls(); len(calls) != 1 || calls[0] != "Z9NL " {
		t.Errorf("second run calls = %v", calls)
	}

	// A restart the next morning finds the live session's quotes: the 18th is settled but not refetched,
	// the 19th is not settled yet.
	s.options.collect(ctx, time.Date(2026, 11, 19, 10, 0, 0, 0, newYork))
	if calls := f.takeCalls(); len(calls) != 1 {
		t.Errorf("next morning calls = %v", calls)
	}

	// The next evening Yahoo has rotated the crumb: one new session, then the chains.
	f.update(func(f *fakeOptions) {
		f.crumb = "crumb-2"
		// Z9.B's quote stays the 18th's (a halt): skipped.
		f.books["Z9ZT"] = flatBook("2026-11-19", "2026-12-15", expiries...)
	})
	s.options.collect(ctx, time.Date(2026, 11, 19, 21, 0, 0, 0, newYork))
	calls = f.takeCalls()
	if len(calls) < 4 || calls[0] != "Z9-B " || calls[1] != "cookie" || calls[2] != "crumb" || calls[3] != "Z9-B " {
		t.Errorf("rotated crumb calls = %v", calls)
	}
	getStocksJSON(t, h, "/api/stocks/options?symbol=Z9ZT", &got)
	if len(got.Snapshots) != 2 || got.Snapshots[1].Date != "2026-11-19" {
		t.Errorf("after the 19th: %+v", got.Snapshots)
	}
	getStocksJSON(t, h, "/api/stocks/options?symbol=Z9.B", &got)
	if len(got.Snapshots) != 1 {
		t.Errorf("stale Z9.B stored: %+v", got.Snapshots)
	}

	// A Saturday is no trading day: nothing asked.
	s.options.collect(ctx, time.Date(2026, 11, 21, 21, 0, 0, 0, newYork))
	if calls := f.takeCalls(); len(calls) != 0 {
		t.Errorf("Saturday calls = %v", calls)
	}

	// Yahoo failing: logged once, the run ends, and the next success says so.
	buf.Reset()
	f.update(func(f *fakeOptions) { f.status = http.StatusInternalServerError })
	s.options.collect(ctx, time.Date(2026, 11, 20, 21, 0, 0, 0, newYork))
	s.options.collect(ctx, time.Date(2026, 11, 20, 22, 0, 0, 0, newYork))
	if n := strings.Count(buf.String(), "skipped until Yahoo answers again"); n != 1 {
		t.Errorf("failure logged %d times: %q", n, buf.String())
	}
	if calls := f.takeCalls(); len(calls) != 2 {
		t.Errorf("failing runs asked %v", calls)
	}
	f.update(func(f *fakeOptions) { f.status = 0 })
	s.options.collect(ctx, time.Date(2026, 11, 20, 23, 0, 0, 0, newYork))
	if !strings.Contains(buf.String(), "Yahoo answering again") {
		t.Errorf("recovery not logged: %q", buf.String())
	}

	// A symbol off the watchlist loses its rows.
	replaceWatchlist(t, s, uid, "Z9.B")
	f.takeCalls()
	s.options.collect(ctx, time.Date(2026, 11, 23, 21, 0, 0, 0, newYork))
	if n := countRows(t, s, "stock_option_snapshots", "Z9ZT"); n != 0 {
		t.Errorf("Z9ZT rows after removal = %d", n)
	}
	getStocksJSON(t, h, "/api/stocks/options?symbol=Z9ZT", &got)
	if got.Tracked || len(got.Snapshots) != 0 {
		t.Errorf("removed Z9ZT = %+v", got)
	}
}

func TestStockOptionsHandler(t *testing.T) {
	_, h, _, _ := optionsTestServer(t)
	var got StockOptions
	getStocksJSON(t, h, "/api/stocks/options?symbol=005930", &got)
	if got.Covered || got.Tracked || got.Snapshots == nil || len(got.Snapshots) != 0 {
		t.Errorf("domestic = %+v", got)
	}
	rec := testutil.Do(h, http.MethodGet, "/api/stocks/options?symbol=bad%20symbol", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad symbol status = %d", rec.Code)
	}
}
