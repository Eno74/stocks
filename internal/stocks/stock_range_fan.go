package stocks

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
)

// Range fan study (`backtest -range -fan`): the band shape of the stock tab's one-month range. The
// spread forecast is the #64 pick (mix60: the 60 and 250-session variances averaged); the question is
// how to turn it into several bands and into probabilities of finishing past a price. Candidates:
//
//   - gauss: normal quantiles of the forecast sigma.
//   - scaled: symmetric quantiles of |return / sigma| (what #64 fitted at 68%).
//   - table: the first half's empirical quantiles of return / sigma on fanGrid, linearly interpolated,
//     asymmetric (skew and drift) and fat-tailed; the stock tab embeds these tables.
//   - earn: two tables, for windows with and without an expected earnings date, when -earnings gives
//     past earnings dates. An origin's expected dates are projectReports of the dates before it (the
//     estimate the stock tab shows), so no later date is used.
//
// Every fitted table uses first-half origins only. Scored per market and half: band coverage, width and
// interval score at fanLevels (also split by the earnings flag), the hit rate of each fanCheck quantile
// (y below q_p should happen p of the time), Brier scores of finishing past ±5% and ±10%, and the mean
// absolute move predicted against the realized one. Gains are per-date interval score differences
// against mix60 gauss with a Newey-West t.

// fanGrid are the probabilities of the embedded quantile tables.
var fanGrid = []float64{0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.45, 0.5,
	0.55, 0.6, 0.65, 0.7, 0.75, 0.8, 0.85, 0.9, 0.95, 0.975, 0.99}

// fanLevels are the band levels checked; the stock tab shows 50, 80 and 95.
var fanLevels = [5]float64{0.5, 0.6827, 0.8, 0.9, 0.95}

// fanChecks are the quantile probabilities whose hit rate is checked.
var fanChecks = [9]float64{0.025, 0.05, 0.1, 0.25, 0.5, 0.75, 0.9, 0.95, 0.975}

// fanEvents are the moves whose probability is scored: finishing at or above +5%, +10%, at or below
// -5%, -10% of the origin close.
var fanEvents = [4]float64{0.05, 0.10, -0.05, -0.10}

// fanMethods: estimator and band map.
var fanMethods = [8][2]string{{"cc60", "gauss"}, {"mix60", "gauss"}, {"mix60", "scaled"}, {"mix60", "table"},
	{"mix60", "earn"}, {"mix60", "shift"}, {"mix60", "shift-earn"}, {"cc60", "shift"}}

// FanCell is one band over a set of origins.
type FanCell struct {
	N        int     `json:"n"`
	Coverage float64 `json:"coverage"`
	Width    float64 `json:"width"`
	Score    float64 `json:"score"`
}

// FanLevel is one band level of a method: per half, and per half and earnings flag (false, true).
type FanLevel struct {
	Level    float64       `json:"level"`
	Halves   [2]FanCell    `json:"halves"`
	Earnings [2][2]FanCell `json:"earnings"`
	Gain     [2]StudyStat  `json:"gain"`
	Regimes  [2][3]float64 `json:"regimes"` // coverage per half and regime (calm, normal, stressed)
}

// FanEvent is one move's probability: mean predicted, realized frequency and Brier score per half.
type FanEvent struct {
	Move      float64    `json:"move"`
	Predicted [2]float64 `json:"predicted"`
	Realized  [2]float64 `json:"realized"`
	Brier     [2]float64 `json:"brier"`
}

// FanMethod is one estimator and band map.
type FanMethod struct {
	Estimator string      `json:"estimator"`
	Map       string      `json:"map"`
	Levels    [5]FanLevel `json:"levels"`
	// Checks is the hit rate of each fanChecks quantile per half.
	Checks [9][2]float64 `json:"checks"`
	Events [4]FanEvent   `json:"events"`
	// Move is the predicted and realized mean absolute log move per half, in percent.
	Move [2][2]float64 `json:"move"`
}

// FanTable is a fitted distribution of return / sigma: its quantiles on fanGrid and mean |z|, and the
// shift form, the median with the quantiles of |z - median| on fanAbsGrid (symmetric about the median).
type FanTable struct {
	Estimator string    `json:"estimator"`
	Kind      string    `json:"kind"` // all, quiet (no earnings in the window), earnings
	N         int       `json:"n"`
	Quantiles []float64 `json:"quantiles"`
	MeanAbs   float64   `json:"meanAbs"`
	Median    float64   `json:"median"`
	Abs       []float64 `json:"abs"`
}

// fanAbsGrid are the two-sided levels of the shift form's |z - median| quantiles.
var fanAbsGrid = []float64{0, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.45, 0.5, 0.55, 0.6, 0.65, 0.7,
	0.75, 0.8, 0.85, 0.9, 0.95, 0.98}

// gridAt interpolates ys on xs at x, clamped to the ends.
func gridAt(xs, ys []float64, x float64) float64 {
	last := len(xs) - 1
	if x <= xs[0] {
		return ys[0]
	}
	if x >= xs[last] {
		return ys[last]
	}
	j, _ := slices.BinarySearch(xs, x)
	if xs[j] == x {
		return ys[j]
	}
	return ys[j-1] + (x-xs[j-1])/(xs[j]-xs[j-1])*(ys[j]-ys[j-1])
}

// shiftQuantile is the shift form's quantile at p: the median plus or minus |z - median| at level |2p - 1|.
func (t FanTable) shiftQuantile(p float64) float64 {
	d := gridAt(fanAbsGrid, t.Abs, math.Abs(2*p-1))
	if p < 0.5 {
		return t.Median - d
	}
	return t.Median + d
}

// shiftCDF inverts shiftQuantile: the probability of finishing at or below z.
func (t FanTable) shiftCDF(z float64) float64 {
	level := gridAt(t.Abs, fanAbsGrid, math.Abs(z-t.Median))
	if z < t.Median {
		return (1 - level) / 2
	}
	return (1 + level) / 2
}

// RangeFan is the answer of `backtest -range -fan -json` for one market.
type RangeFan struct {
	Market   string      `json:"market"`
	Symbols  int         `json:"symbols"`
	Origins  int         `json:"origins"`
	Earnings int         `json:"earningsSymbols"` // symbols with past earnings dates
	Flagged  [2]float64  `json:"flagged"`         // share of origins with an expected earnings date, per half
	From     string      `json:"from"`
	Split    string      `json:"split"`
	To       string      `json:"to"`
	Tables   []FanTable  `json:"tables"`
	Methods  []FanMethod `json:"methods"`
}

// interpTable is the quantile at p of a table on fanGrid, clamped to its ends.
func interpTable(table []float64, p float64) float64 {
	if p <= fanGrid[0] {
		return table[0]
	}
	last := len(fanGrid) - 1
	if p >= fanGrid[last] {
		return table[last]
	}
	j, _ := slices.BinarySearch(fanGrid, p)
	if fanGrid[j] == p {
		return table[j]
	}
	a, b := fanGrid[j-1], fanGrid[j]
	return table[j-1] + (p-a)/(b-a)*(table[j]-table[j-1])
}

// tableCDF inverts interpTable: the probability of finishing at or below z, clamped to the grid ends.
func tableCDF(table []float64, z float64) float64 {
	last := len(table) - 1
	if z <= table[0] {
		return fanGrid[0]
	}
	if z >= table[last] {
		return fanGrid[last]
	}
	j := 1
	for j < last && table[j] < z {
		j++
	}
	if table[j] == table[j-1] {
		return fanGrid[j]
	}
	return fanGrid[j-1] + (z-table[j-1])/(table[j]-table[j-1])*(fanGrid[j]-fanGrid[j-1])
}

func fitTable(est, kind string, zs []float64) FanTable {
	sorted := slices.Clone(zs)
	slices.Sort(sorted)
	t := FanTable{Estimator: est, Kind: kind, N: len(sorted), Quantiles: make([]float64, len(fanGrid))}
	for g, p := range fanGrid {
		t.Quantiles[g] = quantile(sorted, p)
	}
	for _, z := range sorted {
		t.MeanAbs += math.Abs(z)
	}
	if len(sorted) > 0 {
		t.MeanAbs /= float64(len(sorted))
		t.Median = quantile(sorted, 0.5)
		dev := make([]float64, len(sorted))
		for i, z := range sorted {
			dev[i] = math.Abs(z - t.Median)
		}
		slices.Sort(dev)
		t.Abs = make([]float64, len(fanAbsGrid))
		for g, level := range fanAbsGrid {
			t.Abs[g] = quantile(dev, level)
		}
	}
	return t
}

// earningsAhead flags each day i of se whose window (date i, date i+rangeHorizon] holds an earnings
// date projected from the earnings dates up to date i.
func earningsAhead(se *rangeSeries, dates []string) []bool {
	out := make([]bool, len(se.dates))
	if len(dates) == 0 {
		return out
	}
	for i := 0; i+rangeHorizon < len(se.dates); i++ {
		today, end := se.dates[i], se.dates[i+rangeHorizon]
		_, next := projectReports(dates, today)
		for _, d := range next {
			if d > today && d <= end {
				out[i] = true
				break
			}
		}
	}
	return out
}

// readEarnings reads "symbol,YYYY-MM-DD" lines.
func readEarnings(path string) (map[string][]string, error) {
	out := map[string][]string{}
	if path == "" {
		return out, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		sym, date, ok := strings.Cut(strings.TrimSpace(sc.Text()), ",")
		if ok && len(date) == len("2006-01-02") {
			out[sym] = append(out[sym], date)
		}
	}
	return out, sc.Err()
}

type fanAcc struct {
	n                  int
	hits, width, score float64
}

func (a *fanAcc) add(hit bool, width, score float64) {
	a.n++
	if hit {
		a.hits++
	}
	a.width += width
	a.score += score
}

func (a fanAcc) cell() FanCell {
	if a.n == 0 {
		return FanCell{}
	}
	n := float64(a.n)
	return FanCell{N: a.n, Coverage: a.hits / n, Width: a.width / n, Score: a.score / n}
}

// runRangeFan scores fanMethods on one market's series; earnings maps symbols to past earnings dates.
func runRangeFan(market string, all []*rangeSeries, earnings map[string][]string) RangeFan {
	out := RangeFan{Market: market}
	mix, cc := blend(60, rangeLong), closeToClose(60)
	type series struct {
		fwd, mix, cc []float64
		earn         []bool
	}
	data := make([]series, len(all))
	var originDates []string
	for k, se := range all {
		t := se.terms()
		f := nanSlice(len(se.close))
		for i := 0; i+rangeHorizon < len(f); i++ {
			f[i] = math.Log(se.close[i+rangeHorizon] / se.close[i])
		}
		dates := slices.Clone(earnings[se.symbol])
		slices.Sort(dates)
		if len(dates) > 0 {
			out.Earnings++
		}
		data[k] = series{fwd: f, mix: mix.forecast(&t), cc: cc.forecast(&t), earn: earningsAhead(se, dates)}
		for i := rangeWarmup; i+rangeHorizon < len(se.close); i++ {
			originDates = append(originDates, se.dates[i])
		}
	}
	if len(originDates) == 0 {
		return out
	}
	slices.Sort(originDates)
	distinct := slices.Compact(slices.Clone(originDates))
	out.From, out.To, out.Split = distinct[0], distinct[len(distinct)-1], distinct[len(distinct)/2]

	type origin struct {
		k, i, half, regime, date int
	}
	var origins []origin
	dateIndex := map[string]int{}
	for d, date := range distinct {
		dateIndex[date] = d
	}
	medians := make([][]float64, len(distinct))
	symbols := map[int]bool{}
	for k, se := range all {
		s := data[k]
		for i := rangeWarmup; i+rangeHorizon < len(se.close); i++ {
			if !(s.mix[i] > 0) || !(s.cc[i] > 0) || math.IsNaN(s.fwd[i]) {
				continue
			}
			half := 1
			if se.dates[i] < out.Split {
				half = 0
			}
			d := dateIndex[se.dates[i]]
			origins = append(origins, origin{k: k, i: i, half: half, date: d})
			medians[d] = append(medians[d], math.Sqrt(s.cc[i]))
			symbols[k] = true
		}
	}
	out.Symbols, out.Origins = len(symbols), len(origins)
	if len(origins) == 0 {
		return out
	}
	// Regimes as in the range study: terciles of the per-date median cc60 sigma.
	med := make([]float64, len(distinct))
	var meds []float64
	for d, xs := range medians {
		if len(xs) > 0 {
			slices.Sort(xs)
			med[d] = quantile(xs, 0.5)
			meds = append(meds, med[d])
		}
	}
	slices.Sort(meds)
	lo, hi := quantile(meds, 1.0/3), quantile(meds, 2.0/3)
	var flagged [2][2]int
	for o := range origins {
		switch m := med[origins[o].date]; {
		case m >= hi:
			origins[o].regime = 2
		case m >= lo:
			origins[o].regime = 1
		}
		f := 0
		if data[origins[o].k].earn[origins[o].i] {
			f = 1
		}
		flagged[origins[o].half][f]++
	}
	for h := range 2 {
		if n := flagged[h][0] + flagged[h][1]; n > 0 {
			out.Flagged[h] = float64(flagged[h][1]) / float64(n)
		}
	}

	// First-half fits.
	var zMix, zCC, absMix []float64
	var zFlag [2][]float64
	for _, o := range origins {
		if o.half != 0 {
			continue
		}
		s := data[o.k]
		z := s.fwd[o.i] / math.Sqrt(s.mix[o.i])
		zMix = append(zMix, z)
		absMix = append(absMix, math.Abs(z))
		zCC = append(zCC, s.fwd[o.i]/math.Sqrt(s.cc[o.i]))
		f := 0
		if s.earn[o.i] {
			f = 1
		}
		zFlag[f] = append(zFlag[f], z)
	}
	slices.Sort(absMix)
	tAll, tCC := fitTable("mix60", "all", zMix), fitTable("cc60", "all", zCC)
	tFlag := [2]FanTable{fitTable("mix60", "quiet", zFlag[0]), fitTable("mix60", "earnings", zFlag[1])}
	if tFlag[1].N == 0 {
		tFlag = [2]FanTable{tAll, tAll}
	}
	out.Tables = []FanTable{tAll, tFlag[0], tFlag[1], tCC}
	absCDF := func(x float64) float64 {
		j, _ := slices.BinarySearch(absMix, x)
		return float64(j) / float64(len(absMix))
	}
	normCDF := func(z float64) float64 { return 0.5 * math.Erfc(-z/math.Sqrt2) }
	normQ := func(p float64) float64 { return math.Sqrt2 * math.Erfinv(2*p-1) }
	gaussAbs := math.Sqrt(2 / math.Pi)

	// Per method: quantile, CDF and mean |z| of the map at an origin.
	type fanMap struct {
		sigma   func(s series, i int) float64
		q       func(flag, p float64) float64
		cdf     func(flag, z float64) float64
		meanAbs func(flag float64) float64
	}
	table := func(t FanTable) fanMap {
		return fanMap{
			q:       func(_, p float64) float64 { return interpTable(t.Quantiles, p) },
			cdf:     func(_, z float64) float64 { return tableCDF(t.Quantiles, z) },
			meanAbs: func(float64) float64 { return t.MeanAbs },
		}
	}
	gauss := fanMap{q: func(_, p float64) float64 { return normQ(p) }, cdf: func(_, z float64) float64 { return normCDF(z) }, meanAbs: func(float64) float64 { return gaussAbs }}
	scaled := fanMap{
		q: func(_, p float64) float64 {
			k := quantile(absMix, math.Abs(2*p-1))
			if p < 0.5 {
				return -k
			}
			return k
		},
		cdf: func(_, z float64) float64 {
			if z < 0 {
				return 0.5 - absCDF(-z)/2
			}
			return 0.5 + absCDF(z)/2
		},
		meanAbs: func(float64) float64 { return tAll.MeanAbs },
	}
	earn := fanMap{
		q:       func(f, p float64) float64 { return interpTable(tFlag[int(f)].Quantiles, p) },
		cdf:     func(f, z float64) float64 { return tableCDF(tFlag[int(f)].Quantiles, z) },
		meanAbs: func(f float64) float64 { return tFlag[int(f)].MeanAbs },
	}
	shift := func(t FanTable) fanMap {
		return fanMap{
			q:       func(_, p float64) float64 { return t.shiftQuantile(p) },
			cdf:     func(_, z float64) float64 { return t.shiftCDF(z) },
			meanAbs: func(float64) float64 { return t.MeanAbs },
		}
	}
	shiftEarn := fanMap{
		q:       func(f, p float64) float64 { return tFlag[int(f)].shiftQuantile(p) },
		cdf:     func(f, z float64) float64 { return tFlag[int(f)].shiftCDF(z) },
		meanAbs: func(f float64) float64 { return tFlag[int(f)].MeanAbs },
	}
	mixSigma := func(s series, i int) float64 { return math.Sqrt(s.mix[i]) }
	ccSigma := func(s series, i int) float64 { return math.Sqrt(s.cc[i]) }
	maps := make([]fanMap, len(fanMethods))
	for m, fm := range fanMethods {
		var mp fanMap
		switch fm[1] {
		case "gauss":
			mp = gauss
		case "scaled":
			mp = scaled
		case "table":
			mp = table(tAll)
			if fm[0] == "cc60" {
				mp = table(tCC)
			}
		case "shift":
			mp = shift(tAll)
			if fm[0] == "cc60" {
				mp = shift(tCC)
			}
		case "shift-earn":
			mp = shiftEarn
		case "earn":
			mp = earn
		}
		mp.sigma = mixSigma
		if fm[0] == "cc60" {
			mp.sigma = ccSigma
		}
		maps[m] = mp
	}

	ref := slices.IndexFunc(fanMethods[:], func(m [2]string) bool { return m == [2]string{"mix60", "gauss"} })
	nm := len(fanMethods)
	var (
		levels   = make([][5][2]fanAcc, nm)
		byFlag   = make([][5][2][2]fanAcc, nm)
		regimes  = make([][5][2][3]fanAcc, nm)
		checks   = make([][9][2]fanAcc, nm)
		events   = make([][4][2][3]float64, nm) // predicted, realized, brier sums
		evN      [2]float64
		moves    = make([][2][2]float64, nm)
		gain     = make([][5][]float64, nm)
		perDateN = make([]float64, len(distinct))
	)
	for m := range nm {
		for l := range fanLevels {
			gain[m][l] = make([]float64, len(distinct))
		}
	}
	is := make([][5]float64, nm)
	for _, o := range origins {
		s := data[o.k]
		y := s.fwd[o.i]
		flag := 0.0
		if s.earn[o.i] {
			flag = 1
		}
		evN[o.half]++
		perDateN[o.date]++
		for m, mp := range maps {
			sigma := mp.sigma(s, o.i)
			for l, level := range fanLevels {
				alpha := 1 - level
				lo, hi := sigma*mp.q(flag, alpha/2), sigma*mp.q(flag, 1-alpha/2)
				score := (hi - lo) * 100
				hit := false
				switch {
				case y < lo:
					score += 2 / alpha * (lo - y) * 100
				case y > hi:
					score += 2 / alpha * (y - hi) * 100
				default:
					hit = true
				}
				width := (math.Exp(hi) - math.Exp(lo)) * 100
				levels[m][l][o.half].add(hit, width, score)
				byFlag[m][l][o.half][int(flag)].add(hit, width, score)
				regimes[m][l][o.half][o.regime].add(hit, width, score)
				is[m][l] = score
			}
			for c, p := range fanChecks {
				checks[m][c][o.half].add(y <= sigma*mp.q(flag, p), 0, 0)
			}
			for e, move := range fanEvents {
				x := math.Log(1+move) / sigma
				var p float64
				var happened bool
				if move > 0 {
					p, happened = 1-mp.cdf(flag, x), y >= math.Log(1+move)
				} else {
					p, happened = mp.cdf(flag, x), y <= math.Log(1+move)
				}
				r := 0.0
				if happened {
					r = 1
				}
				acc := &events[m][e][o.half]
				acc[0] += p
				acc[1] += r
				acc[2] += (p - r) * (p - r)
			}
			moves[m][o.half][0] += sigma * mp.meanAbs(flag) * 100
			moves[m][o.half][1] += math.Abs(y) * 100
		}
		for m := range nm {
			for l := range fanLevels {
				gain[m][l][o.date] += is[m][l] - is[ref][l]
			}
		}
	}
	splitAt := slices.Index(distinct, out.Split)
	for m, fm := range fanMethods {
		meth := FanMethod{Estimator: fm[0], Map: fm[1]}
		for l, level := range fanLevels {
			perDate := make([]float64, len(distinct))
			for d := range perDate {
				perDate[d] = math.NaN()
				if perDateN[d] > 0 {
					perDate[d] = gain[m][l][d] / perDateN[d]
				}
			}
			fl := FanLevel{Level: level, Gain: [2]StudyStat{newStudyStat(perDate[:splitAt], rangeHorizon-1), newStudyStat(perDate[splitAt:], rangeHorizon-1)}}
			for h := range 2 {
				fl.Halves[h] = levels[m][l][h].cell()
				fl.Earnings[h] = [2]FanCell{byFlag[m][l][h][0].cell(), byFlag[m][l][h][1].cell()}
				for r := range 3 {
					fl.Regimes[h][r] = regimes[m][l][h][r].cell().Coverage
				}
			}
			meth.Levels[l] = fl
		}
		for c := range fanChecks {
			for h := range 2 {
				meth.Checks[c][h] = checks[m][c][h].cell().Coverage
			}
		}
		for e, move := range fanEvents {
			ev := FanEvent{Move: move}
			for h := range 2 {
				if evN[h] > 0 {
					ev.Predicted[h] = events[m][e][h][0] / evN[h]
					ev.Realized[h] = events[m][e][h][1] / evN[h]
					ev.Brier[h] = events[m][e][h][2] / evN[h]
				}
			}
			meth.Events[e] = ev
		}
		for h := range 2 {
			if evN[h] > 0 {
				meth.Move[h] = [2]float64{moves[m][h][0] / evN[h], moves[m][h][1] / evN[h]}
			}
		}
		out.Methods = append(out.Methods, meth)
	}
	return out
}

// runRangeFanCommand is `backtest -range -fan`: the fan study of each market among symbols.
func runRangeFanCommand(ctx context.Context, q queryer, symbols []string, earningsPath string, asJSON bool, out io.Writer, indent func(any) error) error {
	earnings, err := readEarnings(earningsPath)
	if err != nil {
		return err
	}
	var studies []RangeFan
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
		studies = append(studies, runRangeFan(market, series, earnings))
	}
	if asJSON {
		return indent(studies)
	}
	for n, st := range studies {
		if n > 0 {
			fmt.Fprintln(out)
		}
		printRangeFan(out, st)
	}
	return nil
}

func printRangeFan(out io.Writer, st RangeFan) {
	fmt.Fprintf(out, "range fan: market %s, %d symbols (%d with earnings dates), %d origins, %s..%s, split %s; expected earnings in the window: %.1f%%|%.1f%% of origins\n",
		st.Market, st.Symbols, st.Earnings, st.Origins, st.From, st.To, st.Split, st.Flagged[0]*100, st.Flagged[1]*100)
	fmt.Fprintln(out, "halves H1|H2; tables, scales and earnings tables are fitted on H1 only; gain: interval score minus mix60 gauss (t)")
	fmt.Fprintln(out, "\nfirst-half quantile tables of return / sigma")
	fmt.Fprintf(out, "%-6s %-9s %6s %6s", "estim.", "kind", "n", "E|z|")
	for _, p := range fanGrid {
		fmt.Fprintf(out, " %6.3f", p)
	}
	fmt.Fprintln(out)
	for _, t := range st.Tables {
		fmt.Fprintf(out, "%-6s %-9s %6d %6.3f", t.Estimator, t.Kind, t.N, t.MeanAbs)
		for _, q := range t.Quantiles {
			fmt.Fprintf(out, " %+6.3f", q)
		}
		fmt.Fprintln(out)
	}
	gain := func(s StudyStat) string {
		if s.Mean == nil || s.T == nil {
			return fmt.Sprintf("%13s", "-")
		}
		return fmt.Sprintf("%+6.2f(%+5.1f)", *s.Mean, *s.T)
	}
	for l, level := range fanLevels {
		fmt.Fprintf(out, "\nlevel %.1f%%\n%-6s %-7s %13s %13s %13s %27s %23s %23s\n", level*100, "estim.", "map",
			"cover H1|H2", "width H1|H2", "IS H1|H2", "gain H1|H2", "cover no-earn H1|H2", "cover earn H1|H2")
		for _, m := range st.Methods {
			c := m.Levels[l]
			fmt.Fprintf(out, "%-6s %-7s %5.1f | %5.1f %5.1f | %5.1f %5.2f | %5.2f %s %s %5.1f | %5.1f (%5d) %5.1f | %5.1f (%5d)\n",
				m.Estimator, m.Map, c.Halves[0].Coverage*100, c.Halves[1].Coverage*100, c.Halves[0].Width, c.Halves[1].Width,
				c.Halves[0].Score, c.Halves[1].Score, gain(c.Gain[0]), gain(c.Gain[1]),
				c.Earnings[0][0].Coverage*100, c.Earnings[1][0].Coverage*100, c.Earnings[1][0].N,
				c.Earnings[0][1].Coverage*100, c.Earnings[1][1].Coverage*100, c.Earnings[1][1].N)
		}
	}
	fmt.Fprintf(out, "\nquantile hit rates (share of returns at or below q_p), H1|H2\n%-6s %-7s", "estim.", "map")
	for _, p := range fanChecks {
		fmt.Fprintf(out, " %13.3f", p)
	}
	fmt.Fprintln(out)
	for _, m := range st.Methods {
		fmt.Fprintf(out, "%-6s %-7s", m.Estimator, m.Map)
		for _, c := range m.Checks {
			fmt.Fprintf(out, "  %5.1f|%5.1f", c[0]*100, c[1]*100)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "\nmove probabilities: predicted / realized %% and Brier x100, H1|H2; mean |move| predicted / realized %%\n%-6s %-7s", "estim.", "map")
	for _, e := range fanEvents {
		fmt.Fprintf(out, " %31s", fmt.Sprintf("%+.0f%%", e*100))
	}
	fmt.Fprintf(out, " %23s\n", "|move|")
	for _, m := range st.Methods {
		fmt.Fprintf(out, "%-6s %-7s", m.Estimator, m.Map)
		for _, e := range m.Events {
			fmt.Fprintf(out, " %4.1f/%4.1f %4.1f|%4.1f/%4.1f %4.1f", e.Predicted[0]*100, e.Realized[0]*100, e.Brier[0]*100,
				e.Predicted[1]*100, e.Realized[1]*100, e.Brier[1]*100)
		}
		fmt.Fprintf(out, " %5.2f/%5.2f|%5.2f/%5.2f\n", m.Move[0][0], m.Move[0][1], m.Move[1][0], m.Move[1][1])
	}
	fmt.Fprintf(out, "\ncover by regime (calm|normal|stressed), H1 ; H2\n")
	for l, level := range fanLevels {
		for _, m := range st.Methods {
			r := m.Levels[l].Regimes
			fmt.Fprintf(out, "%5.1f%% %-6s %-7s %5.1f|%5.1f|%5.1f ; %5.1f|%5.1f|%5.1f\n", level*100, m.Estimator, m.Map,
				r[0][0]*100, r[0][1]*100, r[0][2]*100, r[1][0]*100, r[1][1]*100, r[1][2]*100)
		}
	}
}
