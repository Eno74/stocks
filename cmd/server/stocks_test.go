package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeBroker records what a fake Toss or KIS server received.
type fakeBroker struct {
	srv     *httptest.Server
	mu      sync.Mutex
	tokens  int
	revoke  int // upcoming API calls answered 401 even with a valid token
	headers map[string]http.Header
	fail    map[string]bool // paths answered 500 with a body that must never reach our clients
}

func newFakeBroker(t *testing.T, handler func(*fakeBroker, http.ResponseWriter, *http.Request)) *fakeBroker {
	f := &fakeBroker{headers: map[string]http.Header{}, fail: map[string]bool{}}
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
		// Every Toss call must be a read; an order POST to /api/v1/orders fails here.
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
			result(`{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1401","midRate":"1400.5"}`)
		case "/api/v1/accounts":
			result(`[{"accountNo":"12345678901","accountSeq":1,"accountType":"BROKERAGE"},{"accountNo":"99999999","accountSeq":2,"accountType":"PENSION"}]`)
		case "/api/v1/holdings":
			result(`{"items":[{"symbol":"AAPL","name":"애플","marketCountry":"US","currency":"USD","quantity":"3","lastPrice":"189.50",
				"averagePurchasePrice":"150","marketValue":{"amount":"568.5"},"profitLoss":{"amount":"118.5","rate":"0.2633"}}]}`)
		case "/api/v1/orders":
			if q.Get("status") != "CLOSED" || r.Header.Get("X-Tossinvest-Account") != "1" {
				t.Errorf("orders query %v account %q", q, r.Header.Get("X-Tossinvest-Account"))
			}
			result(`{"orders":[
				{"orderId":"o1","symbol":"AAPL","side":"BUY","currency":"USD","orderedAt":"2026-11-10T23:30:00.000+09:00",
				 "execution":{"filledQuantity":"2","averageFilledPrice":"180.5","filledAmount":"361","commission":"0.18","tax":null,"filledAt":"2026-11-11T00:15:00.000+09:00"}},
				{"orderId":"o2","symbol":"AAPL","side":"SELL","currency":"USD","orderedAt":"2026-11-12T23:30:00.000+09:00",
				 "execution":{"filledQuantity":"0","averageFilledPrice":null,"filledAmount":null,"commission":null,"tax":null,"filledAt":null}}
			],"hasNext":false,"nextCursor":null}`)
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

func newFakeKIS(t *testing.T) *fakeBroker {
	return newFakeBroker(t, func(f *fakeBroker, w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.Contains(path, "/trading/order") {
			t.Errorf("kis order path called: %s", path)
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if path == "/oauth2/tokenP" {
			var in map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&in) != nil || in["appkey"] != "kkey" || in["appsecret"] != "ksecret" {
				t.Errorf("kis token request %s", r.Method)
			}
			f.issue()
			fmt.Fprint(w, `{"access_token":"kis-tok","token_type":"Bearer","expires_in":86400}`)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("kis %s %s: only reads are allowed", r.Method, path)
		}
		if !f.admit(w, r, func(int) string { return "Bearer kis-tok" }) {
			return
		}
		q := r.URL.Query()
		if path != kisIndexPath && (q.Get("CANO") != "12345678" || q.Get("ACNT_PRDT_CD") != "01") {
			t.Errorf("kis account query %v", q)
		}
		switch path {
		case kisDomesticBalancePath:
			fmt.Fprint(w, `{"rt_cd":"0","msg_cd":"KIOK0000","output1":[
				{"pdno":"000660","prdt_name":"SK하이닉스","hldg_qty":"2","pchs_avg_pric":"150000.0000","prpr":"180000","evlu_amt":"360000","evlu_pfls_amt":"60000","evlu_pfls_rt":"20.00"},
				{"pdno":"035720","prdt_name":"카카오","hldg_qty":"0","pchs_avg_pric":"0","prpr":"40000","evlu_amt":"0","evlu_pfls_amt":"0","evlu_pfls_rt":"0"}],"output2":[]}`)
		case kisOverseasBalancePath:
			fmt.Fprint(w, `{"rt_cd":"0","output1":[{"ovrs_pdno":"TSLA","ovrs_item_name":"테슬라","ovrs_cblc_qty":"1","pchs_avg_pric":"200",
				"now_pric2":"250","ovrs_stck_evlu_amt":"250","frcr_evlu_pfls_amt":"50","evlu_pfls_rt":"25.00"}]}`)
		case kisDomesticFillsPath:
			fmt.Fprint(w, `{"rt_cd":"0","output1":[{"ord_dt":"20261110","odno":"0000123","sll_buy_dvsn_cd":"02","pdno":"000660",
				"prdt_name":"SK하이닉스","tot_ccld_qty":"2","avg_prvs":"150000","tot_ccld_amt":"300000"}]}`)
		case kisOverseasFillsPath:
			fmt.Fprint(w, `{"rt_cd":"0","output":[{"ord_dt":"20261110","odno":"0000456","sll_buy_dvsn_cd":"02","pdno":"TSLA",
				"prdt_name":"테슬라","ft_ccld_qty":"1","ft_ccld_unpr3":"200","ft_ccld_amt3":"200","tr_crcy_cd":"USD"}]}`)
		case kisIndexPath:
			out, ok := fakeKisIndices[q.Get("FID_INPUT_ISCD")]
			if !ok {
				out = `{}`
			}
			fmt.Fprintf(w, `{"rt_cd":"0","output1":%s,"output2":[]}`, out)
		default:
			t.Errorf("unexpected kis path %s", path)
			http.NotFound(w, r)
		}
	})
}

// stocksTestServer starts fake Toss and KIS servers; withToss and withKIS decide which are configured.
func stocksTestServer(t *testing.T, withToss, withKIS bool) (*server, http.Handler, *fakeBroker, *fakeBroker) {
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
	t.Setenv("KIS_ACCOUNT", "12345678-01")
	t.Setenv("KIS_BASE_URL", kis.srv.URL)
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	if s.stocks.toss != nil {
		s.stocks.toss.universeGap = 0
	}
	return s, h, toss, kis
}

func getStocksJSON(t *testing.T, h http.Handler, target string, out any) {
	t.Helper()
	rec := do(h, http.MethodGet, target, "")
	expect(t, rec, http.StatusOK)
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
		expect(t, do(h, http.MethodGet, "/api/stocks/quotes?symbols="+q, ""), http.StatusBadRequest)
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
		rec := do(h, http.MethodGet, target, "")
		expect(t, rec, http.StatusServiceUnavailable)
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
	rec := do(h, http.MethodGet, "/api/stocks/quotes?symbols=005930", "")
	expect(t, rec, http.StatusBadGateway)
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
	expect(t, do(h, http.MethodGet, "/api/stocks/candles?symbol=ZZZZ&interval=day", ""), http.StatusNotFound)
	expect(t, do(h, http.MethodGet, "/api/stocks/candles?symbol=005930&interval=year", ""), http.StatusBadRequest)
	expect(t, do(h, http.MethodGet, "/api/stocks/candles?symbol=aapl&interval=day", ""), http.StatusBadRequest)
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

// addMovingAverageLedger enters the step-2 example: 15 shares of 005930 at a book cost of 2257.5.
func addMovingAverageLedger(t *testing.T, h http.Handler) {
	t.Helper()
	expect(t, do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"미래에셋증권"}`), http.StatusCreated)
	for _, in := range []string{
		trade("2026-11-01", "buy", 10, 100, 10),
		trade("2026-11-02", "buy", 10, 200, 0),
		trade("2026-11-03", "sell", 5, 300, 5),
	} {
		expect(t, do(h, http.MethodPost, "/api/stocks/manual-trades", in), http.StatusCreated)
	}
}

func TestStockPortfolio(t *testing.T) {
	_, h, toss, kis := stocksTestServer(t, true, true)
	kis.failPath(kisOverseasBalancePath)
	addMovingAverageLedger(t, h)

	var p Portfolio
	getStocksJSON(t, h, "/api/stocks/portfolio", &p)
	if !p.Brokers.Toss || !p.Brokers.KIS || !near(p.UsdKrw, 1400.5) || len(p.Accounts) != 3 {
		t.Fatalf("portfolio = %+v", p)
	}
	tossAcc, kisAcc, manual := p.Accounts[0], p.Accounts[1], p.Accounts[2]
	if tossAcc.ID != "toss:1" || tossAcc.Broker != "toss" || tossAcc.Name != "토스증권 ··8901" || tossAcc.Error != nil || len(tossAcc.Holdings) != 1 {
		t.Fatalf("toss account = %+v", tossAcc)
	}
	if h := tossAcc.Holdings[0]; h.Symbol != "AAPL" || h.Currency != "USD" || h.Quantity != 3 || h.AveragePrice != 150 ||
		!near(h.Price, 189.5) || !near(h.MarketValue, 568.5) || !near(h.ProfitLoss, 118.5) || !near(h.ProfitRate, 26.33) {
		t.Fatalf("toss holding = %+v", h)
	}
	if kisAcc.ID != "kis" || kisAcc.Name != "한국투자증권 ··5678" || kisAcc.Error == nil || *kisAcc.Error != "upstream" ||
		kisAcc.Holdings == nil || len(kisAcc.Holdings) != 0 {
		t.Fatalf("kis account = %+v", kisAcc)
	}
	if manual.ID != "manual:1" || manual.Broker != "manual" || manual.Name != "미래에셋증권" || len(manual.Holdings) != 1 {
		t.Fatalf("manual account = %+v", manual)
	}
	value := 15 * 71200.0
	if h := manual.Holdings[0]; h.Symbol != "005930" || h.Name != "삼성전자" || h.Quantity != 15 || math.Abs(h.AveragePrice-2257.5/15) > 1e-9 ||
		!near(h.Price, 71200) || !near(h.MarketValue, value) || !near(h.ProfitLoss, value-2257.5) || !near(h.ProfitRate, (value-2257.5)/2257.5*100) {
		t.Fatalf("manual holding = %+v", h)
	}
	if got := toss.header("/api/v1/holdings").Get("X-Tossinvest-Account"); got != "1" {
		t.Fatalf("X-Tossinvest-Account = %q", got)
	}
	if hd := kis.header(kisDomesticBalancePath); hd.Get("tr_id") != "TTTC8434R" || hd.Get("custtype") != "P" || hd.Get("appkey") != "kkey" {
		t.Fatalf("kis headers = %v", hd)
	}
}

func TestStockPortfolioKISHoldings(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, false, true)
	var p Portfolio
	getStocksJSON(t, h, "/api/stocks/portfolio", &p)
	if p.Brokers.Toss || !p.Brokers.KIS || p.UsdKrw != nil || len(p.Accounts) != 1 {
		t.Fatalf("portfolio = %+v", p)
	}
	hs := p.Accounts[0].Holdings
	if p.Accounts[0].Error != nil || len(hs) != 2 || hs[0].Symbol != "000660" || hs[0].Currency != "KRW" || !near(hs[0].ProfitRate, 20) ||
		hs[1].Symbol != "TSLA" || hs[1].Name != "테슬라" || hs[1].Currency != "USD" || !near(hs[1].MarketValue, 250) {
		t.Fatalf("kis holdings = %+v", hs)
	}
}

func TestStockTrades(t *testing.T) {
	_, h, _, kis := stocksTestServer(t, true, true)
	kis.failPath(kisOverseasFillsPath)
	addMovingAverageLedger(t, h)

	var list StockTradeList
	getStocksJSON(t, h, "/api/stocks/trades", &list)
	if len(list.Failed) != 1 || list.Failed[0] != "kis" {
		t.Fatalf("failed = %v", list.Failed)
	}
	ids := make([]string, len(list.Trades))
	for i, tr := range list.Trades {
		ids[i] = tr.ID
	}
	if strings.Join(ids, ",") != "toss:o1,manual:3,manual:2,manual:1" {
		t.Fatalf("trade ids = %v", ids)
	}
	fill := list.Trades[0]
	if fill.AccountID != "toss:1" || fill.Broker != "toss" || fill.Date != "2026-11-11" || fill.Name != "애플" || fill.Side != "buy" ||
		fill.Quantity != 2 || !near(fill.Price, 180.5) || !near(fill.Amount, 361) || !near(fill.Fee, 0.18) || fill.Currency != "USD" {
		t.Fatalf("toss fill = %+v", fill)
	}
	first := list.Trades[3]
	if first.AccountID != "manual:1" || first.Broker != "manual" || first.Name != "삼성전자" || first.Date != "2026-11-01" ||
		!near(first.Amount, 1000) || !near(first.Fee, 10) || first.Currency != "KRW" {
		t.Fatalf("manual trade = %+v", first)
	}
}

func TestStockTradesKIS(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, false, true)
	var list StockTradeList
	getStocksJSON(t, h, "/api/stocks/trades", &list)
	if len(list.Failed) != 0 || len(list.Trades) != 2 {
		t.Fatalf("trades = %+v", list)
	}
	// Same date: the longer overseas ID sorts first.
	us, kr := list.Trades[0], list.Trades[1]
	if us.ID != "kis:us:20261110:0000456" || us.Currency != "USD" || us.Fee != nil ||
		kr.ID != "kis:20261110:0000123" || kr.Date != "2026-11-10" || kr.Name != "SK하이닉스" || kr.Side != "buy" || !near(kr.Amount, 300000) {
		t.Fatalf("kis trades = %+v", list.Trades)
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
	expect(t, do(h, http.MethodGet, "/api/stocks/search?q=%20", ""), http.StatusBadRequest)
	expect(t, do(h, http.MethodGet, "/api/stocks/search?q="+strings.Repeat("a", 41), ""), http.StatusBadRequest)
}
