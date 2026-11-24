package stocks

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dashboard/internal/testutil"
)

func TestProjectReports(t *testing.T) {
	today := "2026-11-22"
	for _, tc := range []struct {
		name string
		past []string
		want string
	}{
		// Each quarter recurs 52 weeks later; the oldest is more than a year back and drops out.
		{"quarterly", []string{"2025-11-01", "2026-01-29", "2026-04-30", "2026-07-30", "2026-11-02"},
			"[2027-01-28 2027-04-29 2027-07-29 2027-11-01]"},
		// The 2025-12-01 quarter (due 2026-11-30) already came out on 2026-11-20.
		{"already reported", []string{"2025-12-01", "2026-11-20"}, "[2027-11-19]"},
		// Monthly reports collapse to at most one projection every three weeks.
		{"monthly", []string{"2025-12-05", "2025-12-20", "2026-01-05"}, "[2026-12-04 2027-01-04]"},
	} {
		_, got := projectReports(tc.past, today)
		if fmt.Sprint(got) != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
}

// fakeEventUpstreams serves SEC, Alpha Vantage, DART and data.go.kr on one test server and counts calls.
type fakeEventUpstreams struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
	// avLimited answers every Alpha Vantage call with the rate-limit notice.
	avLimited bool
}

func (f *fakeEventUpstreams) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func ymdCompact(date string) string { return strings.ReplaceAll(date, "-", "") }

func dartCorpZip(t *testing.T) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("CORPCODE.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><result>
<list><corp_code>00126380</corp_code><corp_name>삼성전자</corp_name><stock_code>005930</stock_code><modify_date>20260101</modify_date></list>
<list><corp_code>00999999</corp_code><corp_name>비상장</corp_name><stock_code> </stock_code><modify_date>20260101</modify_date></list>
</result>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newFakeEventUpstreams(t *testing.T, now time.Time) *fakeEventUpstreams {
	f := &fakeEventUpstreams{calls: map[string]int{}}
	kr := marketToday("005930", now)
	us := marketToday("AAPL", now)
	krDay := func(days int) string { return ymdCompact(addDate(kr, days)) }
	usDay := func(days int) string { return addDate(us, days) }
	corpZip := dartCorpZip(t)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := r.URL.Path
		if r.URL.Path == "/query" {
			key += ":" + q.Get("function")
		}
		if r.URL.Path == "/api/list.json" {
			key += ":" + q.Get("pblntf_ty")
		}
		f.mu.Lock()
		f.calls[key]++
		f.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/files/") || strings.HasPrefix(r.URL.Path, "/submissions/"):
			if r.Header.Get("User-Agent") != "dashboard a@example.com" {
				t.Errorf("SEC user agent %q", r.Header.Get("User-Agent"))
			}
		case r.URL.Path == "/query":
			if q.Get("apikey") != "avkey" {
				t.Errorf("alpha vantage key %q", q.Get("apikey"))
			}
		case strings.HasPrefix(r.URL.Path, "/api/"):
			if q.Get("crtfc_key") != "dartkey" {
				t.Errorf("dart key %q", q.Get("crtfc_key"))
			}
		case strings.HasPrefix(r.URL.Path, "/1160100/"):
			// The encoded portal key is decoded and sent encoded once.
			if q.Get("serviceKey") != "a+b" || q.Get("resultType") != "json" {
				t.Errorf("data.go.kr query %v", q)
			}
		}
		switch key {
		case "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL","title":"Apple"},"1":{"cik_str":789019,"ticker":"MSFT","title":"Microsoft"}}`)
		case "/submissions/CIK0000320193.json":
			fmt.Fprintf(w, `{"filings":{"recent":{"form":["8-K"],"items":["2.02,9.01"],"filingDate":[%q],"acceptanceDateTime":["%sT21:30:00.000Z"]}}}`,
				usDay(-344), usDay(-344))
		case "/submissions/CIK0000789019.json":
			// today-354 projects to today+10, but today-5 already reported that quarter.
			fmt.Fprintf(w, `{"filings":{"recent":{
				"form":["8-K","8-K","10-Q","8-K","8-K"],
				"items":["2.02","5.07","","2.02","2.02,9.01"],
				"filingDate":[%q,%q,%q,%q,%q],
				"acceptanceDateTime":["%sT11:05:00.000Z","","","%sT21:30:00.000Z","%sT21:05:00.000Z"]}}}`,
				usDay(-5), usDay(-100), usDay(-4), usDay(-290), usDay(-354), usDay(-5), usDay(-290), usDay(-354))
		case "/query:EARNINGS_CALENDAR":
			if f.avLimited {
				fmt.Fprint(w, `{"Information":"We have detected your API key as ... 25 requests per day."}`)
				return
			}
			if q.Get("horizon") != "3month" {
				t.Errorf("calendar horizon %q", q.Get("horizon"))
			}
			fmt.Fprintf(w, "symbol,name,reportDate,fiscalDateEnding,estimate,currency,timeOfTheDay\r\nAAPL,Apple Inc,%s,2026-12-31,2.4,USD,post-market\r\nIBM,IBM,%s,2026-12-31,1,USD,pre-market\r\n",
				usDay(22), usDay(3))
		case "/query:DIVIDENDS":
			switch q.Get("symbol") {
			case "AAPL":
				fmt.Fprintf(w, `{"symbol":"AAPL","data":[{"ex_dividend_date":%q,"declaration_date":%q,"record_date":%q,"payment_date":%q,"amount":"0.26"},
					{"ex_dividend_date":%q,"declaration_date":"None","record_date":%q,"payment_date":"None","amount":"0.25"}]}`,
					usDay(5), usDay(-10), usDay(6), usDay(12), usDay(-80), usDay(-79))
			case "MSFT":
				fmt.Fprint(w, `{"symbol":"MSFT","data":[]}`)
			default:
				fmt.Fprint(w, `{"Error Message":"Invalid API call."}`)
			}
		case "/api/corpCode.xml":
			w.Write(corpZip)
		case "/api/list.json:I":
			if q.Get("corp_code") != "00126380" {
				t.Errorf("dart corp %q", q.Get("corp_code"))
			}
			fmt.Fprintf(w, `{"status":"000","message":"정상","page_no":1,"page_count":100,"total_count":4,"total_page":1,"list":[
				{"report_nm":"연결재무제표기준영업(잠정)실적(공정공시)","rcept_dt":%q},
				{"report_nm":"[기재정정]연결재무제표기준영업(잠정)실적(공정공시)","rcept_dt":%q},
				{"report_nm":"기업설명회(IR)개최(안내공시)","rcept_dt":%q},
				{"report_nm":"연결재무제표기준영업(잠정)실적(공정공시)","rcept_dt":%q}]}`,
				krDay(-340), krDay(-300), krDay(-200), krDay(-230))
		case "/api/list.json:A":
			// -130 is a quarter without preliminary results; corrections are ignored.
			fmt.Fprintf(w, `{"status":"000","total_page":1,"list":[
				{"report_nm":"분기보고서 (2026.03)","rcept_dt":%q},
				{"report_nm":"[기재정정]분기보고서 (2025.09)","rcept_dt":%q}]}`, krDay(-130), krDay(-335))
		case "/1160100/GetStocDiviInfoService_V2/getDiviInfo_V2":
			if q.Get("isinCd") != "KR7005930003" {
				t.Errorf("dividend isin %q", q.Get("isinCd"))
			}
			fmt.Fprintf(w, `{"response":{"header":{"resultCode":"00","resultMsg":"NORMAL SERVICE."},"body":{"numOfRows":1000,"pageNo":1,"totalCount":4,"items":{"item":[
				{"basDt":"20261001","isinCd":"KR7005930003","dvdnBasDt":%q,"stckGenrDvdnAmt":"361"},
				{"basDt":"20261101","isinCd":"KR7005930003","dvdnBasDt":%q,"stckGenrDvdnAmt":"370"},
				{"basDt":"20260601","isinCd":"KR7005930003","dvdnBasDt":%q,"stckGenrDvdnAmt":"361"},
				{"basDt":"20261101","isinCd":"KR7005931001","dvdnBasDt":%q,"stckGenrDvdnAmt":"361"}]}}}}`,
				krDay(40), krDay(40), krDay(-60), krDay(41))
		case "/1160100/GetStocIssuInfoService_V3/getItemBasiInfo_V3":
			fmt.Fprint(w, `{"response":{"header":{"resultCode":"00"},"body":{"totalCount":1,"items":{"item":{"crno":"1301110006246","isinCd":"KR7005930003"}}}}}`)
		case "/1160100/GetStocIssuInfoService_V3/getLockUpRetuInfo_V3":
			if q.Get("crno") != "1301110006246" {
				t.Errorf("lock-up crno %q", q.Get("crno"))
			}
			fmt.Fprintf(w, `{"response":{"header":{"resultCode":"00"},"body":{"totalCount":3,"items":{"item":[
				{"isinCd":"KR7005930003","rsrnDt":%q,"rsrnStckCnt":"1000"},
				{"isinCd":"KR7005930003","rsrnDt":%q,"rsrnStckCnt":"500"},
				{"isinCd":"KR7005930003","rsrnDt":%q,"rsrnStckCnt":"9"}]}}}}`,
				krDay(15), krDay(15), krDay(-3))
		default:
			t.Errorf("unexpected upstream call %s", key)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// eventsTestServer configures every event source against f, with the given keys set.
func eventsTestServer(t *testing.T, f *fakeEventUpstreams, withKeys bool) (*Server, http.Handler) {
	t.Helper()
	for _, name := range []string{"SEC_BASE_URL", "SEC_DATA_BASE_URL", "ALPHAVANTAGE_BASE_URL", "DART_BASE_URL", "DATA_GO_KR_BASE_URL"} {
		t.Setenv(name, f.srv.URL)
	}
	av, dart, gokr := "", "", ""
	if withKeys {
		av, dart, gokr = "avkey", "dartkey", "a%2Bb"
	}
	t.Setenv("ALPHAVANTAGE_API_KEY", av)
	t.Setenv("DART_API_KEY", dart)
	t.Setenv("DATA_GO_KR_API_KEY", gokr)
	s, h, _, _ := stocksTestServer(t, true, false)
	// AAPL is tracked as a manual position.
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"미래에셋증권"}`), http.StatusCreated)
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades",
		`{"accountId":1,"date":"2026-11-01","symbol":"AAPL","side":"buy","quantity":1,"price":100,"fee":0}`), http.StatusCreated)
	for _, src := range s.events.sources {
		switch v := src.(type) {
		case *edgarSource:
			v.gap = 0
		case *alphaVantageSource:
			v.gap = 0
		case *dartSource:
			v.gap = 0
		case *dataGoKrSource:
			v.gap = 0
		}
	}
	return s, h
}

func withFakeTossStock(t *testing.T, symbol, info string) {
	t.Helper()
	old, had := fakeTossStocks[symbol]
	fakeTossStocks[symbol] = info
	t.Cleanup(func() {
		if had {
			fakeTossStocks[symbol] = old
		} else {
			delete(fakeTossStocks, symbol)
		}
	})
}

func eventLine(e StockEvent) string {
	s := fmt.Sprintf("%s %s %s %s", e.Date, e.Symbol, e.Kind, e.Source)
	if e.Estimated {
		s += " est"
	}
	if e.Timing != nil {
		s += " " + *e.Timing
	}
	if e.Amount != nil {
		s += fmt.Sprintf(" amount=%g", *e.Amount)
	}
	if e.ExDate != nil {
		s += " ex=" + *e.ExDate
	}
	if e.Shares != nil {
		s += fmt.Sprintf(" shares=%g", *e.Shares)
	}
	return s
}

func sourceStates(list StockEventList) string {
	var out []string
	for _, s := range list.Sources {
		out = append(out, s.ID+"="+s.Status)
	}
	return strings.Join(out, " ")
}

func TestStockEventsCollectAndServe(t *testing.T) {
	now := time.Now()
	f := newFakeEventUpstreams(t, now)
	us := marketToday("AAPL", now)
	listed := addDate(marketToday("005930", now), -30)
	withFakeTossStock(t, "005930", `{"symbol":"005930","name":"삼성전자","market":"KOSPI","currency":"KRW","status":"ACTIVE","isinCode":"KR7005930003","listDate":"1975-06-11"}`)
	withFakeTossStock(t, "NEWCO", `{"symbol":"NEWCO","name":"뉴코","market":"NASDAQ","currency":"USD","status":"ACTIVE","listDate":"`+listed+`"}`)
	s, h := eventsTestServer(t, f, true)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","MSFT","NEWCO"]`), http.StatusNoContent)

	var before StockEventList
	getStocksJSON(t, h, "/api/stocks/events", &before)
	if got := sourceStates(before); got != "edgar=pending alphavantage=pending dart=pending datagokr=pending toss=ok" {
		t.Fatalf("sources before the first run: %s", got)
	}

	s.events.collect(context.Background(), now)
	var list StockEventList
	getStocksJSON(t, h, "/api/stocks/events", &list)
	if got := sourceStates(list); got != "edgar=ok alphavantage=ok dart=ok datagokr=ok toss=ok" {
		t.Fatalf("sources: %s", got)
	}
	kr := marketToday("005930", now)
	usDay := func(days int) string { return addDate(us, days) }
	krDay := func(days int) string { return addDate(kr, days) }
	want := []string{
		// Alpha Vantage's announced AAPL date replaces the EDGAR projection (today+20).
		usDay(6) + " AAPL dividend alphavantage amount=0.26 ex=" + usDay(5),
		krDay(15) + " 005930 lockup datagokr shares=1500",
		usDay(22) + " AAPL earnings alphavantage post",
		krDay(24) + " 005930 earnings dart est",
		krDay(40) + " 005930 dividend datagokr amount=370",
		usDay(74) + " MSFT earnings edgar est post",
		krDay(134) + " 005930 earnings dart est",
		addDate(listed, 180) + " NEWCO lockup toss est",
		krDay(234) + " 005930 earnings dart est",
		usDay(359) + " MSFT earnings edgar est pre",
	}
	var got []string
	for _, e := range list.Events {
		got = append(got, eventLine(e))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if list.Events[1].Name != "삼성전자" || list.Events[5].Name != "MSFT" {
		t.Fatalf("names %q %q", list.Events[1].Name, list.Events[5].Name)
	}
	if n := f.count("/api/list.json:A"); n != 1 {
		t.Fatalf("periodic list asked %d times, want 1", n)
	}
	if n := f.count("/query:EARNINGS_CALENDAR") + f.count("/query:DIVIDENDS"); n != 4 {
		t.Fatalf("alpha vantage calls %d, want 4 (calendar + 3 symbols)", n)
	}

	// A later run within the TTLs fetches nothing again, so restarts do not spend the quotas.
	calls := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.calls {
			n += c
		}
		return n
	}
	first := calls()
	s.events.collect(context.Background(), now.Add(time.Hour))
	if calls() != first {
		t.Fatalf("second run called upstreams %d more times", calls()-first)
	}
}

func TestStockEventsAlphaVantageBudget(t *testing.T) {
	now := time.Now()
	f := newFakeEventUpstreams(t, now)
	s, h := eventsTestServer(t, f, true)
	// 25 tracked US symbols but at most alphaVantageDailyCalls per 24 hours: calendar + 19 symbols.
	var symbols []string
	for i := range 25 {
		symbols = append(symbols, fmt.Sprintf(`"Z%02d"`, i))
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", "["+strings.Join(symbols, ",")+"]"), http.StatusNoContent)
	s.events.collect(context.Background(), now)
	if n := f.count("/query:EARNINGS_CALENDAR") + f.count("/query:DIVIDENDS"); n != alphaVantageDailyCalls {
		t.Fatalf("alpha vantage calls %d, want %d", n, alphaVantageDailyCalls)
	}
	s.events.collect(context.Background(), now.Add(2*time.Hour))
	if n := f.count("/query:EARNINGS_CALENDAR") + f.count("/query:DIVIDENDS"); n != alphaVantageDailyCalls {
		t.Fatalf("alpha vantage calls %d after a second run within 24 hours", n)
	}
	s.events.collect(context.Background(), now.Add(25*time.Hour))
	if n := f.count("/query:DIVIDENDS"); n <= alphaVantageDailyCalls-1 {
		t.Fatalf("no new dividend calls on the next day (%d)", n)
	}
}

func TestStockEventsUnconfiguredAndFailed(t *testing.T) {
	now := time.Now()
	f := newFakeEventUpstreams(t, now)
	s, h := eventsTestServer(t, f, false)
	s.events.collect(context.Background(), now)
	var list StockEventList
	getStocksJSON(t, h, "/api/stocks/events", &list)
	// Only AAPL (manual position) is tracked: EDGAR still projects its earnings without any key.
	if got := sourceStates(list); got != "edgar=ok alphavantage=unconfigured dart=unconfigured datagokr=unconfigured toss=ok" {
		t.Fatalf("sources without keys: %s", got)
	}
	if len(list.Events) != 1 || list.Events[0].Source != "edgar" || list.Events[0].Symbol != "AAPL" {
		t.Fatalf("events without keys: %+v", list.Events)
	}
	if f.count("/query:EARNINGS_CALENDAR")+f.count("/api/corpCode.xml") != 0 {
		t.Fatal("an unconfigured source was called")
	}

	f2 := newFakeEventUpstreams(t, now)
	f2.avLimited = true
	s2, h2 := eventsTestServer(t, f2, true)
	s2.events.collect(context.Background(), now)
	getStocksJSON(t, h2, "/api/stocks/events", &list)
	if got := sourceStates(list); !strings.Contains(got, "alphavantage=failed") || !strings.Contains(got, "edgar=ok") {
		t.Fatalf("sources with a limited key: %s", got)
	}
	// The limited call stops Alpha Vantage for this run instead of spending the rest of the day.
	if n := f2.count("/query:DIVIDENDS"); n != 0 {
		t.Fatalf("dividend calls after the limit: %d", n)
	}
}

// OpenDART only offers RSA key exchange; the default Go client fails its handshake.
func TestDartTransportAcceptsRSAKeyExchange(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())

	plain := http.DefaultTransport.(*http.Transport).Clone()
	plain.TLSClientConfig = &tls.Config{RootCAs: roots}
	if _, err := fetchStockEventBody(context.Background(), &http.Client{Transport: plain}, srv.URL, nil); err == nil {
		t.Fatal("default suites unexpectedly negotiated RSA key exchange")
	}
	got, err := fetchStockEventBody(context.Background(), &http.Client{Transport: dartTransport(roots)}, srv.URL, nil)
	if err != nil || string(got) != "ok" {
		t.Fatalf("dart transport: %q %v", got, err)
	}
}

func TestDartEarningsOnePerQuarter(t *testing.T) {
	prelim := "연결재무제표기준영업(잠정)실적(공정공시)"
	// Samsung-style: preliminary results early in the month, then again with the final results.
	exchange := [][2]string{
		{prelim, "2026-01-08"}, {prelim, "2026-01-29"},
		{prelim, "2026-04-07"}, {prelim, "2026-04-30"},
		{prelim, "2026-10-13"}, {prelim, "2026-10-30"},
	}
	// Q2 2026 has no preliminary results, so its half-year report stands in; the others are ignored.
	periodic := [][2]string{
		{"사업보고서 (2025.12)", "2026-03-10"}, {"분기보고서 (2026.03)", "2026-05-15"},
		{"반기보고서 (2026.06)", "2026-08-14"}, {"분기보고서 (2026.09)", "2026-11-14"},
	}
	var got []string
	for _, e := range dartEarnings("005930", exchange, periodic, "2026-11-22") {
		got = append(got, e.Date)
	}
	if want := "[2027-01-07 2027-04-06 2027-08-13 2027-10-12]"; fmt.Sprint(got) != want {
		t.Fatalf("estimates %v, want %s", got, want)
	}
}
