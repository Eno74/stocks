package stocks

import (
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/testutil"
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
		full, _, _, _ := walkGrades(build(c.n, len(dates)), c.alone)
		part, _, _, first := walkGrades(build(c.n, 601), c.alone)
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

// TestGradeBacktestAPI: twelve steady trends, steeper ones ahead. Momentum and chart rank them by
// slope and slope decides the next months, so every grade beats the one below it.
func TestGradeBacktestAPI(t *testing.T) {
	t.Setenv("DASHBOARD_STOCKS_MEMBERS", "b@example.com")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	other := testutil.AsUser(s.routes(), testutil.AddUser(t, s.db, "sub-b", "b@example.com"))
	dates := gradeDays(time.Now().In(shared.Seoul).AddDate(0, 0, -1), 1000)
	var symbols []string
	for k := range 12 {
		sym := fmt.Sprintf("%06d", 100+k)
		candles := make([]gradeCandle, len(dates))
		for i, d := range dates {
			c := 100 * math.Exp(0.0005*float64(k-6)*float64(i))
			candles[i] = gradeCandle{date: d, high: c, close: c}
		}
		insertCandles(t, s, sym, candles)
		symbols = append(symbols, `"`+sym+`"`)
	}
	body := "[" + symbols[0]
	for _, sym := range symbols[1:] {
		body += "," + sym
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", body+"]"), http.StatusNoContent)

	var bt GradeBacktest
	getStocksJSON(t, h, "/api/stocks/grades/backtest", &bt)
	if bt.Symbols != 12 || bt.Basis != "peers" || bt.Rebalances < 20 || bt.From >= bt.To || bt.Recommended != "seven" ||
		!slices.Equal(bt.Factors, []string{"momentum"}) {
		t.Fatalf("backtest %+v", bt)
	}
	seven := bt.Scales[0]
	if seven.Steps != 7 || len(seven.Grades) != 7 || seven.Grades[0].Grade != 3 || bt.Scales[1].Steps != 5 || len(bt.Scales[1].Grades) != 5 {
		t.Fatalf("scales %+v", bt.Scales)
	}
	for h := range backtestHorizons {
		if seven.Ordered[h] == nil || !*seven.Ordered[h] || *seven.Spread[h] <= 0 || bt.Hold.Count[h] == 0 {
			t.Fatalf("horizon %d: ordered %v spread %v hold %+v", h, seven.Ordered[h], seven.Spread[h], bt.Hold)
		}
		best, worst := seven.Grades[0], seven.Grades[6]
		if *best.Excess[h] <= 0 || *worst.Excess[h] >= 0 || *best.Hit[h] != 1 || *best.Mean[h] <= *bt.Hold.Mean[h] {
			t.Fatalf("horizon %d: best %+v worst %+v", h, best, worst)
		}
	}

	// An account tracking nothing has nothing to test.
	getStocksJSON(t, other, "/api/stocks/grades/backtest", &bt)
	if bt.Rebalances != 0 || bt.Recommended != "insufficient" || len(bt.Scales[0].Grades) != 7 {
		t.Fatalf("empty backtest %+v", bt)
	}
}

// TestBacktestScaleFive: +3 trails +2, so seven steps break, but merged into +2 the order holds.
func TestBacktestScaleFive(t *testing.T) {
	acc := func(n int, excess float64) *backtestAcc {
		a := &backtestAcc{}
		for h := range backtestHorizons {
			a.n[h], a.exc[h] = n, excess*float64(n)
		}
		return a
	}
	seven := map[int]*backtestAcc{3: acc(30, 0.01), 2: acc(60, 0.02), 1: acc(90, 0.01), 0: acc(90, 0), -1: acc(90, -0.01),
		-2: acc(60, -0.02), -3: acc(5, 0.05)}
	// The five-step rows merge ±3 into ±2: +2 is 90 at 0.0167, -2 is 65 (the -3 has too few to count alone).
	five := map[int]*backtestAcc{2: acc(90, 0.05/3), 1: acc(90, 0.01), 0: acc(90, 0), -1: acc(90, -0.01), -2: acc(65, -0.0146)}
	scales := [2]BacktestScale{backtestScale(7, seven), backtestScale(5, five)}
	if o := scales[0].Ordered[0]; o == nil || *o {
		t.Fatalf("seven steps ordered %v", o)
	}
	// The -3 row has under backtestMinObs observations and stays out of the check and the spread.
	if got := *scales[0].Spread[0]; math.Abs(got-0.03) > 1e-9 {
		t.Fatalf("spread %v", got)
	}
	if o := scales[1].Ordered[0]; o == nil || !*o {
		t.Fatalf("five steps ordered %v", o)
	}
	if got := recommendScale(scales); got != "five" {
		t.Fatalf("recommended %s", got)
	}
}
