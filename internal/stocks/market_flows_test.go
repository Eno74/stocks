package stocks

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// fakeMarketFlows serves KIS, Toss, data.go.kr (KOFIA), FRED and Yahoo behind the market flows collector.
// Every source answers for the weekdays up to last; KIS program pages hold 15 days.
type fakeMarketFlows struct {
	srv          *httptest.Server
	last         string
	mu           sync.Mutex
	unregistered bool
	failProgram  bool
	queries      map[string][]string // path -> raw queries
}

func (f *fakeMarketFlows) seen(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries[path]...)
}

// fakeDayIndex is a small number that differs between days.
func fakeDayIndex(date string) int {
	t, _ := time.Parse(shared.DateLayout, date)
	return int(t.Unix()/86400)%50 + 1
}

func newFakeMarketFlows(t *testing.T, last string) *fakeMarketFlows {
	f := &fakeMarketFlows{last: last, queries: map[string][]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.queries[r.URL.Path] = append(f.queries[r.URL.Path], r.URL.RawQuery)
		unregistered, failProgram := f.unregistered, f.failProgram
		f.mu.Unlock()
		day := func(key string) string {
			d, err := time.Parse(kisDay, q.Get(key))
			if err != nil {
				t.Errorf("%s %s %q", r.URL.Path, key, q.Get(key))
			}
			return d.Format(shared.DateLayout)
		}
		switch path := r.URL.Path; {
		case path == "/oauth2/tokenP":
			fmt.Fprint(w, `{"access_token":"kis","expires_in":86400}`)
		case path == "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"toss","expires_in":3600}`)
		case path == kisapi.ProgramTradePath:
			if failProgram {
				http.Error(w, "down", http.StatusInternalServerError)
				return
			}
			if q.Get("FID_COND_MRKT_DIV_CODE") != "J" || r.Header.Get("tr_id") != kisProgramTradeTR {
				t.Errorf("program query %v", q)
			}
			scale := map[string]float64{"K": 1, "Q": 0.5}[q.Get("FID_MRKT_CLS_CODE")]
			days := fakeWeekdays(day("FID_INPUT_DATE_1"), min(day("FID_INPUT_DATE_2"), f.last))
			var rows []string
			for _, d := range days[:min(len(days), 15)] {
				i := float64(fakeDayIndex(d)) * scale
				rows = append(rows, fmt.Sprintf(`{"stck_bsop_date":%q,"arbt_smtn_ntby_tr_pbmn":"%.1f","nabt_smtn_ntby_tr_pbmn":"%.1f"}`,
					strings.ReplaceAll(d, "-", ""), i, -2*i))
			}
			fmt.Fprintf(w, `{"rt_cd":"0","output":[%s]}`, strings.Join(rows, ","))
		case path == kisapi.FuturesBoardPath:
			if q.Get("FID_COND_MRKT_DIV_CODE") != "F" || r.Header.Get("tr_id") != kisFuturesBoardTR {
				t.Errorf("futures board query %v", q)
			}
			// A spread row is not a futures month.
			fmt.Fprint(w, `{"rt_cd":"0","output":[{"futs_shrn_iscd":"101X03","hts_otst_stpl_qty":"60000","hts_rmnn_dynu":"80"},
				{"futs_shrn_iscd":"101W12","hts_otst_stpl_qty":"240000","hts_rmnn_dynu":"17"},
				{"futs_shrn_iscd":"401W12X03","hts_otst_stpl_qty":"9999","hts_rmnn_dynu":"17"}]}`)
		case path == kisapi.OptionPricePath:
			if q.Get("FID_COND_MRKT_DIV_CODE") != "F" || q.Get("FID_INPUT_ISCD") != "101W12" {
				t.Errorf("futures quote %v", q)
			}
			fmt.Fprint(w, `{"rt_cd":"0","output1":{"futs_prpr":"745.30","mrkt_basis":"1.25","basis":"1.10","dprt":"0.02"}}`)
		case path == kisapi.ETFPricePath:
			if q.Get("FID_INPUT_ISCD") == "360750" {
				fmt.Fprint(w, `{"rt_cd":"0","output":{"stck_prpr":"15010","nav":"15000.5","lstn_stcn":"12500000"}}`)
				return
			}
			fmt.Fprint(w, `{"rt_cd":"0","output":{"stck_prpr":"0","nav":"0.00","lstn_stcn":"0"}}`)
		case strings.HasPrefix(path, "/api/v1/market-indicators/") && strings.HasSuffix(path, "/investor-trading"):
			market := strings.Split(path, "/")[4]
			if q.Get("interval") != "1d" || market != "KOSPI" && market != "KOSDAQ" {
				t.Errorf("investors %s %v", path, q)
			}
			until := cmp.Or(q.Get("until"), f.last)
			count, _ := strconv.Atoi(q.Get("count"))
			days := fakeWeekdays(shiftDate(f.last, -150), min(until, f.last))
			page := days[:min(len(days), count)]
			var rows []string
			for _, d := range page {
				i := fakeDayIndex(d)
				amount := func(buy, sell int) string { return fmt.Sprintf(`{"buyAmount":"%d","sellAmount":"%d"}`, buy, sell) }
				rows = append(rows, fmt.Sprintf(`{"date":%q,"updatedAt":"2026-06-11T18:10:00+09:00","individual":%s,"foreigner":%s,"otherCorporation":%s,
					"institution":{"buyAmount":"700","sellAmount":"600","breakdown":{"pensionFund":%s,"financialInvestment":%s,"trust":%s,
					"privateEquityFund":%s,"insurance":%s,"bank":%s,"otherFinancialInstitution":%s}}}`,
					d, amount(1000, 1000+i), amount(2000+i, 2000), amount(10, 10), amount(100+i, 100), amount(100, 100+2*i),
					amount(100, 100), amount(100, 100), amount(100, 100), amount(100, 100), amount(100, 100)))
			}
			next := "null"
			if len(page) < len(days) {
				next = strconv.Quote(shiftDate(page[len(page)-1], -1))
			}
			fmt.Fprintf(w, `{"result":{"nextUntil":%s,"records":[%s]}}`, next, strings.Join(rows, ","))
		case strings.HasPrefix(path, "/1160100/service/GetKofiaStatisticsInfoService/"):
			if q.Get("serviceKey") != "dgk" || q.Get("resultType") != "json" || q.Get("beginBasDt") == "" {
				t.Errorf("kofia query %v", q)
			}
			if unregistered {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `<OpenAPI_ServiceResponse><cmmMsgHeader><returnAuthMsg>SERVICE_KEY_IS_NOT_REGISTERED_ERROR</returnAuthMsg></cmmMsgHeader></OpenAPI_ServiceResponse>`)
				return
			}
			prev := fakeWeekdays("2000-01-01", f.last)[1]
			var items []string
			for _, d := range []string{prev, f.last} {
				i := fakeDayIndex(d)
				b := strings.ReplaceAll(d, "-", "")
				if strings.HasSuffix(path, "getGrantingOfCreditBalanceInfo") {
					items = append(items, fmt.Sprintf(`{"basDt":%q,"crdTrFingWhl":"%d","crdTrFingScrs":"%d","crdTrFingKosdaq":"%d","crdTrLndrWhl":"1"}`,
						b, 30000+i, 20000+i, 10000))
				} else {
					// A field left out is skipped.
					items = append(items, fmt.Sprintf(`{"basDt":%q,"invrDpsgAmt":"%d","brkTrdUcolMny":"1000","brkTrdUcolMnyVsOppsTrdAmt":"%d","ucolMnyVsOppsTrdRlImpt":".5"}`,
						b, 500000+i, i))
				}
			}
			fmt.Fprintf(w, `{"response":{"header":{"resultCode":"00"},"body":{"totalCount":2,"items":{"item":[%s]}}}}`, strings.Join(items, ","))
		case path == "/fred/series/observations":
			if q.Get("series_id") != seriesBroadDollar || q.Get("api_key") != "fk" {
				t.Errorf("fred query %v", q)
			}
			fmt.Fprintf(w, `{"observations":[{"date":%q,"value":"121.5"},{"date":%q,"value":"."}]}`, shiftDate(f.last, -7), f.last)
		case path == "/v8/finance/chart/"+yahooDollarIndex:
			// Two settled days and the bar of the collector's New York date, which has not closed.
			var ts []string
			var closes []string
			for i, d := range []string{shiftDate(f.last, -2), shiftDate(f.last, -1), f.last} {
				at, _ := time.ParseInLocation(shared.DateLayout, d, shared.NewYork)
				ts = append(ts, strconv.FormatInt(at.Add(9*time.Hour).Unix(), 10))
				closes = append(closes, fmt.Sprintf("%v", 104+float64(i)/2))
			}
			c := strings.Join(closes, ",")
			fmt.Fprintf(w, `{"chart":{"result":[{"timestamp":[%s],"events":{},"indicators":{"quote":[{"open":[%s],"high":[%s],"low":[%s],"close":[%s],"volume":[0,0,0]}],"adjclose":[{"adjclose":[%s]}]}}]}}`,
				strings.Join(ts, ","), c, c, c, c, c)
		default:
			t.Errorf("unexpected %s", path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// marketFlowsTestServer is a server whose market flows collector reads the fake; now is a KRX trading
// day before today at 16:10 Seoul, after the close.
func marketFlowsTestServer(t *testing.T) (*Server, http.Handler, *marketFlowCollector, *fakeMarketFlows, time.Time) {
	t.Helper()
	day := time.Now().In(shared.Seoul).AddDate(0, 0, -1)
	for !krxTradingDay(day) || day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, -1)
	}
	y, m, d := day.Date()
	now := time.Date(y, m, d, 16, 10, 0, 0, shared.Seoul)
	f := newFakeMarketFlows(t, now.Format(shared.DateLayout))
	t.Setenv("DATA_GO_KR_API_KEY", "dgk")
	t.Setenv("DATA_GO_KR_BASE_URL", f.srv.URL)
	t.Setenv("FRED_API_KEY", "fk")
	t.Setenv("FRED_BASE_URL", f.srv.URL)
	t.Setenv("YAHOO_BASE_URL", f.srv.URL)
	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	s.WatchETFFlows([]string{"360750", "9E0009"})
	c := newMarketFlowCollector(s)
	c.kis, c.toss = newTestKis(f.srv.URL), newTestToss(f.srv.URL)
	c.dataGoKr.gap = 0
	c.yahoo.gap = 0
	c.autoKick = false
	for _, id := range marketFlowSources {
		c.status[id] = sentimentPending
	}
	s.marketFlows = c
	return s, h, c, f, now
}

func getMarketFlows(t *testing.T, h http.Handler) (map[string]string, map[string]MarketFlowSeries) {
	t.Helper()
	var got MarketFlows
	getStocksJSON(t, h, "/api/stocks/market-flows", &got)
	status := map[string]string{}
	for _, s := range got.Sources {
		status[s.ID] = s.Status
	}
	series := map[string]MarketFlowSeries{}
	for _, s := range got.Series {
		key := s.ID + "|" + s.Market
		if s.Symbol != nil {
			key += "|" + *s.Symbol
		}
		series[key] = s
	}
	return status, series
}

func pointOn(s MarketFlowSeries, date string) (float64, bool) {
	for _, p := range s.History {
		if p.Date == date {
			return p.Value, true
		}
	}
	return 0, false
}

func TestMarketFlowsCollect(t *testing.T) {
	s, h, c, f, now := marketFlowsTestServer(t)
	ctx := context.Background()
	today := now.Format(shared.DateLayout)
	prev := fakeWeekdays("2000-01-01", today)[1]
	// The listed shares stored the trading day before make today's flow.
	if _, err := s.db.Exec(`INSERT INTO market_flows (series, date, value, fetched_at) VALUES (?, ?, 12000000, 0)`,
		etfSeries("SHARES", "360750"), prev); err != nil {
		t.Fatal(err)
	}
	if !c.collect(ctx, now) {
		t.Fatal("collect failed")
	}
	status, series := getMarketFlows(t, h)
	for _, id := range marketFlowSources {
		if status[id] != sentimentOK {
			t.Errorf("source %s = %q", id, status[id])
		}
	}
	// The answer serves the days since marketFlowHistoryDays before the request.
	served := fakeWeekdays(time.Now().In(shared.Seoul).AddDate(0, 0, -marketFlowHistoryDays).Format(shared.DateLayout), today)
	// Program trading: million KRW sent, KRW served, a first run back marketFlowBackfillDays over pages.
	arb := series["programArbitrage|KOSDAQ"]
	if len(arb.History) != len(served) || arb.UpdatedAt == nil {
		t.Fatalf("program history %d points, want %d", len(arb.History), len(served))
	}
	if v, _ := pointOn(series["programNonArbitrage|KOSPI"], today); v != -2*float64(fakeDayIndex(today))*1e6 {
		t.Errorf("non-arbitrage %v", v)
	}
	if v, _ := pointOn(arb, prev); v != float64(fakeDayIndex(prev))*0.5*1e6 {
		t.Errorf("KOSDAQ arbitrage %v", v)
	}
	if n := len(f.seen(kisapi.ProgramTradePath)); n < 2*(marketFlowBackfillDays*5/7/15) {
		t.Errorf("%d program pages", n)
	}
	// Investors: buy minus sell, the seven kinds of institutions under their Toss names.
	i := float64(fakeDayIndex(today))
	for key, want := range map[string]float64{"individual|KOSPI": -i, "foreigner|KOSDAQ": i, "institution|KOSPI": 100,
		"pensionFund|KOSPI": i, "financialInvestment|KOSDAQ": -2 * i, "otherCorporation|KOSPI": 0, "otherFinancialInstitution|KOSDAQ": 0} {
		if v, ok := pointOn(series[key], today); !ok || v != want {
			t.Errorf("%s = %v, want %v", key, v, want)
		}
	}
	if n := len(series["trust|KOSPI"].History); n != len(served) {
		t.Errorf("investor history %d, want %d", n, len(served))
	}
	// Futures: every month's open interest without the spread, the front month's basis.
	for key, want := range map[string]float64{"futuresOpenInterest|": 300000, "futuresFrontOpenInterest|": 240000,
		"futuresBasis|": 1.25, "futuresTheoreticalBasis|": 1.10, "futuresGap|": 0.02} {
		if v, ok := pointOn(series[key], today); !ok || v != want {
			t.Errorf("%s = %v, want %v", key, v, want)
		}
	}
	// KOFIA: KRW as sent; the forced sale share in percent.
	for key, want := range map[string]float64{"creditLoan|": 30000 + i, "creditLoan|KOSPI": 20000 + i, "creditLoan|KOSDAQ": 10000,
		"investorDeposit|": 500000 + i, "unsettled|": 1000, "forcedSale|": i, "forcedSaleShare|": 0.5} {
		if v, ok := pointOn(series[key], today); !ok || v != want {
			t.Errorf("%s = %v, want %v", key, v, want)
		}
	}
	// FRED skips its missing day; Yahoo's bar of today in New York is not settled.
	if h := series["dollarBroad|"].History; len(h) != 1 || h[0] != (MarketPoint{shiftDate(today, -7), 121.5}) {
		t.Errorf("broad dollar %+v", h)
	}
	if h := series["dxy|"].History; len(h) != 2 || h[1] != (MarketPoint{shiftDate(today, -1), 104.5}) {
		t.Errorf("dxy %+v", h)
	}
	// The ETF: listed shares and the flow (new shares times the NAV); one KIS gives nothing for is empty.
	etf := series["etfFlow||360750"]
	if len(etf.History) != 1 || etf.History[0] != (MarketPoint{today, 500000 * 15000.5}) {
		t.Errorf("etf flow %+v", etf.History)
	}
	if h := series["etfShares||360750"].History; len(h) != 2 || h[1].Value != 12500000 {
		t.Errorf("etf shares %+v", h)
	}
	if h := series["etfFlow||9E0009"].History; len(h) != 0 {
		t.Errorf("unknown etf %+v", h)
	}

	// A rerun asks each source from marketFlowOverlapDays before its newest day only.
	before := len(f.seen(kisapi.ProgramTradePath))
	if !c.collect(ctx, now) {
		t.Fatal("rerun failed")
	}
	program := f.seen(kisapi.ProgramTradePath)[before:]
	if len(program) != 2 || !strings.Contains(program[0], "FID_INPUT_DATE_1="+strings.ReplaceAll(shiftDate(today, -marketFlowOverlapDays), "-", "")) {
		t.Errorf("rerun program queries %v", program)
	}
}

// A source that fails or waits for 활용신청 reports it; the others are stored. No alert is sent: the
// collector only logs.
func TestMarketFlowsFailures(t *testing.T) {
	_, h, c, f, now := marketFlowsTestServer(t)
	f.mu.Lock()
	f.unregistered, f.failProgram = true, true
	f.mu.Unlock()
	if c.collect(context.Background(), now) {
		t.Fatal("collect succeeded with failing sources")
	}
	status, series := getMarketFlows(t, h)
	if status[sourceKofia] != sentimentUnregistered || status[sourceKis] != sentimentFailed || status[sourceToss] != sentimentOK {
		t.Fatalf("status %v", status)
	}
	// KIS's futures still came in after its program trading failed.
	if len(series["programArbitrage|KOSPI"].History) != 0 || len(series["futuresOpenInterest|"].History) != 1 ||
		len(series["creditLoan|"].History) != 0 || len(series["foreigner|KOSPI"].History) == 0 {
		t.Fatalf("series after failures: program %d futures %d credit %d investors %d", len(series["programArbitrage|KOSPI"].History),
			len(series["futuresOpenInterest|"].History), len(series["creditLoan|"].History), len(series["foreigner|KOSPI"].History))
	}
}

// Before the close the futures and the ETFs are not read; during the session a refresh asks for today
// only.
func TestMarketFlowsSessionTimes(t *testing.T) {
	s, _, c, f, now := marketFlowsTestServer(t)
	ctx := context.Background()
	morning := now.Add(-6 * time.Hour) // 10:10 Seoul
	if !c.collect(ctx, morning) {
		t.Fatal("collect failed")
	}
	if n := len(f.seen(kisapi.FuturesBoardPath)) + len(f.seen(kisapi.ETFPricePath)); n != 0 {
		t.Fatalf("%d snapshot calls during the session", n)
	}
	if late := now.Add(2 * time.Hour); snapshotTime(late) {
		t.Fatal("18:10 is in the night session")
	}
	beforePrograms := len(f.seen(kisapi.ProgramTradePath))
	beforeInvestors := len(f.seen("/api/v1/market-indicators/KOSPI/investor-trading"))
	c.intraday(ctx, morning)
	today := strings.ReplaceAll(now.Format(shared.DateLayout), "-", "")
	for _, q := range f.seen(kisapi.ProgramTradePath)[beforePrograms:] {
		if !strings.Contains(q, "FID_INPUT_DATE_1="+today) || !strings.Contains(q, "FID_INPUT_DATE_2="+today) {
			t.Errorf("intraday program query %s", q)
		}
	}
	investors := f.seen("/api/v1/market-indicators/KOSPI/investor-trading")[beforeInvestors:]
	if len(investors) != 1 || !strings.Contains(investors[0], "count=2") {
		t.Errorf("intraday investor queries %v", investors)
	}
	var at int64
	if err := s.db.QueryRow(`SELECT fetched_at FROM market_flows WHERE series = ? AND date = ?`,
		investorSeries("foreigner", "KOSPI"), now.Format(shared.DateLayout)).Scan(&at); err != nil || at != morning.Unix() {
		t.Fatalf("intraday row fetched at %d (%v)", at, err)
	}
	// Outside the session a request starts nothing.
	c.autoKick = true
	c.kickIntraday(now)
	if !c.intradayAt.IsZero() {
		t.Fatal("kicked after the close")
	}
}

func TestNextMarketFlowRun(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, shared.Seoul)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for now, want := range map[string]string{"2026-11-23 09:00": "2026-11-23 16:00", "2026-11-23 16:00": "2026-11-23 18:40",
		"2026-11-23 18:40": "2026-11-24 16:00", "2026-11-30 23:59": "2026-12-01 16:00"} {
		if got := nextMarketFlowRun(at(now)); !got.Equal(at(want)) {
			t.Errorf("next run after %s = %v, want %s", now, got, want)
		}
	}
}
