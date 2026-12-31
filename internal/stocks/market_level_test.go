package stocks

import (
	"context"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// Made-up closes; no real index level appears.

// levelDays are the weekdays from from through to, each with the close at gives it (0 leaves the day out).
func levelDays(from, to string, at func(date string) float64) []dailyClose {
	var out []dailyClose
	day, _ := time.Parse(shared.DateLayout, from)
	for ; ; day = day.AddDate(0, 0, 1) {
		date := day.Format(shared.DateLayout)
		if date > to {
			return out
		}
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			continue
		}
		if v := at(date); v > 0 {
			out = append(out, dailyClose{date, v})
		}
	}
}

func flat(v float64) func(string) float64 { return func(string) float64 { return v } }

func close1e9(a *float64, b float64) bool { return a != nil && math.Abs(*a-b) < 1e-9 }

// The bounds belong to the state between them: exactly on the average and exactly 10% above it are normal.
func TestLevelStateBounds(t *testing.T) {
	base := levelDays("2025-01-01", "2026-06-30", flat(0.1))
	at := func(last float64) []dailyClose {
		out := append([]dailyClose{}, base...)
		out[len(out)-1].close = last
		return out
	}
	// last = r × average, the average holding last itself: last = r × 199 × 0.1 / (200 − r).
	last := func(r float64) float64 { return r * 199 * 0.1 / (200 - r) }
	for _, tc := range []struct {
		ratio float64
		want  string
	}{{1, levelNormal}, {1.1, levelNormal}, {1.1001, levelHot}, {0.9999, levelBelow}, {1.05, levelNormal}} {
		state, gap, days := levelStateOf(at(last(tc.ratio)))
		if state != tc.want || days != 200 || math.Abs(gap-(tc.ratio-1)) > 1e-9 {
			t.Errorf("%v × the average: %q, gap %v, %d days; want %q", tc.ratio, state, gap, days, tc.want)
		}
	}
}

func TestLevelStateNeedsTheAverage(t *testing.T) {
	closes := levelDays("2025-01-01", "2026-06-30", flat(100))
	if state, _, days := levelStateOf(closes[:199]); state != "" || days != 199 {
		t.Errorf("199 closes: %q, %d days", state, days)
	}
	if state, _, days := levelStateOf(closes[:200]); state != levelNormal || days != 200 {
		t.Errorf("200 closes: %q, %d days", state, days)
	}
	if state, _, days := levelStateOf(nil); state != "" || days != 0 {
		t.Errorf("no closes: %q, %d days", state, days)
	}
	// Single missing days only reach further back; a hole of three months leaves no average.
	odd := levelDays("2025-01-01", "2026-06-30", func(d string) float64 {
		if strings.HasSuffix(d, "-15") {
			return 0
		}
		return 100
	})
	if state, _, days := levelStateOf(odd); state != levelNormal || days != 200 {
		t.Errorf("missing days: %q, %d days", state, days)
	}
	hole := levelDays("2025-01-01", "2026-06-30", func(d string) float64 {
		if d >= "2026-02-01" && d < "2026-05-01" {
			return 0
		}
		return 100
	})
	if state, _, days := levelStateOf(hole); state != "" || days >= 200 {
		t.Errorf("a hole: %q, %d days", state, days)
	}
}

// The running month and a month without its last days have no month end.
func TestLevelMonthEnds(t *testing.T) {
	closes := levelDays("2026-01-01", "2026-05-29", func(d string) float64 {
		if d > "2026-02-10" && d < "2026-03-01" || d == "2026-03-31" {
			return 0
		}
		return 100
	})
	var got []string
	for _, m := range levelMonthEnds(closes) {
		got = append(got, closes[m.at].date)
	}
	if want := "2026-01-30 2026-03-30 2026-04-30"; strings.Join(got, " ") != want {
		t.Errorf("month ends %v, want %s", got, want)
	}
}

// A period opens with a month whose year does not overlap the one that opened the period before.
func TestLevelPeriods(t *testing.T) {
	for _, tc := range []struct {
		months []int
		want   int
	}{{nil, 0}, {[]int{5}, 1}, {[]int{5, 6, 16}, 1}, {[]int{5, 17}, 2}, {[]int{5, 16, 17, 28, 29}, 3}, {[]int{0, 11, 22, 33}, 2}} {
		var s levelSample
		for _, m := range tc.months {
			s.add(m, 0.1)
		}
		if s.periods != tc.want {
			t.Errorf("months %v: %d periods, want %d", tc.months, s.periods, tc.want)
		}
	}
}

// A flat index jumps by half in March 2022 and halves again in June 2023: overheated at the month ends
// while the average catches up, under it after the fall.
func TestLevelPast(t *testing.T) {
	closes := levelDays("2021-01-01", "2024-01-10", func(d string) float64 {
		if d >= "2022-03-01" && d < "2023-06-01" {
			return 150
		}
		return 100
	})
	hot := levelPastOf(levelHot, closes, closes)
	if hot == nil {
		t.Fatal("no past")
	}
	// 200 weekdays from 2021-01-01 end on 2021-10-07. The month ends of the last year (2023-01 on) have no
	// year after them, 2023-12 is the last finished month.
	if hot.From != "2021-10" || hot.Through != "2024-01-10" || hot.All.Months != 15 || hot.All.Periods != 2 {
		t.Errorf("past = %+v", hot)
	}
	// Hot at the ends of March to August 2022: up to 145 weekdays at 150 leave the average under 150 / 1.1.
	// The first three are still at 150 a year later, the last three back at 100.
	if hot.Same.Months != 6 || hot.Same.Periods != 1 || !close1e9(hot.Same.Mean, -1.0/6) || !close1e9(hot.Same.Up, 0) {
		t.Errorf("hot sample = %d months, %d periods, %v, %v", hot.Same.Months, hot.Same.Periods, *hot.Same.Mean, *hot.Same.Up)
	}
	// 26 months held: up by half, back to the start. Out of it while hot misses neither the rise in March
	// (the February end is normal) nor the fall in June 2023.
	if !close1e9(hot.Held.Yearly, 0) || !close1e9(hot.Held.Drawdown, -1.0/3) || !close1e9(hot.Sold.Yearly, 0) || !close1e9(hot.Sold.Drawdown, -1.0/3) {
		t.Errorf("hot paths = %v %v, %v %v", *hot.Held.Yearly, *hot.Held.Drawdown, *hot.Sold.Yearly, *hot.Sold.Drawdown)
	}
	// Out of it in the normal months misses both moves: the state of a month end acts from the next month on.
	normal := levelPastOf(levelNormal, closes, closes)
	if !close1e9(normal.Sold.Yearly, 0) || !close1e9(normal.Sold.Drawdown, 0) || normal.Same.Months != 9 || normal.Same.Periods != 2 {
		t.Errorf("normal = %+v", normal)
	}
	// Under the average only since June 2023: no year after any of those month ends yet.
	below := levelPastOf(levelBelow, closes, closes)
	if below.Same.Months != 0 || below.Same.Periods != 0 || below.Same.Mean != nil || below.Same.Up != nil {
		t.Errorf("below = %+v", below.Same)
	}
	if levelPastOf(levelHot, closes[:200], closes[:200]) != nil || levelPastOf(levelHot, nil, nil) != nil {
		t.Error("a past without a judged month")
	}

	// Later closes change no earlier judgement.
	for _, m := range levelMonthEnds(closes) {
		a, _, _ := levelStateOf(closes[:m.at+1])
		moved := append([]dailyClose{}, closes...)
		for i := m.at + 1; i < len(moved); i++ {
			moved[i].close = 1
		}
		if b, _, _ := levelStateOf(moved[:m.at+1]); a != b {
			t.Errorf("%s judged %q, then %q", closes[m.at].date, a, b)
		}
	}

	// A month missing in the middle of the values leaves the samples and paths that need it.
	gappy := levelDays("2021-01-01", "2024-01-10", func(d string) float64 {
		if strings.HasPrefix(d, "2022-12") {
			return 0
		}
		return 100
	})
	if got := levelPastOf(levelNormal, closes, gappy); got.All.Months != 13 || !close1e9(got.Held.Yearly, 0) {
		t.Errorf("with a missing month: %+v", got.All)
	}
}

func TestMarketLevelAnswer(t *testing.T) {
	ctx := context.Background()
	s, h, f, uid := yahooTestServer(t)
	get := func() MarketLevels {
		t.Helper()
		var out MarketLevels
		getStocksJSON(t, h, "/api/stocks/market-level", &out)
		if len(out.Indices) != 2 || out.Indices[0].Code != "SPX" || out.Indices[1].Code != "KOSPI" || out.AverageDays != 200 || out.Overheat != 0.1 {
			t.Fatalf("answer = %+v", out)
		}
		return out
	}
	for _, l := range get().Indices {
		if l.State != nil || l.Date != nil || l.Past != nil || l.PastStatus != "pending" || l.Days != 0 {
			t.Errorf("empty = %+v", l)
		}
	}

	now := time.Now()
	today := now.Format(shared.DateLayout)
	candles := func(code, from string) {
		t.Helper()
		for _, c := range levelDays(from, today, flat(100)) {
			if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
				VALUES ('index', ?, ?, 0, 0, 0, ?, 0)`, code, c.date, c.close); err != nil {
				t.Fatal(err)
			}
		}
	}
	candles("SPX", now.AddDate(0, -18, 0).Format(shared.DateLayout))
	candles("KOSPI", now.AddDate(0, -3, 0).Format(shared.DateLayout))
	chart := func(growth float64) fakeChart {
		var c fakeChart
		v := 100.0
		for _, d := range levelDays(now.AddDate(-4, 0, 0).Format(shared.DateLayout), addDate(today, -3), flat(1)) {
			c.bars = append(c.bars, bar(d.date, v, v))
			v *= growth
		}
		return c
	}
	f.set("^GSPC", chart(1))
	f.set("^SP500TR", chart(1.0001))
	f.setStatus(http.StatusTooManyRequests)
	buf := captureLog(t)
	s.yahoo.collectLevels(ctx, "US", now)
	s.yahoo.collectLevels(ctx, "US", now)
	if n := strings.Count(buf.String(), "the stored history stays"); n != 1 {
		t.Errorf("refusal logged %d times: %s", n, buf)
	}
	spx := get().Indices[0]
	if spx.State == nil || *spx.State != levelNormal || spx.Past != nil || spx.PastStatus != "failed" || !close1e9(spx.YearReturn, 0) {
		t.Errorf("refused = %+v", spx)
	}

	f.setStatus(0)
	s.yahoo.collectLevels(ctx, "US", now)
	got := get()
	spx = got.Indices[0]
	if spx.PastStatus != "ok" || spx.Past == nil || !spx.Past.Dividends || spx.Past.Same.Months == 0 || !close1e9(spx.Past.Same.Up, 1) {
		t.Fatalf("stored = %+v", spx)
	}
	// The KOSPI has three months of candles: how many days there are, and no state.
	if k := got.Indices[1]; k.State != nil || k.Gap != nil || k.Date == nil || k.Days == 0 || k.Days >= 200 || k.YearReturn != nil || k.Past != nil {
		t.Errorf("short = %+v", k)
	}

	// The next failure keeps the stored history, and pruning the stocks does too.
	setWatchlist(t, s.db, uid, "Z9ZT")
	if err := s.yahoo.prune(ctx); err != nil {
		t.Fatal(err)
	}
	f.setStatus(http.StatusInternalServerError)
	s.yahoo.collectLevels(ctx, "US", now)
	if again := get().Indices[0]; again.PastStatus != "failed" || again.Past == nil || again.Past.Through != spx.Past.Through || again.Past.All.Months != spx.Past.All.Months {
		t.Errorf("after a failure = %+v", again)
	}
	if n := countRows(t, s, "stock_yahoo_candles", "SPX"); n != 0 {
		t.Errorf("%d rows under our own code", n)
	}
	var mixed int
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_daily_candles WHERE symbol LIKE '^%'`).Scan(&mixed); err != nil || mixed != 0 {
		t.Errorf("%d Yahoo rows in stock_daily_candles, %v", mixed, err)
	}
}
