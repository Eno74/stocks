package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Grades (#14): after each candle collection every stocks account's tracked symbols (its watchlist)
// get a five-step grade, +2 (favorable) to -2 (unfavorable), stored per
// account and symbol for each of the symbol's trading days in stock_grades.
//
// Five factors are measured: momentum from stock_daily_candles, earnings revision from
// stock_consensus, value from the consensus forward EPS or else (or for a trailing loss) the trailing EPS of stock_fundamentals,
// quality (ROE) from stock_fundamentals, investor flows from stock_flows (FINRA short volume share for
// US stocks). Each factor becomes a percentile (1 = most favorable) among the account's other tracked
// symbols on that day, or, when fewer than gradeMinPeers of them have it, against the symbol's own past
// year. The grade averages, in equal weights, only the factors of gradedFactors for the symbol's
// market; the others are ranked and stored beside them as reference. The grade is the rank of that
// mean in the same set, cut into fifths (top 20/40/60/80%), with hysteresis: a grade is reached at
// its band's lower bound and kept until the score falls gradeHysteresis below it (0.60 up, 0.55 down
// for +1). An account tracking fewer than gradeMinPeers symbols is graded in the same way among the
// grade universe of each symbol's market (stock_universe.go) plus its own symbols there.
//
// Grades are per account because the peers are the account's own list: another account's symbols never
// move this account's grades. Stored rows are not rewritten as days pass; a newly tracked symbol is
// backfilled over gradeHistoryDays against the current list. An account's rows are rebuilt over that span,
// from the inputs as of each day, when its stock_grade_builds row says they came from another gradeModel
// or a graded symbol (or universe stock) has since gained a factor source (consensus, fundamentals,
// fundamentals history from EDGAR, flows) it lacked. Rows of another model are copied to
// stock_grade_archive first, so a model change never mixes or loses what was shown.

// gradeModel versions the grade computation; a change rebuilds every account's rows once. 1 (rows
// without a build record) predates the ROE quality, the trailing-EPS value and the flows (#47, #50);
// 2 adds them and the accumulating status; 3 drops the chart factor, which added nothing to momentum
// in the factor study (#53), and grades a symbol on a single factor (momentum alone); 4 grades an
// account under gradeMinPeers symbols among the grade universe instead of each symbol's own past; 5
// gives US stocks a flow factor (FINRA short volume share, ranked within the US only) and a revision
// from Alpha Vantage estimates; 6 follows docs/grade-backtest-analysis.md: five steps instead of seven
// (±3 were 3 to 9 stocks a day, too few to tell apart) and a grade made of the factors with a
// ten-year record only (gradedFactors); 7 takes value and quality out of the domestic grade, which
// is momentum alone as the US one (owner decision 2026-12-21).
const gradeModel = 7

const (
	// gradeHistoryDays is the span the API shows; rows are kept gradeMonthDays longer so the change
	// against last month exists for the oldest shown day.
	gradeHistoryDays = 183
	gradeMonthDays   = 30
	// gradeCandleDays of candles feed one run: a year of own past percentiles, each over a year of
	// own values, each needing a year of closes, before the oldest graded day.
	gradeCandleDays = 1600
	// gradeMinPeers is the smallest set ranked against each other; fewer and the symbol is ranked
	// against its own past.
	gradeMinPeers = 10
	// gradeOwnWindow trading days of the symbol's own past; gradeMinOwn of them must have a value.
	gradeOwnWindow = 252
	gradeMinOwn    = 60
	// gradeStaleDays: a symbol whose newest candle is older than this (halted, delisted) sits out.
	gradeStaleDays = 10
	// gradeMinFactors is how many graded factors a grade needs: one, so a symbol with momentum alone
	// is graded on it (gradeSeries.minFactors; the factor study raises it to require its pair).
	gradeMinFactors = 1
	gradeHysteresis = 0.05
	// Momentum: 12-month return without the latest month.
	momentumLookback = 252
	momentumSkip     = 21
	// Consensus older than consensusFreshDays is not used; revision compares against the snapshot
	// revisionDays before, at most revisionMaxDays old.
	consensusFreshDays = 45
	revisionDays       = 30
	revisionMaxDays    = 60
	// fundamentalsFreshDays: a fundamentals snapshot older than this on a graded day is not used.
	fundamentalsFreshDays = 10
	// flowFreshDays: flows whose newest day is older than this before a graded day are not used.
	flowFreshDays = 10
)

const (
	factorMomentum = iota
	factorRevision
	factorValue
	factorQuality
	factorFlow
	gradeFactorCount
)

var gradeFactorIDs = [gradeFactorCount]string{"momentum", "revision", "value", "quality", "flow"}

// gradedFactors are the factors a market's grade averages, in equal weights: momentum alone in both
// markets, the one tested factor that separated the top (docs/grade-backtest-analysis.md). US value
// and quality ran the other way in the ten-year reconstruction and the short volume share had no
// rank correlation. Domestic value and quality were graded in model 6 on a reconstruction that the
// second look of 2026-12-21 (the same document's last section) did not find again from statements
// used only after their filing deadline: their rank correlation was about zero and the three-factor
// score separated the top and bottom fifths less than momentum alone, so the owner took them out
// (model 7). Earnings revision and the domestic investor flows have no record long enough to test.
// Every factor left out stays measured, ranked and shown as reference. No weights are fitted (about
// 100 independent rebalance dates); a factor is in or out.
var gradedFactors = map[string][gradeFactorCount]bool{
	"KR": {factorMomentum: true},
	"US": {factorMomentum: true},
}

// noSource reports whether the server has no feed for factor f of se: US revision until Alpha Vantage
// estimates of the symbol are stored (stock_estimates_alphavantage.go). US flows come from FINRA.
func (se *gradeSeries) noSource(f int) bool {
	return f == factorRevision && stockMarketOf(se.symbol) != "KR" && len(se.cons) == 0
}

// gradeTop is the best grade and -gradeTop the worst; gradeBounds are the lower score bounds of the
// grades above the worst, which starts at 0.
const gradeTop = 2

var gradeBounds = [...]float64{0.20, 0.40, 0.60, 0.80}

// strongBound is the score from which a US grade is marked strong (StockGrade.Strong): the top 5%,
// where the +3 of models up to 5 started. In the ten-year US backtest that tier was the only part of
// the momentum score clearly ahead of holding (+1.05/+2.50/+3.98%p over one to three months), which
// the top fifth of five steps dilutes (+0.18/+0.50/+0.99%p). The marker has no hysteresis: it is the
// newest day's score alone, so a stored row and a preview mark it alike. Domestic grades are not
// marked: their top 5% was not tested apart.
const strongBound = 0.95

// gradeStrong reports whether a grade of symbol with score is marked strong.
func gradeStrong(symbol string, score float64) bool {
	return stockMarketOf(symbol) == "US" && score >= strongBound
}

// GradeFactor is one factor of a grade. Graded is whether the grade averages it (gradedFactors of the
// symbol's market); a factor that is not is ranked the same way and shown as reference. Status "ok"
// has a percentile (1 = most favorable) and its
// basis ("peers": among the account's list, "universe": among the grade universe of the market with the
// account's symbols there, "history": against the symbol's own past year); "accumulating": still
// building up, Remaining more days to the next requirement, which WaitFor
// names: "history", own past values to rank against (trading days), or "input", the input history the
// value needs (calendar days of consensus for revision, trading days otherwise); "no-data": this symbol
// lacks it that day; "no-source": the server has no feed for it (US revision before its estimates).
// Metrics are the inputs behind it as fractions.
type GradeFactor struct {
	ID         string             `json:"id"`
	Graded     bool               `json:"graded"`
	Status     string             `json:"status"`
	Percentile *float64           `json:"percentile"`
	Basis      *string            `json:"basis"`
	Metrics    map[string]float64 `json:"metrics"`
	Remaining  *int               `json:"remaining"`
	WaitFor    *string            `json:"waitFor"`
}

// GradePoint is the grade of one trading day.
type GradePoint struct {
	Date  string `json:"date"`
	Grade int    `json:"grade"`
}

// StockGrade is the newest stored grade of one tracked symbol, or with Preview the grade computed on
// request for a symbol the account does not track (stock_grade_preview.go): newest day only, no
// hysteresis, no month-ago grade. Strong marks a US score of strongBound or more (gradeStrong).
type StockGrade struct {
	Symbol    string        `json:"symbol"`
	Date      string        `json:"date"`
	Grade     int           `json:"grade"`
	Score     float64       `json:"score"`
	Basis     string        `json:"basis"`
	Rank      *int          `json:"rank"`
	Count     int           `json:"count"`
	NextUp    *float64      `json:"nextUp"`
	FallBelow *float64      `json:"fallBelow"`
	MonthAgo  *GradePoint   `json:"monthAgo"`
	Direction *string       `json:"direction"`
	Factors   []GradeFactor `json:"factors"`
	Strong    bool          `json:"strong"`
	Preview   bool          `json:"preview"`
}

// StockGradeList is the answer of GET /api/stocks/grades.
type StockGradeList struct {
	Grades []StockGrade `json:"grades"`
}

// StockGradeHistory is the answer of GET /api/stocks/grades/history.
type StockGradeHistory struct {
	Symbol string       `json:"symbol"`
	Points []GradePoint `json:"points"`
}

// bandGrade is the grade of score without hysteresis.
func bandGrade(score float64) int {
	g := -gradeTop
	for _, b := range gradeBounds {
		if score >= b {
			g++
		}
	}
	return g
}

func gradeLowerBound(g int) float64 {
	if g <= -gradeTop {
		return 0
	}
	return gradeBounds[g+gradeTop-1]
}

// gradeFallBelow is the score under which grade g (above the worst) drops.
func gradeFallBelow(g int) float64 {
	return gradeLowerBound(g) - gradeHysteresis
}

// applyHysteresis moves from prev (nil: none) to the grade of score: up as soon as score reaches a
// band, down one step at a time only while score is under that step's fall-below bound.
func applyHysteresis(score float64, prev *int) int {
	g := bandGrade(score)
	if prev == nil || g >= *prev {
		return g
	}
	h := *prev
	for h > g && score < gradeFallBelow(h) {
		h--
	}
	return h
}

// percentileOf places x among vals (x included): 0 lowest, 1 highest, ties share the middle.
func percentileOf(x float64, vals []float64) float64 {
	below, equal := 0, 0
	for _, v := range vals {
		if v < x {
			below++
		} else if v == x {
			equal++
		}
	}
	if len(vals) < 2 {
		return 0.5
	}
	return (float64(below) + float64(equal-1)/2) / float64(len(vals)-1)
}

func dayNumber(date string) (int, error) {
	t, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return 0, err
	}
	return int(t.Unix() / 86400), nil
}

type gradeConsensus struct {
	day         int
	source      string
	target, eps *float64
}

// gradeFundamentals is one stored fundamentals snapshot as the grades use it.
type gradeFundamentals struct {
	day      int
	eps, roe *float64 // roe in percent
	edgar    bool     // a snapshot rebuilt from SEC filings (stock_fundamentals_edgar.go)
}

// gradeFlow is one stored trading day of investor flows as the grades use it: the net buy value of
// foreigners and institutions together, and the traded value, in KRW.
type gradeFlow struct {
	day         int
	net, traded float64
}

// gradeSeries is one symbol's candles, consensus, fundamentals and flows, with each factor's raw value
// per trading day (NaN: not computable that day). Higher raw values are more favorable.
type gradeSeries struct {
	symbol              string
	dates               []string
	days                []int
	high, close, volume []float64
	cons                []gradeConsensus
	// consAt and consThen index cons: the newest fresh snapshot at or before each day, and the
	// one revisionDays before it; -1 for none.
	consAt, consThen []int
	fund             []gradeFundamentals
	// fundAt indexes fund: the newest snapshot at or before each day, at most fundamentalsFreshDays
	// old; -1 for none.
	fundAt []int
	flows  []gradeFlow
	// flowAt indexes flows: the newest day before each day (that day's flows are published after
	// its close, so a grade never sees them), at most flowFreshDays old; -1 for none.
	flowAt  []int
	raw     [gradeFactorCount][]float64
	own     []float64 // own-past composite memo
	ownDone []bool
	// graded are the factors the grade averages: gradedFactors of the symbol's market, or momentum
	// with the candidate in the factor study's pairs.
	graded [gradeFactorCount]bool
	// minFactors is how many graded factors a grade of this series needs: gradeMinFactors, or two in
	// the factor study's pairs.
	minFactors int
}

type gradeCandle struct {
	date                string
	high, close, volume float64
}

func newGradeSeries(symbol string, candles []gradeCandle, cons []gradeConsensus, fund []gradeFundamentals, flows []gradeFlow) (*gradeSeries, error) {
	n := len(candles)
	se := &gradeSeries{symbol: symbol, cons: cons, fund: fund, flows: flows, dates: make([]string, n), days: make([]int, n),
		high: make([]float64, n), close: make([]float64, n), volume: make([]float64, n), consAt: make([]int, n),
		consThen: make([]int, n), fundAt: make([]int, n), flowAt: make([]int, n), own: make([]float64, n), ownDone: make([]bool, n),
		graded: gradedFactors[stockMarketOf(symbol)], minFactors: gradeMinFactors}
	for i, c := range candles {
		d, err := dayNumber(c.date)
		if err != nil {
			return nil, err
		}
		se.dates[i], se.days[i], se.high[i], se.close[i], se.volume[i] = c.date, d, c.high, c.close, c.volume
	}
	at, then, fat, wat := -1, -1, -1, -1
	for i, d := range se.days {
		for at+1 < len(cons) && cons[at+1].day <= d {
			at++
		}
		for then+1 < len(cons) && cons[then+1].day <= d-revisionDays {
			then++
		}
		se.consAt[i], se.consThen[i] = -1, -1
		if at >= 0 && d-cons[at].day <= consensusFreshDays {
			se.consAt[i] = at
			if then >= 0 && then != at && d-cons[then].day <= revisionMaxDays && cons[then].source == cons[at].source {
				se.consThen[i] = then
			}
		}
		for fat+1 < len(fund) && fund[fat+1].day <= d {
			fat++
		}
		se.fundAt[i] = -1
		if fat >= 0 && d-fund[fat].day <= fundamentalsFreshDays {
			se.fundAt[i] = fat
		}
		for wat+1 < len(flows) && flows[wat+1].day < d {
			wat++
		}
		se.flowAt[i] = -1
		if wat >= 0 && d-flows[wat].day <= flowFreshDays {
			se.flowAt[i] = wat
		}
	}
	for f := range gradeFactorCount {
		se.raw[f] = make([]float64, n)
		for i := range n {
			se.raw[f][i] = math.NaN()
		}
	}
	for i := range n {
		for f := range gradeFactorCount {
			if m, ok := se.metrics(f, i); ok {
				se.raw[f][i] = m.raw
			}
		}
	}
	return se, nil
}

// factorMetrics are the inputs of one factor on one day: up to two named fractions and the value
// ranked from them.
type factorMetrics struct {
	names  [2]string // "" unused
	values [2]float64
	raw    float64
}

func (m factorMetrics) asMap() map[string]float64 {
	out := map[string]float64{}
	for k, name := range m.names {
		if name != "" {
			out[name] = m.values[k]
		}
	}
	return out
}

// metrics computes the inputs of factor f on day i; ok is false when the factor has no value.
func (se *gradeSeries) metrics(f, i int) (factorMetrics, bool) {
	var m factorMetrics
	switch f {
	case factorMomentum:
		if i < momentumLookback || se.close[i-momentumLookback] <= 0 {
			return m, false
		}
		ret := se.close[i-momentumSkip]/se.close[i-momentumLookback] - 1
		m.names[0], m.values[0], m.raw = "return12m1m", ret, ret
		return m, true
	case factorValue:
		// Earnings yield on the consensus 12-month forward EPS, or else on the trailing EPS of the
		// fundamentals (US stocks and domestic ones outside KIS research). A stock with a trailing loss
		// is ranked by the loss: a forecast of profits does not make it one of the cheap ones.
		if se.close[i] <= 0 {
			return m, false
		}
		var forward, trailing *float64
		if at := se.consAt[i]; at >= 0 {
			forward = se.cons[at].eps
		}
		if at := se.fundAt[i]; at >= 0 {
			trailing = se.fund[at].eps
		}
		name, eps := "eps12m", forward
		if forward == nil || trailing != nil && *trailing < 0 {
			name, eps = "epsTrailing", trailing
		}
		if eps == nil {
			return m, false
		}
		m.names, m.values = [2]string{"earningsYield", name}, [2]float64{*eps / se.close[i], *eps}
		m.raw = m.values[0]
		return m, true
	case factorQuality:
		if at := se.fundAt[i]; at < 0 || se.fund[at].roe == nil {
			return m, false
		}
		roe := *se.fund[se.fundAt[i]].roe / 100
		m.names[0], m.values[0], m.raw = "roe", roe, roe
		return m, true
	case factorFlow:
		// Foreign and institutional net buying as a share of the traded value over flowLongDays
		// trading days before the day (KR), or minus the FINRA short volume share (US); the
		// flowShortDays share is shown beside it.
		at := se.flowAt[i]
		if at+1 < flowLongDays || se.days[i]-se.flows[at+1-flowLongDays].day > flowWindowSpan {
			return m, false
		}
		share := func(rows []gradeFlow) (float64, bool) {
			net, traded := 0.0, 0.0
			for _, r := range rows {
				net += r.net
				traded += r.traded
			}
			return net / traded, traded > 0
		}
		long, ok1 := share(se.flows[at+1-flowLongDays : at+1])
		short, ok2 := share(se.flows[at+1-flowShortDays : at+1])
		if !ok1 || !ok2 {
			return m, false
		}
		if stockMarketOf(se.symbol) == "US" {
			// FINRA short volume rows: net is minus the short volume, so the shares are minus the
			// short share; the card shows the short share itself.
			m.names, m.values, m.raw = [2]string{"shortShare20d", "shortShare5d"}, [2]float64{-long, -short}, long
			return m, true
		}
		m.names, m.values, m.raw = [2]string{"netBuy20d", "netBuy5d"}, [2]float64{long, short}, long
		return m, true
	case factorRevision:
		if se.consThen[i] < 0 {
			return m, false
		}
		now, then := se.cons[se.consAt[i]], se.cons[se.consThen[i]]
		n := 0
		if now.eps != nil && then.eps != nil && *then.eps != 0 {
			m.names[n], m.values[n] = "epsRevision", (*now.eps-*then.eps)/math.Abs(*then.eps)
			m.raw += m.values[n]
			n++
		}
		if now.target != nil && then.target != nil && *then.target > 0 && *now.target > 0 {
			m.names[n], m.values[n] = "targetRevision", *now.target / *then.target - 1
			m.raw += m.values[n]
			n++
		}
		if n == 0 {
			return m, false
		}
		m.raw /= float64(n)
		return m, true
	}
	return m, false
}

// indexAt is the last trading day at or before day, or -1.
func (se *gradeSeries) indexAt(day int) int {
	i, found := slices.BinarySearch(se.days, day)
	if found {
		return i
	}
	return i - 1
}

// factorCount is how many graded factors have a value on day i.
func (se *gradeSeries) factorCount(i int) int {
	n := 0
	for f := range gradeFactorCount {
		if se.graded[f] && !math.IsNaN(se.raw[f][i]) {
			n++
		}
	}
	return n
}

// ownPercentile ranks factor f on day i against the symbol's own past gradeOwnWindow days.
func (se *gradeSeries) ownPercentile(f, i int) float64 {
	x := se.raw[f][i]
	if math.IsNaN(x) {
		return math.NaN()
	}
	vals := make([]float64, 0, gradeOwnWindow)
	for _, v := range se.raw[f][max(0, i+1-gradeOwnWindow) : i+1] {
		if !math.IsNaN(v) {
			vals = append(vals, v)
		}
	}
	if len(vals) < gradeMinOwn {
		return math.NaN()
	}
	return percentileOf(x, vals)
}

// ownComposite is the mean of the own-past factor percentiles on day i (NaN under se.minFactors).
func (se *gradeSeries) ownComposite(i int) float64 {
	if !se.ownDone[i] {
		var pcts [gradeFactorCount]float64
		for f := range gradeFactorCount {
			pcts[f] = se.ownPercentile(f, i)
		}
		se.own[i], se.ownDone[i] = se.composite(pcts), true
	}
	return se.own[i]
}

// composite is the mean of the graded factors' percentiles present, NaN when fewer than minFactors are.
func (se *gradeSeries) composite(pcts [gradeFactorCount]float64) float64 {
	sum, n := 0.0, 0
	for f, p := range pcts {
		if se.graded[f] && !math.IsNaN(p) {
			sum += p
			n++
		}
	}
	if n < se.minFactors {
		return math.NaN()
	}
	return sum / float64(n)
}

// gradeResult is one symbol's ungraded score on one day; the grade follows with hysteresis.
type gradeResult struct {
	score   float64
	basis   string
	rank    int // 1 = best; 0 for basis "history"
	count   int
	factors []GradeFactor
}

func (se *gradeSeries) factorsOf(i int, pcts [gradeFactorCount]float64, basis [gradeFactorCount]string) []GradeFactor {
	out := make([]GradeFactor, gradeFactorCount)
	for f := range gradeFactorCount {
		gf := GradeFactor{ID: gradeFactorIDs[f], Graded: se.graded[f], Status: "no-data", Metrics: map[string]float64{}}
		if m, ok := se.metrics(f, i); ok {
			// Also kept while the value waits for its own history, so the card can show it.
			gf.Metrics = m.asMap()
		}
		switch {
		case se.noSource(f):
			gf.Status = "no-source"
		case !math.IsNaN(pcts[f]):
			p, b := pcts[f], basis[f]
			gf.Status, gf.Percentile, gf.Basis = "ok", &p, &b
		default:
			if n, wait, ok := se.pending(f, i); ok {
				gf.Status, gf.Remaining, gf.WaitFor = "accumulating", &n, &wait
			}
		}
		out[f] = gf
	}
	return out
}

// pending is how many more days factor f of day i, which has no percentile, is waiting for, and what
// for (see GradeFactor.WaitFor). ok is false when the input is missing rather than building up.
func (se *gradeSeries) pending(f, i int) (int, string, bool) {
	if !math.IsNaN(se.raw[f][i]) {
		have := 0
		for _, v := range se.raw[f][max(0, i+1-gradeOwnWindow) : i+1] {
			if !math.IsNaN(v) {
				have++
			}
		}
		return gradeMinOwn - have, "history", have < gradeMinOwn
	}
	switch f {
	case factorMomentum:
		return momentumLookback - i, "input", i < momentumLookback
	case factorFlow:
		at := se.flowAt[i]
		return flowLongDays - (at + 1), "input", at >= 0 && at+1 < flowLongDays
	case factorRevision:
		// The current source's snapshots have not reached revisionDays back yet.
		at := se.consAt[i]
		if at < 0 {
			return 0, "", false
		}
		first := at
		for first > 0 && se.cons[first-1].source == se.cons[at].source {
			first--
		}
		age := se.days[i] - se.cons[first].day
		return revisionDays - age, "input", age < revisionDays
	}
	return 0, "", false
}

// ownResult scores day i of se against its own past only.
func (se *gradeSeries) ownResult(i int) (gradeResult, bool) {
	c := se.ownComposite(i)
	if math.IsNaN(c) {
		return gradeResult{}, false
	}
	vals := make([]float64, 0, gradeOwnWindow)
	for j := max(0, i+1-gradeOwnWindow); j <= i; j++ {
		if v := se.ownComposite(j); !math.IsNaN(v) {
			vals = append(vals, v)
		}
	}
	if len(vals) < gradeMinOwn {
		return gradeResult{}, false
	}
	var pcts [gradeFactorCount]float64
	var basis [gradeFactorCount]string
	for f := range gradeFactorCount {
		pcts[f], basis[f] = se.ownPercentile(f, i), "history"
	}
	return gradeResult{score: percentileOf(c, vals), basis: "history", count: len(vals), factors: se.factorsOf(i, pcts, basis)}, true
}

// scoreDay scores every series with a candle on day, against the others as of day.
func scoreDay(all []*gradeSeries, day int) map[*gradeSeries]gradeResult {
	return scoreDayAmong(all, day, nil)
}

// percentileWith places x among vals with x added (percentileOf of vals and x).
func percentileWith(x float64, vals []float64) float64 {
	below, equal := 0, 1
	for _, v := range vals {
		if v < x {
			below++
		} else if v == x {
			equal++
		}
	}
	if len(vals) == 0 {
		return 0.5
	}
	return (float64(below) + float64(equal-1)/2) / float64(len(vals))
}

// scoreDayAmong is scoreDay with the cross-section limited to the series member names (nil: all of
// them). Every other series with a candle on day is placed among the members without moving them or
// the other outsiders: each factor value among the members' values with its own added, then its
// composite among the members' composites the same way. That is its rank had it joined alone, but for
// the members' composites, which are not made again with it (a score off by half a rank at most).
func scoreDayAmong(all []*gradeSeries, day int, member func(k int) bool) map[*gradeSeries]gradeResult {
	idx := make([]int, len(all))
	var universe, outside []int
	for k, se := range all {
		idx[k] = se.indexAt(day)
		if idx[k] >= 0 && day-se.days[idx[k]] > gradeStaleDays {
			idx[k] = -1
		}
		if idx[k] >= 0 && se.factorCount(idx[k]) >= se.minFactors {
			if member == nil || member(k) {
				universe = append(universe, k)
			} else {
				outside = append(outside, k)
			}
		}
	}
	out := map[*gradeSeries]gradeResult{}
	due := func(k int) bool { return idx[k] >= 0 && all[k].days[idx[k]] == day }
	ownAll := func() map[*gradeSeries]gradeResult {
		for k, se := range all {
			if due(k) {
				if r, ok := se.ownResult(idx[k]); ok {
					out[se] = r
				}
			}
		}
		return out
	}
	if len(universe) < gradeMinPeers {
		return ownAll()
	}

	pcts := make([][gradeFactorCount]float64, len(all))
	basis := make([][gradeFactorCount]string, len(all))
	for f := range gradeFactorCount {
		// Flows are two different measures (KR investor net buying, US short volume share), so they
		// are ranked within each market; the other factors across the set.
		bucket := func(k int) string {
			if f == factorFlow {
				return stockMarketOf(all[k].symbol)
			}
			return ""
		}
		vals := map[string][]float64{}
		for _, k := range universe {
			if v := all[k].raw[f][idx[k]]; !math.IsNaN(v) {
				vals[bucket(k)] = append(vals[bucket(k)], v)
			}
		}
		for _, k := range universe {
			i := idx[k]
			switch {
			case math.IsNaN(all[k].raw[f][i]):
				pcts[k][f] = math.NaN()
			case len(vals[bucket(k)]) >= gradeMinPeers:
				pcts[k][f], basis[k][f] = percentileOf(all[k].raw[f][i], vals[bucket(k)]), "peers"
			default:
				pcts[k][f], basis[k][f] = all[k].ownPercentile(f, i), "history"
			}
		}
		for _, k := range outside {
			i := idx[k]
			switch {
			case !due(k):
			case math.IsNaN(all[k].raw[f][i]):
				pcts[k][f] = math.NaN()
			case len(vals[bucket(k)])+1 >= gradeMinPeers:
				pcts[k][f], basis[k][f] = percentileWith(all[k].raw[f][i], vals[bucket(k)]), "peers"
			default:
				pcts[k][f], basis[k][f] = all[k].ownPercentile(f, i), "history"
			}
		}
	}
	comps := map[int]float64{}
	var vals []float64
	for _, k := range universe {
		if c := all[k].composite(pcts[k]); !math.IsNaN(c) {
			comps[k] = c
			vals = append(vals, c)
		}
	}
	if len(vals) < gradeMinPeers {
		return ownAll()
	}
	result := func(k int, c float64, score float64, count int) {
		rank := 1
		for _, v := range vals {
			if v > c {
				rank++
			}
		}
		out[all[k]] = gradeResult{score: score, basis: "peers", rank: rank, count: count,
			factors: all[k].factorsOf(idx[k], pcts[k], basis[k])}
	}
	for k, c := range comps {
		if due(k) {
			result(k, c, percentileOf(c, vals), len(vals))
		}
	}
	for _, k := range outside {
		if !due(k) {
			continue
		}
		if c := all[k].composite(pcts[k]); !math.IsNaN(c) {
			result(k, c, percentileWith(c, vals), len(vals)+1)
		}
	}
	return out
}

// updateGrades grades every stocks account after a candle collection (and after a consensus or
// fundamentals run that stored anything). Symbols stay out of the log.
func (s *Server) updateGrades(ctx context.Context, now time.Time) {
	s.gradesMu.Lock()
	defer s.gradesMu.Unlock()
	uids, err := s.stocksUsers(ctx)
	if err != nil {
		log.Printf("grades: stocks accounts: %v", err)
		return
	}
	rows, rebuilt, failed := 0, 0, 0
	for _, uid := range uids {
		n, again, err := s.updateUserGrades(ctx, uid, now)
		if err != nil {
			log.Printf("grades: %v", err)
			failed++
			continue
		}
		rows += n
		if again {
			rebuilt++
		}
	}
	log.Printf("grades: %d accounts, %d rebuilt, %d rows written, %d failed", len(uids), rebuilt, rows, failed)
}

// gradeSources are the factor sources with stored data for each tracked symbol, the build record of
// stock_grade_builds.
type gradeSources map[string][]string

// sources lists the factor sources with stored data for se, in a fixed order.
func (se *gradeSeries) sources() []string {
	out := []string{}
	if len(se.cons) > 0 {
		out = append(out, "consensus")
	}
	if len(se.fund) > 0 {
		out = append(out, "fundamentals")
	}
	if slices.ContainsFunc(se.fund, func(f gradeFundamentals) bool { return f.edgar }) {
		out = append(out, "fundamentals-edgar")
	}
	if len(se.flows) > 0 {
		out = append(out, "flows")
	}
	return out
}

// needsRebuild reports whether the stored rows of graded symbols must be recomputed: they came from
// another model (found false: rows without a build record, model 1), or a graded symbol now has a source
// it lacked when last graded. Sources of symbols without rows, and sources that went away, do not count.
func needsRebuild(found bool, model int, built, now gradeSources, graded map[string]bool) bool {
	if len(graded) == 0 {
		return false
	}
	if !found || model != gradeModel {
		return true
	}
	for sym := range graded {
		for _, src := range now[sym] {
			if !slices.Contains(built[sym], src) {
				return true
			}
		}
	}
	return false
}

// accountSymbols is the account's tracked symbols of both markets.
func (s *Server) accountSymbols(ctx context.Context, uid int64) ([]string, error) {
	all := []string{} // never nil: json.Marshal(nil) is null, which the prune's json_each matches nothing with
	for _, market := range []string{"KR", "US"} {
		got, err := s.userTrackedSymbols(ctx, uid, market)
		if err != nil {
			return nil, err
		}
		all = append(all, got...)
	}
	return all, nil
}

// updateUserGrades drops the rows of untracked symbols and of days past the kept span, rebuilds the rest
// when needsRebuild says so, then grades each tracked symbol's trading days after its newest stored row
// (from gradeHistoryDays ago at most) and records the build. An account with fewer than gradeMinPeers
// symbols is graded among the grade universe of each symbol's market (gradeGroups), whose sources
// then count for the rebuild too. It returns the number of rows written and whether the account was
// rebuilt.
func (s *Server) updateUserGrades(ctx context.Context, uid int64, now time.Time) (int, bool, error) {
	symbols, err := s.accountSymbols(ctx, uid)
	if err != nil {
		return 0, false, err
	}
	today := now.In(shared.Seoul)
	keepFrom := today.AddDate(0, 0, -gradeHistoryDays-gradeMonthDays).Format(shared.DateLayout)
	windowFrom := today.AddDate(0, 0, -gradeHistoryDays).Format(shared.DateLayout)
	loadFrom := today.AddDate(0, 0, -gradeCandleDays).Format(shared.DateLayout)
	list, err := json.Marshal(symbols)
	if err != nil {
		return 0, false, err
	}
	// The universe is shared market data, read before the account's transaction takes the connection.
	var universe []*gradeSeries
	if len(symbols) > 0 && len(symbols) < gradeMinPeers {
		if universe, err = s.loadUniverse(ctx, symbols, loadFrom); err != nil {
			return 0, false, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_grades WHERE user_id = ? AND
		(date < ? OR symbol NOT IN (SELECT value FROM json_each(?)))`, uid, keepFrom, string(list)); err != nil {
		return 0, false, err
	}
	type last struct {
		date  string
		grade int
	}
	stored := map[string]last{}
	rows, err := tx.QueryContext(ctx, `SELECT symbol, date, grade FROM stock_grades g WHERE user_id = ? AND
		date = (SELECT max(date) FROM stock_grades WHERE user_id = g.user_id AND symbol = g.symbol)`, uid)
	if err != nil {
		return 0, false, err
	}
	for rows.Next() {
		var sym string
		var l last
		if err := rows.Scan(&sym, &l.date, &l.grade); err != nil {
			rows.Close()
			return 0, false, err
		}
		stored[sym] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}

	var series []*gradeSeries
	sources := gradeSources{}
	for _, sym := range symbols {
		se, err := loadGradeSeries(ctx, tx, sym, loadFrom)
		if err != nil {
			return 0, false, err
		}
		series = append(series, se)
		sources[sym] = se.sources()
	}
	groups, inUniverse := gradeGroups(series, universe)

	var model int
	var builtJSON string
	err = tx.QueryRowContext(ctx, `SELECT model, sources FROM stock_grade_builds WHERE user_id = ?`, uid).Scan(&model, &builtJSON)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	built := gradeSources{}
	if found {
		if err := json.Unmarshal([]byte(builtJSON), &built); err != nil {
			return 0, false, err
		}
	}
	graded := map[string]bool{}
	for sym := range stored {
		graded[sym] = true
	}
	if inUniverse {
		// Universe stocks move the ranks too: one gaining its first candles (collected after the grades
		// ran, as on the first run with a universe) or a first consensus or fundamentals snapshot
		// rebuilds the account's rows, like a tracked symbol gaining a source.
		for _, se := range universe {
			src := se.sources()
			if len(se.days) > 0 {
				src = append([]string{"candles"}, src...)
			}
			sources[se.symbol] = src
			if len(stored) > 0 {
				graded[se.symbol] = true
			}
		}
	}
	rebuild := needsRebuild(found, model, built, sources, graded)
	if rebuild {
		if !found || model != gradeModel {
			// Rows of another model go to the archive instead of being lost: stock_grades then
			// holds one model only, and the replaced grades stay readable for a later comparison.
			if !found {
				model = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO stock_grade_archive
				(user_id, model, symbol, date, grade, score, basis, rank, count, factors)
				SELECT user_id, ?, symbol, date, grade, score, basis, rank, count, factors FROM stock_grades WHERE user_id = ?`,
				model, uid); err != nil {
				return 0, false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM stock_grades WHERE user_id = ?`, uid); err != nil {
			return 0, false, err
		}
		stored = map[string]last{}
	}

	days := map[int]bool{}
	for _, se := range series {
		from := max(windowFrom, stored[se.symbol].date)
		for i, d := range se.dates {
			if d >= from && d != stored[se.symbol].date {
				days[se.days[i]] = true
			}
		}
	}
	order := make([]int, 0, len(days))
	for d := range days {
		order = append(order, d)
	}
	slices.Sort(order)

	prev := map[string]*int{}
	for sym, l := range stored {
		g := l.grade
		prev[sym] = &g
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO stock_grades (user_id, symbol, date, grade, score, basis, rank, count, factors)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, false, err
	}
	defer stmt.Close()
	written := 0
	for _, day := range order {
		for se, r := range scoreGroups(groups, inUniverse, series, day) {
			date := se.dates[se.indexAt(day)]
			if date < windowFrom || date <= stored[se.symbol].date {
				continue
			}
			g := applyHysteresis(r.score, prev[se.symbol])
			prev[se.symbol] = &g
			factors, err := json.Marshal(r.factors)
			if err != nil {
				return 0, false, err
			}
			var rank any
			if r.rank > 0 {
				rank = r.rank
			}
			if _, err := stmt.ExecContext(ctx, uid, se.symbol, date, g, r.score, r.basis, rank, r.count, string(factors)); err != nil {
				return 0, false, err
			}
			written++
		}
	}
	record, err := json.Marshal(sources)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO stock_grade_builds (user_id, model, sources) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET model = excluded.model, sources = excluded.sources`, uid, gradeModel, string(record)); err != nil {
		return 0, false, err
	}
	return written, rebuild, tx.Commit()
}

// loadGradeSeries reads one symbol's candles, consensus, fundamentals and flows since from. Callers
// pass only the account's own tracked symbols, grade universe stocks or, for a preview, the one asked
// about.
func loadGradeSeries(ctx context.Context, q queryer, symbol, from string) (*gradeSeries, error) {
	in, err := loadGradeInputs(ctx, q, symbol, from)
	if err != nil {
		return nil, err
	}
	return newGradeSeries(symbol, in.candles, in.cons, in.fund, in.flows)
}

// gradeInputs are one symbol's candles, consensus, fundamentals and flows as the grades use them.
type gradeInputs struct {
	candles []gradeCandle
	cons    []gradeConsensus
	fund    []gradeFundamentals
	flows   []gradeFlow
}

// loadGradeInputs reads one symbol's stored grade inputs since from.
func loadGradeInputs(ctx context.Context, q queryer, symbol, from string) (gradeInputs, error) {
	var in gradeInputs
	var err error
	if in.candles, err = loadGradeCandles(ctx, q, symbol, from); err != nil {
		return in, err
	}
	if in.cons, err = loadGradeConsensus(ctx, q, symbol, from); err != nil {
		return in, err
	}
	snaps, err := fundamentalsSince(ctx, q, symbol, from)
	if err != nil {
		return in, err
	}
	if in.fund, err = gradeFundamentalsOf(snaps); err != nil {
		return in, err
	}
	if stockMarketOf(symbol) == "US" {
		in.flows, err = readShortVolume(ctx, q, symbol, from)
		return in, err
	}
	stored, err := readFlows(ctx, q, symbol, from)
	if err != nil {
		return in, err
	}
	in.flows, err = gradeFlowsOf(stored)
	return in, err
}

// loadGradeConsensus reads one symbol's stored consensus snapshots since from, oldest first.
func loadGradeConsensus(ctx context.Context, q queryer, symbol, from string) ([]gradeConsensus, error) {
	var cons []gradeConsensus
	rows, err := q.QueryContext(ctx, `SELECT date, source, target_price, eps_12m FROM stock_consensus
		WHERE symbol = ? AND date >= ? ORDER BY date`, symbol, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c gradeConsensus
		var date string
		if err := rows.Scan(&date, &c.source, &c.target, &c.eps); err != nil {
			return nil, err
		}
		if c.day, err = dayNumber(date); err != nil {
			return nil, err
		}
		cons = append(cons, c)
	}
	return cons, rows.Err()
}

// gradeFundamentalsOf takes the value and quality inputs of derived snapshots, oldest first.
func gradeFundamentalsOf(snaps []FundamentalsSnapshot) ([]gradeFundamentals, error) {
	fund := make([]gradeFundamentals, len(snaps))
	for k, f := range snaps {
		day, err := dayNumber(f.Date)
		if err != nil {
			return nil, err
		}
		fund[k] = gradeFundamentals{day: day, eps: f.EPS, roe: f.ROE, edgar: f.QuoteSource == edgarQuoteSource}
	}
	return fund, nil
}

// gradeFlowsOf takes the flow inputs of the rows, oldest first, that have the investor figures.
func gradeFlowsOf(rows []flowRow) ([]gradeFlow, error) {
	var flows []gradeFlow
	for _, r := range rows {
		if !r.hasInvestors() {
			continue
		}
		day, err := dayNumber(r.date)
		if err != nil {
			return nil, err
		}
		flows = append(flows, gradeFlow{day: day, net: *r.foreign + *r.institution, traded: *r.traded})
	}
	return flows, nil
}

// loadGradeCandles reads one symbol's stored daily candles since from, oldest first.
func loadGradeCandles(ctx context.Context, q queryer, symbol, from string) ([]gradeCandle, error) {
	var candles []gradeCandle
	rows, err := q.QueryContext(ctx, `SELECT date, high, close, volume FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ? AND date >= ? ORDER BY date`, symbol, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c gradeCandle
		if err := rows.Scan(&c.date, &c.high, &c.close, &c.volume); err != nil {
			return nil, err
		}
		candles = append(candles, c)
	}
	return candles, rows.Err()
}

// getStockGrades answers the newest stored grade of each symbol the session account tracks.
func (s *Server) getStockGrades(w http.ResponseWriter, r *http.Request, uid int64) {
	ctx := r.Context()
	symbols, err := s.accountSymbols(ctx, uid)
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out := StockGradeList{Grades: []StockGrade{}}
	for _, sym := range symbols {
		g, err := latestGrade(ctx, s.db, uid, sym)
		if err != nil {
			shared.InternalError(w, "read grades", err)
			return
		}
		if g != nil {
			out.Grades = append(out.Grades, *g)
		}
	}
	slices.SortStableFunc(out.Grades, func(a, b StockGrade) int {
		if a.Grade != b.Grade {
			return b.Grade - a.Grade
		}
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Symbol, b.Symbol)
	})
	shared.WriteJSON(w, http.StatusOK, out)
}

// latestGrade reads the newest grade of symbol with the grade a month before it, or nil.
func latestGrade(ctx context.Context, q queryer, uid int64, symbol string) (*StockGrade, error) {
	g := StockGrade{Symbol: symbol}
	var rank sql.NullInt64
	var factors string
	err := q.QueryRowContext(ctx, `SELECT date, grade, score, basis, rank, count, factors FROM stock_grades
		WHERE user_id = ? AND symbol = ? ORDER BY date DESC LIMIT 1`, uid, symbol).
		Scan(&g.Date, &g.Grade, &g.Score, &g.Basis, &rank, &g.Count, &factors)
	g.Strong = gradeStrong(symbol, g.Score)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rank.Valid {
		v := int(rank.Int64)
		g.Rank = &v
	}
	if err := json.Unmarshal([]byte(factors), &g.Factors); err != nil {
		return nil, err
	}
	if g.Grade < gradeTop {
		v := gradeLowerBound(g.Grade + 1)
		g.NextUp = &v
	}
	if g.Grade > -gradeTop {
		v := gradeFallBelow(g.Grade)
		g.FallBelow = &v
	}
	day, err := time.Parse(shared.DateLayout, g.Date)
	if err != nil {
		return nil, err
	}
	var p GradePoint
	err = q.QueryRowContext(ctx, `SELECT date, grade FROM stock_grades WHERE user_id = ? AND symbol = ? AND date <= ?
		ORDER BY date DESC LIMIT 1`, uid, symbol, day.AddDate(0, 0, -gradeMonthDays).Format(shared.DateLayout)).Scan(&p.Date, &p.Grade)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		dir := "same"
		if g.Grade > p.Grade {
			dir = "up"
		} else if g.Grade < p.Grade {
			dir = "down"
		}
		g.MonthAgo, g.Direction = &p, &dir
	}
	return &g, nil
}

// getStockGradeHistory answers the stored grades of one tracked symbol over gradeHistoryDays, oldest
// first. A symbol the account does not track answers no points.
func (s *Server) getStockGradeHistory(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	out := StockGradeHistory{Symbol: symbol, Points: []GradePoint{}}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	if !slices.Contains(tracked, symbol) {
		shared.WriteJSON(w, http.StatusOK, out)
		return
	}
	since := time.Now().In(shared.Seoul).AddDate(0, 0, -gradeHistoryDays).Format(shared.DateLayout)
	rows, err := s.db.QueryContext(r.Context(), `SELECT date, grade FROM stock_grades
		WHERE user_id = ? AND symbol = ? AND date >= ? ORDER BY date`, uid, symbol, since)
	if err != nil {
		shared.InternalError(w, "read grades", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var p GradePoint
		if err := rows.Scan(&p.Date, &p.Grade); err != nil {
			shared.InternalError(w, "read grades", err)
			return
		}
		out.Points = append(out.Points, p)
	}
	if err := rows.Err(); err != nil {
		shared.InternalError(w, "read grades", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
