package stocks

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// noisyCandles are daily closes with drift mu and daily volatility sigma, and volumes that swing with
// the absolute return, reproducible from seed.
func noisyCandles(dates []string, mu, sigma float64, seed uint64) []gradeCandle {
	rng := rand.New(rand.NewPCG(seed, 7))
	out := make([]gradeCandle, len(dates))
	c := 100.0
	for i, d := range dates {
		r := mu + sigma*rng.NormFloat64()
		c *= math.Exp(r)
		out[i] = gradeCandle{date: d, high: c * (1 + math.Abs(r)/2), close: c, volume: 1e6 * (1 + 20*math.Abs(r))}
	}
	return out
}

// TestStudyCandidatesAsOf: every candidate's value on a day is the same when the later bars are gone.
func TestStudyCandidatesAsOf(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 400)
	candles := noisyCandles(dates, 0.0003, 0.02, 1)
	full, err := newGradeSeries("S", candles, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{130, 260, 399} {
		part, err := newGradeSeries("S", candles[:cut+1], nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range studyCandidates {
			for i := 0; i <= cut; i++ {
				a, okA := c.value(full, i)
				b, okB := c.value(part, i)
				if okA != okB || (okA && a != b) {
					t.Fatalf("%s on day %d: %v %v with later bars, %v %v without", c.id, i, a, okA, b, okB)
				}
			}
		}
	}
}

// TestFactorStudyLowVolatilityWins: twelve symbols whose drift falls as their volatility rises, so the
// calm ones earn the most. Volatility ranks them right alone and next to momentum, and lower is favorable.
func TestFactorStudyLowVolatilityWins(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 900)
	var all []*gradeSeries
	for k := range 12 {
		se, err := newGradeSeries(fmt.Sprintf("S%02d", k), noisyCandles(dates, 0.002-0.0003*float64(k), 0.005+0.003*float64(k), uint64(k)), nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, se)
	}
	st := runFactorStudy(all)
	if st.Symbols != 12 || st.Rebalances < 20 || len(st.Candidates) != len(studyCandidates) {
		t.Fatalf("study %+v", st)
	}
	for _, c := range st.Candidates {
		if c.ID != "vol60" {
			continue
		}
		if c.Favorable != "lower" {
			t.Fatalf("vol60 favorable %s", c.Favorable)
		}
		for p, per := range c.Periods {
			for h := range backtestHorizons {
				for name, s := range map[string]StudyStat{"alone IC": per.AloneIC[h], "alone spread": per.AloneSpread[h],
					"pair IC": per.PairIC[h], "pair spread": per.PairSpread[h]} {
					if s.Mean == nil || *s.Mean <= 0 {
						t.Fatalf("period %d horizon %d: %s %+v", p, h, name, s)
					}
				}
			}
			if per.CorrMomentum.Mean == nil || *per.CorrMomentum.Mean <= 0 {
				t.Fatalf("period %d: correlation with momentum %+v", p, per.CorrMomentum)
			}
		}
		return
	}
	t.Fatal("no vol60 candidate")
}
