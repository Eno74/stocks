package stocks

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
)

// Factor study: daily-bar candidates for a second price factor next to momentum, computed from daily
// bars only and each as of its day (bars up to and including it). On the backtest's rebalance dates
// (every backtestStep trading days, bought at the next close, held backtestHorizons) every candidate
// is measured alone, as its percentile among the symbols that date, and paired, graded next to
// momentum through walkGrades (the production scoring and hysteresis), over the whole span and each
// half; the gains compare the pair with momentum alone, the backtest's grade. `backtest -study`
// prints it. The ideas, not code, come from Qlib's Alpha158 (rolling volatility, drawdown, volume
// trend, price-volume correlation, short-term return) and low-volatility screens. The chart factor
// (#53, dropped from the grades in model 3) stays here as a candidate with its two components.

// studySlot holds the paired candidate: the flow slot, which backtest series never fill.
const studySlot = factorFlow

// chartMinBars, chartAverage: the former chart factor needs 120 bars and uses the 60-day average.
const (
	chartMinBars = 120
	chartAverage = 60
)

// studyCandidate is one candidate: value is its input on day i of se, sign +1 when higher values are
// favorable and -1 when lower ones are.
type studyCandidate struct {
	id    string
	sign  float64
	value func(se *gradeSeries, i int) (float64, bool)
}

// studyCandidates: momentum (in both slots, so momentum alone) is the reference the gains compare with.
var studyCandidates = []studyCandidate{
	{"momentum", 1, func(se *gradeSeries, i int) (float64, bool) {
		v := se.raw[factorMomentum][i]
		return v, !math.IsNaN(v)
	}},
	{"chart", 1, func(se *gradeSeries, i int) (float64, bool) {
		ma, high, ok := se.chartGaps(i)
		return (ma + high) / 2, ok
	}},
	{"ma60Gap", 1, func(se *gradeSeries, i int) (float64, bool) {
		ma, _, ok := se.chartGaps(i)
		return ma, ok
	}},
	{"high52Gap", 1, func(se *gradeSeries, i int) (float64, bool) {
		_, high, ok := se.chartGaps(i)
		return high, ok
	}},
	{"vol60", -1, func(se *gradeSeries, i int) (float64, bool) { return se.volatility(i, 60) }},
	{"vol120", -1, func(se *gradeSeries, i int) (float64, bool) { return se.volatility(i, 120) }},
	{"downVol60", -1, func(se *gradeSeries, i int) (float64, bool) { return se.downsideVolatility(i, 60) }},
	{"drawdown120", -1, func(se *gradeSeries, i int) (float64, bool) { return se.drawdown(i, 120) }},
	{"volumeTrend", -1, func(se *gradeSeries, i int) (float64, bool) { return se.volumeTrend(i, 20, 120) }},
	{"pvCorr20", -1, func(se *gradeSeries, i int) (float64, bool) { return se.priceVolumeCorr(i, 20) }},
	{"return1m", -1, func(se *gradeSeries, i int) (float64, bool) { return se.periodReturn(i, 21) }},
}

// logReturn is the log return into day j; ok is false on the first day or a non-positive close.
func (se *gradeSeries) logReturn(j int) (float64, bool) {
	if j < 1 || se.close[j] <= 0 || se.close[j-1] <= 0 {
		return 0, false
	}
	return math.Log(se.close[j] / se.close[j-1]), true
}

// chartGaps are the distances of day i's close from the 60-day average and from the high of the last
// 52 weeks (fewer bars early on), the inputs of the former chart factor; ok needs chartMinBars bars.
func (se *gradeSeries) chartGaps(i int) (ma, high float64, ok bool) {
	if i+1 < chartMinBars || se.close[i] <= 0 {
		return 0, 0, false
	}
	sum := 0.0
	for _, c := range se.close[i+1-chartAverage : i+1] {
		sum += c
	}
	top := 0.0
	for _, h := range se.high[max(0, i+1-momentumLookback) : i+1] {
		top = math.Max(top, h)
	}
	if sum <= 0 || top <= 0 {
		return 0, 0, false
	}
	return se.close[i]/(sum/chartAverage) - 1, se.close[i]/top - 1, true
}

// volatility is the standard deviation of the n daily log returns up to day i.
func (se *gradeSeries) volatility(i, n int) (float64, bool) {
	if i < n {
		return 0, false
	}
	sum, sq := 0.0, 0.0
	for j := i + 1 - n; j <= i; j++ {
		r, ok := se.logReturn(j)
		if !ok {
			return 0, false
		}
		sum += r
		sq += r * r
	}
	mean := sum / float64(n)
	return math.Sqrt(math.Max(0, sq/float64(n)-mean*mean)), true
}

// downsideVolatility is the root mean square of the falls among the n daily log returns up to day i.
func (se *gradeSeries) downsideVolatility(i, n int) (float64, bool) {
	if i < n {
		return 0, false
	}
	sq := 0.0
	for j := i + 1 - n; j <= i; j++ {
		r, ok := se.logReturn(j)
		if !ok {
			return 0, false
		}
		r = math.Min(r, 0)
		sq += r * r
	}
	return math.Sqrt(sq / float64(n)), true
}

// drawdown is the largest fall from a running peak of the n closes up to day i, as a positive fraction.
func (se *gradeSeries) drawdown(i, n int) (float64, bool) {
	if i+1 < n {
		return 0, false
	}
	peak, dd := 0.0, 0.0
	for _, c := range se.close[i+1-n : i+1] {
		if c <= 0 {
			return 0, false
		}
		peak = math.Max(peak, c)
		dd = math.Max(dd, 1-c/peak)
	}
	return dd, true
}

// volumeTrend is the mean volume of the short days up to day i over that of the long days.
func (se *gradeSeries) volumeTrend(i, short, long int) (float64, bool) {
	if i+1 < long {
		return 0, false
	}
	s, l := 0.0, 0.0
	for j := i + 1 - long; j <= i; j++ {
		l += se.volume[j]
		if j > i-short {
			s += se.volume[j]
		}
	}
	if l <= 0 {
		return 0, false
	}
	return s / float64(short) / (l / float64(long)), true
}

// priceVolumeCorr is the correlation of the daily log returns and log volume changes over the n days
// up to day i.
func (se *gradeSeries) priceVolumeCorr(i, n int) (float64, bool) {
	if i < n {
		return 0, false
	}
	var sx, sy, sxx, syy, sxy float64
	for j := i + 1 - n; j <= i; j++ {
		x, ok := se.logReturn(j)
		if !ok {
			return 0, false
		}
		y := math.Log((se.volume[j] + 1) / (se.volume[j-1] + 1))
		sx, sy, sxx, syy, sxy = sx+x, sy+y, sxx+x*x, syy+y*y, sxy+x*y
	}
	k := float64(n)
	vx, vy := sxx-sx*sx/k, syy-sy*sy/k
	if vx <= 0 || vy <= 0 {
		return 0, false
	}
	return (sxy - sx*sy/k) / math.Sqrt(vx*vy), true
}

// periodReturn is the return of the n days up to day i.
func (se *gradeSeries) periodReturn(i, n int) (float64, bool) {
	if i < n || se.close[i-n] <= 0 {
		return 0, false
	}
	return se.close[i]/se.close[i-n] - 1, true
}

// ranks are the 1-based ranks of xs, ties sharing their mean rank.
func ranks(xs []float64) []float64 {
	idx := make([]int, len(xs))
	for k := range idx {
		idx[k] = k
	}
	slices.SortFunc(idx, func(a, b int) int { return cmp.Compare(xs[a], xs[b]) })
	out := make([]float64, len(xs))
	for a := 0; a < len(idx); {
		b := a
		for b+1 < len(idx) && xs[idx[b+1]] == xs[idx[a]] {
			b++
		}
		r := float64(a+b)/2 + 1
		for _, k := range idx[a : b+1] {
			out[k] = r
		}
		a = b + 1
	}
	return out
}

// pearson is the correlation of xs and ys; NaN when either is constant.
func pearson(xs, ys []float64) float64 {
	n := float64(len(xs))
	var sx, sy, sxx, syy, sxy float64
	for k, x := range xs {
		y := ys[k]
		sx, sy, sxx, syy, sxy = sx+x, sy+y, sxx+x*x, syy+y*y, sxy+x*y
	}
	vx, vy := sxx-sx*sx/n, syy-sy*sy/n
	if vx <= 0 || vy <= 0 {
		return math.NaN()
	}
	return (sxy - sx*sy/n) / math.Sqrt(vx*vy)
}

// spearman is the rank correlation of xs and ys; NaN under gradeMinPeers pairs.
func spearman(xs, ys []float64) float64 {
	if len(xs) < gradeMinPeers {
		return math.NaN()
	}
	return pearson(ranks(xs), ranks(ys))
}

// StudyStat is the mean of one per-date measure over a span of rebalance dates and its t-statistic,
// Newey-West corrected for the overlap of holding periods longer than backtestStep. N counts dates.
type StudyStat struct {
	Mean *float64 `json:"mean"`
	T    *float64 `json:"t"`
	N    int      `json:"n"`
}

// newStudyStat summarizes xs (NaN: no value that date) with lag autocovariances.
func newStudyStat(xs []float64, lag int) StudyStat {
	var vals []float64
	for _, x := range xs {
		if !math.IsNaN(x) {
			vals = append(vals, x)
		}
	}
	st := StudyStat{N: len(vals)}
	if len(vals) == 0 {
		return st
	}
	n := float64(len(vals))
	mean := 0.0
	for _, v := range vals {
		mean += v
	}
	mean /= n
	st.Mean = new(mean)
	if len(vals) <= lag+1 {
		return st
	}
	cov := func(l int) float64 {
		s := 0.0
		for k := l; k < len(vals); k++ {
			s += (vals[k] - mean) * (vals[k-l] - mean)
		}
		return s / n
	}
	v := cov(0)
	for l := 1; l <= lag; l++ {
		v += 2 * (1 - float64(l)/float64(lag+1)) * cov(l)
	}
	if v > 0 {
		st.T = new(mean / math.Sqrt(v/n))
	}
	return st
}

// StudyPeriod is one candidate over a span of rebalance dates. CorrMomentum is the mean cross-sectional
// rank correlation with momentum. Per horizon, IC is the rank correlation with the forward return and
// Spread the mean forward return of the top fifth minus the bottom fifth: alone by the candidate's
// percentile that date, paired by the grade of momentum with the candidate (+2 against -2).
// The gains are the per-date differences of the paired IC and spread from those of momentum alone.
type StudyPeriod struct {
	From           string       `json:"from"`
	To             string       `json:"to"`
	CorrMomentum   StudyStat    `json:"corrMomentum"`
	AloneIC        [3]StudyStat `json:"aloneIC"`
	AloneSpread    [3]StudyStat `json:"aloneSpread"`
	PairIC         [3]StudyStat `json:"pairIC"`
	PairSpread     [3]StudyStat `json:"pairSpread"`
	PairICGain     [3]StudyStat `json:"pairICGain"`
	PairSpreadGain [3]StudyStat `json:"pairSpreadGain"`
}

// StudyCandidate is one candidate over the whole span (Periods[0]) and its first and second half.
type StudyCandidate struct {
	ID        string         `json:"id"`
	Favorable string         `json:"favorable"`
	Periods   [3]StudyPeriod `json:"periods"`
}

// FactorStudy is the answer of `backtest -study -json`.
type FactorStudy struct {
	Symbols    int              `json:"symbols"`
	Rebalances int              `json:"rebalances"`
	Horizons   [3]int           `json:"horizons"`
	Candidates []StudyCandidate `json:"candidates"`
}

// studySamples are one candidate's per-date measures (NaN: none that date).
type studySamples struct {
	corr                             []float64
	aloneIC, aloneSp, pairIC, pairSp [3][]float64
}

// withCandidate copies all with studySlot holding c, signed so that higher is favorable; a grade
// then averages momentum and c and needs both.
func withCandidate(all []*gradeSeries, c studyCandidate) []*gradeSeries {
	out := make([]*gradeSeries, len(all))
	for k, se := range all {
		cp := *se
		cp.raw[studySlot] = make([]float64, len(se.days))
		for i := range se.days {
			cp.raw[studySlot][i] = math.NaN()
			if v, ok := c.value(se, i); ok {
				cp.raw[studySlot][i] = c.sign * v
			}
		}
		cp.own, cp.ownDone, cp.minFactors = make([]float64, len(se.days)), make([]bool, len(se.days)), 2
		cp.graded = [gradeFactorCount]bool{factorMomentum: true, studySlot: true}
		out[k] = &cp
	}
	return out
}

// runFactorStudy measures every studyCandidate on all, which must carry candles only, ranked as peers.
func runFactorStudy(all []*gradeSeries) FactorStudy {
	out := FactorStudy{Horizons: backtestHorizons}
	type walk struct {
		series []*gradeSeries
		grades [][]int8
	}
	walks := make([]walk, len(studyCandidates))
	var days []int
	first := -1
	for c, cand := range studyCandidates {
		series := withCandidate(all, cand)
		grades, _, _, d, f := walkGrades(series, false)
		walks[c] = walk{series, grades}
		// Every pairing needs momentum, so every walk starts on the same day; the dates are shared.
		if c == 0 {
			days, first = d, f
		}
	}
	samples := make([]studySamples, len(studyCandidates))
	var dates []int
	graded := make([]bool, len(all))
	for t := first; first >= 0 && t < len(days); t += backtestStep {
		d := days[t]
		type obs struct {
			k, i int
			ret  [3]float64
			ok   [3]bool
		}
		var list []obs
		for k, se := range all {
			i := se.indexAt(d)
			if i < 0 || d-se.days[i] > backtestMaxGap {
				continue
			}
			o := obs{k: k, i: i}
			entry := i + 1
			for h, n := range backtestHorizons {
				if exit := entry + n; exit < len(se.close) && se.close[entry] > 0 {
					o.ret[h], o.ok[h] = se.close[exit]/se.close[entry]-1, true
				}
			}
			if o.ok[0] {
				list = append(list, o)
			}
		}
		if len(list) < gradeMinPeers {
			continue
		}
		dates = append(dates, d)
		for c := range studyCandidates {
			w, sm := walks[c], &samples[c]
			var xs, mom []float64
			var xsAll []float64
			for _, o := range list {
				if x := w.series[o.k].raw[studySlot][o.i]; !math.IsNaN(x) {
					xsAll = append(xsAll, x)
					if m := all[o.k].raw[factorMomentum][o.i]; !math.IsNaN(m) {
						xs, mom = append(xs, x), append(mom, m)
					}
				}
			}
			sm.corr = append(sm.corr, spearman(xs, mom))
			for h := range backtestHorizons {
				var ax, ar, gx, gr []float64
				var top, bottom, gTop, gBottom []float64
				for _, o := range list {
					if !o.ok[h] {
						continue
					}
					if x := w.series[o.k].raw[studySlot][o.i]; !math.IsNaN(x) {
						ax, ar = append(ax, x), append(ar, o.ret[h])
						switch p := percentileOf(x, xsAll); {
						case p >= gradeBounds[len(gradeBounds)-1]:
							top = append(top, o.ret[h])
						case p < gradeBounds[0]:
							bottom = append(bottom, o.ret[h])
						}
					}
					if g := w.grades[o.k][o.i]; g != noGrade {
						graded[o.k] = true
						gx, gr = append(gx, float64(g)), append(gr, o.ret[h])
						switch {
						case g == gradeTop:
							gTop = append(gTop, o.ret[h])
						case g == -gradeTop:
							gBottom = append(gBottom, o.ret[h])
						}
					}
				}
				sm.aloneIC[h] = append(sm.aloneIC[h], spearman(ax, ar))
				sm.aloneSp[h] = append(sm.aloneSp[h], meanOf(top)-meanOf(bottom))
				sm.pairIC[h] = append(sm.pairIC[h], spearman(gx, gr))
				sm.pairSp[h] = append(sm.pairSp[h], meanOf(gTop)-meanOf(gBottom))
			}
		}
	}
	for _, g := range graded {
		if g {
			out.Symbols++
		}
	}
	out.Rebalances = len(dates)
	half := (len(dates) + 1) / 2
	spans := [3][2]int{{0, len(dates)}, {0, half}, {half, len(dates)}}
	base := samples[slices.IndexFunc(studyCandidates, func(c studyCandidate) bool { return c.id == "momentum" })]
	gain := func(xs, ref []float64) []float64 {
		d := make([]float64, len(xs))
		for t := range xs {
			d[t] = xs[t] - ref[t]
		}
		return d
	}
	for c, cand := range studyCandidates {
		sc := StudyCandidate{ID: cand.id, Favorable: map[bool]string{true: "higher", false: "lower"}[cand.sign > 0]}
		sm := samples[c]
		for p, span := range spans {
			a, b := span[0], span[1]
			if a >= b {
				continue
			}
			per := StudyPeriod{From: dayDate(dates[a]), To: dayDate(dates[b-1]), CorrMomentum: newStudyStat(sm.corr[a:b], 0)}
			for h, n := range backtestHorizons {
				lag := overlapLag(n)
				per.AloneIC[h] = newStudyStat(sm.aloneIC[h][a:b], lag)
				per.AloneSpread[h] = newStudyStat(sm.aloneSp[h][a:b], lag)
				per.PairIC[h] = newStudyStat(sm.pairIC[h][a:b], lag)
				per.PairSpread[h] = newStudyStat(sm.pairSp[h][a:b], lag)
				per.PairICGain[h] = newStudyStat(gain(sm.pairIC[h], base.pairIC[h])[a:b], lag)
				per.PairSpreadGain[h] = newStudyStat(gain(sm.pairSp[h], base.pairSp[h])[a:b], lag)
			}
			sc.Periods[p] = per
		}
		out.Candidates = append(out.Candidates, sc)
	}
	return out
}

// meanOf is the mean of xs, NaN when empty.
func meanOf(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func printFactorStudy(out io.Writer, market string, st FactorStudy) {
	cell := func(s StudyStat, scale float64) string {
		if s.Mean == nil {
			return fmt.Sprintf("%15s", "-")
		}
		t := "    -"
		if s.T != nil {
			t = fmt.Sprintf("%+5.1f", *s.T)
		}
		return fmt.Sprintf("%+8.3f(%s)", *s.Mean*scale, t)
	}
	type column struct {
		name  string
		scale float64
		pick  func(StudyPeriod) [3]StudyStat
	}
	tables := []struct {
		title string
		cols  []column
	}{
		{"alone", []column{
			{"IC", 1, func(p StudyPeriod) [3]StudyStat { return p.AloneIC }},
			{"spread", 100, func(p StudyPeriod) [3]StudyStat { return p.AloneSpread }},
		}},
		{"next to momentum", []column{
			{"IC", 1, func(p StudyPeriod) [3]StudyStat { return p.PairIC }},
			{"spread", 100, func(p StudyPeriod) [3]StudyStat { return p.PairSpread }},
			{"IC gain", 1, func(p StudyPeriod) [3]StudyStat { return p.PairICGain }},
			{"spread gain", 100, func(p StudyPeriod) [3]StudyStat { return p.PairSpreadGain }},
		}},
	}
	fmt.Fprintf(out, "factor study: market %s, %d symbols, %d rebalances every %d trading days, held %v trading days\n",
		market, st.Symbols, st.Rebalances, backtestStep, st.Horizons)
	fmt.Fprintln(out, "IC: rank correlation with the forward return; spread: top fifth minus bottom fifth (grade +2")
	fmt.Fprintln(out, "against -2 next to momentum), in percent points; gain: over momentum alone, date by date;")
	fmt.Fprintln(out, "(t) Newey-West over rebalance dates; corr: rank correlation with momentum")
	if len(st.Candidates) == 0 {
		return
	}
	for p, name := range []string{"whole", "first half", "second half"} {
		span := st.Candidates[0].Periods[p]
		for k, tb := range tables {
			fmt.Fprintf(out, "\n%s %s..%s, %s\n%-12s", name, span.From, span.To, tb.title, "candidate")
			if k == 0 {
				fmt.Fprintf(out, " %6s", "corr")
			}
			for _, col := range tb.cols {
				for h := range st.Horizons {
					fmt.Fprintf(out, " %15s", fmt.Sprintf("%s %dM", col.name, h+1))
				}
			}
			fmt.Fprintln(out)
			for _, c := range st.Candidates {
				per := c.Periods[p]
				fmt.Fprintf(out, "%-12s", c.ID)
				if k == 0 {
					corr := "     -"
					if per.CorrMomentum.Mean != nil {
						corr = fmt.Sprintf("%+6.2f", *per.CorrMomentum.Mean)
					}
					fmt.Fprintf(out, " %s", corr)
				}
				for _, col := range tb.cols {
					for _, s := range col.pick(per) {
						fmt.Fprintf(out, " %s", cell(s, col.scale))
					}
				}
				fmt.Fprintln(out)
			}
		}
	}
}
