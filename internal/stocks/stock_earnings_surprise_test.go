package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// epsFacts are made-up XBRL EPS facts of a calendar-year company that split 2:1 on 2026-03-10: fiscal
// 2025 has its nine months, fiscal 2024 only its three quarters, Q1 2025 was restated after the split
// in the 2026 10-Q, and the 2026 quarter ends on a Saturday.
const epsFacts = `{"units":{"USD/shares":[
	{"start":"2024-01-01","end":"2024-03-31","val":0.90,"form":"10-Q","filed":"2024-04-30"},
	{"start":"2024-04-01","end":"2024-06-30","val":0.95,"form":"10-Q","filed":"2024-07-30"},
	{"start":"2024-07-01","end":"2024-09-30","val":1.00,"form":"10-Q","filed":"2024-10-29"},
	{"start":"2024-01-01","end":"2024-12-31","val":4.00,"form":"10-K","filed":"2025-02-11"},
	{"start":"2025-01-01","end":"2025-03-31","val":1.00,"form":"10-Q","filed":"2025-04-30"},
	{"start":"2025-01-01","end":"2025-03-31","val":0.51,"form":"10-Q","filed":"2026-04-29"},
	{"start":"2025-04-01","end":"2025-06-30","val":1.10,"form":"10-Q","filed":"2025-07-30"},
	{"start":"2025-01-01","end":"2025-06-30","val":2.10,"form":"10-Q","filed":"2025-07-30"},
	{"start":"2025-07-01","end":"2025-09-30","val":1.20,"form":"10-Q","filed":"2025-10-29"},
	{"start":"2025-01-01","end":"2025-09-30","val":3.30,"form":"10-Q","filed":"2025-10-29"},
	{"start":"2025-01-01","end":"2025-12-31","val":4.70,"form":"10-K","filed":"2026-02-10"},
	{"start":"2026-01-01","end":"2026-03-28","val":0.65,"form":"10-Q","filed":"2026-04-29"},
	{"start":"2026-03-29","end":"2026-06-27","val":9.00,"form":"8-K","filed":"2026-07-20"},
	{"end":"2026-03-28","val":1.00,"form":"10-Q","filed":"2026-04-29"}]}}`

var epsSplits = []stockSplit{{date: "2026-03-10", numerator: 2, denominator: 1}}

func epsLines(rows []quarterlyEPS) string {
	var out []string
	for _, r := range rows {
		line := fmt.Sprintf("%s %.4f %s", r.periodEnd, *r.eps, *r.date)
		if r.derived {
			line += " derived"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// TestEdgarQuarters: each quarter's latest filed value on today's share basis, the fourth quarter as the
// year less nine months (or less three quarters), and nothing from other forms or instants.
func TestEdgarQuarters(t *testing.T) {
	var body struct {
		Units map[string][]edgarFact `json:"units"`
	}
	if err := json.Unmarshal([]byte(epsFacts), &body); err != nil {
		t.Fatal(err)
	}
	got := epsLines(edgarQuarters(body.Units["USD/shares"], epsSplits, "2026-12-04"))
	want := strings.Join([]string{
		"2026-03-28 0.6500 2026-04-29",
		"2025-12-31 0.7000 2026-02-10 derived",
		"2025-09-30 0.6000 2025-10-29",
		"2025-06-30 0.5500 2025-07-30",
		"2025-03-31 0.5100 2026-04-29",
		"2024-12-31 0.5750 2025-02-11 derived",
		"2024-09-30 0.5000 2024-10-29",
		"2024-06-30 0.4750 2024-07-30",
		"2024-03-31 0.4500 2024-04-30",
	}, "\n")
	if got != want {
		t.Errorf("quarters\n%s\nwant\n%s", got, want)
	}
}

func TestSurpriseDue(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	ago := func(h int) *time.Time { return new(now.Add(-time.Duration(h) * time.Hour)) }
	for _, c := range []struct {
		name            string
		fetched         *time.Time
		newest, release string
		want            bool
	}{
		{"never fetched", nil, "", "", true},
		{"fresh", ago(48), "2026-07-30", "2026-07-30", false},
		{"older than the ttl", ago(31 * 24), "2026-07-30", "2026-07-30", true},
		{"a release not stored yet", ago(25), "2026-07-30", "2026-10-30", true},
		{"asked again within a day", ago(20), "2026-07-30", "2026-10-30", false},
		{"a day or two off the release", ago(25), "2026-10-28", "2026-10-30", false},
		{"past the window", ago(25), "2026-07-30", "2026-10-20", false},
	} {
		got := surpriseDue(c.fetched, c.newest, c.release, "2026-11-05", alphaVantageEarningsTTL, alphaVantageEarningsWindow, now)
		if got != c.want {
			t.Errorf("%s: due %v, want %v", c.name, got, c.want)
		}
	}
}

// TestEarningsSurprise: a US watchlist symbol fetches Alpha Vantage and EDGAR in the background and
// answers both surprises; domestic and untracked symbols fetch nothing; the shared budget and a
// rejected key are respected.
func TestEarningsSurprise(t *testing.T) {
	var avCalls atomic.Int32
	var limited atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/query":
			if q := r.URL.Query(); q.Get("function") != "EARNINGS" || q.Get("symbol") != "MSFT" || q.Get("apikey") != "k" {
				t.Errorf("query %v", q)
			}
			avCalls.Add(1)
			if limited.Load() {
				fmt.Fprint(w, `{"Information": "rate limit"}`)
				return
			}
			fmt.Fprint(w, `{"symbol":"MSFT","annualEarnings":[{"fiscalDateEnding":"2025-12-31","reportedEPS":"2.6"}],"quarterlyEarnings":[
				{"fiscalDateEnding":"2026-03-31","reportedDate":"2026-04-28","reportedEPS":"0.72","estimatedEPS":"0.64","reportTime":"post-market"},
				{"fiscalDateEnding":"2025-12-31","reportedDate":"2026-01-28","reportedEPS":"0.75","estimatedEPS":"0.72","reportTime":"pre-market"},
				{"fiscalDateEnding":"2025-09-30","reportedDate":"2025-10-28","reportedEPS":"0.62","estimatedEPS":"0.62","reportTime":"post-market"},
				{"fiscalDateEnding":"2025-06-30","reportedDate":"2025-07-29","reportedEPS":"0.50","estimatedEPS":"0.55","reportTime":"post-market"},
				{"fiscalDateEnding":"2025-03-31","reportedDate":"2025-04-29","reportedEPS":"0.55","estimatedEPS":"None","reportTime":"post-market"},
				{"fiscalDateEnding":"2024-12-31","reportedDate":"2025-01-28","reportedEPS":"0.50","estimatedEPS":"0.004","reportTime":"post-market"}]}`)
		case r.URL.Path == "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":789019,"ticker":"MSFT"}}`)
		case r.URL.Path == "/api/xbrl/companyconcept/CIK0000789019/us-gaap/EarningsPerShareDiluted.json":
			fmt.Fprint(w, epsFacts)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ALPHAVANTAGE_API_KEY", "k")
	t.Setenv("ALPHAVANTAGE_BASE_URL", srv.URL)
	t.Setenv("SEC_BASE_URL", srv.URL)
	t.Setenv("SEC_DATA_BASE_URL", srv.URL)
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	s.surprises.av.gap, s.surprises.edgar.gap = 0, 0
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO stock_splits (symbol, date, numerator, denominator) VALUES ('MSFT', '2026-03-10', 2, 1)`); err != nil {
		t.Fatal(err)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["MSFT","005930"]`), http.StatusNoContent)
	get := func(symbol string) StockEarningsSurprise {
		t.Helper()
		var out StockEarningsSurprise
		if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/earnings-surprise?symbol="+symbol, "", http.StatusOK)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/earnings-surprise?symbol=x!", ""), http.StatusBadRequest)
	if kr := get("005930"); kr.Covered || len(kr.Quarters) != 0 {
		t.Fatalf("domestic %+v", kr)
	}
	if other := get("AAPL"); !other.Covered || other.Tracked || len(other.Quarters) != 0 {
		t.Fatalf("untracked %+v", other)
	}
	if first := get("MSFT"); first.Status != "pending" || !first.Tracked || len(first.Quarters) != 0 || len(first.Stats) != 2 {
		t.Fatalf("before the first fetch %+v", first)
	}

	if err := s.surprises.fetch(ctx, "MSFT", true, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := get("MSFT")
	if got.Status != "ok" || got.EstimatesAt == nil || got.ActualsAt == nil || len(got.Quarters) != 6 || avCalls.Load() != 1 {
		t.Fatalf("after the fetch: %+v, %d calls", got, avCalls.Load())
	}
	pct := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%+.2f", *v*100)
	}
	var lines []string
	for _, q := range got.Quarters {
		lines = append(lines, fmt.Sprintf("%s gaap %s adjusted %s derived %v", q.Quarter, pct(q.ActualSurprise), pct(q.ReportedSurprise), q.ActualDerived))
	}
	want := strings.Join([]string{
		"2026-03-31 gaap +1.56 adjusted +12.50 derived false", // EDGAR's quarter ends 2026-03-28
		"2025-12-31 gaap -2.78 adjusted +4.17 derived true",
		"2025-09-30 gaap -3.23 adjusted +0.00 derived false",
		"2025-06-30 gaap +0.00 adjusted -9.09 derived false",
		"2025-03-31 gaap - adjusted - derived false", // no estimate
		"2024-12-31 gaap - adjusted - derived true",  // an estimate too small to divide by
	}, "\n")
	if strings.Join(lines, "\n") != want {
		t.Errorf("quarters\n%s\nwant\n%s", strings.Join(lines, "\n"), want)
	}
	if q := got.Quarters[0]; q.Timing == nil || *q.Timing != "post" || q.Date == nil || *q.Date != "2026-04-28" ||
		q.ActualFiled == nil || *q.ActualFiled != "2026-04-29" || math.Abs(*q.Actual-0.65) > 1e-9 {
		t.Errorf("newest quarter %+v", q)
	}
	gaap, adjusted := got.Stats[0], got.Stats[1]
	if gaap.Basis != "gaap" || gaap.Count != 4 || gaap.Beat != 1 || gaap.Miss != 2 || gaap.Median == nil ||
		math.Abs(*gaap.Median-(-0.02778+0)/2) > 1e-4 {
		t.Errorf("gaap stats %+v", gaap)
	}
	if adjusted.Basis != "adjusted" || adjusted.Count != 4 || adjusted.Beat != 2 || adjusted.Miss != 1 || adjusted.Mean == nil {
		t.Errorf("adjusted stats %+v", adjusted)
	}

	// A full day of other Alpha Vantage calls leaves nothing: no call, nothing failed.
	for k := range alphaVantageDailyCalls {
		if err := s.events.save(ctx, "alphavantage", fmt.Sprintf("E%d", k), nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.surprises.fetch(ctx, "MSFT", true, false, time.Now()); err != nil || avCalls.Load() != 1 {
		t.Fatalf("over budget: %d calls, %v", avCalls.Load(), err)
	}
	if _, err := s.db.Exec(`DELETE FROM stock_event_fetches WHERE source = 'alphavantage'`); err != nil {
		t.Fatal(err)
	}
	// A rejected key fails the fetch; the stored quarters stay.
	limited.Store(true)
	if err := s.surprises.fetch(ctx, "MSFT", true, false, time.Now()); err == nil || avCalls.Load() != 2 {
		t.Fatalf("rate limited: %d calls, %v", avCalls.Load(), err)
	}
	if failed := get("MSFT"); failed.Status != "failed" || len(failed.Quarters) != 6 {
		t.Fatalf("after a failure %+v", failed)
	}
}
