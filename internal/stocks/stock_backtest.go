package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/store"
)

// Grade backtest (#15): a walk-forward check of the seven-step grade on the stored daily candles.
// Every trading day is graded as of that day only, with the scoring and hysteresis of the daily run
// (scoreDay, applyHysteresis) fed with candles up to that day. Every backtestStep trading days, each
// graded symbol is bought at the next trading day's close and held 1, 2 and 3 months (21, 42, 63
// trading days). A grade's return is compared with holding every symbol graded that date in equal
// weight ("hold", the buy-and-hold of the list over the same window).
//
// Only momentum has a past: consensus, fundamentals and flows begin with their collection
// (fundamentals are kept 213 days, flows 223), so the backtest grades on momentum alone.

const (
	backtestStep = 21
	// backtestMinObs: a grade with fewer observations at a horizon stays out of the order check.
	backtestMinObs = 20
	// backtestMaxGap: a symbol whose newest candle at a rebalance date is older than this (calendar
	// days) is not bought that date.
	backtestMaxGap = 7
	noGrade        = math.MinInt8
)

// backtestHorizons are the holding periods in trading days: about 1, 2 and 3 months.
var backtestHorizons = [3]int{21, 42, 63}

// backtestFactors are the factors the backtest grades on.
var backtestFactors = []string{gradeFactorIDs[factorMomentum]}

// BacktestGrade is one grade's forward returns per horizon as fractions; nil without observations.
type BacktestGrade struct {
	Grade  int         `json:"grade"`
	Count  [3]int      `json:"count"`
	Mean   [3]*float64 `json:"mean"`
	Excess [3]*float64 `json:"excess"`
	Hit    [3]*float64 `json:"hit"`
}

// BacktestHold is holding every graded symbol in equal weight.
type BacktestHold struct {
	Count [3]int      `json:"count"`
	Mean  [3]*float64 `json:"mean"`
}

// BacktestScale is the result on one grade scale: seven steps, or five (±3 merged into ±2).
type BacktestScale struct {
	Steps   int             `json:"steps"`
	Grades  []BacktestGrade `json:"grades"`
	Ordered [3]*bool        `json:"ordered"`
	Spread  [3]*float64     `json:"spread"`
}

// GradeBacktest is the answer of GET /api/stocks/grades/backtest.
type GradeBacktest struct {
	From        string           `json:"from"`
	To          string           `json:"to"`
	Symbols     int              `json:"symbols"`
	Rebalances  int              `json:"rebalances"`
	Basis       string           `json:"basis"`
	Factors     []string         `json:"factors"`
	Horizons    [3]int           `json:"horizons"`
	Hold        BacktestHold     `json:"hold"`
	Scales      [2]BacktestScale `json:"scales"`
	Recommended string           `json:"recommended"`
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
// its day i (noGrade: none) and basis[k][i] its basis ('p' peers, 'h' history). alone grades each
// series against its own past only, as a list under gradeMinPeers symbols is. days is the union
// calendar and first the index of its first graded day, or -1.
func walkGrades(all []*gradeSeries, alone bool) (grades [][]int8, basis [][]byte, days []int, first int) {
	daySet := map[int]bool{}
	pos := map[*gradeSeries]int{}
	grades = make([][]int8, len(all))
	basis = make([][]byte, len(all))
	for k, se := range all {
		pos[se] = k
		grades[k] = make([]int8, len(se.days))
		basis[k] = make([]byte, len(se.days))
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
		grades[k][i], basis[k][i] = int8(g), r.basis[0]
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
	return grades, basis, days, first
}

// runGradeBacktest grades all walking forward (walkGrades) and measures the forward returns of
// each grade. The series carry candles only, so only momentum counts.
func runGradeBacktest(all []*gradeSeries, alone bool) GradeBacktest {
	out := GradeBacktest{Factors: backtestFactors, Horizons: backtestHorizons}
	grades, basis, days, first := walkGrades(all, alone)
	if first < 0 {
		out.Scales = [2]BacktestScale{backtestScale(7, nil), backtestScale(5, nil)}
		out.Recommended = "insufficient"
		return out
	}

	type obs struct {
		grade int
		ret   [3]float64
		ok    [3]bool
	}
	accs := [2]map[int]*backtestAcc{{}, {}}
	var hold backtestAcc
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
			o := obs{grade: int(grades[k][i])}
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
		var base [3]float64
		for h := range backtestHorizons {
			n := 0
			for _, o := range list {
				if o.ok[h] {
					base[h] += o.ret[h]
					n++
				}
			}
			if n > 0 {
				base[h] /= float64(n)
			}
		}
		for _, o := range list {
			for s, g := range [2]int{o.grade, max(-2, min(2, o.grade))} {
				a := accs[s][g]
				if a == nil {
					a = &backtestAcc{}
					accs[s][g] = a
				}
				for h := range backtestHorizons {
					if !o.ok[h] {
						continue
					}
					ex := o.ret[h] - base[h]
					a.n[h]++
					a.sum[h] += o.ret[h]
					a.exc[h] += ex
					if ex > 0 {
						a.hits[h]++
					}
				}
			}
			for h := range backtestHorizons {
				if o.ok[h] {
					hold.n[h]++
					hold.sum[h] += o.ret[h]
				}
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
	for h := range backtestHorizons {
		if hold.n[h] > 0 {
			out.Hold.Mean[h] = new(hold.sum[h] / float64(hold.n[h]))
		}
	}
	out.Scales = [2]BacktestScale{backtestScale(7, accs[0]), backtestScale(5, accs[1])}
	out.Recommended = recommendScale(out.Scales)
	return out
}

// backtestScale lists every grade of the scale, best first, and checks their order per horizon:
// over the grades with backtestMinObs observations (at least three of them), the excess return must
// fall strictly from the best grade to the worst.
func backtestScale(steps int, accs map[int]*backtestAcc) BacktestScale {
	top := (steps - 1) / 2
	sc := BacktestScale{Steps: steps}
	for g := top; g >= -top; g-- {
		row := BacktestGrade{Grade: g}
		if a := accs[g]; a != nil {
			row.Count = a.n
			for h := range backtestHorizons {
				if n := float64(a.n[h]); n > 0 {
					row.Mean[h], row.Excess[h], row.Hit[h] = new(a.sum[h]/n), new(a.exc[h]/n), new(float64(a.hits[h])/n)
				}
			}
		}
		sc.Grades = append(sc.Grades, row)
	}
	for h := range backtestHorizons {
		var ex []float64
		for _, row := range sc.Grades {
			if row.Count[h] >= backtestMinObs {
				ex = append(ex, *row.Excess[h])
			}
		}
		if len(ex) < 3 {
			continue
		}
		ordered := true
		for k := 1; k < len(ex); k++ {
			ordered = ordered && ex[k] < ex[k-1]
		}
		sc.Ordered[h], sc.Spread[h] = new(ordered), new(ex[0]-ex[len(ex)-1])
	}
	return sc
}

// recommendScale is "seven" when the seven-step order holds at two of the three horizons, else
// "five" when the five-step order does, else "none"; "insufficient" when no order could be checked.
func recommendScale(scales [2]BacktestScale) string {
	held := func(sc BacktestScale) (n int, checked bool) {
		for _, o := range sc.Ordered {
			if o != nil {
				checked = true
				if *o {
					n++
				}
			}
		}
		return n, checked
	}
	n7, checked := held(scales[0])
	n5, _ := held(scales[1])
	switch {
	case !checked:
		return "insufficient"
	case n7 >= 2:
		return "seven"
	case n5 >= 2:
		return "five"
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
	path := fs.String("db", shared.EnvOr("DASHBOARD_DB", store.DefaultPath), "database file, opened read-only")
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
	fmt.Fprintf(out, "grade backtest: market %s, %d symbols, basis %s, %s..%s, %d rebalances every %d trading days\n",
		market, bt.Symbols, bt.Basis, bt.From, bt.To, bt.Rebalances, backtestStep)
	fmt.Fprintf(out, "factors: %s (revision, value, quality and flow have no history)\n", strings.Join(bt.Factors, ", "))
	fmt.Fprintf(out, "bought at the next close, held %v trading days; excess is against holding every graded symbol that date\n", bt.Horizons)
	for _, sc := range bt.Scales {
		fmt.Fprintf(out, "\n%d steps  %-32s  %-32s  %-32s\n", sc.Steps, "1M: n, mean, excess, hit", "2M", "3M")
		for _, g := range sc.Grades {
			fmt.Fprintf(out, "  %+d    ", g.Grade)
			for h := range bt.Horizons {
				fmt.Fprintf(out, "%6d %s %s %s  ", g.Count[h], pct(g.Mean[h], "%+6.2f%%"), pct(g.Excess[h], "%+6.2f%%"), pct(g.Hit[h], "%5.1f%%"))
			}
			fmt.Fprintln(out)
		}
		if sc.Steps == 7 {
			fmt.Fprint(out, "  hold  ")
			for h := range bt.Horizons {
				fmt.Fprintf(out, "%6d %s %-16s  ", bt.Hold.Count[h], pct(bt.Hold.Mean[h], "%+6.2f%%"), "")
			}
			fmt.Fprintln(out)
		}
		fmt.Fprint(out, "  order: ")
		for h, o := range sc.Ordered {
			state := "unchecked"
			if o != nil {
				state = map[bool]string{true: "holds", false: "broken"}[*o] + ", spread " + strings.TrimSpace(pct(sc.Spread[h], "%+.2f%%"))
			}
			fmt.Fprintf(out, "%dM %s; ", h+1, state)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "\nrecommended: %s\n", bt.Recommended)
}
