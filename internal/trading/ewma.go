package trading

import (
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"

	"stocks/internal/shared"
)

// The EWMA cut of the dual momentum's new buys (docs/trading.md 14 'EWMA 축소'): at each month end the
// picks' volatility is forecast from their daily closes up to that month end, weighted exponentially,
// and when it is above a fixed target the shares the sleeve buys new that month are cut to
// target/forecast, never below AdjustMin. It only sizes new buys through the adjustment hook
// (adjust.go): what is held stays, sales follow the momentum rules alone, and what the cut leaves
// unbought stays in the sleeve as won (the sweep sleeve does not take it).

// The defaults of the cut, fixed before the trial: the RiskMetrics daily decay over about three months
// of sessions against a yearly volatility of 15%.
const (
	defaultEWMATarget = 0.15
	defaultEWMALambda = 0.94
	defaultEWMADays   = 60
	// sessionsPerYear turns a daily volatility into a yearly one.
	sessionsPerYear = 252
)

// EWMAAdjuster cuts the new buys of the dual momentum sleeves it names. Target is the yearly
// volatility the buys are sized for, Lambda the weight a session's squared return keeps each session
// after it, and Days how many sessions of returns up to the month end it reads.
type EWMAAdjuster struct {
	Target float64
	Lambda float64
	Days   int
	// Sleeves are the sleeves it adjusts, with their strategies: the picks are theirs.
	Sleeves map[string]DualMomentum
}

// NewEWMAAdjuster is the adjuster of the dual momentum sleeves among sleeves; nil when there is none.
func NewEWMAAdjuster(sleeves []Sleeve, target, lambda float64, days int) *EWMAAdjuster {
	a := &EWMAAdjuster{Target: target, Lambda: lambda, Days: days, Sleeves: map[string]DualMomentum{}}
	for _, s := range sleeves {
		if m, ok := s.Strategy.(DualMomentum); ok {
			a.Sleeves[s.ID] = m
		}
	}
	if len(a.Sleeves) == 0 {
		return nil
	}
	return a
}

// Source names the adjuster, its version and its parameters: what a decision record keeps.
func (a *EWMAAdjuster) Source() string {
	return fmt.Sprintf("ewma/1 target=%g lambda=%g days=%d", a.Target, a.Lambda, a.Days)
}

// ewmaVolatility is the yearly volatility forecast from the last days daily returns of closes dated end
// or before (oldest first): the exponentially weighted mean of their squares, the newest weighing
// 1-lambda and each one before it lambda times the one after, started at the first return's square.
// ok is false with fewer than days returns or a close that is not above 0.
func ewmaVolatility(closes []Close, end string, lambda float64, days int) (float64, bool) {
	n := len(closes)
	for n > 0 && closes[n-1].Date > end {
		n--
	}
	if days < 1 || n < days+1 {
		return 0, false
	}
	window := closes[n-days-1 : n]
	variance := 0.0
	for i := 1; i < len(window); i++ {
		if !(window[i-1].Close > 0) || !(window[i].Close > 0) {
			return 0, false
		}
		r := math.Log(window[i].Close / window[i-1].Close)
		if i == 1 {
			variance = r * r
			continue
		}
		variance = lambda*variance + (1-lambda)*r*r
	}
	return math.Sqrt(variance * sessionsPerYear), true
}

// Adjust is the cut of sleeve's new buys this month: the target over the mean forecast volatility of the
// candidates its strategy picks on s, keyed by the month end the forecast was made at. It adjusts
// nothing for a sleeve it does not name, a decision that picks no candidate, or a pick without enough
// closes to forecast from.
func (a *EWMAAdjuster) Adjust(sleeve string, s Snapshot) Adjustment {
	m, ok := a.Sleeves[sleeve]
	if !ok || !(a.Target > 0) {
		return Adjustment{}
	}
	end, ok := monthEnd(s.Calendar, s.Now)
	if !ok {
		return Adjustment{}
	}
	key := end.Format(shared.DateLayout)
	sum, picks := 0.0, 0
	for _, t := range m.Decide(s).Targets {
		if t.Symbol == m.Cash || !(t.Value > s.Holdings[t.Symbol]) {
			continue
		}
		v, ok := ewmaVolatility(s.Daily[t.Symbol], key, a.Lambda, a.Days)
		if !ok {
			return Adjustment{}
		}
		sum += v
		picks++
	}
	if picks == 0 {
		return Adjustment{}
	}
	// Whole hundredths: a later revision of the stored closes (a distribution re-adjusts them) seldom
	// moves the multiplier, which would start the month's cut over from what is held by then.
	multiplier := 1.0
	if forecast := sum / float64(picks); forecast > a.Target {
		multiplier = math.Max(AdjustMin, math.Round(a.Target/forecast*100)/100)
	}
	return Adjustment{Multiplier: multiplier, Source: a.Source(), Key: key}
}

// EWMAFromEnv is the EWMA adjuster of sleeves with the parameters of STOCKS_TRADING_B_EWMA_TARGET (a
// yearly volatility, 0.01 to 2), STOCKS_TRADING_B_EWMA_LAMBDA (0.5 to 0.999) and
// STOCKS_TRADING_B_EWMA_DAYS (10 to 250), each its default when empty; nil without a dual momentum
// sleeve. A variable that does not read keeps its default and is a problem named by variable.
func EWMAFromEnv(sleeves []Sleeve) (*EWMAAdjuster, []string) {
	var problems []string
	target, ok := envFloat(bookBPrefix+"EWMA_TARGET", defaultEWMATarget, 0.01, 2)
	if !ok {
		target, problems = defaultEWMATarget, append(problems, bookBPrefix+"EWMA_TARGET is not 0.01 to 2: the default is kept")
	}
	lambda, ok := envFloat(bookBPrefix+"EWMA_LAMBDA", defaultEWMALambda, 0.5, 0.999)
	if !ok {
		lambda, problems = defaultEWMALambda, append(problems, bookBPrefix+"EWMA_LAMBDA is not 0.5 to 0.999: the default is kept")
	}
	days, ok := envInt(bookBPrefix+"EWMA_DAYS", defaultEWMADays, 10, 250)
	if !ok {
		days, problems = defaultEWMADays, append(problems, bookBPrefix+"EWMA_DAYS is not 10 to 250: the default is kept")
	}
	return NewEWMAAdjuster(sleeves, target, lambda, days), problems
}

// TrialFromEnv reads book B (docs/trading.md 14): on reports whether STOCKS_TRADING_BOOK_B asks for it
// (on, 1 or true; empty or off: no), and trial is cfg with book B's own settings. Its sleeves read
// STOCKS_TRADING_B_SLEEVES and each kind's STOCKS_TRADING_B_* twin (bookBEnv), so an unset twin keeps
// book A's value; its adjuster is the EWMA cut unless STOCKS_TRADING_B_ADJUST is off. watch are the
// stocks sleeve's default candidates. Its own are also STOCKS_TRADING_B_REINVEST (Config.Compound),
// STOCKS_TRADING_B_ROUND (Config.Round) and the caps of bookBCaps. Problems are named by variable only;
// a value of STOCKS_TRADING_BOOK_B that does not read keeps book B off.
func TrialFromEnv(cfg Config, watch []string) (trial Config, on bool, problems []string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STOCKS_TRADING_BOOK_B"))) {
	case "", "off", "0", "false":
		return Config{}, false, nil
	case "on", "1", "true":
	default:
		return Config{}, false, []string{"STOCKS_TRADING_BOOK_B is not on or off: book B is off"}
	}
	trial = cfg
	trial.Alerts, trial.Adjuster = nil, nil
	trial.Sleeves, problems = sleevesFrom(bookBEnv("STOCKS_TRADING_SLEEVES"), watch, bookBEnv)
	if n := KeepCandidates(trial.Sleeves, func(c string) bool { return cfg.Universe[c] }); n > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS lacks %d candidates of the stocks sleeve: they are left out", n))
	}
	PricePools(trial.Sleeves, poolCapital(cfg.Caps))
	outside := 0
	for _, s := range SleeveSymbols(trial.Sleeves) {
		if !cfg.Universe[s] {
			outside++
		}
	}
	if outside > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS lacks %d symbols the sleeves read: their orders are refused", outside))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(bookBPrefix + "ADJUST"))) {
	case "", "ewma":
		a, more := EWMAFromEnv(trial.Sleeves)
		problems = append(problems, more...)
		if a != nil {
			trial.Adjuster = a
		}
	case "off":
	default:
		problems = append(problems, bookBPrefix+"ADJUST is not ewma or off: book B adjusts nothing")
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(bookBPrefix + "REINVEST"))) {
	case "", "off":
	case "on":
		trial.Compound = true
	default:
		problems = append(problems, bookBPrefix+"REINVEST is not on or off: book B reinvests nothing")
	}
	round, ok := envInt(bookBPrefix+"ROUND", 0, 1, 10_000)
	if !ok {
		round, problems = 0, append(problems, bookBPrefix+"ROUND is not 1 to 10000: book B stays in its round")
	}
	trial.Round = round
	trial.Caps = maps.Clone(cfg.Caps)
	for _, key := range bookBCaps {
		name := bookBPrefix + "MAX_" + strings.ToUpper(key)
		v, ok := envFloat(name, -1, 0, 1)
		switch {
		case !ok || v == 0:
			problems = append(problems, name+" is not above 0 to 1: book A's limit is kept")
		case v > 0:
			trial.Caps[key] = v
		}
	}
	for _, key := range limitOrder {
		if name := bookBPrefix + "MAX_" + strings.ToUpper(key); !slices.Contains(bookBCaps, key) && strings.TrimSpace(os.Getenv(name)) != "" {
			problems = append(problems, name+" is not read: book B keeps book A's limit")
		}
	}
	return trial, true, problems
}

// bookBCaps are the only limits book B may have of its own, wider than book A's too
// (STOCKS_TRADING_B_MAX_<KEY>): it places no real order. Every other limit is book A's.
var bookBCaps = []string{LimitDrawdown, LimitPositionWeight}
