package stocks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// fakeKisFundamentals answers the three fundamentals quotations. 005930 and 000660 are domestic
// (000660 without foreign holdings, designated 관리종목, 단기과열 and 투자경고), AAPL and QQQ (a fund: EPS
// and BPS 0) are on NASDAQ, KO (a loss) on NYSE; anything else is quoted nowhere. KO's dividends come
// on two rights pages.
func fakeKisFundamentals(t *testing.T, w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, fakeKisFundamentalsBody(t, w.Header(), r))
}

func fakeKisFundamentalsBody(t *testing.T, out http.Header, r *http.Request) string {
	path, q := r.URL.Path, r.URL.Query()
	const ok = `{"rt_cd":"0","msg_cd":"MCA00000","output":`
	switch path {
	case kisapi.DomesticPricePath:
		if q.Get("FID_COND_MRKT_DIV_CODE") != "J" {
			t.Errorf("kis domestic price query %v", q)
		}
		switch q.Get("FID_INPUT_ISCD") {
		case "005930":
			return ok + `{"stck_prpr":"70000","lstn_stcn":"1000","frgn_hldn_qty":"400","hts_frgn_ehrt":"80.00","mang_issu_cls_code":"N","temp_stop_yn":"N","sltr_yn":"N","short_over_yn":"N","mrkt_warn_cls_code":"00"}}`
		case "000660":
			return ok + `{"stck_prpr":"100000","lstn_stcn":"500","frgn_hldn_qty":"","mang_issu_cls_code":"Y","temp_stop_yn":"N","sltr_yn":"N","short_over_yn":"Y","mrkt_warn_cls_code":"02"}}`
		}
		return ok + `{"stck_prpr":"","lstn_stcn":"","frgn_hldn_qty":""}}`
	case kisapi.OverseasDetailPath:
		quotes := map[string]string{
			"NAS:AAPL": `{"last":"200.0000","shar":"100","epsx":"8.00","bpsx":"4.00"}`,
			"NAS:QQQ":  `{"last":"500.0000","shar":"10","epsx":"0.00","bpsx":"0.00"}`,
			"NYS:KO":   `{"last":"60.0000","shar":"50","epsx":"-2.00","bpsx":"10.00"}`,
		}
		out, found := quotes[q.Get("EXCD")+":"+q.Get("SYMB")]
		if !found {
			out = `{"last":"","shar":"","epsx":"","bpsx":""}`
		}
		return ok + out + `}`
	}
	today := time.Now().In(newYork)
	if q.Get("RGHT_TYPE_CD") != kisCashDividend || q.Get("INQR_END_DT") != today.Format(kisDay) ||
		q.Get("INQR_STRT_DT") != today.AddDate(0, 0, -364).Format(kisDay) {
		t.Errorf("kis rights query %v", q)
	}
	row := func(amount, confirmed, currency string) string {
		return fmt.Sprintf(`{"rght_type_cd":"03","acpl_bass_dt":"20260101","alct_frcr_unpr":%q,"crcy_cd":%q,"dfnt_yn":%q}`,
			amount, currency, confirmed)
	}
	switch q.Get("PDNO") + ":" + q.Get("PRDT_TYPE_CD") {
	case "AAPL:512":
		return ok + `[` + row("0.25000", "Y", "USD") + `,` + row("0.25000", "Y", "USD") + `,` + row("0.30000", "N", "USD") + `]}`
	case "KO:513":
		// Page one names the rest with tr_cont M and its continuation keys; page two is the last.
		if r.Header.Get("tr_cont") != "N" {
			out.Set("tr_cont", "M")
			return ok + `[` + row("0.51000", "Y", "USD") + `],"ctx_area_nk50":"KO-next","ctx_area_fk50":"KO-f"}`
		}
		if q.Get("CTX_AREA_NK50") != "KO-next" || q.Get("CTX_AREA_FK50") != "KO-f" {
			t.Errorf("kis rights continuation %v", q)
		}
		out.Set("tr_cont", "D")
		return ok + `[` + row("0.49000", "Y", "USD") + `],"ctx_area_nk50":"","ctx_area_fk50":"KO-f"}`
	}
	return ok + `[]}`
}

// fakeDart serves the OpenDART corp codes and the three business-report APIs of 005930 for the last
// fiscal year; every other year has no report. status, when set, answers alotMatter with that status.
// maxInflight is the most requests it ever served at once.
type fakeDart struct {
	srv                   *httptest.Server
	mu                    sync.Mutex
	calls                 map[string]int
	status                string
	inflight, maxInflight int
}

func (f *fakeDart) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func (f *fakeDart) setStatus(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = s
}

func newFakeDart(t *testing.T) *fakeDart {
	f := &fakeDart{calls: map[string]int{}}
	corpZip := dartCorpZip(t)
	year := strconv.Itoa(time.Now().In(shared.Seoul).Year() - 1)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.calls[r.URL.Path]++
		status := f.status
		f.inflight++
		f.maxInflight = max(f.maxInflight, f.inflight)
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.inflight--
			f.mu.Unlock()
		}()
		time.Sleep(time.Millisecond) // long enough for overlapping requests to show
		if r.Method != http.MethodGet || q.Get("crtfc_key") != "dartkey" {
			t.Errorf("dart %s %s key %q", r.Method, r.URL.Path, q.Get("crtfc_key"))
		}
		if r.URL.Path == "/api/corpCode.xml" {
			w.Write(corpZip)
			return
		}
		if q.Get("corp_code") != "00126380" || q.Get("reprt_code") != dartAnnualReport {
			t.Errorf("dart %s query %v", r.URL.Path, q)
		}
		if r.URL.Path == "/api/alotMatter.json" && status != "" {
			fmt.Fprintf(w, `{"status":%q,"message":"limit"}`, status)
			return
		}
		if q.Get("bsns_year") != year {
			fmt.Fprint(w, `{"status":"013","message":"no data"}`)
			return
		}
		switch r.URL.Path {
		case "/api/alotMatter.json":
			fmt.Fprint(w, `{"status":"000","list":[
				{"se":"(별도)주당순이익(원)","stock_knd":"-","thstrm":"6,000"},
				{"se":"(연결)주당순이익(원)","stock_knd":"-","thstrm":"7,000"},
				{"se":"주당 현금배당금(원)","stock_knd":"보통주","thstrm":"1,400"},
				{"se":"주당 현금배당금(원)","stock_knd":"우선주","thstrm":"1,401"}]}`)
		case "/api/stockTotqySttus.json":
			fmt.Fprint(w, `{"status":"000","list":[
				{"se":"보통주","distb_stock_co":"1,000"},{"se":"우선주","distb_stock_co":"250"},{"se":"합계","distb_stock_co":"1,250"}]}`)
		case "/api/fnlttSinglAcntAll.json":
			if q.Get("fs_div") != "CFS" {
				t.Errorf("dart statements %v, want the consolidated ones", q)
			}
			fmt.Fprint(w, `{"status":"000","list":[
				{"sj_div":"BS","account_id":"ifrs-full_Equity","thstrm_amount":"30000000"},
				{"sj_div":"SCE","account_id":"ifrs-full_EquityAttributableToOwnersOfParent","thstrm_amount":"1"},
				{"sj_div":"BS","account_id":"ifrs-full_EquityAttributableToOwnersOfParent","thstrm_amount":"25000000"}]}`)
		default:
			t.Errorf("dart path %s", r.URL.Path)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// fundamentalsTestServer is stocksTestServer with KIS and a fake DART (withDart sets its key).
func fundamentalsTestServer(t *testing.T, withDart bool) (*fundamentalsCollector, http.Handler, *fakeBroker, *fakeDart) {
	t.Helper()
	dart := newFakeDart(t)
	key := ""
	if withDart {
		key = "dartkey"
	}
	t.Setenv("DART_API_KEY", key)
	t.Setenv("DART_BASE_URL", dart.srv.URL)
	s, h, _, kis := stocksTestServer(t, false, true)
	c := newFundamentalsCollector(s)
	c.dart.gap = 0
	return c, h, kis, dart
}

func getFundamentals(t *testing.T, h http.Handler, symbol string) StockFundamentals {
	t.Helper()
	var out StockFundamentals
	getStocksJSON(t, h, "/api/stocks/fundamentals?symbol="+symbol, &out)
	return out
}

// checkMissing fails unless the snapshot's null fields are exactly want, with those reasons.
func checkMissing(t *testing.T, symbol string, f *FundamentalsSnapshot, want map[string]string) {
	t.Helper()
	fields := map[string]*float64{
		"price": f.Price, "shares": f.Shares, "marketCap": f.MarketCap, "eps": f.EPS, "bps": f.BPS, "dps": f.DPS,
		"per": f.PER, "pbr": f.PBR, "dividendYield": f.DividendYield, "roe": f.ROE, "foreignRate": f.ForeignRate,
	}
	for name, v := range fields {
		if (v == nil) != (want[name] != "") || f.Missing[name] != want[name] {
			t.Errorf("%s %s = %v, reason %q, want reason %q", symbol, name, v, f.Missing[name], want[name])
		}
	}
	if len(f.Missing) != len(want) {
		t.Errorf("%s missing %v, want %v", symbol, f.Missing, want)
	}
}

func TestFundamentalsCollect(t *testing.T) {
	c, h, kis, dart := fundamentalsTestServer(t, true)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660","AAPL","QQQ","KO","ZZZZ"]`), http.StatusNoContent)
	now := time.Now()
	if failed := c.collect(context.Background(), now); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	year := strconv.Itoa(now.In(shared.Seoul).Year() - 1)

	// Samsung: KIS quote, DART consolidated EPS, parent equity over all outstanding shares, common DPS.
	got := getFundamentals(t, h, "005930")
	f := got.Latest
	if !got.Configured || !got.Tracked || f == nil || f.Date != fundamentalsDate(now) || f.Currency != "KRW" ||
		f.QuoteSource != "kis" || f.StatementSource == nil || *f.StatementSource != "dart" || f.Period == nil || *f.Period != year {
		t.Fatalf("005930 %+v", got)
	}
	if !near(f.MarketCap, 70000000) || !near(f.EPS, 7000) || !near(f.PER, 10) || !near(f.BPS, 20000) || !near(f.PBR, 3.5) ||
		!near(f.DPS, 1400) || !near(f.DividendYield, 2) || !near(f.ROE, 35) || !near(f.ForeignRate, 40) {
		t.Fatalf("005930 %+v", *f)
	}
	checkMissing(t, "005930", f, map[string]string{})

	// No DART corp code: the statements and every ratio built on them are not covered.
	f = getFundamentals(t, h, "000660").Latest
	if !near(f.MarketCap, 50000000) {
		t.Fatalf("000660 %+v", *f)
	}
	checkMissing(t, "000660", f, map[string]string{"eps": "not-covered", "bps": "not-covered", "dps": "not-covered",
		"per": "not-covered", "pbr": "not-covered", "dividendYield": "not-covered", "roe": "not-covered", "foreignRate": "no-data"})

	// US: KIS EPS and BPS, confirmed dividends of the last year; no foreign ownership figure.
	f = getFundamentals(t, h, "AAPL").Latest
	if f.Currency != "USD" || f.Period != nil || f.StatementSource == nil || *f.StatementSource != "kis" ||
		!near(f.MarketCap, 20000) || !near(f.PER, 25) || !near(f.PBR, 50) || !near(f.DPS, 0.5) || !near(f.DividendYield, 0.25) || !near(f.ROE, 200) {
		t.Fatalf("AAPL %+v", *f)
	}
	checkMissing(t, "AAPL", f, map[string]string{"foreignRate": "not-applicable"})
	f = getFundamentals(t, h, "QQQ").Latest
	if !near(f.DividendYield, 0) {
		t.Fatalf("QQQ %+v", *f)
	}
	checkMissing(t, "QQQ", f, map[string]string{"eps": "no-data", "bps": "no-data", "per": "no-data", "pbr": "no-data",
		"roe": "no-data", "foreignRate": "not-applicable"})
	f = getFundamentals(t, h, "KO").Latest
	// 0.51 + 0.49 over two rights pages, at 60.
	if !near(f.PBR, 6) || !near(f.ROE, -20) || !near(f.DividendYield, 1.0/60*100) {
		t.Fatalf("KO %+v", *f)
	}
	checkMissing(t, "KO", f, map[string]string{"per": "deficit", "foreignRate": "not-applicable"})
	f = getFundamentals(t, h, "ZZZZ").Latest
	all := map[string]string{}
	for _, name := range []string{"price", "shares", "marketCap", "eps", "bps", "dps", "per", "pbr", "dividendYield", "roe", "foreignRate"} {
		all[name] = "not-covered"
	}
	checkMissing(t, "ZZZZ", f, all)

	// With Yahoo's history the dividend is its distributions of the last year, whatever KIS lists; a history
	// that stopped is not used.
	day := func(back int) string { return now.In(shared.Seoul).AddDate(0, 0, -back).Format(shared.DateLayout) }
	bars := func(newest int) {
		t.Helper()
		if _, err := c.s.db.Exec(`DELETE FROM stock_yahoo_candles`); err != nil {
			t.Fatal(err)
		}
		if _, err := c.s.db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
			VALUES ('AAPL', ?, 1, 1, 1, 1, 1, 1)`, day(newest)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.s.db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ('AAPL', ?, 9), ('AAPL', ?, 0.5), ('AAPL', ?, 0.7)`,
		day(400), day(200), day(100)); err != nil {
		t.Fatal(err)
	}
	bars(3)
	f = getFundamentals(t, h, "AAPL").Latest
	if !near(f.DPS, 1.2) || !near(f.DividendYield, 0.6) || f.DividendSource == nil || *f.DividendSource != "yahoo" ||
		*f.StatementSource != "kis" || !near(f.PER, 25) {
		t.Fatalf("AAPL with Yahoo's dividends %+v", *f)
	}
	bars(yahooFreshDays + 5)
	if f = getFundamentals(t, h, "AAPL").Latest; !near(f.DPS, 0.5) || *f.DividendSource != "kis" {
		t.Fatalf("AAPL with a stale Yahoo history %+v", *f)
	}

	// The accessor of the value and quality factors gives the same derived snapshot.
	acc, err := latestFundamentals(context.Background(), c.s.db, []string{"005930", "AAPL", "NONE"})
	if err != nil || len(acc) != 2 || !near(acc["005930"].PER, 10) || !near(acc["AAPL"].DividendYield, 0.25) {
		t.Fatalf("latestFundamentals %+v %v", acc, err)
	}

	// A rerun in the slot asks nobody; the next day asks KIS for quotes only (statements are fresh)
	// and remembers which exchange quotes each US stock.
	calls := func() [4]int {
		return [4]int{kis.callCount(kisapi.DomesticPricePath), kis.callCount(kisapi.OverseasDetailPath),
			kis.callCount(kisapi.RightsPath), dart.count("/api/alotMatter.json")}
	}
	before := calls()
	c.collect(context.Background(), now)
	if calls() != before {
		t.Fatalf("rerun calls %v, before %v", calls(), before)
	}
	c.collect(context.Background(), now.Add(24*time.Hour))
	after := calls()
	if want := [4]int{before[0] + 2, before[1] + 3 + 3, before[2], before[3]}; after != want {
		t.Fatalf("next day calls %v, want %v", after, want)
	}
	acc, _ = latestFundamentals(context.Background(), c.s.db, []string{"005930"})
	if f := acc["005930"]; f.Date != fundamentalsDate(now.Add(24*time.Hour)) || !near(f.PER, 10) || f.Period == nil {
		t.Fatalf("next day 005930 %+v", f)
	}

	// Rows older than fundamentalsKeepDays go at the next run.
	rows := func() (n int) {
		t.Helper()
		if err := c.s.db.QueryRow(`SELECT count(*) FROM stock_fundamentals`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	old := &FundamentalsSnapshot{Date: now.In(shared.Seoul).AddDate(0, 0, -fundamentalsKeepDays-1).Format(shared.DateLayout),
		Currency: "KRW", Price: new(1.0), QuoteSource: "kis", Missing: map[string]string{}}
	if err := storeFundamentals(context.Background(), c.s.db, "005930", old); err != nil {
		t.Fatal(err)
	}
	kept := rows() - 1
	c.collect(context.Background(), now.Add(24*time.Hour))
	if n := rows(); n != kept {
		t.Fatalf("%d rows after pruning, want %d", n, kept)
	}

	// Symbols the account does not track answer nothing, even when stored; the next run drops them.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `[]`), http.StatusNoContent)
	if got := getFundamentals(t, h, "005930"); got.Tracked || got.Latest != nil {
		t.Fatalf("untracked %+v", got)
	}
	c.collect(context.Background(), now.Add(24*time.Hour))
	if n := rows(); n != 0 {
		t.Fatalf("%d rows of untracked symbols kept", n)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/fundamentals?symbol=aapl", ""), http.StatusBadRequest)
}

// The event and fundamentals collectors share one DART source: its requests never overlap and the
// corp-code table is downloaded once.
func TestDartSourceSerializesRequests(t *testing.T) {
	c, _, _, dart := fundamentalsTestServer(t, true)
	d := c.s.stocks.dart
	now := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := d.annualStatements(context.Background(), "005930", now); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	dart.mu.Lock()
	defer dart.mu.Unlock()
	if dart.maxInflight != 1 || dart.calls["/api/corpCode.xml"] != 1 || dart.calls["/api/alotMatter.json"] != 4 {
		t.Fatalf("max %d in flight, calls %v", dart.maxInflight, dart.calls)
	}
}

func TestFundamentalsDartFailureRetries(t *testing.T) {
	c, h, _, dart := fundamentalsTestServer(t, true)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	dart.setStatus("020") // over the request limit
	now := time.Now()
	if failed := c.collect(context.Background(), now); failed != 1 {
		t.Fatalf("%d failed, want 1", failed)
	}
	f := getFundamentals(t, h, "005930").Latest
	if !near(f.MarketCap, 70000000) || !near(f.ForeignRate, 40) {
		t.Fatalf("quote part %+v", *f)
	}
	checkMissing(t, "005930", f, map[string]string{"eps": "upstream", "bps": "upstream", "dps": "upstream",
		"per": "upstream", "pbr": "upstream", "dividendYield": "upstream", "roe": "upstream"})

	// The retry in the same slot asks DART again and replaces the row.
	dart.setStatus("")
	if failed := c.collect(context.Background(), now); failed != 0 {
		t.Fatalf("retry %d failed", failed)
	}
	f = getFundamentals(t, h, "005930").Latest
	checkMissing(t, "005930", f, map[string]string{})

	// Statements past their TTL that DART fails to refresh are kept, and asked again next run.
	dart.setStatus("020")
	later := now.Add(statementsTTL + time.Hour)
	if failed := c.collect(context.Background(), later); failed != 0 {
		t.Fatalf("stale statements run %d failed", failed)
	}
	asked := dart.count("/api/alotMatter.json")
	f = getFundamentals(t, h, "005930").Latest
	if f.Date != fundamentalsDate(later) || !near(f.PER, 10) {
		t.Fatalf("kept statements %+v", *f)
	}
	c.collect(context.Background(), later.Add(24*time.Hour))
	if dart.count("/api/alotMatter.json") != asked+1 {
		t.Fatalf("stale statements not asked again")
	}
}

func TestFundamentalsWithoutDartKey(t *testing.T) {
	c, h, _, dart := fundamentalsTestServer(t, false)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	if got := getFundamentals(t, h, "005930"); !got.Tracked || got.Latest != nil {
		t.Fatalf("before collection %+v", got)
	}
	if failed := c.collect(context.Background(), time.Now()); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	f := getFundamentals(t, h, "005930").Latest
	checkMissing(t, "005930", f, map[string]string{"eps": "not-configured", "bps": "not-configured", "dps": "not-configured",
		"per": "not-configured", "pbr": "not-configured", "dividendYield": "not-configured", "roe": "not-configured"})
	if f.StatementSource != nil || dart.count("/api/corpCode.xml") != 0 {
		t.Fatalf("dart asked without key: %+v", *f)
	}
}

func TestFundamentalsDate(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, shared.Seoul)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := fundamentalsDate(at("2026-11-23 06:59")); got != "2026-11-22" {
		t.Errorf("before the run: %s", got)
	}
	if got := fundamentalsDate(at("2026-11-23 07:00")); got != "2026-11-23" {
		t.Errorf("at the run: %s", got)
	}
	if got := nextFundamentalsRun(at("2026-11-23 07:00")); !got.Equal(at("2026-11-24 07:00")) {
		t.Errorf("next run %v", got)
	}
}
