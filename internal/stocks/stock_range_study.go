package stocks

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"sync"
)

// Range study (`backtest -range`): a walk-forward check of the stock tab's one-month expected range.
// On every trading day of every stored symbol, each candidate forecasts the spread of the log return
// over the next rangeHorizon trading days from bars up to and including that day, and a band map
// turns the forecast into a band at each of rangeLevels. A band is scored on the realized return by
// coverage (its hit rate), width (in percent of the price) and the interval (Winkler) score, which is
// the width plus 2/alpha times any miss; the interval score is the sum of the two quantiles' pinball
// losses times 2/alpha, so lower is better and it rewards a narrow band only when it still covers.
//
// The ideas, not code, come from open-source volatility work: close-to-close windows, RiskMetrics
// EWMA and GARCH/GJR-GARCH (bashtage/arch), range-based estimators (Parkinson, Garman-Klass,
// Yang-Zhang; jasonstrimpel/volatility-trading), HAR-RV (Corsi) and split / rolling conformal
// calibration (scikit-learn-contrib/MAPIE, Gibbs and Candès' adaptive conformal inference). The mix
// blends (a short window's variance averaged with the one-year one) are the parameter-free form of
// the mean reversion GARCH and HAR fit; the stock tab uses mix60 with the scaled map.
//
// Every origin of a market is split at the median origin date. Parameters that are fitted (the GARCH
// grid pick, the HAR coefficients, the scaled and skewed band constants) use first-half origins only,
// so the second half is out of sample for every method; the first half is in sample for those.

const (
	rangeHorizon = 21
	// rangeLong is the longest estimator window (GARCH's variance target, HAR's anchor, cc250).
	rangeLong = 250
	// rangeScores is how many realized standardized returns of its own past the ownpast map reads.
	rangeScores = 250
	// rangeMinScores: ownpast needs this many finite scores in its window.
	rangeMinScores = 200
	// rangeBurnIn: recursive estimators (EWMA, GARCH) are not used before this many returns.
	rangeBurnIn = 60
	// rangeWorkers is how many series are scored at once.
	rangeWorkers = 16
	// rangeWarmup is the first origin: every estimator and ownpast's score window exist from here.
	rangeWarmup = rangeLong + rangeBurnIn + rangeHorizon + rangeScores
)

// rangeLevels are the nominal coverages: one sigma (the stock tab's band), 80% and 90%.
var rangeLevels = [3]float64{0.6827, 0.8, 0.9}

// rangeMaps turn a forecast sigma into a band: gauss is ±z sigma; scaled is ±k sigma with k the
// first-half quantile of |return / sigma|; skewed puts the two ends at the first-half lower and upper
// quantiles of return / sigma; ownpast does the same with the symbol's own last rangeScores realized
// ratios (a rolling conformal band, computable from one symbol's candles).
var rangeMaps = [4]string{"gauss", "scaled", "skewed", "ownpast"}

// rangeRegimes label the terciles of the market's median cc60 sigma by date.
var rangeRegimes = [3]string{"calm", "normal", "stressed"}

type rangeSeries struct {
	symbol                 string
	dates                  []string
	open, high, low, close []float64
}

// rangeTerms are a series' daily log terms; index j is day j, and ret and overnight start at 1.
type rangeTerms struct {
	ret, overnight, intraday, hl, rs []float64
}

func (se *rangeSeries) terms() rangeTerms {
	n := len(se.close)
	t := rangeTerms{ret: make([]float64, n), overnight: make([]float64, n), intraday: make([]float64, n), hl: make([]float64, n), rs: make([]float64, n)}
	for j := range n {
		o, h, l, c := se.open[j], se.high[j], se.low[j], se.close[j]
		if j > 0 {
			t.ret[j] = math.Log(c / se.close[j-1])
			t.overnight[j] = math.Log(o / se.close[j-1])
		}
		t.intraday[j] = math.Log(c / o)
		t.hl[j] = math.Log(h / l)
		t.rs[j] = math.Log(h/c)*math.Log(h/o) + math.Log(l/c)*math.Log(l/o)
	}
	return t
}

// rangeEstimator forecasts, for every day i of a series, the variance of the log return over the next
// rangeHorizon days from days up to i only; NaN where it has too few bars.
type rangeEstimator struct {
	id       string
	params   string
	forecast func(t *rangeTerms) []float64
}

func nanSlice(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

// windowVariance is the sample variance (mean removed) of xs[i-n+1..i].
func windowVariance(xs []float64, i, n int) float64 {
	sum, sq := 0.0, 0.0
	for _, x := range xs[i-n+1 : i+1] {
		sum += x
		sq += x * x
	}
	mean := sum / float64(n)
	return math.Max(0, (sq-float64(n)*mean*mean)/float64(n-1))
}

// windowMeanSquare is the mean of xs[i-n+1..i] squared.
func windowMeanSquare(xs []float64, i, n int) float64 {
	sq := 0.0
	for _, x := range xs[i-n+1 : i+1] {
		sq += x * x
	}
	return sq / float64(n)
}

// closeToClose is the stock tab's estimator: the sample variance of the last n daily log returns,
// times the horizon (sigma scaled by its square root).
func closeToClose(n int) rangeEstimator {
	return rangeEstimator{id: fmt.Sprintf("cc%d", n), forecast: func(t *rangeTerms) []float64 {
		out := nanSlice(len(t.ret))
		for i := n; i < len(out); i++ {
			out[i] = rangeHorizon * windowVariance(t.ret, i, n)
		}
		return out
	}}
}

// ewma is RiskMetrics: v = lambda v + (1 - lambda) r^2, flat over the horizon.
func ewma(lambda float64) rangeEstimator {
	return rangeEstimator{id: fmt.Sprintf("ewma%02.0f", lambda*100), forecast: func(t *rangeTerms) []float64 {
		out := nanSlice(len(t.ret))
		v := 0.0
		for j := 1; j < len(out); j++ {
			r := t.ret[j]
			if j == 1 {
				v = r * r
			} else {
				v = lambda*v + (1-lambda)*r*r
			}
			if j >= rangeBurnIn {
				out[j] = rangeHorizon * v
			}
		}
		return out
	}}
}

// parkinson is the high-low estimator over n days: mean(ln(H/L)^2) / (4 ln 2).
func parkinson(n int) rangeEstimator {
	return rangeEstimator{id: fmt.Sprintf("park%d", n), forecast: func(t *rangeTerms) []float64 {
		out := nanSlice(len(t.ret))
		for i := n - 1; i < len(out); i++ {
			out[i] = rangeHorizon * windowMeanSquare(t.hl, i, n) / (4 * math.Ln2)
		}
		return out
	}}
}

// garmanKlass is mean(0.5 ln(H/L)^2 - (2 ln 2 - 1) ln(C/O)^2) over n days; like Parkinson it sees no
// overnight gap.
func garmanKlass(n int) rangeEstimator {
	return rangeEstimator{id: fmt.Sprintf("gk%d", n), forecast: func(t *rangeTerms) []float64 {
		out := nanSlice(len(t.ret))
		for i := n - 1; i < len(out); i++ {
			out[i] = rangeHorizon * math.Max(0, 0.5*windowMeanSquare(t.hl, i, n)-(2*math.Ln2-1)*windowMeanSquare(t.intraday, i, n))
		}
		return out
	}}
}

// yangZhang adds the overnight variance and Rogers-Satchell's drift-free intraday term over n days.
func yangZhang(n int) rangeEstimator {
	k := 0.34 / (1.34 + float64(n+1)/float64(n-1))
	return rangeEstimator{id: fmt.Sprintf("yz%d", n), forecast: func(t *rangeTerms) []float64 {
		out := nanSlice(len(t.ret))
		for i := n; i < len(out); i++ {
			rs := 0.0
			for _, x := range t.rs[i-n+1 : i+1] {
				rs += x
			}
			out[i] = rangeHorizon * (windowVariance(t.overnight, i, n) + k*windowVariance(t.intraday, i, n) + (1-k)*rs/float64(n))
		}
		return out
	}}
}

// garch is GJR-GARCH(1,1) with a rolling variance target VL (mean square of the last rangeLong
// returns): h' = (1 - phi) VL + alpha r^2 + gamma r^2 [r < 0] + beta h, persistence phi = alpha +
// gamma/2 + beta, and the horizon variance is the sum of the mean-reverting daily forecasts.
func garch(alpha, gamma, phi float64) rangeEstimator {
	beta := phi - alpha - gamma/2
	return rangeEstimator{
		id:     "garch",
		params: fmt.Sprintf("alpha %.2f gamma %.2f phi %.3f", alpha, gamma, phi),
		forecast: func(t *rangeTerms) []float64 {
			out := nanSlice(len(t.ret))
			if len(out) <= rangeLong {
				return out
			}
			sq := 0.0
			for _, r := range t.ret[1 : rangeLong+1] {
				sq += r * r
			}
			vl := sq / rangeLong
			h := vl
			sum := (1 - math.Pow(phi, rangeHorizon)) / (1 - phi)
			for j := rangeLong; j < len(out); j++ {
				if j > rangeLong {
					old := t.ret[j-rangeLong]
					sq += t.ret[j]*t.ret[j] - old*old
					vl = math.Max(0, sq/rangeLong)
				}
				r := t.ret[j]
				next := (1-phi)*vl + alpha*r*r + beta*h
				if r < 0 {
					next += gamma * r * r
				}
				h = next
				if j >= rangeLong+rangeBurnIn {
					out[j] = rangeHorizon*vl + (h-vl)*sum
				}
			}
			return out
		},
	}
}

// garchGrid is the GJR-GARCH grid the first half picks from by QLIKE.
func garchGrid() []rangeEstimator {
	var out []rangeEstimator
	for _, alpha := range []float64{0.04, 0.07, 0.10} {
		for _, gamma := range []float64{0, 0.06} {
			for _, phi := range []float64{0.95, 0.97, 0.985} {
				out = append(out, garch(alpha, gamma, phi))
			}
		}
	}
	return out
}

// harFeatures are HAR-RV's regressors on day i, scale-free: the 5, 22 and 66-day mean squared
// returns over the rangeLong one, which is returned as the anchor.
func harFeatures(t *rangeTerms, i int) (x [4]float64, anchor float64, ok bool) {
	if i < rangeLong {
		return x, 0, false
	}
	anchor = windowMeanSquare(t.ret, i, rangeLong)
	if anchor <= 0 {
		return x, 0, false
	}
	x = [4]float64{1, windowMeanSquare(t.ret, i, 5) / anchor, windowMeanSquare(t.ret, i, 22) / anchor, windowMeanSquare(t.ret, i, 66) / anchor}
	return x, anchor, true
}

// har forecasts the horizon's realized variance as the anchor times b . harFeatures, floored at a
// twentieth of the anchor.
func har(b [4]float64) rangeEstimator {
	return rangeEstimator{
		id:     "har",
		params: fmt.Sprintf("%.2f %+.2f rv5 %+.2f rv22 %+.2f rv66", b[0], b[1], b[2], b[3]),
		forecast: func(t *rangeTerms) []float64 {
			out := nanSlice(len(t.ret))
			for i := rangeLong; i < len(out); i++ {
				if x, anchor, ok := harFeatures(t, i); ok {
					out[i] = rangeHorizon * anchor * math.Max(0.05, b[0]*x[0]+b[1]*x[1]+b[2]*x[2]+b[3]*x[3])
				}
			}
			return out
		},
	}
}

// blend shrinks the short window's variance halfway to the long one's, the mean reversion GARCH and
// HAR fit, without fitted parameters.
func blend(short, long int) rangeEstimator {
	s, l := closeToClose(short), closeToClose(long)
	return rangeEstimator{id: fmt.Sprintf("mix%d", short), params: fmt.Sprintf("(cc%d + cc%d) / 2", short, long), forecast: func(t *rangeTerms) []float64 {
		a, b := s.forecast(t), l.forecast(t)
		for i := range a {
			a[i] = (a[i] + b[i]) / 2
		}
		return a
	}}
}

// fixedEstimators are the candidates without fitted parameters; cc60 is the stock tab's.
func fixedEstimators() []rangeEstimator {
	return []rangeEstimator{
		closeToClose(20), closeToClose(60), closeToClose(120), closeToClose(250),
		blend(20, rangeLong), blend(60, rangeLong), blend(120, rangeLong),
		ewma(0.94), ewma(0.97),
		parkinson(60), garmanKlass(60), yangZhang(60),
	}
}

// quantile is the linearly interpolated q-quantile of sorted xs.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	pos := q * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	if lo >= len(sorted)-1 {
		return sorted[len(sorted)-1]
	}
	return sorted[lo] + (pos-float64(lo))*(sorted[lo+1]-sorted[lo])
}

// gaussZ is the two-sided normal quantile of level.
func gaussZ(level float64) float64 { return math.Sqrt2 * math.Erfinv(level) }

// RangeCell is one band over a set of origins: N origins, the hit rate, the mean width in percent of
// the price and the mean interval score in log percent.
type RangeCell struct {
	N        int     `json:"n"`
	Coverage float64 `json:"coverage"`
	Width    float64 `json:"width"`
	Score    float64 `json:"score"`
}

// RangeLevel is a method at one nominal level, per half and per regime (whole span). Gain is the
// mean per-date interval score minus the stock tab's at the same level, per half and per calendar year
// (negative: better), with a Newey-West t over dates for the overlapping horizons.
type RangeLevel struct {
	Level   float64      `json:"level"`
	Halves  [2]RangeCell `json:"halves"`
	Regimes [3]RangeCell `json:"regimes"`
	Gain    [2]StudyStat `json:"gain"`
	Years   []RangeYear  `json:"years"`
}

// RangeYear is the gain over one calendar year's origins.
type RangeYear struct {
	Year string    `json:"year"`
	Gain StudyStat `json:"gain"`
}

// RangeMethod is one estimator with one band map.
type RangeMethod struct {
	Estimator string        `json:"estimator"`
	Map       string        `json:"map"`
	Levels    [3]RangeLevel `json:"levels"`
}

// RangeEstimatorFit is an estimator's fitted parameters and its QLIKE (r^2 / v + ln v of the horizon
// return) per half; lower is better.
type RangeEstimatorFit struct {
	ID     string     `json:"id"`
	Params string     `json:"params,omitempty"`
	QLIKE  [2]float64 `json:"qlike"`
	// Scaled and Skewed are the first-half band constants per level: k, and the lower and upper ends.
	Scaled [3]float64    `json:"scaled"`
	Skewed [3][2]float64 `json:"skewed"`
}

// RangeStudy is the answer of `backtest -range -json` for one market.
type RangeStudy struct {
	Market     string              `json:"market"`
	Symbols    int                 `json:"symbols"`
	Origins    int                 `json:"origins"`
	From       string              `json:"from"`
	Split      string              `json:"split"`
	To         string              `json:"to"`
	Regimes    [2]float64          `json:"regimeBounds"`
	Estimators []RangeEstimatorFit `json:"estimators"`
	Methods    []RangeMethod       `json:"methods"`
}

type rangeAcc struct {
	n                  int
	hits, width, score float64
}

func (a *rangeAcc) add(b rangeAcc) {
	a.n += b.n
	a.hits += b.hits
	a.width += b.width
	a.score += b.score
}

func (a rangeAcc) cell() RangeCell {
	if a.n == 0 {
		return RangeCell{}
	}
	n := float64(a.n)
	return RangeCell{N: a.n, Coverage: a.hits / n, Width: a.width / n, Score: a.score / n}
}

// rangeOrigin is one evaluated day: series k, day i, its half and regime.
type rangeOrigin struct {
	k, i         int
	half, regime int
}

// runRangeStudy measures every candidate on all, one market's series.
func runRangeStudy(market string, all []*rangeSeries) RangeStudy {
	out := RangeStudy{Market: market}
	terms := make([]rangeTerms, len(all))
	fwd := make([][]float64, len(all)) // log return over the next rangeHorizon days
	for k, se := range all {
		terms[k] = se.terms()
		f := nanSlice(len(se.close))
		for i := 0; i+rangeHorizon < len(f); i++ {
			f[i] = math.Log(se.close[i+rangeHorizon] / se.close[i])
		}
		fwd[k] = f
	}
	var originDates []string
	for _, se := range all {
		for i := rangeWarmup; i+rangeHorizon < len(se.close); i++ {
			originDates = append(originDates, se.dates[i])
		}
	}
	if len(originDates) == 0 {
		return out
	}
	slices.Sort(originDates)
	out.From, out.To = originDates[0], originDates[len(originDates)-1]
	distinct := slices.Compact(slices.Clone(originDates))
	out.Split = distinct[len(distinct)/2]
	firstHalf := func(k, i int) bool { return all[k].dates[i] < out.Split }
	forEachOrigin := func(fn func(k, i int)) {
		for k, se := range all {
			for i := rangeWarmup; i+rangeHorizon < len(se.close); i++ {
				fn(k, i)
			}
		}
	}
	qlike := func(fc [][]float64, half int) float64 {
		sum, n := 0.0, 0
		forEachOrigin(func(k, i int) {
			v, y := fc[k][i], fwd[k][i]
			if (half == 0) != firstHalf(k, i) || !(v > 0) || math.IsNaN(y) {
				return
			}
			sum += y*y/v + math.Log(v)
			n++
		})
		return sum / float64(n)
	}
	forecastAll := func(e rangeEstimator) [][]float64 {
		fc := make([][]float64, len(all))
		for k := range all {
			fc[k] = e.forecast(&terms[k])
		}
		return fc
	}

	estimators := fixedEstimators()
	forecasts := make([][][]float64, 0, len(estimators)+2)
	for _, e := range estimators {
		forecasts = append(forecasts, forecastAll(e))
	}
	// GARCH: the grid point with the lowest first-half QLIKE.
	best, bestQ := -1, math.Inf(1)
	var bestFc [][]float64
	grid := garchGrid()
	for g, e := range grid {
		fc := forecastAll(e)
		if q := qlike(fc, 0); q < bestQ {
			best, bestQ, bestFc = g, q, fc
		}
	}
	estimators = append(estimators, grid[best])
	forecasts = append(forecasts, bestFc)
	// HAR: pooled least squares of the horizon's mean squared return over the anchor, first half.
	var xtx [4][4]float64
	var xty [4]float64
	forEachOrigin(func(k, i int) {
		if !firstHalf(k, i) {
			return
		}
		x, anchor, ok := harFeatures(&terms[k], i)
		if !ok {
			return
		}
		y := windowMeanSquare(terms[k].ret, i+rangeHorizon, rangeHorizon) / anchor
		for a := range 4 {
			xty[a] += x[a] * y
			for b := range 4 {
				xtx[a][b] += x[a] * x[b]
			}
		}
	})
	h := har(solve4(xtx, xty))
	estimators = append(estimators, h)
	forecasts = append(forecasts, forecastAll(h))

	// Standardized realized returns and which origins every method can score.
	ne := len(estimators)
	scores := make([][][]float64, ne)
	for e := range ne {
		scores[e] = make([][]float64, len(all))
		for k := range all {
			z := nanSlice(len(fwd[k]))
			for j, v := range forecasts[e][k] {
				if v > 0 && !math.IsNaN(fwd[k][j]) {
					z[j] = fwd[k][j] / math.Sqrt(v)
				}
			}
			scores[e][k] = z
		}
	}
	valid := func(k, i int) bool {
		if math.IsNaN(fwd[k][i]) {
			return false
		}
		for e := range ne {
			if !(forecasts[e][k][i] > 0) {
				return false
			}
			finite := 0
			for _, z := range scores[e][k][i-rangeHorizon-rangeScores+1 : i-rangeHorizon+1] {
				if !math.IsNaN(z) {
					finite++
				}
			}
			if finite < rangeMinScores {
				return false
			}
		}
		return true
	}
	// Regimes: terciles of the per-date median cc60 sigma over the dates.
	cc60 := slices.IndexFunc(estimators, func(e rangeEstimator) bool { return e.id == "cc60" })
	byDate := map[string][]float64{}
	var origins []rangeOrigin
	symbols := map[int]bool{}
	forEachOrigin(func(k, i int) {
		if !valid(k, i) {
			return
		}
		half := 1
		if firstHalf(k, i) {
			half = 0
		}
		origins = append(origins, rangeOrigin{k: k, i: i, half: half})
		symbols[k] = true
		d := all[k].dates[i]
		byDate[d] = append(byDate[d], math.Sqrt(forecasts[cc60][k][i]))
	})
	out.Symbols, out.Origins = len(symbols), len(origins)
	if len(origins) == 0 {
		return out
	}
	medians := map[string]float64{}
	var meds []float64
	for d, xs := range byDate {
		slices.Sort(xs)
		medians[d] = quantile(xs, 0.5)
		meds = append(meds, medians[d])
	}
	slices.Sort(meds)
	out.Regimes = [2]float64{quantile(meds, 1.0/3), quantile(meds, 2.0/3)}
	for o := range origins {
		m := medians[all[origins[o].k].dates[origins[o].i]]
		switch {
		case m >= out.Regimes[1]:
			origins[o].regime = 2
		case m >= out.Regimes[0]:
			origins[o].regime = 1
		}
	}

	// First-half band constants per estimator and level.
	fits := make([]RangeEstimatorFit, ne)
	for e, est := range estimators {
		var zs, abs []float64
		for _, o := range origins {
			if o.half == 0 {
				z := scores[e][o.k][o.i]
				zs, abs = append(zs, z), append(abs, math.Abs(z))
			}
		}
		slices.Sort(zs)
		slices.Sort(abs)
		fit := RangeEstimatorFit{ID: est.id, Params: est.params, QLIKE: [2]float64{qlike(forecasts[e], 0), qlike(forecasts[e], 1)}}
		for l, level := range rangeLevels {
			fit.Scaled[l] = quantile(abs, level)
			fit.Skewed[l] = [2]float64{quantile(zs, (1-level)/2), quantile(zs, (1+level)/2)}
		}
		fits[e] = fit
	}
	out.Estimators = fits

	// Score every origin. Series are independent: they run in waves of rangeWorkers and merge in
	// series order, so the sums do not depend on scheduling. Gain sums the per-origin interval score
	// minus the stock tab's (cc60, gauss) at the same level by date, for a paired test over dates.
	dateIndex := map[string]int{}
	var dateList []string
	for _, d := range distinct {
		if _, ok := byDate[d]; ok {
			dateIndex[d] = len(dateList)
			dateList = append(dateList, d)
		}
	}
	nm := ne * len(rangeMaps) * len(rangeLevels)
	type partial struct {
		acc   [][5]rangeAcc // per method and level: halves 0-1, regimes 2-4
		gain  [][]float64   // per method and level, per date
		count []int         // origins per date
	}
	slot := func(e, m, l int) int { return (e*len(rangeMaps)+m)*len(rangeLevels) + l }
	bySeries := make([][]rangeOrigin, len(all))
	for _, o := range origins {
		bySeries[o.k] = append(bySeries[o.k], o)
	}
	score := func(k int) partial {
		p := partial{acc: make([][5]rangeAcc, nm), gain: make([][]float64, nm), count: make([]int, len(dateList))}
		for s := range p.gain {
			p.gain[s] = make([]float64, len(dateList))
		}
		window := make([]float64, 0, rangeScores)
		is := make([]float64, nm)
		for _, o := range bySeries[k] {
			y := fwd[k][o.i]
			d := dateIndex[all[k].dates[o.i]]
			p.count[d]++
			for e := range ne {
				sigma := math.Sqrt(forecasts[e][k][o.i])
				window = window[:0]
				for _, z := range scores[e][k][o.i-rangeHorizon-rangeScores+1 : o.i-rangeHorizon+1] {
					if !math.IsNaN(z) {
						window = append(window, z)
					}
				}
				slices.Sort(window)
				for l, level := range rangeLevels {
					alpha := 1 - level
					z := gaussZ(level)
					bands := [len(rangeMaps)][2]float64{
						{-z, z},
						{-fits[e].Scaled[l], fits[e].Scaled[l]},
						fits[e].Skewed[l],
						{quantile(window, alpha/2), quantile(window, 1-alpha/2)},
					}
					for m, b := range bands {
						lo, hi := sigma*b[0], sigma*b[1]
						a := rangeAcc{n: 1, width: (math.Exp(hi) - math.Exp(lo)) * 100, score: (hi - lo) * 100}
						switch {
						case y < lo:
							a.score += 2 / alpha * (lo - y) * 100
						case y > hi:
							a.score += 2 / alpha * (y - hi) * 100
						default:
							a.hits = 1
						}
						s := slot(e, m, l)
						p.acc[s][o.half].add(a)
						p.acc[s][2+o.regime].add(a)
						is[s] = a.score
					}
				}
			}
			for e := range ne {
				for m := range rangeMaps {
					for l := range rangeLevels {
						s := slot(e, m, l)
						p.gain[s][d] += is[s] - is[slot(cc60, 0, l)]
					}
				}
			}
		}
		return p
	}
	total := partial{acc: make([][5]rangeAcc, nm), gain: make([][]float64, nm), count: make([]int, len(dateList))}
	for s := range total.gain {
		total.gain[s] = make([]float64, len(dateList))
	}
	for start := 0; start < len(all); start += rangeWorkers {
		wave := make([]partial, min(rangeWorkers, len(all)-start))
		var wg sync.WaitGroup
		for w := range wave {
			wg.Go(func() { wave[w] = score(start + w) })
		}
		wg.Wait()
		for _, p := range wave {
			for s := range nm {
				for c := range 5 {
					total.acc[s][c].add(p.acc[s][c])
				}
				for d, g := range p.gain[s] {
					total.gain[s][d] += g
				}
			}
			for d, c := range p.count {
				total.count[d] += c
			}
		}
	}
	splitAt, _ := slices.BinarySearch(dateList, out.Split)
	var years [][2]int // date index span of each calendar year
	for d, date := range dateList {
		if d == 0 || date[:4] != dateList[d-1][:4] {
			years = append(years, [2]int{d, d})
		}
		years[len(years)-1][1] = d + 1
	}
	for e, est := range estimators {
		for m, name := range rangeMaps {
			rm := RangeMethod{Estimator: est.id, Map: name}
			for l, level := range rangeLevels {
				s := slot(e, m, l)
				a := total.acc[s]
				perDate := make([]float64, len(dateList))
				for d, g := range total.gain[s] {
					perDate[d] = g / float64(total.count[d])
				}
				lv := RangeLevel{
					Level:   level,
					Halves:  [2]RangeCell{a[0].cell(), a[1].cell()},
					Regimes: [3]RangeCell{a[2].cell(), a[3].cell(), a[4].cell()},
					Gain:    [2]StudyStat{newStudyStat(perDate[:splitAt], rangeHorizon-1), newStudyStat(perDate[splitAt:], rangeHorizon-1)},
				}
				for _, y := range years {
					lv.Years = append(lv.Years, RangeYear{Year: dateList[y[0]][:4], Gain: newStudyStat(perDate[y[0]:y[1]], rangeHorizon-1)})
				}
				rm.Levels[l] = lv
			}
			out.Methods = append(out.Methods, rm)
		}
	}
	return out
}

// solve4 solves a x = b by Gaussian elimination with partial pivoting.
func solve4(a [4][4]float64, b [4]float64) [4]float64 {
	for c := range 4 {
		p := c
		for r := c + 1; r < 4; r++ {
			if math.Abs(a[r][c]) > math.Abs(a[p][c]) {
				p = r
			}
		}
		a[c], a[p] = a[p], a[c]
		b[c], b[p] = b[p], b[c]
		for r := c + 1; r < 4; r++ {
			f := a[r][c] / a[c][c]
			for j := c; j < 4; j++ {
				a[r][j] -= f * a[c][j]
			}
			b[r] -= f * b[c]
		}
	}
	var x [4]float64
	for r := 3; r >= 0; r-- {
		s := b[r]
		for j := r + 1; j < 4; j++ {
			s -= a[r][j] * x[j]
		}
		x[r] = s / a[r][r]
	}
	return x
}

// runRangeCommand is `backtest -range`: the range study of each market among symbols, KR then US.
func runRangeCommand(ctx context.Context, q queryer, symbols []string, asJSON bool, out io.Writer, indent func(any) error) error {
	var studies []RangeStudy
	for _, market := range []string{"KR", "US"} {
		var picked []string
		for _, sym := range symbols {
			if stockMarketOf(sym) == market {
				picked = append(picked, sym)
			}
		}
		if len(picked) == 0 {
			continue
		}
		series, err := loadRangeSeries(ctx, q, picked)
		if err != nil {
			return err
		}
		studies = append(studies, runRangeStudy(market, series))
	}
	if asJSON {
		return indent(studies)
	}
	for n, st := range studies {
		if n > 0 {
			fmt.Fprintln(out)
		}
		printRangeStudy(out, st)
	}
	return nil
}

// loadRangeSeries reads every stored candle of each symbol with its open, high, low and close.
func loadRangeSeries(ctx context.Context, q queryer, symbols []string) ([]*rangeSeries, error) {
	out := make([]*rangeSeries, 0, len(symbols))
	for _, sym := range symbols {
		rows, err := q.QueryContext(ctx, `SELECT date, open, high, low, close FROM stock_daily_candles
			WHERE kind = 'stock' AND symbol = ? AND open > 0 AND high > 0 AND low > 0 AND close > 0 ORDER BY date`, sym)
		if err != nil {
			return nil, err
		}
		se := &rangeSeries{symbol: sym}
		for rows.Next() {
			var d string
			var o, h, l, c float64
			if err := rows.Scan(&d, &o, &h, &l, &c); err != nil {
				rows.Close()
				return nil, err
			}
			se.dates = append(se.dates, d)
			se.open, se.high, se.low, se.close = append(se.open, o), append(se.high, h), append(se.low, l), append(se.close, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, nil
}

func printRangeStudy(out io.Writer, st RangeStudy) {
	fmt.Fprintf(out, "range study: market %s, %d symbols, %d origins (every trading day), %s..%s, split %s, horizon %d trading days\n",
		st.Market, st.Symbols, st.Origins, st.From, st.To, st.Split, rangeHorizon)
	fmt.Fprintln(out, "cover: hit rate; width: mean band width in % of price; IS: mean interval (Winkler) score in log %, lower is better;")
	fmt.Fprintf(out, "halves H1|H2 (fitted parameters use H1 only); regimes by median cc60 sigma (bounds %.3f, %.3f): calm|normal|stressed cover\n",
		st.Regimes[0], st.Regimes[1])
	fmt.Fprintf(out, "\n%-8s %-28s %13s %13s %13s\n", "estim.", "params", "QLIKE H1|H2", "scaled k", "skewed 80%")
	for _, e := range st.Estimators {
		fmt.Fprintf(out, "%-8s %-28s %6.3f|%6.3f %4.2f/%4.2f/%4.2f %+5.2f/%+5.2f\n", e.ID, e.Params, e.QLIKE[0], e.QLIKE[1],
			e.Scaled[0], e.Scaled[1], e.Scaled[2], e.Skewed[1][0], e.Skewed[1][1])
	}
	gain := func(s StudyStat) string {
		if s.Mean == nil || s.T == nil {
			return fmt.Sprintf("%13s", "-")
		}
		return fmt.Sprintf("%+6.2f(%+5.1f)", *s.Mean, *s.T)
	}
	for l, level := range rangeLevels {
		fmt.Fprintf(out, "\nlevel %.1f%%\n%-8s %-8s %13s %13s %13s %27s %17s\n", level*100, "estim.", "map",
			"cover H1|H2", "width H1|H2", "IS H1|H2", "IS gain (t) H1|H2", "cover by regime")
		for _, m := range st.Methods {
			c := m.Levels[l]
			mark := ""
			if m.Estimator == "cc60" && m.Map == "gauss" {
				mark = " <- stock tab"
			}
			fmt.Fprintf(out, "%-8s %-8s %5.1f | %5.1f %5.1f | %5.1f %5.2f | %5.2f %s %s %5.1f|%5.1f|%5.1f%s\n", m.Estimator, m.Map,
				c.Halves[0].Coverage*100, c.Halves[1].Coverage*100, c.Halves[0].Width, c.Halves[1].Width,
				c.Halves[0].Score, c.Halves[1].Score, gain(c.Gain[0]), gain(c.Gain[1]),
				c.Regimes[0].Coverage*100, c.Regimes[1].Coverage*100, c.Regimes[2].Coverage*100, mark)
		}
	}
	if len(st.Methods) == 0 {
		return
	}
	fmt.Fprintf(out, "\nIS gain by year at level %.1f%% (negative: better than the stock tab)\n%-8s %-8s", rangeLevels[0]*100, "estim.", "map")
	for _, y := range st.Methods[0].Levels[0].Years {
		fmt.Fprintf(out, " %6s", y.Year)
	}
	fmt.Fprintln(out)
	for _, m := range st.Methods {
		if m.Map == "ownpast" {
			continue
		}
		fmt.Fprintf(out, "%-8s %-8s", m.Estimator, m.Map)
		for _, y := range m.Levels[0].Years {
			if y.Gain.Mean == nil {
				fmt.Fprintf(out, " %6s", "-")
			} else {
				fmt.Fprintf(out, " %+6.2f", *y.Gain.Mean)
			}
		}
		fmt.Fprintln(out)
	}
}
