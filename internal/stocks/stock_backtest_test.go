package stocks

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// TestWalkGradesNoLookAhead: cutting every series after a day leaves every grade up to that day as it was.
func TestWalkGradesNoLookAhead(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 800)
	cut, _ := dayNumber(dates[600])
	build := func(n int, end int) []*gradeSeries {
		var all []*gradeSeries
		for k := range n {
			candles := trendCandles(dates, 0.0004*float64(k-n/2), float64(k))
			// Later prices turn around, so a leak of the future would move the earlier grades.
			for i := 601; i < len(candles); i++ {
				candles[i].close *= math.Exp(-0.002 * float64(k-n/2) * float64(i-600))
				candles[i].high = candles[i].close * 1.01
			}
			se, err := newGradeSeries(fmt.Sprintf("S%02d", k), candles[:end], nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, se)
		}
		return all
	}
	for _, c := range []struct {
		n     int
		alone bool
	}{{12, false}, {3, false}, {3, true}} {
		full, _, _, _, _ := walkGrades(build(c.n, len(dates)), c.alone)
		part, _, _, _, first := walkGrades(build(c.n, 601), c.alone)
		if first < 0 {
			t.Fatalf("%+v: nothing graded", c)
		}
		for k := range full {
			if !slices.Equal(full[k][:601], part[k]) {
				t.Fatalf("%+v: series %d grades up to %s depend on later candles", c, k, dayDate(cut))
			}
		}
	}
}

// TestGradeBacktestAPI: twelve wiggling trends, steeper ones ahead. Momentum ranks them by slope and
// slope decides the next months, so the grades rank the returns on every date.
func TestGradeBacktestAPI(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	other := testutil.AddUser(t, s.db, "sub-b", "b@example.com")
	dates := gradeDays(time.Now().In(shared.Seoul).AddDate(0, 0, -1), 1000)
	var symbols []string
	for k := range 12 {
		sym := fmt.Sprintf("%06d", 100+k)
		insertCandles(t, s, sym, trendCandles(dates, 0.0005*float64(k-6), float64(k)))
		symbols = append(symbols, `"`+sym+`"`)
	}
	body := "[" + symbols[0]
	for _, sym := range symbols[1:] {
		body += "," + sym
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", body+"]"), http.StatusNoContent)

	var bt GradeBacktest
	getStocksJSON(t, h, "/api/stocks/grades/backtest", &bt)
	if bt.Symbols != 12 || bt.Basis != "peers" || bt.Rebalances < backtestMinDates || bt.From >= bt.To || bt.Verdict != "ranked" ||
		!slices.Equal(bt.Factors, []string{"momentum"}) {
		t.Fatalf("backtest %+v", bt)
	}
	if len(bt.Grades) != 5 || bt.Grades[0].Grade != 2 || bt.Grades[4].Grade != -2 {
		t.Fatalf("grades %+v", bt.Grades)
	}
	for h := range backtestHorizons {
		ic, spread := bt.IC[h], bt.Spread[h]
		if ic.T == nil || *ic.T < backtestT || *ic.Mean < 0.5 || *ic.Low <= 0 || *ic.Low > *ic.Mean || *ic.High < *ic.Mean ||
			ic.N > bt.Rebalances {
			t.Fatalf("horizon %d: IC %+v", h, ic.StudyStat)
		}
		if spread.T == nil || *spread.T < backtestT || *spread.Mean <= 0 || *spread.Low <= 0 || bt.Hold.Count[h] == 0 {
			t.Fatalf("horizon %d: spread %+v hold %+v", h, spread.StudyStat, bt.Hold)
		}
		best, worst := bt.Grades[0], bt.Grades[4]
		if *best.Excess[h] <= 0 || *worst.Excess[h] >= 0 || *best.ExcessT[h] < backtestT || *worst.ExcessT[h] > -backtestT ||
			*best.Mean[h] <= *bt.Hold.Mean[h] {
			t.Fatalf("horizon %d: best %+v worst %+v", h, best, worst)
		}
		if bt.Order[h] == nil || *bt.Order[h] != 1 {
			t.Fatalf("horizon %d: order %v", h, bt.Order[h])
		}
	}
	// Domestic symbols are never marked strong.
	if bt.Strong.Count != [3]int{} || bt.Strong.Excess[0] != nil {
		t.Fatalf("domestic strong group %+v", bt.Strong)
	}

	// An account tracking nothing has nothing to test: the owner moved to another Google account, say.
	s.stocks.owner = "b@example.com"
	getStocksJSON(t, testutil.AsUser(s.routes(), other), "/api/stocks/grades/backtest", &bt)
	if bt.Rebalances != 0 || bt.Verdict != "insufficient" || len(bt.Grades) != 5 || bt.IC[0].Mean != nil {
		t.Fatalf("empty backtest %+v", bt)
	}
}

// TestBacktestStrongGroup: among twelve US trends only the steepest scores in the top 5%, so the strong
// group is that one symbol, a part of the best grade and further ahead of holding than the grade.
func TestBacktestStrongGroup(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 1000)
	var all []*gradeSeries
	for k := range 12 {
		se, err := newGradeSeries(fmt.Sprintf("US%02d", k), trendCandles(dates, 0.0005*float64(k-6), float64(k)), nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, se)
	}
	bt := runGradeBacktest(all, false)
	best, strong := bt.Grades[0], bt.Strong
	for h := range backtestHorizons {
		if strong.Count[h] == 0 || strong.Count[h]*3 > best.Count[h]+2 || strong.ExcessT[h] == nil ||
			*strong.Excess[h] <= *best.Excess[h] {
			t.Fatalf("horizon %d: strong %+v best %+v", h, strong, best)
		}
	}
}

// TestBacktestStat: the t-statistic and the bootstrap interval need backtestMinDates dates, the
// interval brackets the mean, and the same dates give the same interval again.
func TestBacktestStat(t *testing.T) {
	series := func(n int, mean float64) []float64 {
		xs := make([]float64, n)
		for i := range xs {
			xs[i] = mean + 0.03*math.Sin(float64(i)*1.7)
		}
		return xs
	}
	rng := func() *rand.Rand { return rand.New(rand.NewPCG(backtestSeed, backtestSeed)) }

	few := newBacktestStat(series(backtestMinDates-1, 0.02), 0, rng())
	if few.N != backtestMinDates-1 || few.Mean == nil || few.T != nil || few.Low != nil || few.High != nil {
		t.Fatalf("few dates %+v", few)
	}
	// Dates without a value do not count.
	gaps := append(series(60, 0.02), math.NaN(), math.NaN())
	st := newBacktestStat(gaps, 2, rng())
	if st.N != 60 || *st.T < backtestT || *st.Low <= 0 || *st.Low >= *st.Mean || *st.High <= *st.Mean {
		t.Fatalf("stat %+v low %v high %v", st.StudyStat, *st.Low, *st.High)
	}
	if again := newBacktestStat(gaps, 2, rng()); *again.Low != *st.Low || *again.High != *st.High {
		t.Fatalf("interval moved: %v..%v then %v..%v", *st.Low, *st.High, *again.Low, *again.High)
	}
	// A mean within the noise is not above zero: the interval spans it.
	if flat := newBacktestStat(series(60, 0.0005), 0, rng()); *flat.T >= backtestT || *flat.Low >= 0 || *flat.High <= 0 {
		t.Fatalf("flat %+v low %v high %v", flat.StudyStat, *flat.Low, *flat.High)
	}
}

// TestBacktestVerdict: two of three horizons decide, the IC before the spread, and only above zero.
func TestBacktestVerdict(t *testing.T) {
	stats := func(ts ...float64) (out [3]BacktestStat) {
		for h, v := range ts {
			out[h].T = new(v)
		}
		return out
	}
	for _, c := range []struct {
		ic, spread [3]BacktestStat
		want       string
	}{
		{stats(2.9, 2.8, 1.2), stats(0.5, 0.4, 0.3), "ranked"},
		{stats(0.9, 1.0, 0.8), stats(1.7, 2.4, 2.6), "ends"}, // the domestic momentum grade of the analysis
		{stats(0.6, 0.8, 0.8), stats(0.4, 0.7, 2.1), "none"},
		{stats(-2.9, -2.8, -2.7), stats(-3, -3, -3), "none"}, // grades that rank backwards are no signal
		{stats(), stats(0.5, 2.5, 2.5), "ends"},              // too few names a date for an IC
		{stats(), stats(), "insufficient"},
	} {
		if got := backtestVerdict(c.ic, c.spread); got != c.want {
			t.Errorf("verdict of IC %v spread %v = %s, want %s", c.ic, c.spread, got, c.want)
		}
	}
}
