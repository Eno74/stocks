package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// fakeDisclosureUpstreams serves DART and SEC with fixed answers relative to now and counts calls.
type fakeDisclosureUpstreams struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
	fail  bool // every call answers 500
}

func (f *fakeDisclosureUpstreams) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func newFakeDisclosureUpstreams(t *testing.T, now time.Time) *fakeDisclosureUpstreams {
	f := &fakeDisclosureUpstreams{calls: map[string]int{}}
	kr := marketToday("005930", now)
	us := marketToday("AAPL", now)
	krDay := func(days int) string { return ymdCompact(addDate(kr, days)) }
	// usAt is an acceptance time days from the New York today at hh:mm UTC.
	usAt := func(days int, clock string) string { return addDate(us, days) + "T" + clock + ":00.000Z" }
	corpZip := dartCorpZip(t)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := r.URL.Path
		if key == "/api/list.json" {
			key += ":" + q.Get("pblntf_ty")
		}
		f.mu.Lock()
		f.calls[key]++
		fail := f.fail
		f.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		}
		if fail {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && q.Get("crtfc_key") != "dartkey" {
			t.Errorf("dart key %q", q.Get("crtfc_key"))
		}
		if (strings.HasPrefix(r.URL.Path, "/files/") || strings.HasPrefix(r.URL.Path, "/submissions/")) &&
			r.Header.Get("User-Agent") != "stocks a@example.com" {
			t.Errorf("SEC user agent %q", r.Header.Get("User-Agent"))
		}
		if strings.HasPrefix(key, "/api/list.json") {
			if q.Get("corp_code") != "00126380" || q.Get("bgn_de") != krDay(-disclosureDays) || q.Get("end_de") != krDay(0) {
				t.Errorf("dart list query %v", q)
			}
		}
		switch key {
		case "/api/corpCode.xml":
			w.Write(corpZip)
		case "/api/list.json:A":
			fmt.Fprintf(w, `{"status":"000","total_page":1,"list":[
				{"report_nm":"분기보고서 (2026.09)  ","rcept_dt":%q,"rcept_no":"20261114000100"}]}`, krDay(-15))
		case "/api/list.json:I":
			// Two pages: the second holds the preliminary results of a year ago, projected forward.
			if q.Get("page_no") == "1" {
				fmt.Fprintf(w, `{"status":"000","total_page":2,"list":[
					{"report_nm":"기업설명회(IR)개최(안내공시)","rcept_dt":%q,"rcept_no":"20261120000200"},
					{"report_nm":"연결재무제표기준영업(잠정)실적(공정공시)","rcept_dt":%q,"rcept_no":"20261030000300"}]}`,
					krDay(-9), krDay(-30))
				return
			}
			fmt.Fprintf(w, `{"status":"000","total_page":2,"list":[
				{"report_nm":"연결재무제표기준영업(잠정)실적(공정공시)","rcept_dt":%q,"rcept_no":"20260108000400"}]}`, krDay(-330))
		case "/api/list.json:D":
			fmt.Fprintf(w, `{"status":"000","total_page":1,"list":[
				{"report_nm":"임원ㆍ주요주주특정증권등소유상황보고서","rcept_dt":%q,"rcept_no":"20261125000500"}]}`, krDay(-4))
		case "/api/list.json:B", "/api/list.json:C", "/api/list.json:E", "/api/list.json:F", "/api/list.json:J":
			fmt.Fprint(w, `{"status":"013","message":"조회된 데이타가 없습니다."}`)
		case "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL","title":"Apple"}}`)
		case "/submissions/CIK0000320193.json":
			// A Form 4 accepted 01:30 UTC is public the evening before in New York; the last filing is
			// older than the window.
			fmt.Fprintf(w, `{"filings":{"recent":{
				"form":["4","10-Q","8-K","8-K","10-K"],
				"items":["","","8.01,9.01","2.02,9.01",""],
				"filingDate":[%q,%q,%q,%q,%q],
				"acceptanceDateTime":[%q,%q,%q,%q,%q],
				"accessionNumber":["0001140361-26-000001","0000320193-26-000002","0000320193-26-000003","0000320193-26-000004","0000320193-22-000005"],
				"reportDate":["","2026-06-27","","","2022-09-24"],
				"primaryDocument":["xslF345X06/form4.xml","aapl-q3.htm","aapl-8k.htm","aapl-er.htm","aapl-10k.htm"]}}}`,
				addDate(us, -2), addDate(us, -40), addDate(us, -60), addDate(us, -340), addDate(us, -disclosureDays-10),
				usAt(-1, "01:30"), usAt(-40, "20:05"), usAt(-60, "12:00"), usAt(-340, "21:30"), usAt(-disclosureDays-10, "20:00"))
		default:
			t.Errorf("unexpected upstream call %s", key)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func disclosuresTestServer(t *testing.T, f *fakeDisclosureUpstreams, dartKey string) (*Server, http.Handler) {
	t.Helper()
	for _, name := range []string{"SEC_BASE_URL", "SEC_DATA_BASE_URL", "DART_BASE_URL"} {
		t.Setenv(name, f.srv.URL)
	}
	t.Setenv("DART_API_KEY", dartKey)
	s, h, _, _ := stocksTestServer(t, true, false)
	s.stocks.dart.gap = 0
	s.disclosures.edgar.gap = 0
	return s, h
}

func disclosureLine(d StockDisclosure) string {
	s := fmt.Sprintf("%s %s %s %s", d.Date, d.Kind, d.Source, d.Title)
	if d.At != nil {
		s += " at=" + *d.At
	}
	if d.Estimated {
		s += " est"
	}
	if d.Timing != nil {
		s += " " + *d.Timing
	}
	if d.Important {
		s += " important"
	}
	if d.URL != nil {
		s += " " + *d.URL
	}
	return s
}

func disclosureLines(list StockDisclosureList) string {
	var out []string
	for _, d := range list.Items {
		out = append(out, disclosureLine(d))
	}
	return strings.Join(out, "\n")
}

func TestStockDisclosuresDart(t *testing.T) {
	now := time.Now()
	f := newFakeDisclosureUpstreams(t, now)
	_, h := disclosuresTestServer(t, f, "dartkey")
	kr := marketToday("005930", now)
	day := func(days int) string { return addDate(kr, days) }

	var list StockDisclosureList
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=005930", &list)
	if list.Status != "ok" || list.Source != "dart" || list.FetchedAt == nil {
		t.Fatalf("list %+v", list)
	}
	viewer := "https://dart.fss.or.kr/dsaf001/main.do?rcpNo="
	// Newest first; DART dates carry no time. Last year's preliminary results (day -330) recur at
	// day(34) and this quarter's (day -30) at day(334).
	want := strings.Join([]string{
		day(334) + " earnings dart 실적 발표 예상 (지난해 같은 분기 기준) est",
		day(34) + " earnings dart 실적 발표 예상 (지난해 같은 분기 기준) est",
		day(-4) + " ownership dart 임원ㆍ주요주주특정증권등소유상황보고서 " + viewer + "20261125000500",
		day(-9) + " current dart 기업설명회(IR)개최(안내공시) " + viewer + "20261120000200",
		day(-15) + " periodic dart 분기보고서 (2026.09) important " + viewer + "20261114000100",
		day(-30) + " earnings dart 연결재무제표기준영업(잠정)실적(공정공시) important " + viewer + "20261030000300",
		day(-330) + " earnings dart 연결재무제표기준영업(잠정)실적(공정공시) important " + viewer + "20260108000400",
	}, "\n")
	if got := disclosureLines(list); got != want {
		t.Fatalf("items:\n%s\nwant:\n%s", got, want)
	}

	// The stored copy answers the next read without asking DART.
	calls := f.total()
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=005930", &list)
	if f.total() != calls || len(list.Items) != 7 {
		t.Fatalf("second read: %d more calls, %d items", f.total()-calls, len(list.Items))
	}

	// A code DART lists no company under (an ETF) is a known empty timeline, not a failure.
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=069500", &list)
	if list.Status != "nofiler" || len(list.Items) != 0 {
		t.Fatalf("ETF %+v", list)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/disclosures?symbol=bad%20sym", ""), http.StatusBadRequest)
}

func TestStockDisclosuresEdgar(t *testing.T) {
	now := time.Now()
	f := newFakeDisclosureUpstreams(t, now)
	s, h := disclosuresTestServer(t, f, "")
	us := marketToday("AAPL", now)
	day := func(days int) string { return addDate(us, days) }
	// The event collector's Alpha Vantage calendar announced the next release of AAPL.
	calendar, _ := json.Marshal([]StockEvent{
		{Symbol: "AAPL", Kind: "earnings", Date: day(30), Timing: new("post"), Source: "alphavantage"},
		{Symbol: "MSFT", Kind: "earnings", Date: day(31), Source: "alphavantage"},
	})
	if _, err := s.db.Exec(`INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES ('alphavantage', '*', ?, ?)`,
		now.Unix(), string(calendar)); err != nil {
		t.Fatal(err)
	}

	var list StockDisclosureList
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=AAPL", &list)
	if list.Status != "ok" || list.Source != "edgar" {
		t.Fatalf("list %+v", list)
	}
	nyDate := func(days int, clock string) string {
		at, _ := time.Parse(time.RFC3339, day(days)+"T"+clock+":00Z")
		return at.In(newYork).Format("2006-01-02")
	}
	archive := "https://www.sec.gov/Archives/edgar/data/320193/"
	// The projection of day(-340) lands on day(24), within 30 days of the announced day(30), so only
	// the announced one stays. The 10-K older than the window is left out.
	want := strings.Join([]string{
		day(30) + " earnings alphavantage 실적 발표 예정 post",
		nyDate(-1, "01:30") + " ownership edgar 내부자 거래 보고 (4) at=" + day(-1) + "T01:30:00Z " +
			archive + "000114036126000001/xslF345X06/form4.xml",
		nyDate(-40, "20:05") + " periodic edgar 분기 보고서 (10-Q) · 2026-06-27 기준 at=" + day(-40) + "T20:05:00Z important " +
			archive + "000032019326000002/aapl-q3.htm",
		nyDate(-60, "12:00") + " current edgar 수시 보고 (8-K): 기타 중요 사항 at=" + day(-60) + "T12:00:00Z " +
			archive + "000032019326000003/aapl-8k.htm",
		nyDate(-340, "21:30") + " earnings edgar 수시 보고 (8-K): 실적 발표 at=" + day(-340) + "T21:30:00Z important " +
			archive + "000032019326000004/aapl-er.htm",
	}, "\n")
	if got := disclosureLines(list); got != want {
		t.Fatalf("items:\n%s\nwant:\n%s", got, want)
	}
}

func TestStockDisclosuresUnavailable(t *testing.T) {
	// A fixed clock: the stored copy below is fetched two hours earlier, which must still be the Seoul
	// day the fake expects in its DART query.
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	f := newFakeDisclosureUpstreams(t, now)
	f.fail = true
	s, h := disclosuresTestServer(t, f, "dartkey")
	s.disclosures.now = func() time.Time { return now }

	// Nothing stored and the source fails: the client sees the failure, not an empty timeline.
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/disclosures?symbol=AAPL", ""), http.StatusBadGateway)
	calls := f.total()
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/disclosures?symbol=AAPL", ""), http.StatusBadGateway)
	if f.total() != calls {
		t.Fatal("a failed symbol was asked again within the retry gap")
	}

	// A stored copy stays visible after a failed refresh, marked failed.
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	if err := s.disclosures.fetch(context.Background(), "005930", now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	if err := s.disclosures.fetch(context.Background(), "005930", now); err == nil {
		t.Fatal("refresh against a failing DART succeeded")
	}
	var list StockDisclosureList
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=005930", &list)
	if list.Status != "failed" || len(list.Items) == 0 || list.FetchedAt == nil {
		t.Fatalf("stale copy %+v", list)
	}
}

func TestStockDisclosuresDartUnconfigured(t *testing.T) {
	f := newFakeDisclosureUpstreams(t, time.Now())
	_, h := disclosuresTestServer(t, f, "")
	var list StockDisclosureList
	getStocksJSON(t, h, "/api/stocks/disclosures?symbol=005930", &list)
	if list.Status != "unconfigured" || len(list.Items) != 0 || f.total() != 0 {
		t.Fatalf("without a DART key: %+v, %d calls", list, f.total())
	}
}
