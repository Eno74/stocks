package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// The calendar adds a row for each collected US symbol whose release is one to seven New York days
// ahead, EARNINGS_ESTIMATES adds the quarter's row with its revenue, a watched release's symbol is
// asked first and daily, every fetch is a row of its own, and after the release the watched symbol's
// report is fetched without a stock tab, measured against the newest estimate stored before it. Every
// company and figure is made up.
func TestReleaseEstimates(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls []string
	day := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("apikey") != "k" {
			t.Errorf("query %v", q)
		}
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, strings.Trim(q.Get("function")+":"+q.Get("symbol"), ":"))
		switch q.Get("function") {
		case "EARNINGS_CALENDAR":
			// ZZZZ in a week; MSFT a day later; AAA tomorrow; BRK-B without an estimate; OTHER is not collected.
			fmt.Fprintf(w, "symbol,name,reportDate,fiscalDateEnding,estimate,currency,timeOfTheDay\r\n"+
				"ZZZZ,Z,2027-01-26,2026-12-31,%s,USD,post-market\r\nMSFT,M,2027-01-27,2026-12-31,3.1,USD,post-market\r\n"+
				"AAA,A,2027-01-20,2026-12-31,0.5,USD,pre-market\r\nBRK-B,B,2027-01-22,2026-12-31,,USD,\r\n"+
				"OTHER,O,2027-01-21,2026-12-31,3,USD,\r\n", map[int]string{1: "1.02", 2: "1.03", 3: "1.03"}[day])
		case "EARNINGS_ESTIMATES":
			fmt.Fprintf(w, `{"symbol":"X","estimates":[
				{"date":"2028-12-31","horizon":"fiscal year","eps_estimate_average":"5.0"},
				{"date":"2027-12-31","horizon":"fiscal year","eps_estimate_average":"4.5"},
				{"date":"2027-03-31","horizon":"fiscal quarter","eps_estimate_average":"1.2","eps_estimate_analyst_count":"15.0000"},
				{"date":"2026-12-31","horizon":"fiscal quarter","eps_estimate_average":%q,"eps_estimate_analyst_count":"16.0000",
				 "revenue_estimate_average":"1000000.00","revenue_estimate_analyst_count":"12.00"}]}`,
				map[int]string{1: "1.0312", 2: "1.04", 3: "1.2"}[day])
		case "EARNINGS":
			// Alpha Vantage's own estimate of the fourth quarter (1.05) is recorded after the release.
			if day < 3 {
				fmt.Fprint(w, `{"quarterlyEarnings":[{"fiscalDateEnding":"2026-09-30","reportedDate":"2026-10-27",
					"reportedEPS":"0.9","estimatedEPS":"0.85","reportTime":"post-market"}]}`)
				return
			}
			fmt.Fprint(w, `{"quarterlyEarnings":[{"fiscalDateEnding":"2026-12-31","reportedDate":"2027-01-26",
				"reportedEPS":"1.10","estimatedEPS":"1.05","reportTime":"post-market"},
				{"fiscalDateEnding":"2026-09-30","reportedDate":"2026-10-27","reportedEPS":"0.9","estimatedEPS":"0.85","reportTime":"post-market"}]}`)
		case "DIVIDENDS":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			t.Errorf("unexpected call %v", q)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ALPHAVANTAGE_BASE_URL", srv.URL)
	t.Setenv("ALPHAVANTAGE_API_KEY", "k")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	s.events.estimates = newAlphaVantageSource()
	s.events.estimates.gap, s.surprises.av.gap = 0, 0
	var av *alphaVantageSource
	for _, src := range s.events.sources {
		if v, ok := src.(*alphaVantageSource); ok {
			av, v.gap = v, 0
		}
	}
	s.universe = map[string][]string{"US": {"AAA", "BRK.B"}}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT"]`), http.StatusNoContent)
	s.WatchReleases([]string{"ZZZZ"})
	// run is what the events collector does with Alpha Vantage, at now.
	run := func(now time.Time) []string {
		mu.Lock()
		from := len(calls)
		mu.Unlock()
		if err := av.refresh(ctx, s.events, nil, []string{"MSFT"}, now); err != nil {
			t.Fatal(err)
		}
		s.refreshReleaseReports(ctx, now)
		if err := s.events.estimates.refreshEstimates(ctx, s.events, []string{"MSFT"}, now); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls[from:])
	}
	type row struct {
		symbol, periodEnd, source, release string
		timing                             *string
		eps                                float64
		epsAnalysts, revenueAnalysts       *int
		revenue                            *float64
		fetched                            int64
	}
	rows := func() []row {
		got, err := s.db.Query(`SELECT symbol, period_end, source, release_date, timing, eps, eps_analysts, revenue, revenue_analysts,
			fetched_at FROM stock_release_estimates ORDER BY fetched_at, symbol, source`)
		if err != nil {
			t.Fatal(err)
		}
		defer got.Close()
		var out []row
		for got.Next() {
			var r row
			if err := got.Scan(&r.symbol, &r.periodEnd, &r.source, &r.release, &r.timing, &r.eps, &r.epsAnalysts, &r.revenue,
				&r.revenueAnalysts, &r.fetched); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	line := func(r row) string {
		s := fmt.Sprintf("%s %s %s %s %g", r.symbol, r.source, r.periodEnd, r.release, r.eps)
		if r.timing != nil {
			s += " " + *r.timing
		}
		if r.epsAnalysts != nil && r.revenue != nil && r.revenueAnalysts != nil {
			s += fmt.Sprintf(" n=%d revenue=%g n=%d", *r.epsAnalysts, *r.revenue, *r.revenueAnalysts)
		}
		return s
	}
	lines := func() []string {
		var out []string
		for _, r := range rows() {
			out = append(out, line(r))
		}
		return out
	}

	// New York 2027-01-19 16:30, after the close.
	first := time.Date(2027, 1, 20, 6, 30, 0, 0, shared.Seoul)
	got := run(first)
	want := []string{"EARNINGS_CALENDAR", "DIVIDENDS:MSFT", "EARNINGS:ZZZZ", "EARNINGS_ESTIMATES:ZZZZ", "EARNINGS_ESTIMATES:MSFT",
		"EARNINGS_ESTIMATES:AAA", "EARNINGS_ESTIMATES:BRK-B"}
	if !slices.Equal(got, want) {
		t.Fatalf("first run calls %v, want %v", got, want)
	}
	wantRows := []string{
		"AAA calendar 2026-12-31 2027-01-20 0.5 pre",
		"AAA estimates 2026-12-31 2027-01-20 1.0312 pre n=16 revenue=1e+06 n=12",
		"ZZZZ calendar 2026-12-31 2027-01-26 1.02 post",
		"ZZZZ estimates 2026-12-31 2027-01-26 1.0312 post n=16 revenue=1e+06 n=12",
	}
	if got := lines(); !slices.Equal(got, wantRows) {
		t.Fatalf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantRows, "\n"))
	}
	// The tracked symbol's release is an event; the others' are not.
	var stored string
	if err := s.db.QueryRow(`SELECT events FROM stock_event_fetches WHERE source = 'alphavantage' AND key = '*'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var events []StockEvent
	if err := json.Unmarshal([]byte(stored), &events); err != nil || len(events) != 1 || events[0].Symbol != "MSFT" ||
		events[0].Date != "2027-01-27" {
		t.Fatalf("events %s (%v)", stored, err)
	}

	// Within the day nothing is asked again.
	if got := run(first.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("second run calls %v", got)
	}

	// A day later, at the same time, the calendar and the watched symbol's estimates are asked again; the
	// rows add up.
	day = 2
	second := first.Add(24 * time.Hour)
	if got := run(second); !slices.Equal(got, []string{"EARNINGS_CALENDAR", "EARNINGS_ESTIMATES:ZZZZ"}) {
		t.Fatalf("next day calls %v", got)
	}
	wantRows = append(wantRows,
		"MSFT calendar 2026-12-31 2027-01-27 3.1 post",
		"ZZZZ calendar 2026-12-31 2027-01-26 1.03 post",
		"ZZZZ estimates 2026-12-31 2027-01-26 1.04 post n=16 revenue=1e+06 n=12")
	if got := lines(); !slices.Equal(got, wantRows) {
		t.Fatalf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantRows, "\n"))
	}

	// After the release (New York 2027-01-26 17:00) the report is fetched without a stock tab and measured
	// against the last estimate stored before the release day, not Alpha Vantage's own.
	day = 3
	if got := run(time.Date(2027, 1, 27, 7, 0, 0, 0, shared.Seoul)); !slices.Contains(got, "EARNINGS:ZZZZ") {
		t.Fatalf("after the release calls %v", got)
	}
	reports, err := s.EarningsReports(ctx, []string{"ZZZZ"})
	if err != nil || len(reports) != 2 {
		t.Fatalf("reports %+v (%v)", reports, err)
	}
	if r := reports[1]; r.Date != "2027-01-26" || r.EPS != 1.1 || r.Estimate != 1.04 || !r.EstimateAt.Equal(second.Truncate(time.Second)) {
		t.Fatalf("report %+v", r)
	}
	if r := reports[0]; r.Estimate != 0 || !r.EstimateAt.IsZero() {
		t.Fatalf("a quarter without a stored estimate %+v", r)
	}
	for _, r := range rows() {
		if r.symbol == "ZZZZ" && r.fetched > second.Unix() {
			t.Fatalf("a row fetched after the release day %+v", line(r))
		}
	}
}

// When the weekly estimates of the grade universe would spend the day's calls, the watched symbol's
// report is still asked (before them), and the next day's run at the same time has the calls back. Every
// company is made up.
func TestReleaseReportsBeforeWeeklyEstimates(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		calls = append(calls, strings.Trim(q.Get("function")+":"+q.Get("symbol"), ":"))
		mu.Unlock()
		switch q.Get("function") {
		case "EARNINGS_CALENDAR":
			fmt.Fprint(w, "symbol,name,reportDate,fiscalDateEnding,estimate,currency,timeOfTheDay\r\n")
		case "EARNINGS_ESTIMATES":
			fmt.Fprint(w, `{"estimates":[]}`)
		case "EARNINGS":
			fmt.Fprint(w, `{"quarterlyEarnings":[{"fiscalDateEnding":"2026-09-30","reportedDate":"2026-10-27",
				"reportedEPS":"0.9","estimatedEPS":"0.85","reportTime":"post-market"}]}`)
		case "DIVIDENDS":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			t.Errorf("unexpected call %v", q)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ALPHAVANTAGE_BASE_URL", srv.URL)
	t.Setenv("ALPHAVANTAGE_API_KEY", "k")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	s.events.estimates = newAlphaVantageSource()
	s.events.estimates.gap, s.surprises.av.gap = 0, 0
	// Only Alpha Vantage: the other sources would reach their real hosts.
	s.events.sources = slices.DeleteFunc(s.events.sources, func(src stockEventSource) bool {
		v, ok := src.(*alphaVantageSource)
		if ok {
			v.gap = 0
		}
		return !ok
	})
	// Five tracked symbols ask their dividends; thirty more are the grade universe.
	tracked := []string{"TA", "TB", "TC", "TD", "TE"}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["TA","TB","TC","TD","TE"]`), http.StatusNoContent)
	var universe []string
	for i := range 30 {
		universe = append(universe, fmt.Sprintf("U%c%c", 'A'+i/26, 'A'+i%26))
	}
	s.universe = map[string][]string{"US": universe}
	s.WatchReleases([]string{"ZZZZ"})
	run := func(now time.Time) []string {
		mu.Lock()
		from := len(calls)
		mu.Unlock()
		s.events.collect(ctx, now)
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls[from:])
	}
	count := func(got []string, prefix string) int {
		n := 0
		for _, c := range got {
			if strings.HasPrefix(c, prefix) {
				n++
			}
		}
		return n
	}

	first := time.Date(2027, 1, 20, 6, 30, 0, 0, shared.Seoul)
	got := run(first)
	// The calendar and five dividends, the report, then the weekly estimates up to the day's twenty calls.
	if len(got) != alphaVantageDailyCalls || !slices.Contains(got, "EARNINGS:ZZZZ") ||
		count(got, "EARNINGS_ESTIMATES:") != alphaVantageDailyCalls-1-len(tracked)-1 {
		t.Fatalf("first run calls %v", got)
	}
	reports, err := s.EarningsReports(ctx, []string{"ZZZZ"})
	if err != nil || len(reports) != 1 {
		t.Fatalf("reports %+v (%v)", reports, err)
	}
	// Within the day nothing is left.
	if got := run(first.Add(23 * time.Hour)); len(got) != 0 {
		t.Fatalf("calls within 24 hours %v", got)
	}
	// The next day's run at the same time: the calendar again and the estimates' full share.
	got = run(first.Add(24 * time.Hour))
	if count(got, "EARNINGS_CALENDAR") != 1 || count(got, "EARNINGS_ESTIMATES:") != alphaVantageEstimateCalls {
		t.Fatalf("next day calls %v", got)
	}
}

// Of one symbol's stored rows, only the newest of the quarter fetched before its release day began in New
// York counts: a row fetched on or after that day, or of another quarter, is passed over, and the release
// day is the earlier of the report's and the one announced at the fetch. Figures are made up.
func TestEstimateBefore(t *testing.T) {
	at := func(v string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04", v, newYork)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	row := func(periodEnd, release, fetched string, eps float64) releaseEstimate {
		return releaseEstimate{symbol: "ZZZZ", periodEnd: periodEnd, releaseDate: release, fetchedAt: at(fetched), eps: eps,
			source: releaseSourceEstimates}
	}
	// Newest fetch first, as releaseEstimatesOf reads them.
	rows := []releaseEstimate{
		row("2026-12-31", "2027-01-26", "2027-01-27 08:00", 1.30), // after the release
		row("2026-12-31", "2027-01-26", "2027-01-26 08:00", 1.20), // on the release day, before the close
		row("2027-03-31", "2027-01-26", "2027-01-25 18:00", 9.99), // another quarter
		row("2026-12-31", "2027-01-26", "2027-01-25 17:30", 1.10), // the evening before
		row("2026-12-31", "2027-01-26", "2027-01-20 17:30", 1.00),
	}
	for _, tc := range []struct {
		name, periodEnd, date string
		want                  float64 // 0: none
	}{
		{name: "the evening before counts, the release day does not", periodEnd: "2026-12-31", date: "2027-01-26", want: 1.10},
		{name: "a quarter end a few days off is the same quarter", periodEnd: "2026-12-28", date: "2027-01-26", want: 1.10},
		{name: "a release moved earlier than announced", periodEnd: "2026-12-31", date: "2027-01-22", want: 1.00},
		{name: "nothing stored before the release", periodEnd: "2026-12-31", date: "2027-01-20", want: 0},
		{name: "no row of the quarter", periodEnd: "2026-09-30", date: "2026-10-27", want: 0},
	} {
		got := estimateBefore(rows, tc.periodEnd, tc.date)
		switch {
		case tc.want == 0 && got != nil:
			t.Errorf("%s: got %+v, want none", tc.name, *got)
		case tc.want != 0 && (got == nil || got.eps != tc.want):
			t.Errorf("%s: got %+v, want %g", tc.name, got, tc.want)
		case got != nil && !got.fetchedAt.Before(at(tc.date+" 00:00")):
			t.Errorf("%s: a row fetched on or after the release day %+v", tc.name, *got)
		}
	}
}
