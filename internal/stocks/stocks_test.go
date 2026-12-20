package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// fakeBroker records what a fake Toss or KIS server received.
type fakeBroker struct {
	srv     *httptest.Server
	mu      sync.Mutex
	tokens  int
	revoke  int // upcoming API calls answered 401 even with a valid token
	headers map[string]http.Header
	calls   map[string]int  // admitted-or-refused API requests per path
	fail    map[string]bool // paths answered 500 with a body that must never reach our clients
}

func newFakeBroker(t *testing.T, handler func(*fakeBroker, http.ResponseWriter, *http.Request)) *fakeBroker {
	f := &fakeBroker{headers: map[string]http.Header{}, calls: map[string]int{}, fail: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(f, w, r) }))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBroker) failPath(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[path] = true
}

func (f *fakeBroker) header(path string) http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headers[path]
}

func (f *fakeBroker) callCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func (f *fakeBroker) tokenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens
}

func (f *fakeBroker) issue() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens++
	return f.tokens
}

// admit records the request and answers 401/500 when the token is stale or the path should fail.
func (f *fakeBroker) admit(w http.ResponseWriter, r *http.Request, validAuth func(tokens int) string) bool {
	f.mu.Lock()
	f.headers[r.URL.Path] = r.Header.Clone()
	f.calls[r.URL.Path]++
	revoked := f.revoke > 0
	if revoked {
		f.revoke--
	}
	valid := validAuth(f.tokens)
	failing := f.fail[r.URL.Path]
	f.mu.Unlock()
	if revoked || r.Header.Get("Authorization") != valid {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"requestId":"r","code":"token-revoked","message":"secret-upstream"}}`)
		return false
	}
	if failing {
		http.Error(w, "secret-upstream", http.StatusInternalServerError)
		return false
	}
	return true
}

func tossCandleJSON(ts string, open, high, low, closePrice, volume float64) string {
	return fmt.Sprintf(`{"timestamp":%q,"openPrice":"%v","highPrice":"%v","lowPrice":"%v","closePrice":"%v","volume":"%v","currency":"KRW"}`,
		ts, open, high, low, closePrice, volume)
}

func candlePage(candles ...string) string {
	return `{"candles":[` + strings.Join(candles, ",") + `],"nextBefore":null}`
}

var fakeTossStocks = map[string]string{
	"005930": `{"symbol":"005930","name":"삼성전자","market":"KOSPI","currency":"KRW","status":"ACTIVE"}`,
	"AAPL":   `{"symbol":"AAPL","name":"애플","market":"NASDAQ","currency":"USD","status":"ACTIVE"}`,
}

var fakeTossPrices = map[string]string{
	"005930": `{"symbol":"005930","timestamp":"2026-11-18T10:00:00+09:00","lastPrice":"71200","currency":"KRW"}`,
	"AAPL":   `{"symbol":"AAPL","timestamp":"2026-11-18T01:00:00+09:00","lastPrice":"189.50","currency":"USD"}`,
}

// fakeTossDaily is ten weekdays, 2026-11-02 (Mon) to 2026-11-13 (Fri), newest first.
func fakeTossDaily() string {
	var bars []string
	for _, day := range []int{13, 12, 11, 10, 9, 6, 5, 4, 3, 2} {
		i := float64(day)
		bars = append(bars, tossCandleJSON(fmt.Sprintf("2026-11-%02dT00:00:00+09:00", day), 100+i, 110+i, 90+i, 105+i, 1000))
	}
	return candlePage(bars...)
}

func pickJSON(table map[string]string, symbols string) string {
	var out []string
	for _, s := range strings.Split(symbols, ",") {
		if v, ok := table[s]; ok {
			out = append(out, v)
		}
	}
	return "[" + strings.Join(out, ",") + "]"
}

func newFakeToss(t *testing.T) *fakeBroker {
	return newFakeTossFor(t, "tid", "tsecret")
}

// newFakeTossFor is a fake Toss that issues tokens to one client ID and secret.
func newFakeTossFor(t *testing.T, id, secret string) *fakeBroker {
	return newFakeBroker(t, func(f *fakeBroker, w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/oauth2/token" {
			if r.Method != http.MethodPost || r.FormValue("grant_type") != "client_credentials" ||
				r.FormValue("client_id") != id || r.FormValue("client_secret") != secret {
				t.Errorf("toss token request %s %v", r.Method, r.Form)
			}
			fmt.Fprintf(w, `{"access_token":"toss-%d","token_type":"Bearer","expires_in":3600}`, f.issue())
			return
		}
		// Every Toss call must be a market-data read: account, holding and order paths fall to the default.
		if r.Method != http.MethodGet {
			t.Errorf("toss %s %s: only reads are allowed", r.Method, path)
			http.Error(w, "no", http.StatusMethodNotAllowed)
			return
		}
		if !f.admit(w, r, func(n int) string { return fmt.Sprintf("Bearer toss-%d", n) }) {
			return
		}
		q := r.URL.Query()
		result := func(v string) { fmt.Fprintf(w, `{"result":%s}`, v) }
		switch path {
		case "/api/v1/stocks":
			result(pickJSON(fakeTossStocks, q.Get("symbols")))
		case "/api/v1/prices":
			result(pickJSON(fakeTossPrices, q.Get("symbols")))
		case "/api/v1/candles":
			switch {
			case q.Get("interval") != "1d":
				t.Errorf("candles interval %q", q.Get("interval"))
			case q.Get("symbol") == "005930" && q.Get("count") == "2":
				result(candlePage(tossCandleJSON("2026-11-18T00:00:00+09:00", 70000, 71500, 69900, 71200, 100),
					tossCandleJSON("2026-11-17T00:00:00+09:00", 69000, 70500, 68900, 70000, 100)))
			case q.Get("symbol") == "005930":
				result(fakeTossDaily())
			case q.Get("symbol") == "AAPL":
				result(candlePage(tossCandleJSON("2026-11-16T14:00:00+09:00", 188, 191, 187, 190, 100),
					tossCandleJSON("2026-11-13T14:00:00+09:00", 184, 186, 183, 185, 100)))
			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"requestId":"r","code":"not-found","message":"no"}}`)
			}
		case "/api/v1/market-indicators/prices":
			if q.Get("symbols") != "KOSPI,KOSDAQ" {
				t.Errorf("indicator symbols %q", q.Get("symbols"))
			}
			result(`[{"symbol":"KOSPI","timestamp":"2026-11-18T10:00:00+09:00","lastPrice":"2600.50"},
				{"symbol":"KOSDAQ","timestamp":"2026-11-18T10:00:00+09:00","lastPrice":"850.25"}]`)
		case "/api/v1/market-indicators/KOSPI/candles":
			result(candlePage(tossCandleJSON("2026-11-18T00:00:00+09:00", 1, 1, 1, 2600.5, 1), tossCandleJSON("2026-11-17T00:00:00+09:00", 1, 1, 1, 2580, 1)))
		case "/api/v1/market-indicators/KOSDAQ/candles":
			result(candlePage(tossCandleJSON("2026-11-18T00:00:00+09:00", 1, 1, 1, 850.25, 1), tossCandleJSON("2026-11-17T00:00:00+09:00", 1, 1, 1, 860.25, 1)))
		case "/api/v1/exchange-rate":
			if q.Get("baseCurrency") != "USD" || q.Get("quoteCurrency") != "KRW" {
				t.Errorf("exchange-rate query %v", q)
			}
			result(`{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1401","midRate":"1400.5"}`)
		case "/api/v1/stocks/all":
			switch q.Get("market") {
			case "KOSPI":
				result(`[{"symbol":"005930","name":"삼성전자"},{"symbol":"005935","name":"삼성전자우"}]`)
			case "NASDAQ":
				result(`[{"symbol":"AAPL","name":"애플"}]`)
			default:
				result(`[]`)
			}
		default:
			t.Errorf("unexpected toss path %s", path)
			http.NotFound(w, r)
		}
	})
}

var fakeKisIndices = map[string]string{
	"SPX":  `{"ovrs_nmix_prpr":"5900.10","ovrs_nmix_prdy_vrss":"12.30","prdy_vrss_sign":"5","prdy_ctrt":"0.21"}`,
	"COMP": `{"ovrs_nmix_prpr":"19000.00","ovrs_nmix_prdy_vrss":"45.00","prdy_vrss_sign":"2","prdy_ctrt":"0.24"}`,
	".DJI": `{"ovrs_nmix_prpr":"44000.00","ovrs_nmix_prdy_vrss":"0.00","prdy_vrss_sign":"3","prdy_ctrt":"0.00"}`,
}

// fakeKisFirstDay and fakeKisLastDay bound the fake KIS daily index bars: every weekday, close = the
// number of weekdays since fakeKisFirstDay (1-based) plus the index's base.
var (
	fakeKisFirstDay = time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)
	fakeKisLastDay  = time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	fakeKisBase     = map[string]float64{"SPX": 0, "COMP": 10000, ".DJI": 20000}
)

// fakeKisChart answers the daily chart the way KIS does: up to kisIndexPageSize weekday bars between
// FID_INPUT_DATE_1 and FID_INPUT_DATE_2, newest first.
func fakeKisChart(t *testing.T, q url.Values) string {
	from, err1 := time.Parse(kisDay, q.Get("FID_INPUT_DATE_1"))
	to, err2 := time.Parse(kisDay, q.Get("FID_INPUT_DATE_2"))
	if err1 != nil || err2 != nil || q.Get("FID_PERIOD_DIV_CODE") != "D" || q.Get("FID_COND_MRKT_DIV_CODE") != "N" {
		t.Errorf("kis chart query %v", q)
		return "[]"
	}
	var rows []string
	n := 0
	for d := fakeKisFirstDay; !d.After(fakeKisLastDay); d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		n++
		if d.Before(from) || d.After(to) {
			continue
		}
		v := fakeKisBase[q.Get("FID_INPUT_ISCD")] + float64(n)
		rows = append([]string{fmt.Sprintf(`{"stck_bsop_date":"%s","ovrs_nmix_prpr":"%v","ovrs_nmix_oprc":"%v","ovrs_nmix_hgpr":"%v","ovrs_nmix_lwpr":"%v","acml_vol":"0","mod_yn":"N"}`,
			d.Format(kisDay), v, v, v+1, v-1)}, rows...)
	}
	return "[" + strings.Join(rows[:min(len(rows), kisIndexPageSize)], ",") + "]"
}

func newFakeKIS(t *testing.T) *fakeBroker {
	return newFakeBroker(t, func(f *fakeBroker, w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/oauth2/tokenP" {
			var in map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&in) != nil || in["appkey"] != "kkey" || in["appsecret"] != "ksecret" {
				t.Errorf("kis token request %s", r.Method)
			}
			f.issue()
			fmt.Fprint(w, `{"access_token":"kis-tok","token_type":"Bearer","expires_in":86400}`)
			return
		}
		// Only market-data quotations may be called: no account, balance, fill or order path.
		trs := map[string]string{kisIndexPath: kisIndexTR, kisOpinionPath: kisOpinionTR, kisEstimatePath: kisEstimateTR,
			kisDomesticPricePath: kisDomesticPriceTR, kisOverseasDetailPath: kisOverseasDetailTR, kisRightsPath: kisRightsTR,
			kisInvestorFlowPath: kisInvestorFlowTR, kisShortSalePath: kisShortSaleTR, kisLendingPath: kisLendingTR}
		if r.Method != http.MethodGet || trs[path] == "" {
			t.Errorf("kis %s %s: only market-data quotations are allowed", r.Method, path)
			http.NotFound(w, r)
			return
		}
		if !f.admit(w, r, func(int) string { return "Bearer kis-tok" }) {
			return
		}
		q := r.URL.Query()
		if r.Header.Get("tr_id") != trs[path] || q.Has("CANO") || q.Has("ACNT_PRDT_CD") {
			t.Errorf("kis %s tr_id %q query %v", path, r.Header.Get("tr_id"), q)
		}
		switch path {
		case kisOpinionPath:
			fmt.Fprint(w, fakeKisOpinions(t, q))
			return
		case kisEstimatePath:
			fmt.Fprint(w, fakeKisEstimate(q.Get("SHT_CD")))
			return
		case kisDomesticPricePath, kisOverseasDetailPath, kisRightsPath:
			fakeKisFundamentals(t, w, r)
			return
		case kisInvestorFlowPath, kisShortSalePath, kisLendingPath:
			fmt.Fprint(w, fakeKisFlows(t, r))
			return
		}
		out, ok := fakeKisIndices[q.Get("FID_INPUT_ISCD")]
		if !ok {
			out = `{}`
		}
		fmt.Fprintf(w, `{"rt_cd":"0","msg_cd":"MCA00000","output1":%s,"output2":%s}`, out, fakeKisChart(t, q))
	})
}

// stocksTestServer starts fake Toss and KIS servers; withToss and withKIS decide which are configured.
func stocksTestServer(t *testing.T, withToss, withKIS bool) (*Server, http.Handler, *fakeBroker, *fakeBroker) {
	t.Helper()
	toss, kis := newFakeToss(t), newFakeKIS(t)
	id, secret, key, ksecret := "", "", "", ""
	if withToss {
		id, secret = "tid", "tsecret"
	}
	if withKIS {
		key, ksecret = "kkey", "ksecret"
	}
	t.Setenv("TOSS_CLIENT_ID", id)
	t.Setenv("TOSS_CLIENT_SECRET", secret)
	t.Setenv("TOSS_BASE_URL", toss.srv.URL)
	t.Setenv("KIS_APP_KEY", key)
	t.Setenv("KIS_APP_SECRET", ksecret)
	t.Setenv("KIS_BASE_URL", kis.srv.URL)
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	if s.stocks.toss != nil {
		s.stocks.toss.universeGap = 0
	}
	if s.stocks.kis != nil {
		s.stocks.kis.gap = 0
	}
	return s, h, toss, kis
}

func getStocksJSON(t *testing.T, h http.Handler, target string, out any) {
	t.Helper()
	rec := testutil.Do(h, http.MethodGet, target, "")
	testutil.Expect(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("%s: %v (%s)", target, err, rec.Body.String())
	}
}

func near(got *float64, want float64) bool {
	return got != nil && math.Abs(*got-want) < 1e-6*math.Max(1, math.Abs(want))
}

func TestStockQuotes(t *testing.T) {
	_, h, toss, _ := stocksTestServer(t, true, false)
	var quotes []StockQuote
	getStocksJSON(t, h, "/api/stocks/quotes?symbols=005930,AAPL,ZZZZ", &quotes)
	if len(quotes) != 2 || quotes[0].Symbol != "005930" || quotes[1].Symbol != "AAPL" {
		t.Fatalf("quotes = %+v", quotes)
	}
	kr, us := quotes[0], quotes[1]
	if kr.Name != "삼성전자" || kr.Currency != "KRW" || kr.Price != 71200 || !near(kr.PreviousClose, 70000) ||
		!near(kr.Change, 1200) || !near(kr.ChangeRate, 1200.0/70000*100) || kr.At == nil {
		t.Fatalf("005930 = %+v", kr)
	}
	// 01:00 KST on 11-18 is 11:00 on 11-17 in New York, so the 11-16 close is the previous one.
	if us.Currency != "USD" || us.Price != 189.5 || !near(us.PreviousClose, 190) || !near(us.Change, -0.5) || !near(us.ChangeRate, -0.5/190*100) {
		t.Fatalf("AAPL = %+v", us)
	}
	getStocksJSON(t, h, "/api/stocks/quotes?symbols=AAPL", &quotes)
	if n := toss.tokenCount(); n != 1 {
		t.Fatalf("token issued %d times, want 1", n)
	}
	for _, q := range []string{"", "aapl", "AAPL,AAPL", "AAPL,,005930", strings.Repeat("A,", 100) + "B"} {
		testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/quotes?symbols="+q, ""), http.StatusBadRequest)
	}
}

func TestStockQuotesReissueTokenOn401(t *testing.T) {
	_, h, toss, _ := stocksTestServer(t, true, false)
	toss.mu.Lock()
	toss.revoke = 1
	toss.mu.Unlock()
	var quotes []StockQuote
	getStocksJSON(t, h, "/api/stocks/quotes?symbols=005930", &quotes)
	if len(quotes) != 1 || toss.tokenCount() != 2 {
		t.Fatalf("quotes = %+v, tokens = %d", quotes, toss.tokenCount())
	}
}

func TestStocksNotConfigured(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, false, false)
	for _, target := range []string{"/api/stocks/quotes?symbols=AAPL", "/api/stocks/candles?symbol=AAPL&interval=day", "/api/stocks/search?q=AAPL"} {
		rec := testutil.Do(h, http.MethodGet, target, "")
		testutil.Expect(t, rec, http.StatusServiceUnavailable)
		if got := strings.TrimSpace(rec.Body.String()); got != stocksNotConfigured {
			t.Fatalf("%s body = %q", target, got)
		}
	}
	var indices []MarketIndex
	getStocksJSON(t, h, "/api/stocks/indices", &indices)
	if len(indices) != 5 {
		t.Fatalf("indices = %+v", indices)
	}
	for _, it := range indices {
		if it.Error == nil || *it.Error != "not-configured" || it.Value != nil {
			t.Fatalf("index %s = %+v", it.Code, it)
		}
	}
}

func TestStockUpstreamBodyHidden(t *testing.T) {
	_, h, toss, _ := stocksTestServer(t, true, false)
	toss.failPath("/api/v1/prices")
	rec := testutil.Do(h, http.MethodGet, "/api/stocks/quotes?symbols=005930", "")
	testutil.Expect(t, rec, http.StatusBadGateway)
	if got := rec.Body.String(); strings.Contains(got, "secret-upstream") || strings.TrimSpace(got) != stocksUpstreamFailed {
		t.Fatalf("body = %q", got)
	}
}

func TestStockCandles(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, true, false)
	var weeks []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=week", &weeks)
	want := []StockCandle{
		{Date: "2026-11-02", Open: 102, High: 116, Low: 92, Close: 111, Volume: 5000},
		{Date: "2026-11-09", Open: 109, High: 123, Low: 99, Close: 118, Volume: 5000},
	}
	if len(weeks) != 2 || weeks[0] != want[0] || weeks[1] != want[1] {
		t.Fatalf("weeks = %+v", weeks)
	}
	var days []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=day", &days)
	if len(days) != 10 || days[0].Date != "2026-11-02" || days[9].Date != "2026-11-13" {
		t.Fatalf("days = %+v", days)
	}
	var months []StockCandle
	getStocksJSON(t, h, "/api/stocks/candles?symbol=005930&interval=month", &months)
	if len(months) != 1 || months[0].Open != 102 || months[0].Close != 118 || months[0].Volume != 10000 {
		t.Fatalf("months = %+v", months)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/candles?symbol=ZZZZ&interval=day", ""), http.StatusNotFound)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/candles?symbol=005930&interval=year", ""), http.StatusBadRequest)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/candles?symbol=aapl&interval=day", ""), http.StatusBadRequest)
}

func TestMarketIndices(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, true, true)
	var indices []MarketIndex
	getStocksJSON(t, h, "/api/stocks/indices", &indices)
	codes := make([]string, len(indices))
	for i, it := range indices {
		codes[i] = it.Code
		if it.Error != nil {
			t.Fatalf("index %s error %s", it.Code, *it.Error)
		}
	}
	if strings.Join(codes, ",") != "KOSPI,KOSDAQ,SPX,COMP,DJI" {
		t.Fatalf("codes = %v", codes)
	}
	if kospi := indices[0]; !near(kospi.Value, 2600.5) || !near(kospi.Change, 20.5) || kospi.At == nil {
		t.Fatalf("KOSPI = %+v", kospi)
	}
	if kosdaq := indices[1]; !near(kosdaq.Change, -10) {
		t.Fatalf("KOSDAQ = %+v", kosdaq)
	}
	if spx := indices[2]; !near(spx.Value, 5900.1) || !near(spx.Change, -12.3) || !near(spx.ChangeRate, -0.21) || spx.At != nil {
		t.Fatalf("SPX = %+v", spx)
	}
	if comp := indices[3]; !near(comp.Change, 45) {
		t.Fatalf("COMP = %+v", comp)
	}
	if dji := indices[4]; !near(dji.Value, 44000) {
		t.Fatalf("DJI = %+v", dji)
	}
}

func TestMarketIndicesWithoutKIS(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, true, false)
	var indices []MarketIndex
	getStocksJSON(t, h, "/api/stocks/indices", &indices)
	if len(indices) != 5 || indices[0].Error != nil || !near(indices[0].Value, 2600.5) || indices[1].Error != nil {
		t.Fatalf("domestic = %+v", indices)
	}
	for _, it := range indices[2:] {
		if it.Error == nil || *it.Error != "not-configured" {
			t.Fatalf("index %s = %+v", it.Code, it)
		}
	}
}

// Broker linking, holdings, trade records and rules were withdrawn before this service was split
// from the dashboard: it has neither their routes nor their tables.
func TestWithdrawnStockRoutesAreGone(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, true, true)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/stocks/links", ""},
		{http.MethodPut, "/api/stocks/links/toss", `{"appKey":"k","appSecret":"s","account":""}`},
		{http.MethodDelete, "/api/stocks/links/toss", ""},
		{http.MethodGet, "/api/stocks/portfolio", ""},
		{http.MethodGet, "/api/stocks/trades", ""},
		{http.MethodGet, "/api/stocks/accounts", ""},
		{http.MethodPost, "/api/stocks/accounts", `{"name":"a"}`},
		{http.MethodPatch, "/api/stocks/accounts/1", `{"name":"b"}`},
		{http.MethodDelete, "/api/stocks/accounts/1", ""},
		{http.MethodPost, "/api/stocks/manual-trades", `{"accountId":1,"date":"2026-11-02","symbol":"AAPL","side":"sell","quantity":1,"price":100,"fee":0}`},
		{http.MethodPatch, "/api/stocks/manual-trades/1", `{"accountId":1,"date":"2026-11-02","symbol":"AAPL","side":"buy","quantity":2,"price":100,"fee":0}`},
		{http.MethodDelete, "/api/stocks/manual-trades/1", ""},
		{http.MethodGet, "/api/stocks/rules", ""},
		{http.MethodPost, "/api/stocks/rules", `{"kind":"weightCap","symbol":null,"value":30,"cash":null}`},
		{http.MethodPatch, "/api/stocks/rules/1", `{"kind":"stopLoss","symbol":null,"value":20,"cash":null}`},
		{http.MethodDelete, "/api/stocks/rules/1", ""},
	} {
		if rec := testutil.Do(h, c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c.method, c.path, rec.Code)
		}
	}
}

// call reaches only market-data reads: an account or order path is refused before any token or request.
func TestTossCallRefusesNonMarketPaths(t *testing.T) {
	f := newFakeToss(t)
	c := newTossClient("tid", "tsecret", f.srv.URL)
	var out any
	for _, path := range []string{"/api/v1/orders", "/api/v1/accounts", "/api/v1/stocks/005930/orders", "/api/v1/market-indicators/KOSPI/orders", "/api/v1/market-indicators/../orders/candles"} {
		if err := c.call(context.Background(), path, nil, &out); !errors.Is(err, errTossPathNotAllowed) {
			t.Errorf("call %s err = %v, want errTossPathNotAllowed", path, err)
		}
		if f.callCount(path) != 0 {
			t.Errorf("call %s reached Toss", path)
		}
	}
	if f.tokenCount() != 0 {
		t.Fatalf("refused calls issued %d tokens", f.tokenCount())
	}
	if err := c.call(context.Background(), "/api/v1/market-indicators/KOSPI/candles", url.Values{"interval": {"1d"}}, &out); err != nil {
		t.Fatalf("market-data read: %v", err)
	}
}

func TestKisCallRefusesNonQuotationPaths(t *testing.T) {
	f := newFakeBroker(t, func(f *fakeBroker, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/tokenP" {
			fmt.Fprintf(w, `{"access_token":"kis-%d","expires_in":86400}`, f.issue())
			return
		}
		if !f.admit(w, r, func(n int) string { return "" }) {
			return
		}
		fmt.Fprint(w, `{"rt_cd":"0","msg_cd":"MCA00000","output":{}}`)
	})
	c := newKisClient("k", "s", f.srv.URL)
	c.gap = 0
	for _, path := range []string{
		"/uapi/domestic-stock/v1/trading/order-cash",
		"/uapi/domestic-stock/v1/trading/inquire-balance",
		"/uapi/overseas-stock/v1/trading/order",
		"/uapi/domestic-stock/v1/quotations/../trading/order-cash",
		kisDomesticPricePath + "/",
	} {
		if _, err := c.call(context.Background(), path, "TTTC0802U", nil); !errors.Is(err, errKisPathNotAllowed) {
			t.Errorf("call %s err = %v, want errKisPathNotAllowed", path, err)
		}
		if f.callCount(path) != 0 {
			t.Errorf("call %s reached KIS", path)
		}
	}
	if f.tokenCount() != 0 {
		t.Fatalf("refused calls issued %d tokens", f.tokenCount())
	}
}

// TestBrokerClientsOnlyReadWithoutAccount sends every allowed path of both clients and checks that
// nothing but the token request is anything other than a GET, and that no request names an account.
func TestBrokerClientsOnlyReadWithoutAccount(t *testing.T) {
	type sent struct {
		method, path string
		header       http.Header
		query        url.Values
	}
	var mu sync.Mutex
	var reqs []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, sent{r.Method, r.URL.Path, r.Header.Clone(), r.URL.Query()})
		mu.Unlock()
		switch r.URL.Path {
		case "/oauth2/token", "/oauth2/tokenP":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
		default:
			fmt.Fprint(w, `{"rt_cd":"0","result":{}}`)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	toss := newTossClient("tid", "tsecret", srv.URL)
	var out any
	for path := range tossMarketPaths {
		if err := toss.call(ctx, path, url.Values{"symbols": {"005930"}}, &out); err != nil {
			t.Errorf("toss %s: %v", path, err)
		}
	}
	if err := toss.call(ctx, "/api/v1/market-indicators/KOSPI/candles", nil, &out); err != nil {
		t.Errorf("toss indicator candles: %v", err)
	}
	kis := newKisClient("k", "s", srv.URL)
	kis.gap = 0
	for path := range kisQuotationPaths {
		if _, _, err := kis.callPage(ctx, path, "FHKST01010100", url.Values{"FID_INPUT_ISCD": {"005930"}}, true); err != nil {
			t.Errorf("kis %s: %v", path, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if want := len(tossMarketPaths) + 1 + len(kisQuotationPaths) + 2; len(reqs) != want {
		t.Fatalf("%d requests, want %d (one token per client)", len(reqs), want)
	}
	for _, r := range reqs {
		token := r.path == "/oauth2/token" || r.path == "/oauth2/tokenP"
		if token && r.method != http.MethodPost || !token && r.method != http.MethodGet {
			t.Errorf("%s %s: only a token POST and quotation GETs are allowed", r.method, r.path)
		}
		for name := range r.header {
			if n := strings.ToLower(name); strings.Contains(n, "account") || n == "personalseckey" {
				t.Errorf("%s sent account header %s", r.path, name)
			}
		}
		for name := range r.query {
			if n := strings.ToUpper(name); n == "CANO" || n == "ACNT_PRDT_CD" || strings.Contains(n, "ACCOUNT") {
				t.Errorf("%s sent account parameter %s", r.path, name)
			}
		}
	}
}

func TestSearchStocks(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, true, false)
	for q, want := range map[string]string{"삼성": "005930,005935", "aapl": "AAPL", "0059": "005930,005935", "zzzz": ""} {
		var got []StockSearchResult
		getStocksJSON(t, h, "/api/stocks/search?q="+url.QueryEscape(q), &got)
		symbols := make([]string, len(got))
		for i, r := range got {
			symbols[i] = r.Symbol
		}
		if strings.Join(symbols, ",") != want {
			t.Fatalf("search %q = %+v", q, got)
		}
	}
	var got []StockSearchResult
	getStocksJSON(t, h, "/api/stocks/search?q=AAPL", &got)
	if len(got) != 1 || got[0].Name != "애플" || got[0].Market != "NASDAQ" {
		t.Fatalf("AAPL search = %+v", got)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/search?q=%20", ""), http.StatusBadRequest)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/search?q="+strings.Repeat("a", 41), ""), http.StatusBadRequest)
}
