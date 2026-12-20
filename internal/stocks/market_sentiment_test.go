package stocks

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// fakeSentimentSources serves data.go.kr (options and VKOSPI), FRED, ECOS and the KIS option quotations
// behind the sentiment collector. unregistered makes data.go.kr answer as for a key without 활용신청.
type fakeSentimentSources struct {
	srv          *httptest.Server
	mu           sync.Mutex
	unregistered bool
	calls        map[string]int
}

func (f *fakeSentimentSources) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func newFakeSentimentSources(t *testing.T) *fakeSentimentSources {
	f := &fakeSentimentSources{calls: map[string]int{}}
	option := func(day, right, strike string, vol, oi int, ctg string) string {
		return fmt.Sprintf(`{"basDt":%q,"prdCtg":%q,"itmsNm":"코스피200 %s 202612   %s","trqu":"%d","opnint":"%d"}`, day, ctg, right, strike, vol, oi)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.calls[r.URL.Path]++
		unregistered := f.unregistered
		f.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/1160100/"):
			if q.Get("serviceKey") != "dgk" || q.Get("resultType") != "json" {
				t.Errorf("data.go.kr query %v", q)
			}
			if unregistered {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `<OpenAPI_ServiceResponse><cmmMsgHeader><errMsg>SERVICE ERROR</errMsg><returnAuthMsg>SERVICE_KEY_IS_NOT_REGISTERED_ERROR</returnAuthMsg><returnReasonCode>30</returnReasonCode></cmmMsgHeader></OpenAPI_ServiceResponse>`)
				return
			}
			var items []string
			switch r.URL.Path {
			case "/1160100/" + dataGoKrOptionsPath:
				if q.Get("prdCtg") != "코스피200" {
					t.Errorf("options query %v", q)
				}
				switch day := q.Get("basDt"); day {
				case "20261120":
					items = []string{
						option(day, "C", "730.0", 600, 1000, kospi200Options), option(day, "C", "740.0", 400, 1000, kospi200Options),
						option(day, "P", "720.0", 750, 3000, kospi200Options),
						// Weekly and mini series are other products and stay out of the totals.
						option(day, "P", "720.0", 99999, 99999, kospi200Options+" 위클리M"),
						option(day, "C", "720.0", 99999, 99999, "파생 옵션 미니코스피200"),
					}
				case "20261119":
					items = []string{option(day, "C", "730.0", 1000, 2000, kospi200Options), option(day, "P", "730.0", 500, 1000, kospi200Options)}
				}
			case "/1160100/" + dataGoKrIndexPath:
				if q.Get("idxNm") != vkospiName {
					t.Errorf("index query %v", q)
				}
				items = []string{
					`{"basDt":"20261120","idxNm":"코스피 200 변동성지수","clpr":"53.18","vs":"-.75"}`,
					`{"basDt":"20261119","idxNm":"코스피 200 변동성지수","clpr":"53.93","vs":"-1.36"}`,
				}
			default:
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"response":{"header":{"resultCode":"00"},"body":{"totalCount":%d,"items":{"item":[%s]}}}}`,
				len(items), strings.Join(items, ","))
		case r.URL.Path == "/fred/series/observations":
			if q.Get("api_key") != "fk" {
				t.Errorf("fred query %v", q)
			}
			v := map[string]string{"VXNCLS": "36.48", "VXAPLCLS": "27.61"}[q.Get("series_id")]
			if v == "" {
				v = "30"
			}
			fmt.Fprintf(w, `{"observations":[{"date":"2026-11-18","value":"."},{"date":"2026-11-19","value":%q}]}`, v)
		case strings.HasPrefix(r.URL.Path, "/api/StatisticSearch/ek/json/kr/1/100/404Y016/M/202509/202611/"):
			value := map[string][2]string{"30911201AA": {"512.27", "541.66"}, "30911202AA": {"284.2", "300"}}[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
			fmt.Fprintf(w, `{"StatisticSearch":{"list_total_count":2,"row":[{"TIME":"202609","DATA_VALUE":%q},{"TIME":"202610","DATA_VALUE":%q}]}}`, value[0], value[1])
		case r.URL.Path == "/oauth2/tokenP":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
		case r.URL.Path == kisapi.IndexPricePath:
			fmt.Fprint(w, `{"rt_cd":"0","output":{"bstp_nmix_prpr":"731.20"}}`)
		case r.URL.Path == kisapi.OptionListPath:
			fmt.Fprint(w, `{"rt_cd":"0","output":[{"mtrt_yymm":"202701"},{"mtrt_yymm":"202612"}]}`)
		case r.URL.Path == kisapi.OptionBoardPath:
			m := q.Get("FID_MTRT_CNT")[3:]
			fmt.Fprintf(w, `{"rt_cd":"0","output1":[{"acpr":"1595.00","optn_shrn_iscd":"B01%sC41"}],"output2":[{"acpr":"1595.00","optn_shrn_iscd":"C01%sC41"}]}`, m, m)
		case r.URL.Path == kisapi.OptionPricePath:
			// December has 3 days left, so January is the front month.
			quotes := map[string]string{
				"B01612730": `{"hts_kor_isnm":"C 202612   730.0","acpr":"730.00","hts_ints_vltl":"60.0","hts_rmnn_dynu":"3"}`,
				"C01612730": `{"hts_kor_isnm":"P 202612   730.0","acpr":"730.00","hts_ints_vltl":"64.0","hts_rmnn_dynu":"3"}`,
				"B01701730": `{"hts_kor_isnm":"C 202701   730.0","acpr":"730.00","hts_ints_vltl":"50.0","hts_rmnn_dynu":"38"}`,
				"C01701730": `{"hts_kor_isnm":"P 202701   730.0","acpr":"730.00","hts_ints_vltl":"54.0","hts_rmnn_dynu":"38"}`,
			}
			out, ok := quotes[q.Get("FID_INPUT_ISCD")]
			if !ok {
				t.Errorf("option quote %v", q)
				out = `{}`
			}
			fmt.Fprintf(w, `{"rt_cd":"0","output1":%s}`, out)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func sentimentTestServer(t *testing.T) (*Server, http.Handler, *sentimentCollector, *fakeSentimentSources) {
	t.Helper()
	f := newFakeSentimentSources(t)
	t.Setenv("DATA_GO_KR_API_KEY", "dgk")
	t.Setenv("DATA_GO_KR_BASE_URL", f.srv.URL)
	t.Setenv("FRED_API_KEY", "fk")
	t.Setenv("FRED_BASE_URL", f.srv.URL)
	t.Setenv("ECOS_API_KEY", "ek")
	t.Setenv("ECOS_BASE_URL", f.srv.URL)
	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	kis := newTestKis(f.srv.URL)
	c := newSentimentCollector(s.db, kis)
	c.dataGoKr.gap = 0
	s.sentiment = c
	return s, h, c, f
}

func getSentiment(t *testing.T, h http.Handler) (map[string]string, map[string]SentimentIndicator) {
	t.Helper()
	var got MarketSentiment
	getStocksJSON(t, h, "/api/stocks/sentiment", &got)
	status := map[string]string{}
	for _, s := range got.Sources {
		status[s.ID] = s.Status
	}
	inds := map[string]SentimentIndicator{}
	for _, ind := range got.Indicators {
		key := ind.ID
		if ind.Symbol != nil {
			key += ":" + *ind.Symbol
		}
		inds[key] = ind
	}
	return status, inds
}

func lastPoint(t *testing.T, ind SentimentIndicator) MarketPoint {
	t.Helper()
	if len(ind.History) == 0 {
		t.Fatalf("%s: no history", ind.ID)
	}
	return ind.History[len(ind.History)-1]
}

func TestSentimentCollect(t *testing.T) {
	_, h, c, f := sentimentTestServer(t)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","AAPL","MSFT"]`), http.StatusNoContent)
	now := time.Date(2026, 11, 23, 16, 30, 0, 0, shared.Seoul) // Monday after the derivatives close
	if !c.collect(context.Background(), now) {
		t.Fatal("collect failed")
	}
	status, inds := getSentiment(t, h)
	for _, id := range sentimentSources {
		if status[id] != sentimentOK {
			t.Fatalf("source %s = %q", id, status[id])
		}
	}
	// P/C from the regular monthly series only: 750/1000 on 11-20, 500/1000 on 11-19.
	pc := inds["putCallVolume"]
	if len(pc.History) != 2 || pc.History[0] != (MarketPoint{"2026-11-19", 0.5}) || pc.History[1] != (MarketPoint{"2026-11-20", 0.75}) {
		t.Fatalf("put/call volume %+v", pc.History)
	}
	if p := lastPoint(t, inds["putCallOpenInterest"]); p != (MarketPoint{"2026-11-20", 1.5}) {
		t.Fatalf("put/call OI %+v", p)
	}
	if p := lastPoint(t, inds["vkospi"]); p != (MarketPoint{"2026-11-20", 53.18}) {
		t.Fatalf("vkospi %+v", p)
	}
	// KOSPI200 731.2 rounds to the 730 strike; December expires within a week, so January's mean.
	if p := lastPoint(t, inds["atmIv"]); p != (MarketPoint{"2026-11-23", 52}) {
		t.Fatalf("atm iv %+v", p)
	}
	if p := lastPoint(t, inds["vxn"]); p != (MarketPoint{"2026-11-19", 36.48}) {
		t.Fatalf("vxn %+v", p)
	}
	if p := lastPoint(t, inds["dram"]); p != (MarketPoint{"2026-10-01", 541.66}) || len(inds["flash"].History) != 2 {
		t.Fatalf("dram %+v flash %+v", p, inds["flash"])
	}
	// Single-stock volatility only for tracked symbols Cboe covers (MSFT has none).
	if p := lastPoint(t, inds["stockIv:AAPL"]); p.Value != 27.61 || len(inds) != len(sentimentIndicators)+1 {
		t.Fatalf("stock iv %+v, %d indicators", p, len(inds))
	}

	// The next run asks data.go.kr only for the days still without totals, and a holiday repeat of the
	// last session's IV (same value) is not stored under the new date.
	before := f.count("/1160100/" + dataGoKrOptionsPath)
	if !c.collect(context.Background(), now.Add(24*time.Hour)) {
		t.Fatal("second collect failed")
	}
	if got := f.count("/1160100/"+dataGoKrOptionsPath) - before; got != 3 {
		t.Fatalf("second run asked %d option days, want 3 (11-17, 11-18 and 11-23)", got)
	}
	_, inds = getSentiment(t, h)
	if p := lastPoint(t, inds["atmIv"]); p.Date != "2026-11-23" {
		t.Fatalf("unchanged IV stored as %+v", p)
	}

	// Before the close nothing is taken from KIS.
	calls := f.count(kisapi.OptionPricePath)
	if !c.collect(context.Background(), time.Date(2026, 11, 25, 10, 0, 0, 0, shared.Seoul)) || f.count(kisapi.OptionPricePath) != calls {
		t.Fatal("KIS asked before the close")
	}
}

func TestSentimentUnregistered(t *testing.T) {
	_, h, c, f := sentimentTestServer(t)
	f.mu.Lock()
	f.unregistered = true
	f.mu.Unlock()
	if c.collect(context.Background(), time.Date(2026, 11, 23, 16, 30, 0, 0, shared.Seoul)) {
		t.Fatal("collect reported success without 활용신청")
	}
	status, inds := getSentiment(t, h)
	if status[sourceDataGoKrOptions] != sentimentUnregistered || status[sourceDataGoKrIndex] != sentimentUnregistered {
		t.Fatalf("data.go.kr status %v", status)
	}
	// The other sources are unaffected.
	if status[sourceFred] != sentimentOK || status[sourceEcos] != sentimentOK || status[sourceKis] != sentimentOK ||
		len(inds["vxn"].History) == 0 || len(inds["vkospi"].History) != 0 {
		t.Fatalf("status %v, vxn %+v, vkospi %+v", status, inds["vxn"], inds["vkospi"])
	}
}

func TestSentimentUnconfigured(t *testing.T) {
	for _, k := range []string{"DATA_GO_KR_API_KEY", "FRED_API_KEY", "ECOS_API_KEY"} {
		t.Setenv(k, "")
	}
	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	status, inds := getSentiment(t, h)
	for _, id := range sentimentSources {
		if status[id] != sentimentUnconfigured {
			t.Fatalf("source %s = %q", id, status[id])
		}
	}
	if len(inds) != len(sentimentIndicators) || len(inds["vkospi"].History) != 0 {
		t.Fatalf("indicators %+v", inds)
	}
}

// The strike codes the 2026-11-23 board and quotes showed: whole strikes below 1000, letter codes above.
func TestKisStrikeCode(t *testing.T) {
	for strike, want := range map[float64]string{730: "730", 680: "680", 1000: "A01", 1370: "B50", 1470: "B90", 1495: "C01", 1595: "C41"} {
		if got, ok := kisStrikeCode(strike); !ok || got != want {
			t.Errorf("strike %v = %q, want %q", strike, got, want)
		}
	}
	for _, strike := range []float64{732.5, 0, 1001, math.NaN()} {
		if got, ok := kisStrikeCode(strike); ok {
			t.Errorf("strike %v = %q, want none", strike, got)
		}
	}
}

func TestSentimentRejectsUnknownRight(t *testing.T) {
	if _, _, err := optionTotals([]map[string]string{{"prdCtg": kospi200Options, "itmsNm": "코스피200 X 202612 730.0", "trqu": "1", "opnint": "1"}}); err == nil {
		t.Fatal("unknown right accepted")
	}
}
