package stocks

import (
	"context"
	"fmt"
	"math"
	"net/http"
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
	traded, volume, short, lending   float64
}

func fakeFlowOf(date string) fakeFlowDay {
	t, _ := time.Parse(shared.DateLayout, date)
	k := int(t.Unix() / 86400)
	f := fakeFlowDay{foreign: float64(k%7-3) * 1000, institution: float64(k%3-1) * 500,
		traded: 1e12 + float64(k%11)*1e10, volume: 1e6 + float64(k%13)*1000, short: 2e4 + float64(k%17)*100,
		lending: 5e7 + float64(k%19)*1e4}
	f.individual = -(f.foreign + f.institution) + 10
	return f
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
			rows = append(rows, row(`{"stck_bsop_date":%q,"stck_clpr":"70000","acml_tr_pbmn":"%.0f","prsn_ntby_tr_pbmn":"%.0f","frgn_ntby_tr_pbmn":"%.0f","orgn_ntby_tr_pbmn":"%.0f"}`,
				d, f.traded, f.individual, f.foreign, f.institution))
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
		}
		inv, sh := got.Investors[k], got.ShortSales[k]
		if inv.Days != n || inv.From != days[n-1] || inv.To != days[0] || !near(&inv.Individual, want.individual) ||
			!near(&inv.Foreign, want.foreign) || !near(&inv.Institution, want.institution) || !near(&inv.TradedValue, want.traded) {
			t.Errorf("investors %d days %+v, want %+v", n, inv, want)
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

// A failed part leaves the others stored and is asked again by the retry.
func TestFlowsPartFailure(t *testing.T) {
	s, h, _, kis := stocksTestServer(t, false, true)
	c := newFlowCollector(s)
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
