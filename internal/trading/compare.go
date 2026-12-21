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

// barReturnPerDrawdown is the owner's bar (docs/trading.md 11, decided 2026-12-21): each percentage
// point the maximum drawdown falls by may cost up to this many points of yearly return.
const barReturnPerDrawdown = 0.5

// BarVerdict is the owner's bar applied to a trial against its base, as fractions: DrawdownGain how
// much smaller the trial's maximum drawdown is, ReturnCost how much lower its yearly return, Allowed
// the cost the gain pays for. Pass needs a drawdown that fell and a cost within Allowed: a trial that
// does not cut the drawdown does not pass, whatever it earns.
type BarVerdict struct {
	DrawdownGain float64 `json:"drawdownGain"`
	ReturnCost   float64 `json:"returnCost"`
	Allowed      float64 `json:"allowed"`
	Pass         bool    `json:"pass"`
}

// JudgeBar applies the owner's bar to a trial's yearly return and maximum drawdown against the base's.
func JudgeBar(baseCAGR, baseDrawdown, trialCAGR, trialDrawdown float64) BarVerdict {
	v := BarVerdict{DrawdownGain: baseDrawdown - trialDrawdown, ReturnCost: baseCAGR - trialCAGR}
	v.Allowed = barReturnPerDrawdown * v.DrawdownGain
	v.Pass = v.DrawdownGain > 0 && v.ReturnCost <= v.Allowed+1e-12
	return v
}

// BookRecord is one book over the compared days, as fractions: Return the equity at the last day over
// the equity just before the first, CAGR that return a year, MaxDrawdown the deepest fall from a high,
// Volatility the yearly standard deviation of the daily returns and Turnover half the won traded over
// the mean equity, a year. Orders counts the fills' intents. Halt is the book's halt state now.
type BookRecord struct {
	Book        BookID  `json:"book"`
	Halt        Halt    `json:"halt"`
	Return      float64 `json:"return"`
	CAGR        float64 `json:"cagr"`
	MaxDrawdown float64 `json:"maxDrawdown"`
	Volatility  float64 `json:"volatility"`
	Turnover    float64 `json:"turnover"`
	Orders      int     `json:"orders"`
}

// Comparison is book A against book B over the trading days From to To (Days of them) both closed since
// book B started. Enough is whether Days reaches MinDays (STOCKS_TRADING_AB_MIN_DAYS): before that the
// numbers are a sample too short to judge and Verdict is shown as a reading only. Trial names what book
// B's adjuster is ("" for none).
type Comparison struct {
	From    string     `json:"from"`
	To      string     `json:"to"`
	Days    int        `json:"days"`
	MinDays int        `json:"minDays"`
	Enough  bool       `json:"enough"`
	Trial   string     `json:"trial"`
	A       BookRecord `json:"a"`
	B       BookRecord `json:"b"`
	Verdict BarVerdict `json:"verdict"`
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
	fills, err := a.ledger.fills(ctx, broker)
	if err != nil {
		return nil, nil, fmt.Errorf("fills: %w", err)
	}
	books := replay(fills)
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
	return &API{ledger: b.ledger, engine: b, session: a.session, now: a.now}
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
	out := &Comparison{From: days[0], To: days[len(days)-1], Days: len(days), MinDays: a.abMinDays()}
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
		}
		r := BookRecord{Book: s.api.ledger.book, Halt: s.halt, Return: equity[len(equity)-1] - 1}
		r.CAGR, r.MaxDrawdown, r.Volatility = curve(1, equity, years)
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
	out.Verdict = JudgeBar(out.A.CAGR, out.A.MaxDrawdown, out.B.CAGR, out.B.MaxDrawdown)
	return out, nil
}

// abMinDays is how many compared days a judgment needs.
func (a *API) abMinDays() int {
	if a.MinDays > 0 {
		return a.MinDays
	}
	return defaultABMinDays
}

// percentText writes a fraction as a signed percentage.
func percentText(v float64) string { return fmt.Sprintf("%+.2f%%", v*100) }

// summaryText is the lines of book B's daily summary: rates only, no won amount or symbol.
func (c *Comparison) summaryText() string {
	verdict := "통과"
	if !c.Verdict.Pass {
		verdict = "미통과"
	}
	if !c.Enough {
		verdict += fmt.Sprintf(" (표본 부족: %d일 / 최소 %d일, 참고만)", c.Days, c.MinDays)
	}
	line := func(r BookRecord) string {
		return fmt.Sprintf("장부 %s: 누적 %s, 최대 낙폭 %.2f%%, 변동성 %.2f%%, 회전율 %.2f, 상태 %s", r.Book, percentText(r.Return),
			math.Abs(r.MaxDrawdown)*100, r.Volatility*100, r.Turnover, haltText[r.Halt])
	}
	return fmt.Sprintf("%s ~ %s (%d거래일)\n%s\n%s\n판정(낙폭 1%%p 개선당 연수익 0.5%%p 양보): %s", c.From, c.To, c.Days, line(c.A), line(c.B), verdict)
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
