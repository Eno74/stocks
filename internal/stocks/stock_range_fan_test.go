package stocks

import (
	"math"
	"testing"
	"time"
)

// TestEarningsAheadAsOf: a window's earnings flag uses only earnings dates up to its origin, so
// adding the later (actual) dates changes nothing, and a reporter every 13 weeks is flagged about a
// third of the time, in the windows that hold last year's date plus 52 weeks.
func TestEarningsAheadAsOf(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 900)
	se := randomBars("S", dates, func(int) float64 { return 0.01 }, 1)
	var reports []string
	for i := 30; i < len(dates); i += 65 {
		reports = append(reports, dates[i])
	}
	full := earningsAhead(se, reports)
	flagged := 0
	for i := 300; i+rangeHorizon < len(dates); i++ {
		var past []string
		for _, d := range reports {
			if d <= dates[i] {
				past = append(past, d)
			}
		}
		if got := earningsAhead(se, past)[i]; got != full[i] {
			t.Fatalf("day %d (%s): flag %v with later dates, %v without", i, dates[i], full[i], got)
		}
		if full[i] {
			flagged++
		}
	}
	if share := float64(flagged) / float64(len(dates)-rangeHorizon-300); share < 0.25 || share > 0.42 {
		t.Fatalf("flagged share %.2f, want about 1/3", share)
	}
}

// TestFanShiftInverse: the shift form's probabilities invert its quantiles, so a band's ends have
// the chances the card shows for them.
func TestFanShiftInverse(t *testing.T) {
	var zs []float64
	for i := range 4000 {
		u := (float64(i) + 0.5) / 4000
		zs = append(zs, 0.1+math.Sqrt2*math.Erfinv(2*u-1)*(1+0.3*math.Abs(2*u-1)))
	}
	tab := fitTable("mix60", "all", zs)
	for _, p := range []float64{0.02, 0.05, 0.1, 0.25, 0.4, 0.5, 0.6, 0.75, 0.9, 0.95, 0.98} {
		if got := tab.shiftCDF(tab.shiftQuantile(p)); math.Abs(got-p) > 1e-9 {
			t.Errorf("shiftCDF(shiftQuantile(%.2f)) = %.6f", p, got)
		}
	}
	if got := tab.shiftCDF(tab.Median); got != 0.5 {
		t.Errorf("shiftCDF(median) = %v", got)
	}
	if got := tab.shiftCDF(tab.Median - 100); math.Abs(got-0.01) > 1e-12 {
		t.Errorf("shiftCDF far below = %v, want the 1%% clamp", got)
	}
}
