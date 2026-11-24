package stocks

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// randomBars are daily bars whose log returns are normal with daily volatility sigma(i), split into an
// overnight gap and an intraday move, reproducible from seed.
func randomBars(symbol string, dates []string, sigma func(i int) float64, seed uint64) *rangeSeries {
	rng := rand.New(rand.NewPCG(seed, 11))
	se := &rangeSeries{symbol: symbol, dates: dates}
	c := 100.0
	for i := range dates {
		s := sigma(i)
		o := c * math.Exp(s*0.4*rng.NormFloat64())
		c = o * math.Exp(s*0.9*rng.NormFloat64())
		h := math.Max(o, c) * math.Exp(s*0.3*math.Abs(rng.NormFloat64()))
		l := math.Min(o, c) * math.Exp(-s*0.3*math.Abs(rng.NormFloat64()))
		se.open, se.high, se.low, se.close = append(se.open, o), append(se.high, h), append(se.low, l), append(se.close, c)
	}
	return se
}

func truncated(se *rangeSeries, n int) *rangeSeries {
	return &rangeSeries{symbol: se.symbol, dates: se.dates[:n], open: se.open[:n], high: se.high[:n], low: se.low[:n], close: se.close[:n]}
}

// TestRangeEstimatorsAsOf: every candidate's forecast on a day is the same when the later bars are gone.
func TestRangeEstimatorsAsOf(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 900)
	// Volatility jumps after day 500, so a forecast that peeks ahead would change.
	full := randomBars("S", dates, func(i int) float64 { return map[bool]float64{true: 0.01, false: 0.04}[i < 500] }, 1)
	estimators := append(fixedEstimators(), garchGrid()...)
	estimators = append(estimators, har([4]float64{0.6, 0.2, 0.15, 0.2}))
	fullTerms := full.terms()
	for _, cut := range []int{320, 499, 650} {
		part := truncated(full, cut+1)
		partTerms := part.terms()
		for _, e := range estimators {
			a, b := e.forecast(&fullTerms), e.forecast(&partTerms)
			for i := 0; i <= cut; i++ {
				if !(a[i] == b[i] || math.IsNaN(a[i]) && math.IsNaN(b[i])) {
					t.Fatalf("%s %s on day %d: %v with later bars, %v without", e.id, e.params, i, a[i], b[i])
				}
			}
		}
	}
}

// TestRangeStudyCalibratedOnNormalReturns: with independent normal returns of constant volatility, the
// long windows' normal bands cover their level in both halves, the fitted scale is the normal quantile,
// and the stock tab's gain over itself is zero.
func TestRangeStudyCalibratedOnNormalReturns(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 1500)
	var all []*rangeSeries
	for k := range 20 {
		sigma := 0.01 + 0.001*float64(k)
		all = append(all, randomBars(fmt.Sprintf("S%02d", k), dates, func(int) float64 { return sigma }, uint64(k)+1))
	}
	st := runRangeStudy("KR", all)
	if st.Symbols != 20 || st.Origins == 0 {
		t.Fatalf("symbols %d origins %d", st.Symbols, st.Origins)
	}
	method := func(est, m string) RangeMethod {
		for _, x := range st.Methods {
			if x.Estimator == est && x.Map == m {
				return x
			}
		}
		t.Fatalf("no method %s %s", est, m)
		return RangeMethod{}
	}
	for l, level := range rangeLevels {
		for _, m := range []RangeMethod{method("cc250", "gauss"), method("mix60", "gauss")} {
			for h, c := range m.Levels[l].Halves {
				if math.Abs(c.Coverage-level) > 0.04 {
					t.Errorf("%s %s level %.3f half %d: coverage %.3f", m.Estimator, m.Map, level, h, c.Coverage)
				}
			}
		}
		if g := method("cc60", "gauss").Levels[l].Gain[1]; g.Mean == nil || *g.Mean != 0 {
			t.Errorf("stock tab gain over itself at level %.3f: %+v", level, g)
		}
	}
	for _, e := range st.Estimators {
		if e.ID != "cc250" {
			continue
		}
		for l, level := range rangeLevels {
			if z := gaussZ(level); math.Abs(e.Scaled[l]-z) > 0.1 {
				t.Errorf("cc250 scaled k at %.3f: %.3f, want about %.3f", level, e.Scaled[l], z)
			}
		}
	}
}
