package stocks

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// fakeFlowDay is the synthetic flows of 005930 on a weekday: amounts in million KRW as KIS sends them.
type fakeFlowDay struct {
	individual, foreign, institution float64 // million KRW
	kinds                            [7]float64
	traded, volume, short, lending   float64
	credit, shortBalance             float64 // shares
}

func fakeFlowOf(date string) fakeFlowDay {
	t, _ := time.Parse(shared.DateLayout, date)
	k := int(t.Unix() / 86400)
	f := fakeFlowDay{foreign: float64(k%7-3) * 1000, institution: float64(k%3-1) * 500,
		traded: 1e12 + float64(k%11)*1e10, volume: 1e6 + float64(k%13)*1000, short: 2e4 + float64(k%17)*100,
		lending: 5e7 + float64(k%19)*1e4, credit: 3e6 + float64(k%29)*1000, shortBalance: 2e6 + float64(k%23)*500}
	f.individual = -(f.foreign + f.institution) + 10
	for i := range f.kinds {
		f.kinds[i] = float64((k+i)%5-2) * 100
	}
	return f
}

// fakeShortLast is the newest day the fake KRX publishes short positions for: two weekdays before the
// newest day a run asks for.
func fakeShortLast() string {
	return fakeWeekdays("2000-01-01", flowEnd(time.Now()))[2]
}

const fakeKrxPath = "/comm/bldAttendant/getJsonData.cmd"

// fakeKrxShortPositions answers the KRX portal's short positions: KOSPI lists 005930 and 000020, KOSDAQ
// 035720, for weekdays up to fakeShortLast; a later day answers an empty block.
func fakeKrxShortPositions(t *testing.T, r *http.Request) string {
	if r.Method != http.MethodPost || r.FormValue("bld") != krxShortPositionBld || r.FormValue("searchType") != "1" {
		t.Errorf("krx request %s %v", r.Method, r.Form)
	}
	d, err := time.Parse(kisDay, r.FormValue("trdDd"))
	date := d.Format(shared.DateLayout)
	if err != nil || d.Weekday() == time.Saturday || d.Weekday() == time.Sunday || date > fakeShortLast() {
		return `{"OutBlock_1":[],"CURRENT_DATETIME":"2026.12.21 AM 11:06:03"}`
	}
	row := func(code string, balance float64) string {
		return fmt.Sprintf(`{"ISU_CD":%q,"ISU_ABBRV":"x","BAL_QTY":"%s","LIST_SHRS":"5,000,000,000","BAL_AMT":"%s","MKTCAP":"1","BAL_RTO":"%.2f"}`,
			code, commas(balance), commas(balance*70000), balance/5e9*100)
	}
	switch r.FormValue("mktTpCd") {
	case "1":
		return `{"OutBlock_1":[` + row("005930", fakeFlowOf(date).shortBalance) + `,` + row("000020", 0) + `]}`
	case "2":
		return `{"OutBlock_1":[` + row("035720", 1234) + `]}`
	}
	t.Errorf("krx market %q", r.FormValue("mktTpCd"))
	return `{"OutBlock_1":[]}`
}

// commas formats a whole number the way the KRX portal does: 2,104,938.
func commas(v float64) string {
	s := fmt.Sprintf("%.0f", v)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// fakeTossCredit answers Toss credit-trades: 005930's margin loans on weekdays from 2020 up to until,
// newest first, count of them; 000660 has none.
func fakeTossCredit(t *testing.T, path string, q url.Values) string {
	until := q.Get("until")
	if _, err := time.Parse(shared.DateLayout, until); err != nil || q.Get("count") != "100" {
		t.Errorf("credit-trades query %v", q)
	}
	if !strings.Contains(path, "005930") {
		return `{"nextUntil":null,"records":[]}`
	}
	days := fakeWeekdays("2020-01-01", until)
	var rows []string
	for _, d := range days[:min(len(days), 100)] {
		f := fakeFlowOf(d)
		rows = append(rows, fmt.Sprintf(`{"date":%q,"updatedAt":"2026-07-17T02:35:00+09:00","marginLoan":{"newQuantity":"1","returnQuantity":"1","balanceQuantity":"%.0f","balanceRate":"%v","tradingRate":"0.1"},"stockLoan":null}`,
			d, f.credit, f.credit/5e9))
	}
	return `{"nextUntil":null,"records":[` + strings.Join(rows, ",") + `]}`
}

// fakeWeekdays lists the weekdays from..to (YYYY-MM-DD), newest first; KIS skips the other days.
func fakeWeekdays(from, to string) []string {
	var out []string
	end, _ := time.Parse(shared.DateLayout, to)
	start, _ := time.Parse(shared.DateLayout, from)
	for d := end; !d.Before(start); d = d.AddDate(0, 0, -1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			out = append(out, d.Format(shared.DateLayout))
		}
	}
	return out
}

// fakeLendingLast is the newest day the fake lends for: the weekday before the newest one a run asks
// for, as KIS publishes lending a day after the other two.
func fakeLendingLast() string {
	return fakeWeekdays("2000-01-01", flowEnd(time.Now()))[1]
}

// fakeKisFlows answers the three flow quotations for 005930 from 2020 on; any other code is answered
// the way KIS answers a code it does not list. Asking for today fails like KIS does during the session.
func fakeKisFlows(t *testing.T, r *http.Request) string {
	q := r.URL.Query()
	day := func(key string) string {
		d, err := time.Parse(kisDay, q.Get(key))
		if err != nil {
			t.Errorf("kis flows %s %q", key, q.Get(key))
		}
		return d.Format(shared.DateLayout)
	}
	today := time.Now().In(shared.Seoul).Format(shared.DateLayout)
	const ok = `{"rt_cd":"0","msg_cd":"MCA00000",`
	row := func(format string, d string, args ...any) string {
		return fmt.Sprintf(format, append([]any{strings.ReplaceAll(d, "-", "")}, args...)...)
	}
	var rows []string
	switch r.URL.Path {
	case kisapi.InvestorFlowPath:
		to := day("FID_INPUT_DATE_1")
		if q.Get("FID_COND_MRKT_DIV_CODE") != "J" || to >= today {
			return `{"rt_cd":"1","msg_cd":"OPSQ2001","msg1":"no data today"}`
		}
		days := fakeWeekdays("2020-01-01", to)
		for _, d := range days[:min(len(days), kisInvestorFlowPage)] {
			if q.Get("FID_INPUT_ISCD") != "005930" {
				rows = append(rows, row(`{"stck_bsop_date":%q,"stck_clpr":"","acml_tr_pbmn":"","prsn_ntby_tr_pbmn":"0","frgn_ntby_tr_pbmn":"0","orgn_ntby_tr_pbmn":"0"}`, d))
				continue
			}
			f := fakeFlowOf(d)
			k := f.kinds
			rows = append(rows, row(`{"stck_bsop_date":%q,"stck_clpr":"70000","acml_tr_pbmn":"%.0f","prsn_ntby_tr_pbmn":"%.0f","frgn_ntby_tr_pbmn":"%.0f","orgn_ntby_tr_pbmn":"%.0f",`+
				`"fund_ntby_tr_pbmn":"%.0f","scrt_ntby_tr_pbmn":"%.0f","ivtr_ntby_tr_pbmn":"%.0f","pe_fund_ntby_tr_pbmn":"%.0f","insu_ntby_tr_pbmn":"%.0f","bank_ntby_tr_pbmn":"%.0f","mrbn_ntby_tr_pbmn":"%.0f"}`,
				d, f.traded, f.individual, f.foreign, f.institution, k[0], k[1], k[2], k[3], k[4], k[5], k[6]))
		}
		return ok + `"output1":{"stck_prpr":"70000"},"output2":[` + strings.Join(rows, ",") + `]}`
	case kisapi.ShortSalePath:
		from, to := day("FID_INPUT_DATE_1"), day("FID_INPUT_DATE_2")
		if q.Get("FID_COND_MRKT_DIV_CODE") != "J" || to >= today {
			t.Errorf("kis short sales %v", q)
		}
		if q.Get("FID_INPUT_ISCD") != "005930" {
			return ok + `"output1":{"stck_prpr":"0"},"output2":[{},{}]}`
		}
		days := fakeWeekdays(max(from, "2020-01-01"), to)
		for _, d := range days[:min(len(days), kisFlowRangePage)] {
			f := fakeFlowOf(d)
			rows = append(rows, row(`{"stck_bsop_date":%q,"acml_vol":"%.0f","ssts_cntg_qty":"%.0f"}`, d, f.volume, f.short))
		}
		return ok + `"output1":{"stck_prpr":"70000"},"output2":[` + strings.Join(rows, ",") + `]}`
	default:
		from, to := day("START_DATE"), day("END_DATE")
		if q.Get("MRKT_DIV_CLS_CODE") != "3" || to >= today {
			t.Errorf("kis lending %v", q)
		}
		if q.Get("MKSC_SHRN_ISCD") != "005930" {
			return ok + `"output1":[]}`
		}
		days := fakeWeekdays(max(from, "2020-01-01"), min(to, fakeLendingLast()))
		for _, d := range days[:min(len(days), kisFlowRangePage)] {
			f := fakeFlowOf(d)
			rows = append(rows, row(`{"bsop_date":%q,"rmnd_stcn":"%.0f","rmnd_amt":"%.0f"}`, d, f.lending, f.lending*0.07))
		}
		return ok + `"output1":[` + strings.Join(rows, ",") + `]}`
	}
}

func getFlows(t *testing.T, h http.Handler, symbol string) StockFlows {
	t.Helper()
	var out StockFlows
	getStocksJSON(t, h, "/api/stocks/flows?symbol="+symbol, &out)
	return out
}

func TestFlowsCollectAndAPI(t *testing.T) {
	s, h, _, kis := stocksTestServer(t, false, true)
	c := newFlowCollector(s)
	c.krx.gap = 0
	ctx := context.Background()
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660","AAPL"]`), http.StatusNoContent)
	if got := getFlows(t, h, "005930"); !got.Tracked || !got.Covered || len(got.Investors) != 0 || got.Lending != nil {
		t.Fatalf("before collection %+v", got)
	}
	now := time.Now()
	if failed := c.collect(ctx, now); failed != 0 {
		t.Fatalf("%d failed", failed)
	}

	// A new symbol is backfilled over flowKeepDays, up to the day before the run; lending lags a day.
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -flowKeepDays).Format(shared.DateLayout)
	days := fakeWeekdays(keepFrom, flowEnd(now)) // newest first
	count := func(symbol, column string) (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT count(*) FROM stock_flows WHERE symbol = ? AND `+column+` IS NOT NULL`, symbol).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for column, want := range map[string]int{"traded_value": len(days), "short_volume": len(days), "lending_balance": len(days) - 1} {
		if n := count("005930", column); n != want {
			t.Errorf("005930 %s rows %d, want %d", column, n, want)
		}
		if n := count("000660", column) + count("AAPL", column); n != 0 {
			t.Errorf("%s rows of uncovered symbols %d", column, n)
		}
	}

	// Sums over the newest 5 and 20 trading days, in KRW.
	got := getFlows(t, h, "005930")
	if !got.Configured || !got.Covered || !got.Tracked || len(got.Investors) != 2 || len(got.ShortSales) != 2 || got.Lending == nil {
		t.Fatalf("005930 %+v", got)
	}
	for k, n := range []int{flowShortDays, flowLongDays} {
		var want fakeFlowDay
		for _, d := range days[:n] {
			f := fakeFlowOf(d)
			want.individual += f.individual * 1e6
			want.foreign += f.foreign * 1e6
			want.institution += f.institution * 1e6
			want.traded += f.traded
			want.volume += f.volume
			want.short += f.short
			for i := range want.kinds {
				want.kinds[i] += f.kinds[i] * 1e6
			}
		}
		inv, sh := got.Investors[k], got.ShortSales[k]
		if inv.Days != n || inv.From != days[n-1] || inv.To != days[0] || !near(&inv.Individual, want.individual) ||
			!near(&inv.Foreign, want.foreign) || !near(&inv.Institution, want.institution) || !near(&inv.TradedValue, want.traded) {
			t.Errorf("investors %d days %+v, want %+v", n, inv, want)
		}
		if i := inv.Institutions; i == nil || [7]float64{i.Pension, i.FinancialInvestment, i.Trust, i.PrivateEquity, i.Insurance, i.Bank, i.OtherFinancial} != want.kinds {
			t.Errorf("institution kinds %d days %+v, want %v", n, i, want.kinds)
		}
		if sh.Days != n || sh.To != days[0] || !near(&sh.Volume, want.volume) || !near(sh.Share, want.short/want.volume*100) {
			t.Errorf("short sales %d days %+v", n, sh)
		}
	}
	lend := days[1:]
	l := got.Lending
	if l.Date != lend[0] || l.Balance != fakeFlowOf(lend[0]).lending || !near(l.Value, fakeFlowOf(lend[0]).lending*0.07*1e6) ||
		!near(l.Change5d, fakeFlowOf(lend[0]).lending-fakeFlowOf(lend[5]).lending) ||
		!near(l.Change20d, fakeFlowOf(lend[0]).lending-fakeFlowOf(lend[20]).lending) {
		t.Fatalf("lending %+v", *l)
	}
	// Foreign ownership comes from the stored daily fundamentals of the last flowForeignDays, oldest first.
	today := now.In(shared.Seoul)
	for _, f := range []ForeignRate{
		{Date: today.AddDate(0, 0, -flowForeignDays-1).Format(shared.DateLayout), Rate: 30},
		{Date: today.AddDate(0, 0, -40).Format(shared.DateLayout), Rate: 31.5},
		{Date: today.AddDate(0, 0, -1).Format(shared.DateLayout), Rate: 32.25},
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_fundamentals (symbol, date, currency, foreign_rate, quote_source, missing)
			VALUES ('005930', ?, 'KRW', ?, 'kis', '{}')`, f.Date, f.Rate); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO stock_fundamentals (symbol, date, currency, quote_source, missing)
		VALUES ('005930', ?, 'KRW', 'kis', '{}')`, today.Format(shared.DateLayout)); err != nil {
		t.Fatal(err)
	}
	if rates := getFlows(t, h, "005930").ForeignRates; len(rates) != 2 || rates[0].Rate != 31.5 || rates[1].Rate != 32.25 ||
		rates[1].Date != today.AddDate(0, 0, -1).Format(shared.DateLayout) {
		t.Fatalf("foreign rates %+v", rates)
	}
	if got := getFlows(t, h, "000660"); !got.Covered || len(got.Investors) != 0 || len(got.ShortSales) != 0 || got.Lending != nil {
		t.Fatalf("000660 %+v", got)
	}
	if got := getFlows(t, h, "AAPL"); got.Covered || !got.Tracked || len(got.Investors) != 0 || got.ForeignRates == nil || len(got.ForeignRates) != 0 {
		t.Fatalf("AAPL %+v", got)
	}

	// A rerun asks each part of each domestic symbol once (the stored days are within one page) and
	// writes the same rows again. Rows past flowKeepDays go.
	calls := func() [3]int {
		return [3]int{kis.callCount(kisapi.InvestorFlowPath), kis.callCount(kisapi.ShortSalePath), kis.callCount(kisapi.LendingPath)}
	}
	before := calls()
	old := shiftDate(keepFrom, -1)
	if _, err := s.db.Exec(`INSERT INTO stock_flows (symbol, date, traded_value) VALUES ('005930', ?, 1)`, old); err != nil {
		t.Fatal(err)
	}
	if failed := c.collect(ctx, now); failed != 0 {
		t.Fatalf("rerun %d failed", failed)
	}
	if after := calls(); after != [3]int{before[0] + 2, before[1] + 2, before[2] + 2} {
		t.Fatalf("rerun calls %v, before %v", after, before)
	}
	if n := count("005930", "traded_value"); n != len(days) {
		t.Fatalf("%d rows after pruning, want %d", n, len(days))
	}

	// Symbols the account does not track answer nothing, even when stored; the next run drops them.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `[]`), http.StatusNoContent)
	if got := getFlows(t, h, "005930"); got.Tracked || len(got.Investors) != 0 || got.Lending != nil {
		t.Fatalf("untracked %+v", got)
	}
	c.collect(ctx, now)
	if n := count("005930", "date"); n != 0 {
		t.Fatalf("%d rows of untracked symbols kept", n)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/flows?symbol=bad!", ""), http.StatusBadRequest)
}

// Margin loans (Toss) and the reported short positions (KRX) fill their own columns: a short position
// is stored for each KRX trading day up to two days back, KOSDAQ's list is read too, and a rerun asks
// KRX again only for the days it has not published yet.
func TestFlowsMarginAndShortPositions(t *testing.T) {
	s, h, toss, kis := stocksTestServer(t, true, true)
	c := newFlowCollector(s)
	c.krx.gap = 0
	ctx := context.Background()
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660"]`), http.StatusNoContent)
	now := time.Now()
	if failed := c.collect(ctx, now); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	got := getFlows(t, h, "005930")
	if !got.CreditConfigured {
		t.Fatal("credit not configured with Toss")
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -flowKeepDays).Format(shared.DateLayout)
	credit := fakeWeekdays(keepFrom, flowEnd(now))
	m := got.Margin
	if m == nil || m.Date != credit[0] || m.Balance != fakeFlowOf(credit[0]).credit || !near(m.Rate, fakeFlowOf(credit[0]).credit/5e9*100) ||
		!near(m.Change5d, fakeFlowOf(credit[0]).credit-fakeFlowOf(credit[5]).credit) ||
		!near(m.Change20d, fakeFlowOf(credit[0]).credit-fakeFlowOf(credit[20]).credit) {
		t.Fatalf("margin %+v", m)
	}

	// The KRX trading days of the last shortPositionDays, newest first; the two newest are not published.
	var asked, stored []string
	end := flowEnd(now)
	for d := end; d >= shiftDate(end, -shortPositionDays) && len(asked) < shortPositionMaxDays; d = shiftDate(d, -1) {
		day, _ := time.ParseInLocation(shared.DateLayout, d, shared.Seoul)
		if !krxTradingDay(day.Add(12 * time.Hour)) {
			continue
		}
		asked = append(asked, d)
		if d <= fakeShortLast() {
			stored = append(stored, d)
		}
	}
	if n := kis.callCount(fakeKrxPath); n != 2*len(asked) {
		t.Fatalf("%d KRX calls, want %d", n, 2*len(asked))
	}
	sp := got.ShortPosition
	want := func(i int) float64 { return fakeFlowOf(stored[i]).shortBalance }
	if sp == nil || sp.Date != stored[0] || sp.Balance != want(0) || !near(sp.Value, want(0)*70000) ||
		!near(sp.Rate, math.Round(want(0)/5e9*1e4)/100) || !near(sp.Change5d, want(0)-want(5)) || !near(sp.Change20d, want(0)-want(20)) {
		t.Fatalf("short position %+v, want %v on %s", sp, want(0), stored[0])
	}
	var others int
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_flows WHERE short_balance IS NOT NULL AND symbol <> '005930'`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others != 0 {
		t.Fatalf("%d short positions of untracked symbols stored", others)
	}
	if got := getFlows(t, h, "000660"); got.Margin != nil || got.ShortPosition != nil {
		t.Fatalf("000660 %+v", got)
	}

	before, credits := kis.callCount(fakeKrxPath), toss.callCount("/api/v1/stocks/005930/credit-trades")
	if failed := c.collect(ctx, now); failed != 0 {
		t.Fatalf("rerun %d failed", failed)
	}
	if n := kis.callCount(fakeKrxPath) - before; n != 2*(len(asked)-len(stored)) {
		t.Fatalf("rerun %d KRX calls, want %d", n, 2*(len(asked)-len(stored)))
	}
	if n := toss.callCount("/api/v1/stocks/005930/credit-trades") - credits; n != 1 {
		t.Fatalf("rerun %d credit calls", n)
	}
}

// A failed part leaves the others stored and is asked again by the retry.
func TestFlowsPartFailure(t *testing.T) {
	s, h, _, kis := stocksTestServer(t, false, true)
	c := newFlowCollector(s)
	c.krx.gap = 0
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	kis.failPath(kisapi.ShortSalePath)
	now := time.Now()
	if failed := c.collect(context.Background(), now); failed != 1 {
		t.Fatalf("%d failed, want 1", failed)
	}
	got := getFlows(t, h, "005930")
	if len(got.Investors) != 2 || len(got.ShortSales) != 0 || got.Lending == nil {
		t.Fatalf("partial %+v", got)
	}
	kis.mu.Lock()
	kis.fail = map[string]bool{}
	kis.mu.Unlock()
	if failed := c.collect(context.Background(), now); failed != 0 {
		t.Fatalf("retry %d failed", failed)
	}
	if got := getFlows(t, h, "005930"); len(got.ShortSales) != 2 {
		t.Fatalf("after retry %+v", got)
	}
}

func TestFlowEnd(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, shared.Seoul)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for now, want := range map[string]string{"2026-11-23 06:59": "2026-11-21", "2026-11-23 07:00": "2026-11-22"} {
		if got := flowEnd(at(now)); got != want {
			t.Errorf("flowEnd(%s) = %s, want %s", now, got, want)
		}
	}
	if got := nextFlowRun(at("2026-11-23 07:00")); !got.Equal(at("2026-11-24 07:00")) {
		t.Errorf("next run %v", got)
	}
}

// The flow factor of a day reads only the flows of the days before it, at most flowFreshDays old, and
// US stocks report no source.
func TestGradeFlowFactor(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 300)
	candles := trendCandles(dates, 0.0002, 0)
	last := len(dates) - 1
	flowsUntil := func(end int, today float64) []gradeFlow {
		var out []gradeFlow
		for i := end - 24; i <= end; i++ {
			d, _ := dayNumber(dates[i])
			out = append(out, gradeFlow{day: d, net: float64(i % 3), traded: 10})
		}
		d, _ := dayNumber(dates[last])
		return append(out, gradeFlow{day: d, net: today, traded: 10})
	}
	se, err := newGradeSeries("005930", candles, nil, nil, flowsUntil(last-1, 1e6))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := se.metrics(factorFlow, last)
	want := func(n int) float64 {
		sum := 0.0
		for i := last - n; i < last; i++ {
			sum += float64(i % 3)
		}
		return sum / float64(10*n)
	}
	// The graded day's own huge buying is not seen.
	if !ok || math.Abs(m.raw-want(flowLongDays)) > 1e-12 || m.asMap()["netBuy20d"] != m.raw ||
		math.Abs(m.asMap()["netBuy5d"]-want(flowShortDays)) > 1e-12 {
		t.Fatalf("flow metrics %+v, want %v", m, want(flowLongDays))
	}

	// Flows that stop more than flowFreshDays before the day are not used.
	se, _ = newGradeSeries("005930", candles, nil, nil, flowsUntil(last-10, 0)[:25])
	if _, ok := se.metrics(factorFlow, last); ok {
		t.Fatal("stale flows used")
	}
	nan := [gradeFactorCount]float64{}
	for f := range nan {
		nan[f] = math.NaN()
	}
	// US flows come from FINRA short volume: without rows they have no data, not no source.
	for sym, want := range map[string]string{"005930": "no-data", "AAPL": "no-data"} {
		se, _ := newGradeSeries(sym, candles, nil, nil, nil)
		fs := se.factorsOf(last, nan, [gradeFactorCount]string{})
		if i := slices.IndexFunc(fs, func(f GradeFactor) bool { return f.ID == "flow" }); fs[i].Status != want {
			t.Errorf("%s flow %+v, want %s", sym, fs[i], want)
		}
	}
}
