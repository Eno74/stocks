package trading

import (
	"context"
	"fmt"
	"log"
	"math"
	"time"

	"stocks/internal/shared"
)

// The comparison of the paper books (docs/trading.md 14 '비교와 판정'): book A and book B over the
// trading days both have a day-end snapshot of since book B started, each measured from its own equity
// just before, and the owner's bar for making the trial the default.

const (
	// defaultABMinDays is how many trading days both books must have closed before their comparison
	// is a decision rather than a sample too short to judge: about three months.
	defaultABMinDays = 60
	// defaultBarDrawdownRise is how much deeper than the base's the trial's maximum drawdown may fall
	// and still pass the owner's bar: 5 percentage points.
	defaultBarDrawdownRise = 0.05
)

// OwnerBar is the owner's bar for making a trial the default (docs/trading.md 11 '해석할 때', decided
// 2026-12-21, return-seeking): a higher yearly return, a higher Sharpe ratio with it, and a maximum
// drawdown at most DrawdownRise (a fraction) deeper than the base's. MinDays is how many trading days
// the paper books' comparison needs before its verdict is a decision.
type OwnerBar struct {
	MinDays      int     `json:"minDays"`
	DrawdownRise float64 `json:"drawdownRise"`
}

// DefaultOwnerBar is the bar without STOCKS_TRADING_AB_MIN_DAYS and STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE.
var DefaultOwnerBar = OwnerBar{MinDays: defaultABMinDays, DrawdownRise: defaultBarDrawdownRise}

// OwnerBarFromEnv reads the bar: STOCKS_TRADING_AB_MIN_DAYS (1 to 2500 trading days) and
// STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE (0 to 100 percentage points). A value that does not read keeps
// its default and is a problem named by variable.
func OwnerBarFromEnv() (OwnerBar, []string) {
	bar := DefaultOwnerBar
	var problems []string
	days, ok := envInt("STOCKS_TRADING_AB_MIN_DAYS", defaultABMinDays, 1, 2500)
	if ok {
		bar.MinDays = days
	} else {
		problems = append(problems, "STOCKS_TRADING_AB_MIN_DAYS is not 1 to 2500: the default is kept")
	}
	rise, ok := envFloat("STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE", defaultBarDrawdownRise*100, 0, 100)
	if ok {
		bar.DrawdownRise = rise / 100
	} else {
		problems = append(problems, "STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE is not 0 to 100: the default is kept")
	}
	return bar, problems
}

// BarMetrics is what the bar reads of a run, as fractions but the ratio: its yearly return, its yearly
// Sharpe ratio and its maximum drawdown.
type BarMetrics struct {
	CAGR        float64
	Sharpe      float64
	MaxDrawdown float64
}

// BarVerdict is the bar applied to a trial against its base: ReturnGain how much higher the trial's
// yearly return is, SharpeGain how much higher its Sharpe ratio, DrawdownRise how much deeper its
// maximum drawdown (fractions but the ratio; negative where the trial is lower or shallower) and
// DrawdownLimit the deepening the bar allows. Pass needs both gains above 0 and the rise within the limit.
type BarVerdict struct {
	ReturnGain    float64 `json:"returnGain"`
	SharpeGain    float64 `json:"sharpeGain"`
	DrawdownRise  float64 `json:"drawdownRise"`
	DrawdownLimit float64 `json:"drawdownLimit"`
	Pass          bool    `json:"pass"`
}

// Judge applies the bar to a trial against its base.
func (b OwnerBar) Judge(base, trial BarMetrics) BarVerdict {
	v := BarVerdict{ReturnGain: trial.CAGR - base.CAGR, SharpeGain: trial.Sharpe - base.Sharpe,
		DrawdownRise: trial.MaxDrawdown - base.MaxDrawdown, DrawdownLimit: b.DrawdownRise}
	v.Pass = v.ReturnGain > 0 && v.SharpeGain > 0 && v.DrawdownRise <= v.DrawdownLimit+1e-12
	return v
}

// BookDecision is what the bar says of book B over the compared days: adopt it (shown only; no setting
// changes), keep book A's rules, or too early to tell before MinDays.
type BookDecision string

const (
	DecideAdopt BookDecision = "adopt"
	DecideKeep  BookDecision = "keep"
	DecideEarly BookDecision = "early"
)

// decisionText is a decision in the owner's words.
var decisionText = map[BookDecision]string{DecideAdopt: "B 채택", DecideKeep: "유지", DecideEarly: "판단 이르다"}

// Decide is the decision on a trial that ran days trading days beside its base and got the verdict v.
func (b OwnerBar) Decide(days int, v BarVerdict) BookDecision {
	switch {
	case days < b.MinDays:
		return DecideEarly
	case v.Pass:
		return DecideAdopt
	default:
		return DecideKeep
	}
}

// Text is the bar in the owner's words, as the summaries head their verdict.
func (b OwnerBar) Text() string {
	return fmt.Sprintf("연수익↑·샤프↑, 최대 낙폭 +%.3g%%p 이내, 최소 %d거래일", b.DrawdownRise*100, b.MinDays)
}

// Metrics is what the bar reads of the run.
func (r BacktestResult) Metrics() BarMetrics {
	return BarMetrics{CAGR: r.CAGR, Sharpe: r.Sharpe, MaxDrawdown: r.MaxDrawdown}
}

// BookRecord is one book over the compared days, as fractions but the ratios: Return the equity at the
// last day over the equity just before the first, CAGR that return a year, MaxDrawdown the deepest fall
// from a high, Volatility the yearly standard deviation of the daily returns, Sharpe, Sortino and Calmar
// the yearly ratios of the backtest (ratios), and Turnover half the won traded over the mean equity, a
// year. Orders counts the fills' intents. Halt is the book's halt state now.
type BookRecord struct {
	Book        BookID  `json:"book"`
	Halt        Halt    `json:"halt"`
	Return      float64 `json:"return"`
	CAGR        float64 `json:"cagr"`
	MaxDrawdown float64 `json:"maxDrawdown"`
	Volatility  float64 `json:"volatility"`
	Sharpe      float64 `json:"sharpe"`
	Sortino     float64 `json:"sortino"`
	Calmar      float64 `json:"calmar"`
	Turnover    float64 `json:"turnover"`
	Orders      int     `json:"orders"`
}

// Metrics is what the bar reads of the book.
func (r BookRecord) Metrics() BarMetrics {
	return BarMetrics{CAGR: r.CAGR, Sharpe: r.Sharpe, MaxDrawdown: r.MaxDrawdown}
}

// HeldRecord is the benchmark over the compared days beside the books: Symbol bought whole at the last
// close before the first day and held, its distributions reinvested after their tax (heldGrowth). VersusA
// and VersusB are the bar applied to each book against it, shown only.
type HeldRecord struct {
	Symbol      string     `json:"symbol"`
	Return      float64    `json:"return"`
	CAGR        float64    `json:"cagr"`
	MaxDrawdown float64    `json:"maxDrawdown"`
	Volatility  float64    `json:"volatility"`
	Sharpe      float64    `json:"sharpe"`
	Sortino     float64    `json:"sortino"`
	Calmar      float64    `json:"calmar"`
	VersusA     BarVerdict `json:"versusA"`
	VersusB     BarVerdict `json:"versusB"`
}

// Metrics is what the bar reads of the benchmark.
func (r HeldRecord) Metrics() BarMetrics {
	return BarMetrics{CAGR: r.CAGR, Sharpe: r.Sharpe, MaxDrawdown: r.MaxDrawdown}
}

// Comparison is book A against book B over the trading days From to To (Days of them) both closed since
// book B started. Enough is whether Days reaches MinDays (STOCKS_TRADING_AB_MIN_DAYS): before that the
// numbers are a sample too short to judge, Verdict is a reading only and Decision is early. Trial names
// what book B's adjuster is ("" for none). Held is the benchmark over the same days; nil without its
// closes. Curve is the two books' equity, and the benchmark's, at each compared day over their own just
// before From (1 is where each started the comparison).
type Comparison struct {
	From     string       `json:"from"`
	To       string       `json:"to"`
	Days     int          `json:"days"`
	MinDays  int          `json:"minDays"`
	Enough   bool         `json:"enough"`
	Trial    string       `json:"trial"`
	A        BookRecord   `json:"a"`
	B        BookRecord   `json:"b"`
	Held     *HeldRecord  `json:"held"`
	Verdict  BarVerdict   `json:"verdict"`
	Decision BookDecision `json:"decision"`
	Curve    []BooksPoint `json:"curve"`
}

// BooksPoint is the two books' equity at the close of Date over each one's base, as the comparison
// measures them, and the benchmark's (nil without its closes).
type BooksPoint struct {
	Date string   `json:"date"`
	A    float64  `json:"a"`
	B    float64  `json:"b"`
	Held *float64 `json:"held"`
}

// allDays is a trading day after every stored one: equityCurve stops before it.
const allDays = "9999-12-31"

// closes are the account's day-end equity points of a's book (equityCurve: the start, then each
// snapshot) and its fills.
func (a *API) closes(ctx context.Context) ([]curvePointJSON, []fill, error) {
	started, err := a.ledger.started(ctx)
	if err != nil || started.IsZero() {
		return nil, nil, err
	}
	broker := a.broker()
	begin := tradingDay(started)
	rows, err := a.ledger.PnL(ctx, broker, begin, allDays)
	if err != nil {
		return nil, nil, fmt.Errorf("daily profit: %w", err)
	}
	books, fills, err := a.ledger.books(ctx, broker)
	if err != nil {
		return nil, nil, err
	}
	latest := map[string]float64{}
	for _, row := range rows {
		latest[row.Sleeve] = row.Capital
	}
	capital := 0.0
	for _, c := range latest {
		capital += c
	}
	if !(capital > 0) {
		return nil, fills, nil
	}
	all := func(string) bool { return true }
	return equityCurve(begin, allDays, capital, rows, all, sleevesOf(books, allSleeves(books)...), bookJSON{}), fills, nil
}

// trialAPI reads book B's ledger and engine as a reads book A's; nil without a book B in this process.
func (a *API) trialAPI() *API {
	b := a.engine.Trial()
	if b == nil {
		return nil
	}
	return &API{ledger: b.ledger, engine: b, ref: a.ref, now: a.now}
}

// Compare is the comparison of the books up to the trading day to ("" for every day); nil without a
// book B in this process or before both have closed a day since it started.
func (a *API) Compare(ctx context.Context, to string) (*Comparison, error) {
	if a.engine == nil {
		return nil, nil
	}
	t := a.trialAPI()
	if t == nil {
		return nil, nil
	}
	if to == "" {
		to = allDays
	}
	type side struct {
		api    *API
		points []curvePointJSON
		fills  []fill
		halt   Halt
	}
	sides := [2]side{{api: a}, {api: t}}
	for i := range sides {
		s := &sides[i]
		var err error
		if s.points, s.fills, err = s.api.closes(ctx); err != nil {
			return nil, fmt.Errorf("book %s: %w", s.api.ledger.book, err)
		}
		st, err := s.api.ledger.State(ctx)
		if err != nil {
			return nil, err
		}
		s.halt = st.Halt
	}
	closed := func(points []curvePointJSON) map[string]float64 {
		out := map[string]float64{}
		for _, p := range points {
			if p.Kind == pointClose && p.Date <= to {
				out[p.Date] = p.Equity
			}
		}
		return out
	}
	// The compared days are the ones both closed from book B's first close on.
	ours, theirs := closed(sides[0].points), closed(sides[1].points)
	var days []string
	for _, p := range sides[1].points {
		if _, ok := ours[p.Date]; ok && p.Kind == pointClose && p.Date <= to {
			days = append(days, p.Date)
		}
	}
	if len(days) == 0 {
		return nil, nil
	}
	first, _ := time.ParseInLocation(shared.DateLayout, days[0], shared.Seoul)
	last, _ := time.ParseInLocation(shared.DateLayout, days[len(days)-1], shared.Seoul)
	years := last.AddDate(0, 0, 1).Sub(first).Hours() / 24 / 365.25
	start, end := first.Add(dayStartHour*time.Hour), last.AddDate(0, 0, 1).Add(dayStartHour*time.Hour)
	bar := a.bar()
	out := &Comparison{From: days[0], To: days[len(days)-1], Days: len(days), MinDays: bar.MinDays, Curve: make([]BooksPoint, len(days))}
	for j, d := range days {
		out.Curve[j].Date = d
	}
	out.Enough = out.Days >= out.MinDays
	if adj, ok := t.engine.cfg.Adjuster.(interface{ Source() string }); ok {
		out.Trial = adj.Source()
	}
	for i, s := range sides {
		// The base is the book's equity just before the first compared day: its last close before it,
		// its capital without one.
		base := s.points[0].Equity
		for _, p := range s.points {
			if p.Kind == pointClose && p.Date < days[0] {
				base = p.Equity
			}
		}
		of := ours
		if i == 1 {
			of = theirs
		}
		equity := make([]float64, len(days))
		mean := 0.0
		for j, d := range days {
			equity[j] = of[d] / base
			mean += of[d] / float64(len(days))
			if i == 0 {
				out.Curve[j].A = equity[j]
			} else {
				out.Curve[j].B = equity[j]
			}
		}
		r := BookRecord{Book: s.api.ledger.book, Halt: s.halt, Return: equity[len(equity)-1] - 1}
		r.CAGR, r.MaxDrawdown, r.Volatility = curve(1, equity, years)
		r.Sharpe, r.Sortino, r.Calmar = ratios(1, equity, years, r.CAGR, r.MaxDrawdown)
		traded := 0.0
		intents := map[int64]bool{}
		for _, f := range s.fills {
			if !f.at.Before(start) && f.at.Before(end) {
				traded += f.quantity * f.price * f.fx
				intents[f.intentID] = true
			}
		}
		r.Orders = len(intents)
		if mean > 0 && years > 0 {
			r.Turnover = traded / 2 / mean / years
		}
		if i == 0 {
			out.A = r
		} else {
			out.B = r
		}
	}
	out.Verdict = bar.Judge(out.A.Metrics(), out.B.Metrics())
	out.Decision = bar.Decide(out.Days, out.Verdict)
	if err := a.held(ctx, out, first, years, bar); err != nil {
		return nil, err
	}
	return out, nil
}

// held puts the benchmark over c's days into c; first is the first day and years how long they span.
func (a *API) held(ctx context.Context, c *Comparison, first time.Time, years float64, bar OwnerBar) error {
	symbol := benchmarkSymbol(a.engine.cfg.Sleeves)
	if symbol == "" || a.engine.cfg.Daily == nil {
		return nil
	}
	closes, ds, err := a.benchmarkData(ctx, symbol, first)
	if err != nil {
		return err
	}
	growth := heldGrowth(closes, ds, c.From)
	if growth == nil {
		return nil
	}
	equity := make([]float64, len(c.Curve))
	for i := range c.Curve {
		equity[i] = growth(c.Curve[i].Date)
		c.Curve[i].Held = &equity[i]
	}
	r := HeldRecord{Symbol: symbol, Return: equity[len(equity)-1] - 1}
	r.CAGR, r.MaxDrawdown, r.Volatility = curve(1, equity, years)
	r.Sharpe, r.Sortino, r.Calmar = ratios(1, equity, years, r.CAGR, r.MaxDrawdown)
	r.VersusA, r.VersusB = bar.Judge(r.Metrics(), c.A.Metrics()), bar.Judge(r.Metrics(), c.B.Metrics())
	c.Held = &r
	return nil
}

// bar is the API's bar, the default where Bar is unset.
func (a *API) bar() OwnerBar {
	if a.Bar == (OwnerBar{}) {
		return DefaultOwnerBar
	}
	return a.Bar
}

// summaryText is the lines of book B's daily summary: rates only, no won amount or symbol.
func (c *Comparison) summaryText() string {
	// yearly is a figure made yearly; left out of a sample too short to judge, as on the screen.
	yearly := func(format string, v float64) string {
		if !c.Enough {
			return ""
		}
		return fmt.Sprintf(format, v)
	}
	line := func(r BookRecord) string {
		return fmt.Sprintf("장부 %s: 누적 %s%s, 최대 낙폭 %.2f%%, 변동성 %.2f%%, 샤프 %.2f, 소르티노 %.2f%s, 회전율 %.2f, 상태 %s",
			r.Book, percentText(r.Return*100), yearly(", 연수익 %+.2f%%", r.CAGR*100), math.Abs(r.MaxDrawdown)*100, r.Volatility*100,
			r.Sharpe, r.Sortino, yearly(", 칼마 %.2f", r.Calmar), r.Turnover, haltText[r.Halt])
	}
	short := ""
	if !c.Enough {
		short = fmt.Sprintf(" (표본 부족: %d일 / 최소 %d일, 참고만)", c.Days, c.MinDays)
	}
	held, versus := "", ""
	if h := c.Held; h != nil {
		held = fmt.Sprintf("\nS&P 500 ETF 보유: 누적 %s%s, 최대 낙폭 %.2f%%, 변동성 %.2f%%, 샤프 %.2f, 소르티노 %.2f%s",
			percentText(h.Return*100), yearly(", 연수익 %+.2f%%", h.CAGR*100), h.MaxDrawdown*100, h.Volatility*100, h.Sharpe, h.Sortino,
			yearly(", 칼마 %.2f", h.Calmar))
		versus = "\n장부 B를 S&P 500 ETF 보유와 견주면(참고): " + h.VersusB.Text(c.Enough)
	}
	return fmt.Sprintf("%s ~ %s (%d거래일)\n%s\n%s%s\n판정(%s): %s · %s%s%s", c.From, c.To, c.Days, line(c.A), line(c.B), held,
		OwnerBar{MinDays: c.MinDays, DrawdownRise: c.Verdict.DrawdownLimit}.Text(), decisionText[c.Decision], c.Verdict.Text(c.Enough), short, versus)
}

// Text is the verdict's figures in the owner's words: "연수익 +1.20%p · 샤프 +0.15 · 최대 낙폭 +2.00%p(허용 +5%p) → 통과".
// A sample too short to judge (enough false) says neither the yearly return nor whether it passes.
func (v BarVerdict) Text(enough bool) string {
	rest := fmt.Sprintf("샤프 %+.2f · 최대 낙폭 %+.2f%%p(허용 +%.3g%%p)", v.SharpeGain, v.DrawdownRise*100, v.DrawdownLimit*100)
	if !enough {
		return rest
	}
	pass := "미통과"
	if v.Pass {
		pass = "통과"
	}
	return fmt.Sprintf("연수익 %+.2f%%p · %s → %s", v.ReturnGain*100, rest, pass)
}

// trialSummary is what book B's engine calls once its trading day is snapshot: the one alert of book
// B, the comparison so far in the trading channel.
func (a *API) trialSummary(ctx context.Context, _ string, now time.Time) {
	c, err := a.Compare(ctx, "")
	if err != nil {
		log.Printf("trading: book B's daily summary: %v", err)
		return
	}
	if c != nil {
		a.alerts.send("장부 B 일일 요약", c.summaryText(), colorResume, now, false)
	}
}
