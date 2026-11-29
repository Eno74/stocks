package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
)

// Grade backtest (#15): a walk-forward check of the five-step grade on the stored daily candles.
// Every trading day is graded as of that day only, with the scoring and hysteresis of the daily run
// (scoreDay, applyHysteresis) fed with candles up to that day. Every backtestStep trading days, each
// graded symbol is bought at the next trading day's close and held 1, 2 and 3 months (21, 42, 63
// trading days). A grade's return is compared with holding every symbol graded that date in equal
// weight ("hold", the buy-and-hold of the list over the same window). The US symbols marked strong
// (gradeStrong) are measured the same way as a group of their own, a part of the best grade.
//
// The verdict is statistical (docs/grade-backtest-analysis.md): per rebalance date, the rank
// correlation of grade and forward return (IC) and the best grade's mean return minus the worst's
// (spread), each averaged over the dates with a Newey-West t-statistic and a block-bootstrap interval.
// A strict "every grade beats the one below" check is not used: with a true slope it passed 12 to 37%
// of the time on ten years of 122 stocks, so its failure said nothing.
//
// Only momentum has a past: consensus, fundamentals and flows begin with their collection
// (fundamentals are kept 213 days, flows 223), so the backtest grades on momentum alone. That is the
// whole US grade, and one of the three graded domestic factors.

const (
	backtestStep = 21
	// backtestMinDates: a measure with fewer rebalance dates gets no t-statistic and no interval.
	backtestMinDates = 20
	// backtestMaxGap: a symbol whose newest candle at a rebalance date is older than this (calendar
	// days) is not bought that date.
	backtestMaxGap = 7
	// backtestT: the t-statistic a mean needs to count as above zero (about 5%, two-sided).
	backtestT = 2.0
	// Block bootstrap of the rebalance dates: backtestBlock consecutive dates a block (the longest
	// holding period spans three), backtestDraws resamples from a fixed seed, so a rerun repeats.
	backtestBlock = 3
	backtestDraws = 2000
	backtestSeed  = 15
	noGrade       = math.MinInt8
	// gradeSteps is the number of grades; grade g is row gradeTop-g, best first, and the strong
	// group row strongRow after them.
	gradeSteps = 2*gradeTop + 1
	strongRow  = gradeSteps
)

// backtestHorizons are the holding periods in trading days: about 1, 2 and 3 months.
var backtestHorizons = [3]int{21, 42, 63}

// backtestFactors are the factors the backtest grades on.
var backtestFactors = []string{gradeFactorIDs[factorMomentum]}

// BacktestGrade is one grade's forward returns per horizon as fractions; nil without observations.
// Mean, Excess and Hit pool every observation; ExcessT is the t-statistic of the grade's mean excess
// per rebalance date.
type BacktestGrade struct {
	Grade   int         `json:"grade"`
	Count   [3]int      `json:"count"`
	Mean    [3]*float64 `json:"mean"`
	Excess  [3]*float64 `json:"excess"`
	ExcessT [3]*float64 `json:"excessT"`
	Hit     [3]*float64 `json:"hit"`
}

// BacktestHold is holding every graded symbol in equal weight.
type BacktestHold struct {
	Count [3]int      `json:"count"`
	Mean  [3]*float64 `json:"mean"`
}

// BacktestStat is the mean of one per-date measure over the rebalance dates that have it (N), its
// Newey-West t-statistic and the 95% block-bootstrap interval of the mean; T, Low and High are nil
// under backtestMinDates dates.
type BacktestStat struct {
	StudyStat
	Low  *float64 `json:"low"`
	High *float64 `json:"high"`
}

// GradeBacktest is the answer of GET /api/stocks/grades/backtest. Grades lists every grade, best
// first; Strong is the group of US symbols marked strong (gradeStrong), a part of the best grade.
// Per horizon, IC is the rank correlation of grade and forward return among the symbols of a
// date (gradeMinPeers or more), Spread the mean return of the best grade minus that of the worst, and
// Order the rank correlation of the grades with their pooled excess returns (nil under three grades
// with observations). Verdict: "ranked" when the IC is above zero (t of backtestT or more) at two of
// the three horizons, else "ends" when the spread is, else "none"; "insufficient" when neither has a
// t-statistic.
type GradeBacktest struct {
	From       string          `json:"from"`
	To         string          `json:"to"`
	Symbols    int             `json:"symbols"`
	Rebalances int             `json:"rebalances"`
	Basis      string          `json:"basis"`
	Factors    []string        `json:"factors"`
	Horizons   [3]int          `json:"horizons"`
	Hold       BacktestHold    `json:"hold"`
	Grades     []BacktestGrade `json:"grades"`
	IC         [3]BacktestStat `json:"ic"`
	Spread     [3]BacktestStat `json:"spread"`
	Order      [3]*float64     `json:"order"`
	Strong     BacktestGrade   `json:"strong"`
	Verdict    string          `json:"verdict"`
}

type backtestAcc struct {
	n        [3]int
	sum, exc [3]float64
	hits     [3]int
}

// dayDate is the date of a dayNumber.
func dayDate(day int) string {
	return time.Unix(int64(day)*86400, 0).UTC().Format(shared.DateLayout)
}

// walkGrades grades every trading day of all as of that day: grades[k][i] is series k's grade on
// its day i (noGrade: none), basis[k][i] its basis ('p' peers, 'h' history) and strong[k][i] whether
// it is marked strong. alone grades each series against its own past only, as a list under
// gradeMinPeers symbols is. days is the union calendar and first the index of its first graded day,
// or -1.
func walkGrades(all []*gradeSeries, alone bool) (grades [][]int8, basis [][]byte, strong [][]bool, days []int, first int) {
	daySet := map[int]bool{}
	pos := map[*gradeSeries]int{}
	grades = make([][]int8, len(all))
	basis = make([][]byte, len(all))
	strong = make([][]bool, len(all))
	for k, se := range all {
		pos[se] = k
		grades[k] = make([]int8, len(se.days))
		basis[k] = make([]byte, len(se.days))
		strong[k] = make([]bool, len(se.days))
		for i, d := range se.days {
			daySet[d] = true
			grades[k][i] = noGrade
		}
	}
	days = make([]int, 0, len(daySet))
	for d := range daySet {
		days = append(days, d)
	}
	slices.Sort(days)

	// Hysteresis carries each series' previous grade, as the daily run carries the stored one.
	prev := make([]*int, len(all))
	first = -1
	grade := func(k, i int, r gradeResult) {
		g := applyHysteresis(r.score, prev[k])
		prev[k] = &g
		grades[k][i], basis[k][i], strong[k][i] = int8(g), r.basis[0], gradeStrong(all[k].symbol, r.score)
	}
	for t, day := range days {
		if alone {
			for k, se := range all {
				if i := se.indexAt(day); i >= 0 && se.days[i] == day {
					if r, ok := se.ownResult(i); ok {
						grade(k, i, r)
					}
				}
			}
		} else {
			for se, r := range scoreDay(all, day) {
				grade(pos[se], se.indexAt(day), r)
			}
		}
		if first < 0 && slices.ContainsFunc(prev, func(p *int) bool { return p != nil }) {
			first = t
		}
	}
	return grades, basis, strong, days, first
}

// overlapLag is how many later rebalance dates a holding period of horizon trading days overlaps: the
// autocovariance lags of its Newey-West t-statistic.
func overlapLag(horizon int) int {
	return (horizon+backtestStep-1)/backtestStep - 1
}

// dateStat summarizes a per-date measure (NaN: none that date) without a t-statistic under
// backtestMinDates dates.
func dateStat(xs []float64, lag int) StudyStat {
	st := newStudyStat(xs, lag)
	if st.N < backtestMinDates {
		st.T = nil
	}
	return st
}

// newBacktestStat is dateStat with the block-bootstrap interval of the mean: dates are redrawn in
// blocks of backtestBlock consecutive ones, and the interval spans the middle 95% of the redrawn means.
func newBacktestStat(xs []float64, lag int, rng *rand.Rand) BacktestStat {
	st := BacktestStat{StudyStat: dateStat(xs, lag)}
	if st.N < backtestMinDates {
		return st
	}
	vals := make([]float64, 0, st.N)
	for _, x := range xs {
		if !math.IsNaN(x) {
			vals = append(vals, x)
		}
	}
	means := make([]float64, backtestDraws)
	for d := range means {
		sum, k := 0.0, 0
		for k < len(vals) {
			start := rng.IntN(len(vals) - backtestBlock + 1)
			for j := start; j < start+backtestBlock && k < len(vals); j++ {
				sum += vals[j]
				k++
			}
		}
		means[d] = sum / float64(len(vals))
	}
	slices.Sort(means)
	st.Low, st.High = new(means[backtestDraws*25/1000]), new(means[backtestDraws*975/1000-1])
	return st
}

// runGradeBacktest grades all walking forward (walkGrades) and measures the forward returns of
// each grade. The series carry candles only, so only momentum counts.
func runGradeBacktest(all []*gradeSeries, alone bool) GradeBacktest {
	out := GradeBacktest{Factors: backtestFactors, Horizons: backtestHorizons, Grades: make([]BacktestGrade, gradeSteps),
		Strong: BacktestGrade{Grade: gradeTop}, Verdict: "insufficient"}
	for s := range out.Grades {
		out.Grades[s].Grade = gradeTop - s
	}
	grades, basis, strong, days, first := walkGrades(all, alone)
	if first < 0 {
		return out
	}

	type obs struct {
		grade  int
		strong bool
		ret    [3]float64
		ok     [3]bool
	}
	// Rows are the grades, best first, and the strong group at strongRow.
	var accs [gradeSteps + 1]backtestAcc
	var hold backtestAcc
	// Per rebalance date and horizon (NaN: none that date): the rank correlation of grade and return,
	// the best grade's mean return minus the worst's, and each row's mean return minus the hold's.
	var ic, spread [3][]float64
	var excess [gradeSteps + 1][3][]float64
	graded := make([]bool, len(all))
	peers, history := 0, 0
	for t := first; t < len(days); t += backtestStep {
		d := days[t]
		var list []obs
		for k, se := range all {
			i := se.indexAt(d)
			if i < 0 || d-se.days[i] > backtestMaxGap || grades[k][i] == noGrade {
				continue
			}
			o := obs{grade: int(grades[k][i]), strong: strong[k][i]}
			entry := i + 1
			for h, n := range backtestHorizons {
				if exit := entry + n; exit < len(se.close) && se.close[entry] > 0 {
					o.ret[h], o.ok[h] = se.close[exit]/se.close[entry]-1, true
				}
			}
			if !o.ok[0] {
				continue
			}
			list = append(list, o)
			graded[k] = true
			if basis[k][i] == 'p' {
				peers++
			} else {
				history++
			}
		}
		if len(list) == 0 {
			continue
		}
		if out.From == "" {
			out.From = dayDate(d)
		}
		out.To = dayDate(d)
		out.Rebalances++
		for h := range backtestHorizons {
			var gx, gr []float64
			var sum [gradeSteps + 1]float64
			var n [gradeSteps + 1]int
			for _, o := range list {
				if o.ok[h] {
					gx, gr = append(gx, float64(o.grade)), append(gr, o.ret[h])
					sum[gradeTop-o.grade] += o.ret[h]
					n[gradeTop-o.grade]++
					if o.strong {
						sum[strongRow] += o.ret[h]
						n[strongRow]++
					}
				}
			}
			mean := func(s int) float64 {
				if n[s] == 0 {
					return math.NaN()
				}
				return sum[s] / float64(n[s])
			}
			base := meanOf(gr)
			ic[h] = append(ic[h], spearman(gx, gr))
			spread[h] = append(spread[h], mean(0)-mean(gradeSteps-1))
			for s := range gradeSteps + 1 {
				excess[s][h] = append(excess[s][h], mean(s)-base)
			}
			for _, o := range list {
				if !o.ok[h] {
					continue
				}
				ex := o.ret[h] - base
				add := func(s int) {
					a := &accs[s]
					a.n[h]++
					a.sum[h] += o.ret[h]
					a.exc[h] += ex
					if ex > 0 {
						a.hits[h]++
					}
				}
				add(gradeTop - o.grade)
				if o.strong {
					add(strongRow)
				}
				hold.n[h]++
				hold.sum[h] += o.ret[h]
			}
		}
	}
	for _, g := range graded {
		if g {
			out.Symbols++
		}
	}
	switch {
	case peers > 0 && history > 0:
		out.Basis = "mixed"
	case peers > 0:
		out.Basis = "peers"
	case history > 0:
		out.Basis = "history"
	}
	out.Hold.Count = hold.n
	rng := rand.New(rand.NewPCG(backtestSeed, backtestSeed))
	for h, horizon := range backtestHorizons {
		lag := overlapLag(horizon)
		if hold.n[h] > 0 {
			out.Hold.Mean[h] = new(hold.sum[h] / float64(hold.n[h]))
		}
		fill := func(row *BacktestGrade, s int) {
			a := accs[s]
			row.Count[h] = a.n[h]
			if n := float64(a.n[h]); n > 0 {
				row.Mean[h], row.Excess[h], row.Hit[h] = new(a.sum[h]/n), new(a.exc[h]/n), new(float64(a.hits[h])/n)
				row.ExcessT[h] = dateStat(excess[s][h], lag).T
			}
		}
		var gs, exs []float64
		for s := range out.Grades {
			row := &out.Grades[s]
			fill(row, s)
			if row.Excess[h] != nil {
				gs, exs = append(gs, float64(row.Grade)), append(exs, *row.Excess[h])
			}
		}
		fill(&out.Strong, strongRow)
		if len(gs) >= 3 {
			if r := pearson(ranks(gs), ranks(exs)); !math.IsNaN(r) {
				out.Order[h] = new(r)
			}
		}
		out.IC[h] = newBacktestStat(ic[h], lag, rng)
		out.Spread[h] = newBacktestStat(spread[h], lag, rng)
	}
	out.Verdict = backtestVerdict(out.IC, out.Spread)
	return out
}

// backtestVerdict is "ranked" when the IC has a t-statistic of backtestT or more at two of the three
// horizons (the grades order the whole list), else "ends" when the spread has (only the best and the
// worst grade stand apart), else "none"; "insufficient" when neither could be tested.
func backtestVerdict(ic, spread [3]BacktestStat) string {
	held := func(stats [3]BacktestStat) (n int, tested bool) {
		for _, st := range stats {
			if st.T != nil {
				tested = true
				if *st.T >= backtestT {
					n++
				}
			}
		}
		return n, tested
	}
	nIC, testedIC := held(ic)
	nSpread, testedSpread := held(spread)
	switch {
	case !testedIC && !testedSpread:
		return "insufficient"
	case nIC >= 2:
		return "ranked"
	case nSpread >= 2:
		return "ends"
	}
	return "none"
}

// loadBacktestSeries reads every stored candle of each symbol, without other factor inputs.
func loadBacktestSeries(ctx context.Context, q queryer, symbols []string) ([]*gradeSeries, error) {
	out := make([]*gradeSeries, 0, len(symbols))
	for _, sym := range symbols {
		candles, err := loadGradeCandles(ctx, q, sym, "")
		if err != nil {
			return nil, err
		}
		se, err := newGradeSeries(sym, candles, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, nil
}

// getStockGradeBacktest answers the backtest of the session account's tracked symbols, ranked
// against each other as their grades are. It reads stored candles only.
func (s *Server) getStockGradeBacktest(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, err := s.accountSymbols(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "grade backtest symbols", err)
		return
	}
	series, err := loadBacktestSeries(r.Context(), s.db, symbols)
	if err != nil {
		shared.InternalError(w, "grade backtest candles", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(runGradeBacktest(series, false))
}

// RunBacktestCommand is `backtest`: the grade backtest over every stock series of a database file,
// opened read-only, printed as a table or as JSON; -study runs the factor study instead.
func RunBacktestCommand(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("backtest", flag.ContinueOnError)
	fs.SetOutput(out)
	defaultPath := os.Getenv("STOCKS_DB")
	if defaultPath == "" {
		defaultPath = store.DefaultPath
	}
	path := fs.String("db", defaultPath, "database file, opened read-only")
	market := fs.String("market", "all", "KR, US or all")
	alone := fs.Bool("history", false, "grade each symbol against its own past only, as a list under 10 symbols is")
	asJSON := fs.Bool("json", false, "print JSON")
	study := fs.Bool("study", false, "measure the chart-slot candidates alone and next to momentum (peers only)")
	ranges := fs.Bool("range", false, "check the one-month expected range candidates (coverage, width, interval score) per market")
	fan := fs.Bool("fan", false, "with -range: check the stock tab's band shapes, move probabilities and the earnings split")
	earningsPath := fs.String("earnings", "", "with -fan: CSV of past earnings dates, symbol,YYYY-MM-DD per line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *market != "KR" && *market != "US" && *market != "all" {
		return fmt.Errorf("market %q: want KR, US or all", *market)
	}
	if *study && *alone {
		return fmt.Errorf("-study ranks peers only, not with -history")
	}
	if *ranges && (*study || *alone) {
		return fmt.Errorf("-range runs alone, not with -study or -history")
	}
	db, err := sql.Open("sqlite", "file:"+*path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT symbol FROM stock_daily_candles WHERE kind = 'stock' ORDER BY symbol`)
	if err != nil {
		return err
	}
	var symbols []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			rows.Close()
			return err
		}
		if *market == "all" || stockMarketOf(sym) == *market {
			symbols = append(symbols, sym)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	indent := func(v any) error {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	if *ranges && *fan {
		return runRangeFanCommand(ctx, db, symbols, *earningsPath, *asJSON, out, indent)
	}
	if *ranges {
		return runRangeCommand(ctx, db, symbols, *asJSON, out, indent)
	}
	series, err := loadBacktestSeries(ctx, db, symbols)
	if err != nil {
		return err
	}
	if *study {
		st := runFactorStudy(series)
		if *asJSON {
			return indent(st)
		}
		printFactorStudy(out, *market, st)
		return nil
	}
	bt := runGradeBacktest(series, *alone)
	if *asJSON {
		return indent(bt)
	}
	printBacktest(out, *market, bt)
	return nil
}

func printBacktest(out io.Writer, market string, bt GradeBacktest) {
	pct := func(p *float64, format string) string {
		if p == nil {
			return fmt.Sprintf("%7s", "-")
		}
		return fmt.Sprintf(format, *p*100)
	}
	tOf := func(t *float64) string {
		if t == nil {
			return "(   -)"
		}
		return fmt.Sprintf("(%+4.1f)", *t)
	}
	fmt.Fprintf(out, "grade backtest: market %s, %d symbols, basis %s, %s..%s, %d rebalances every %d trading days\n",
		market, bt.Symbols, bt.Basis, bt.From, bt.To, bt.Rebalances, backtestStep)
	fmt.Fprintf(out, "factors: %s (revision, value, quality and flow have no history)\n", strings.Join(bt.Factors, ", "))
	fmt.Fprintf(out, "bought at the next close, held %v trading days; excess is against holding every graded symbol that date;\n", bt.Horizons)
	fmt.Fprintf(out, "(t) Newey-West over rebalance dates, [..] 95%% block bootstrap of the dates\n")
	fmt.Fprintf(out, "\ngrade  %-40s  %-40s  %-40s\n", "1M: n, mean, excess (t), hit", "2M", "3M")
	row := func(label string, g BacktestGrade) {
		fmt.Fprint(out, label)
		for h := range bt.Horizons {
			fmt.Fprintf(out, "%6d %s %s %s %s  ", g.Count[h], pct(g.Mean[h], "%+6.2f%%"), pct(g.Excess[h], "%+6.2f%%"), tOf(g.ExcessT[h]),
				pct(g.Hit[h], "%5.1f%%"))
		}
		fmt.Fprintln(out)
	}
	for _, g := range bt.Grades {
		row(fmt.Sprintf("  %+d    ", g.Grade), g)
	}
	// The strong group is US only; a domestic run has none to print.
	if bt.Strong.Count[0] > 0 {
		row("strong  ", bt.Strong)
	}
	fmt.Fprint(out, "  hold  ")
	for h := range bt.Horizons {
		fmt.Fprintf(out, "%6d %s %-23s  ", bt.Hold.Count[h], pct(bt.Hold.Mean[h], "%+6.2f%%"), "")
	}
	fmt.Fprintln(out)
	stat := func(name string, stats [3]BacktestStat, scale float64, unit string) {
		fmt.Fprintf(out, "%-36s", name)
		for h, st := range stats {
			if st.Mean == nil {
				fmt.Fprintf(out, " %dM -;", h+1)
				continue
			}
			fmt.Fprintf(out, " %dM %+.3f%s %s", h+1, *st.Mean*scale, unit, tOf(st.T))
			if st.Low != nil && st.High != nil {
				fmt.Fprintf(out, " [%+.3f..%+.3f]", *st.Low*scale, *st.High*scale)
			}
			fmt.Fprintf(out, " n %d;", st.N)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintln(out)
	stat("IC (grade and return, by date):", bt.IC, 1, "")
	stat(fmt.Sprintf("spread (%+d minus %+d, by date):", gradeTop, -gradeTop), bt.Spread, 100, "%p")
	fmt.Fprintf(out, "%-36s", "order (grades and their excess):")
	for h, o := range bt.Order {
		if o == nil {
			fmt.Fprintf(out, " %dM -;", h+1)
			continue
		}
		fmt.Fprintf(out, " %dM %+.2f;", h+1, *o)
	}
	fmt.Fprintf(out, "\n\nverdict: %s\n", bt.Verdict)
}
