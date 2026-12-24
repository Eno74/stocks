package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// fakeIncome serves SEC's ticker list and net income by concept name. AAPL is CIK 1, KO CIK 2; every
// other symbol is not listed. facts is keyed "cik/concept"; a missing key answers 404, down 503.
type fakeIncome struct {
	facts map[string][]edgarFact
	down  bool
	calls int
}

func (f *fakeIncome) source(t *testing.T) *incomeSource {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls++
		if f.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/files/company_tickers.json" {
			fmt.Fprint(w, `{"0":{"cik_str":1,"ticker":"AAPL"},"1":{"cik_str":2,"ticker":"KO"}}`)
			return
		}
		for key, facts := range f.facts {
			cik, concept := key[:1], key[2:]
			if r.URL.Path == "/api/xbrl/companyconcept/CIK000000000"+cik+"/us-gaap/"+concept+".json" {
				json.NewEncoder(w).Encode(map[string]any{"units": map[string]any{"USD": facts}})
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SEC_BASE_URL", srv.URL)
	t.Setenv("SEC_DATA_BASE_URL", srv.URL)
	s := &incomeSource{edgar: newEdgarSource("a@example.com")}
	s.edgar.gap = 0
	return s
}

// nineMonths is a fiscal year and nine months of the next with the same months a year before, the last
// quarter ending end: the last four quarters are year + now − before.
func nineMonths(end time.Time, year, now, before float64) []edgarFact {
	day := func(months int) string {
		// Month ends counted from the first of the next month, so no month overflows.
		return time.Date(end.Year(), end.Month()+time.Month(months)+1, 0, 0, 0, 0, 0, time.UTC).Format(shared.DateLayout)
	}
	next := func(date string) string { return addDate(date, 1) }
	return []edgarFact{
		{Start: next(day(-21)), End: day(-9), Val: year, Form: "10-K", Filed: day(-7)},
		{Start: next(day(-21)), End: day(-12), Val: before, Form: "10-Q", Filed: day(-11)},
		{Start: next(day(-9)), End: day(0), Val: now, Form: "10-Q", Filed: next(day(0))},
	}
}

// Only a net loss over the last four quarters makes an EPS negative. A profitable stock keeps the KIS
// figure whatever its single quarters, its last fiscal year or an old filing say, and so does one SEC
// has nothing of.
func TestEPSSign(t *testing.T) {
	now := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	quarter := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	last := "2026-09-30"
	for _, tc := range []struct {
		name     string
		symbol   string
		facts    map[string][]edgarFact
		quoted   float64
		eps      float64
		end      string
		reported bool
	}{
		{"profit", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, 100, 90, 70)}, 8, 8, last, true},
		{"loss", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, 100, -90, 70)}, 8, -8, last, true},
		{"loss last year, profit since", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, -100, 90, -60)}, 8, 8, last, true},
		{"loss this year, profit over the four quarters", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, 100, -10, 20)}, 8, 8, last, true},
		{"neither", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, 0, 0, 0)}, 8, 8, last, true},
		{"loss under another name", "AAPL", map[string][]edgarFact{"1/ProfitLoss": nineMonths(quarter, 5, -90, 0)}, 8, -8, last, true},
		{"an old loss", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter.AddDate(0, 0, -200), 100, -900, 70)}, 8, 8, "", false},
		{"an old loss under one name, a profit now under the next", "AAPL", map[string][]edgarFact{
			"1/NetIncomeLoss": nineMonths(quarter.AddDate(-1, 0, 0), 1, -9, 1),
			"1/NetIncomeLossAvailableToCommonStockholdersBasic": nineMonths(quarter, 100, 90, 70)}, 8, 8, last, true},
		{"a loss without the year behind it", "AAPL", map[string][]edgarFact{"1/NetIncomeLoss": nineMonths(quarter, 0, -90, 0)[2:]}, 8, 8, "", false},
		{"no statements", "AAPL", nil, 8, 8, "", false},
		{"not listed at SEC", "ZZZZ", nil, 8, 8, "", false},
		{"a loss the quote says itself", "AAPL", nil, -8, -8, "", false},
		{"a prospectus", "ANT", nil, 9.15, -9.15, last, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &fundamentalsCollector{income: (&fakeIncome{facts: tc.facts}).source(t)}
			snap := &FundamentalsSnapshot{Currency: "USD", Price: new(200.0), Shares: new(10.0), EPS: new(tc.quoted), BPS: new(40.0),
				DPS: new(0.0), Missing: map[string]string{}}
			c.signEPS(context.Background(), tc.symbol, snap, nil, now)
			if *snap.EPS != tc.eps || (snap.IncomeEnd != nil) != tc.reported || tc.reported && *snap.IncomeEnd != tc.end || c.signDue(snap, now) {
				t.Fatalf("EPS %v to %v (asked at %v), want %v to %q", *snap.EPS, snap.IncomeEnd, snap.incomeAt, tc.eps, tc.end)
			}
			snap.derive()
			if loss := tc.eps < 0; loss != (snap.PER == nil) || loss != (snap.Missing["per"] == missingDeficit) || loss != (*snap.ROE < 0) {
				t.Fatalf("PER %v (%q), ROE %v for EPS %v", snap.PER, snap.Missing["per"], *snap.ROE, tc.eps)
			}
		})
	}
	// The figure of a prospectus gives way to nothing once the first annual report is due.
	c := &fundamentalsCollector{income: (&fakeIncome{}).source(t)}
	snap := &FundamentalsSnapshot{Currency: "USD", EPS: new(9.15)}
	c.signEPS(context.Background(), "ANT", snap, nil, now.AddDate(0, 6, 0))
	if *snap.EPS != 9.15 || snap.IncomeEnd != nil {
		t.Fatalf("an old prospectus: EPS %v to %v", *snap.EPS, snap.IncomeEnd)
	}
}

// The sign is stored with the snapshot and used for a week, asked again when the EPS changes, and kept
// while SEC does not answer.
func TestEPSSignCollect(t *testing.T) {
	c, h, _, _ := fundamentalsTestServer(t, false)
	ctx, now := context.Background(), time.Now()
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","KO","QQQ"]`), http.StatusNoContent)
	quarter := now.AddDate(0, -2, -now.Day()+1)
	sec := &fakeIncome{down: true, facts: map[string][]edgarFact{
		"1/NetIncomeLoss": nineMonths(quarter, 100, -190, 70), "2/NetIncomeLoss": nineMonths(quarter, 100, 90, 70)}}
	c.income = sec.source(t)

	// SEC down: KIS's figures stand unconfirmed and the run counts them as failed.
	if failed := c.collect(ctx, now); failed != 2 {
		t.Fatalf("%d failed, want 2", failed)
	}
	if f := getFundamentals(t, h, "AAPL").Latest; !near(f.PER, 25) || f.IncomeEnd != nil {
		t.Fatalf("AAPL without SEC %+v", *f)
	}
	// The next run of the same day asks for them.
	sec.down = false
	if failed := c.collect(ctx, now); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	loss := func(when string) {
		t.Helper()
		f := getFundamentals(t, h, "AAPL").Latest
		if !near(f.EPS, -8) || f.PER != nil || f.Missing["per"] != missingDeficit || !near(f.ROE, -200) || f.IncomeEnd == nil {
			t.Fatalf("%s: AAPL %+v", when, *f)
		}
	}
	loss("SEC back")
	// KIS says a loss itself: SEC's profit does not turn it round.
	if f := getFundamentals(t, h, "KO").Latest; !near(f.EPS, -2) || f.IncomeEnd == nil {
		t.Fatalf("KO %+v", *f)
	}

	calls := sec.calls
	c.collect(ctx, now)
	c.collect(ctx, now.Add(24*time.Hour))
	if loss("the next day"); sec.calls != calls {
		t.Fatalf("%d calls for an answered EPS", sec.calls-calls)
	}
	set := func(query string, args ...any) {
		t.Helper()
		if _, err := c.s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	next := now.Add(24 * time.Hour)
	set(`UPDATE stock_fundamentals SET income_at = income_at - ?`, int64((incomeTTL + time.Hour).Seconds()))
	sec.down = true
	if failed := c.collect(ctx, next); failed != 2 {
		t.Fatalf("a week later with SEC down: %d failed, want 2", failed)
	}
	loss("SEC down a week later")
	sec.down = false
	c.collect(ctx, next)

	// A new amount is asked about at once, and a profit takes the minus off again.
	sec.facts["1/NetIncomeLoss"] = nineMonths(quarter, 100, 90, 70)
	set(`UPDATE stock_fundamentals SET eps = -7, date = ? WHERE symbol = 'AAPL' AND date = ?`,
		fundamentalsDate(now.Add(-24*time.Hour)), fundamentalsDate(next))
	set(`DELETE FROM stock_fundamentals WHERE symbol = 'AAPL' AND eps <> -7`)
	if failed := c.collect(ctx, next); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	if f := getFundamentals(t, h, "AAPL").Latest; !near(f.EPS, 8) || !near(f.PER, 25) {
		t.Fatalf("AAPL in profit again %+v", *f)
	}

	// A grade preview has the same sign, and so an earnings yield below every profitable stock's.
	sec.facts["1/NetIncomeLoss"] = nineMonths(quarter, 100, -190, 70)
	c.s.fundamentals = c
	got, err := c.s.previewFundamentals(ctx, "AAPL", now.Format(shared.DateLayout), now)
	if err != nil || len(got) != 1 || got[0].eps == nil || *got[0].eps != -8 {
		t.Fatalf("preview %+v, %v", got, err)
	}
}
