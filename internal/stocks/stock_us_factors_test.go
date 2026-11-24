package stocks

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/testutil"
)

func TestShortVolumeSyncAndUSFlowFactor(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 11, 0, 0, 0, shared.Seoul) // New York 2026-11-24 21:00: the 24th is settled
	// The fake publishes weekdays except the 2026-11-20 holiday; MSFT is short 25% + k% on day k of
	// the month, KO always 40%. The 2026-11-24 file is not out yet (403).
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/CNMSshvol"), ".txt")
		if name == "20261120" || name == "20261124" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		day := 0
		fmt.Sscan(name[6:], &day)
		fmt.Fprintf(w, "Date|Symbol|ShortVolume|ShortExemptVolume|TotalVolume|Market\n%s|MSFT|%v|0|1000|B,Q,N\n%s|KO|400|0|1000|Q\n%s|ZZZ|1|0|2|Q\n%s|BRK/B|10|0|100|Q\n",
			name, 250+10*day, name, name, name)
	}))
	t.Cleanup(srv.Close)
	c := newShortVolumeCollector(s)
	c.base, c.gap = srv.URL, 0
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT","005930"]`), http.StatusNoContent)
	if _, err := c.sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	var days, rows int
	if err := s.db.QueryRow(`SELECT count(DISTINCT date), count(*) FROM stock_short_volume`).Scan(&days, &rows); err != nil {
		t.Fatal(err)
	}
	// Only MSFT is collected; every weekday of the span but the holiday and the unpublished day.
	if rows != days || days < 140 {
		t.Fatalf("%d days, %d rows", days, rows)
	}
	first := calls.Load()
	// Nothing new: only the days without a file are asked again.
	if _, err := c.sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	if again := calls.Load() - first; again != 2 {
		t.Fatalf("second sync made %d calls, want 2 (holiday and unpublished day)", again)
	}
	// A newly collected symbol is filled over the whole span; the FINRA symbol of BRK.B is BRK/B.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT","KO","BRK.B"]`), http.StatusNoContent)
	if _, err := c.sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	var ko, brk int
	if err := s.db.QueryRow(`SELECT count(*) FILTER (WHERE symbol = 'KO'), count(*) FILTER (WHERE symbol = 'BRK.B') FROM stock_short_volume`).Scan(&ko, &brk); err != nil {
		t.Fatal(err)
	}
	if ko != days || brk != days {
		t.Fatalf("new symbols %d, %d rows, want %d", ko, brk, days)
	}

	// The US flow factor is minus the short share of the 20 files before the day; the card shows the share.
	candles := trendCandles(gradeDays(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), 300), 0, 0)
	in, err := loadGradeInputs(ctx, s.db, "KO", "2020-01-01")
	if err != nil {
		t.Fatal(err)
	}
	se, err := newGradeSeries("KO", candles, nil, nil, in.flows)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := se.metrics(factorFlow, len(candles)-1)
	if !ok || math.Abs(m.raw+0.4) > 1e-12 || math.Abs(m.asMap()["shortShare20d"]-0.4) > 1e-12 || m.asMap()["netBuy20d"] != 0 {
		t.Fatalf("KO flow %+v %v", m.asMap(), ok)
	}
	if se.noSource(factorFlow) || !se.noSource(factorRevision) {
		t.Fatal("US flow has a source now; revision has none without estimates")
	}
}

func TestFlowsRankWithinEachMarket(t *testing.T) {
	end := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	dates := gradeDays(end, 300)
	day, _ := dayNumber(dates[len(dates)-1])
	flowsOf := func(net float64) []gradeFlow {
		var out []gradeFlow
		for _, d := range dates[len(dates)-40 : len(dates)-1] {
			n, _ := dayNumber(d)
			out = append(out, gradeFlow{day: n, net: net, traded: 1})
		}
		return out
	}
	// Ten KR stocks buying 0.00..0.09 of their volume and ten US stocks short 40%..49%.
	var all []*gradeSeries
	for k := range 10 {
		kr, _ := newGradeSeries(fmt.Sprintf("%06d", 100000+k), trendCandles(dates, 0, float64(k)), nil, nil, flowsOf(0.01*float64(k)))
		us, _ := newGradeSeries(fmt.Sprintf("U%d", k), trendCandles(dates, 0, float64(k)), nil, nil, flowsOf(-0.40-0.01*float64(k)))
		all = append(all, kr, us)
	}
	got := scoreDay(all, day)
	// Each market's best is first in its own market, though every US raw value is below every KR one.
	if p := *factorOf(t, got[all[1]], "flow").Percentile; p != 1 {
		t.Fatalf("least shorted US stock %v, want 1 within the US", p)
	}
	if p := *factorOf(t, got[all[18]], "flow").Percentile; p != 1 {
		t.Fatalf("top KR buyer %v", p)
	}
}

func TestEdgarPointInTime(t *testing.T) {
	eps := []edgarFact{
		{Start: "2024-07-01", End: "2025-06-30", Val: 13.64, Form: "10-K", Filed: "2025-07-30"},
		{Start: "2025-07-01", End: "2025-09-30", Val: 3.72, Form: "10-Q", Filed: "2025-10-29"}, // a quarter: not annual
		{Start: "2025-07-01", End: "2026-06-30", Val: 17.95, Form: "10-K", Filed: "2026-07-29"},
		{Start: "2024-07-01", End: "2025-06-30", Val: 13.70, Form: "10-K/A", Filed: "2025-12-01"}, // restated
	}
	income := []edgarFact{
		{Start: "2024-07-01", End: "2025-06-30", Val: 100, Form: "10-K", Filed: "2025-07-30"},
		{Start: "2025-07-01", End: "2026-06-30", Val: 130, Form: "10-K", Filed: "2026-07-29"},
	}
	equity := []edgarFact{
		{End: "2025-06-30", Val: 400, Form: "10-K", Filed: "2025-07-30"},
		{End: "2026-03-31", Val: 480, Form: "10-Q", Filed: "2026-04-29"},
		{End: "2026-06-30", Val: 520, Form: "10-K", Filed: "2026-07-29"},
	}
	facts := edgarFacts{eps: eps, income: income, equity: equity}
	for _, c := range []struct {
		day       string
		eps, roe  float64
		bpsMissed bool
	}{
		{"2025-11-03", 13.64, 100.0 / 400, false}, // the restatement is not out yet
		{"2026-05-01", 13.70, 100.0 / 480, false}, // restated year, newest quarter's equity
		{"2026-07-29", 13.70, 100.0 / 480, false}, // filed that day: not seen before the day
		{"2026-07-30", 17.95, 130.0 / 520, false},
	} {
		snap := edgarSnapshot(facts, c.day, new(100.0))
		snap.derive()
		if snap.EPS == nil || *snap.EPS != c.eps || snap.ROE == nil || math.Abs(*snap.ROE/100-c.roe) > 1e-12 || snap.QuoteSource != "edgar" {
			t.Fatalf("%s: eps %v roe %v", c.day, snap.EPS, snap.ROE)
		}
	}
	if snap := edgarSnapshot(facts, "2025-07-01", nil); snap.EPS != nil || snap.Missing["eps"] != missingNoData {
		t.Fatalf("before any annual report %+v", snap)
	}
}

func TestEdgarBackfill(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	ctx := context.Background()
	now := time.Now()
	dates := gradeDays(now.In(newYork).AddDate(0, 0, -1), 200)
	last := dates[len(dates)-1]
	for _, sym := range []string{"MSFT", "BRK.B"} {
		insertCandles(t, s, sym, trendCandles(dates, 0, 0))
		// Today's KIS snapshot: MSFT's EPS matches EDGAR, BRK.B's is per Class B share (EDGAR per A).
		storeTestFundamentals(t, s, sym, last, map[string]float64{"MSFT": 17.9, "BRK.B": 30}[sym], 60)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT","BRK.B"]`), http.StatusNoContent)
	filed := shiftDate(dates[len(dates)-100], -1) // the newest report, filed in the middle of the span
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("no User-Agent")
		}
		switch {
		case r.URL.Path == "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":789019,"ticker":"MSFT"},"1":{"cik_str":1067983,"ticker":"BRK-B"}}`)
		case strings.HasSuffix(r.URL.Path, "/EarningsPerShareDiluted.json"):
			v := map[bool]float64{true: 17.95, false: 45000}[strings.Contains(r.URL.Path, "789019")]
			fmt.Fprintf(w, `{"units":{"USD/shares":[{"start":"2024-07-01","end":"2025-06-30","val":%v,"form":"10-K","filed":"2025-07-30"},
				{"start":"2025-07-01","end":"2026-06-30","val":%v,"form":"10-K","filed":%q}]}}`, v*0.8, v, filed)
		case strings.HasSuffix(r.URL.Path, "/NetIncomeLoss.json"):
			fmt.Fprintf(w, `{"units":{"USD":[{"start":"2024-07-01","end":"2025-06-30","val":80,"form":"10-K","filed":"2025-07-30"},
				{"start":"2025-07-01","end":"2026-06-30","val":100,"form":"10-K","filed":%q}]}}`, filed)
		case strings.HasSuffix(r.URL.Path, "/StockholdersEquity.json"):
			fmt.Fprint(w, `{"units":{"USD":[{"end":"2025-06-30","val":400,"form":"10-K","filed":"2025-07-30"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SEC_BASE_URL", srv.URL)
	t.Setenv("SEC_DATA_BASE_URL", srv.URL)
	c := newFundamentalsCollector(s)
	c.edgar = newEdgarSource("a@example.com")
	c.edgar.gap = 0
	n, err := c.backfillEdgar(ctx, []string{"MSFT", "BRK.B"}, now)
	if err != nil {
		t.Fatal(err)
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -fundamentalsKeepDays).Format(shared.DateLayout)
	want := 0
	for _, d := range dates {
		if d >= keepFrom && d < last {
			want++
		}
	}
	if n != want {
		t.Fatalf("%d rows, want %d (MSFT only: BRK.B's EDGAR EPS is per Class A share)", n, want)
	}
	snaps, err := fundamentalsSince(ctx, s.db, "MSFT", "2000-01-01")
	if err != nil {
		t.Fatal(err)
	}
	// Before the newest report's filing the previous year counts; from the day after, the newest.
	for _, f := range snaps[:len(snaps)-1] {
		wantEPS := 17.95
		if f.Date <= filed {
			wantEPS = 17.95 * 0.8
		}
		if f.QuoteSource != "edgar" || f.EPS == nil || math.Abs(*f.EPS-wantEPS) > 1e-9 || f.ROE == nil {
			t.Fatalf("%s: %+v", f.Date, f)
		}
	}
	// A second run finds the history and does nothing.
	c.edgarTried = map[string]bool{}
	if n, _ := c.backfillEdgar(ctx, []string{"MSFT"}, now); n != 0 {
		t.Fatalf("second run %d rows", n)
	}
	// The grades see the rebuilt history as a source of its own.
	se, err := loadGradeSeries(ctx, s.db, "MSFT", "2000-01-01")
	if err != nil || !strings.Contains(strings.Join(se.sources(), ","), "fundamentals-edgar") {
		t.Fatalf("sources %v, %v", se.sources(), err)
	}
}

func TestAlphaVantageEstimates(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 23, 0, 0, 0, shared.Seoul)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("function") != "EARNINGS_ESTIMATES" || r.URL.Query().Get("apikey") != "k" {
			t.Errorf("query %v", r.URL.Query())
		}
		calls.Add(1)
		if r.URL.Query().Get("symbol") == "NOPE" {
			fmt.Fprint(w, `{"Error Message": "Invalid API call."}`)
			return
		}
		// Fiscal years end in June: 2027 at 20 (19 a month ago), 2028 at 24 (23.5).
		fmt.Fprint(w, `{"symbol":"X","estimates":[
			{"date":"2028-06-30","horizon":"fiscal year","eps_estimate_average":"24.0","eps_estimate_average_30_days_ago":"23.5"},
			{"date":"2027-06-30","horizon":"fiscal year","eps_estimate_average":"20.0","eps_estimate_average_30_days_ago":"19.0"},
			{"date":"2027-03-31","horizon":"fiscal quarter","eps_estimate_average":"4.9","eps_estimate_average_30_days_ago":null}]}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ALPHAVANTAGE_BASE_URL", srv.URL)
	t.Setenv("ALPHAVANTAGE_API_KEY", "k")
	a := newAlphaVantageSource()
	a.gap = 0
	s.universe = map[string][]string{"US": {"AAA", "NOPE", "MSFT"}}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT"]`), http.StatusNoContent)
	// The events already spent 10 calls today: 10 left in the shared 20, all within the estimates' 15.
	for k := range 10 {
		if err := s.events.save(ctx, "alphavantage", fmt.Sprintf("E%d", k), nil, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.refreshEstimates(ctx, s.events, []string{"MSFT"}, now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("%d calls", calls.Load())
	}
	// A week later only what is due is asked again; before that nothing.
	if err := a.refreshEstimates(ctx, s.events, []string{"MSFT"}, now.Add(time.Hour)); err != nil || calls.Load() != 3 {
		t.Fatalf("rerun: %d calls, %v", calls.Load(), err)
	}
	cons, err := loadGradeConsensus(ctx, s.db, "MSFT", "2026-01-01")
	if err != nil || len(cons) != 2 {
		t.Fatalf("snapshots %+v %v", cons, err)
	}
	// 12-month forward EPS on 2026-11-24: 218 of 365 days of fiscal 2027 ahead.
	ahead := time.Date(2027, 7, 1, 0, 0, 0, 0, newYork).Sub(now.In(shared.Seoul)).Hours() / (365 * 24)
	if want := ahead*20 + (1-ahead)*24; math.Abs(*cons[1].eps-want) > 1e-9 || cons[1].source != "alphavantage" {
		t.Fatalf("today %v, want %v", *cons[1].eps, want)
	}
	candles := trendCandles(gradeDays(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), 300), 0, 0)
	se, err := newGradeSeries("MSFT", candles, cons, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := se.metrics(factorRevision, len(candles)-1)
	if !ok || m.asMap()["epsRevision"] <= 0 || se.noSource(factorRevision) {
		t.Fatalf("revision %+v %v", m.asMap(), ok)
	}
	// The budget: a full day of events leaves the estimates nothing.
	for k := range 20 {
		if err := s.events.save(ctx, "alphavantage", fmt.Sprintf("F%d", k), nil, now.Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.refreshEstimates(ctx, s.events, []string{"MSFT"}, now.Add(8*24*time.Hour)); err != nil || calls.Load() != 3 {
		t.Fatalf("over budget: %d calls, %v", calls.Load(), err)
	}
}
