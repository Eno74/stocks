package trading

import (
	"context"
	"time"
)

// Strategy turns a snapshot into a decision (docs/trading.md 2, 9). Decide must be a pure function of
// the snapshot: the same function over stored data is a backtest, over live quotes paper or live
// trading. The engine quotes Symbols every tick, moves each target's symbol to its target through
// orders, and leaves the symbols no target names alone.
type Strategy interface {
	Name() string
	// Version goes up whenever the rules change, so signals of different rules stay apart.
	Version() int
	// Symbols are the symbols the strategy reads: the engine quotes them and reads their daily closes
	// and earnings for the snapshot.
	Symbols() []string
	Decide(s Snapshot) Decision
}

// Snapshot is what a strategy judges. Holdings and Cost are the sleeve's own, from the ledger's fills
// (open orders not counted); amounts are in won.
type Snapshot struct {
	Now time.Time
	// Quotes are the quotes of the strategy's symbols the engine could read this tick.
	Quotes map[string]Quote
	// Holdings are the sleeve's shares by symbol, Cost their won cost on the average cost method.
	Holdings map[string]float64
	Cost     map[string]float64
	// Capital is the sleeve's capital in won (0 when the capital limit is unset): its weight of the
	// account's, plus the leftovers of the other sleeves for the sweep sleeve. PositionWeight is the
	// most one symbol may be of it at market value (the sleeve's position_weight limit, 0 when unset).
	Capital        float64
	PositionWeight float64
	// USDKRW is the won per dollar of the tick, 0 when no dollar symbol needed it.
	USDKRW float64
	// Started is when the engine first ran on this ledger (its first saved trading state).
	Started time.Time
	// Daily holds each symbol's total-return daily closes (dividends reinvested), oldest first, from
	// about dailySpan before Now; a symbol without stored closes is missing.
	Daily map[string][]Close
	// Earnings are the stored quarterly earnings reports of the strategy's symbols that have both an
	// estimate and a reported EPS, in no particular order.
	Earnings []Earnings
	// Calendar says which days have a regular session; nil (the engine) is the holiday tables.
	Calendar Calendar
}

// Calendar reports whether market ("KR" or "US") has a regular session on the local date of day (day
// in that market's location). A backtest passes the sessions of its stored daily bars, as the holiday
// tables of internal/shared list only the years around now.
type Calendar func(market string, day time.Time) bool

// on is c's answer, the holiday tables' (OrderSession, closed in a year they lack) when c is nil.
func (c Calendar) on(market string, day time.Time) bool {
	if c != nil {
		return c(market, day)
	}
	_, ok := OrderSession(market, time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, day.Location()))
	return ok
}

// Decision is what a strategy wants this tick.
type Decision struct {
	Targets []Target
	// Leftover is the won of what the strategy wants invested now that whole shares leave unbought (a
	// share costs more than the room left). The engine adds the other sleeves' leftovers to the capital
	// of the sweep sleeve (docs/trading.md 9).
	Leftover float64
	// Rest says why the strategy holds still in whole or in part ("" when it does not): an input it lacks
	// or its rule's choice. The engine logs it when it changes; it names neither symbols nor amounts.
	Rest string
	// Partial is set when an input the strategy needs is missing this tick, so its Leftover is not
	// known: the sweep sleeve then waits for a tick where every other sleeve decided fully.
	Partial bool
}

// Target is where a strategy wants one symbol: Value shares (TargetQuantity, whole shares count) or a
// fraction 0..1 of the trading capital in the symbol's currency (TargetWeight). Evidence holds the
// indicator values it used, kept with the signal.
type Target struct {
	Symbol   string
	Kind     TargetKind
	Value    float64
	Evidence map[string]float64
}

// Close is one daily close of a symbol: its market-local date ('YYYY-MM-DD') and the close adjusted
// for splits and dividends (dividends reinvested).
type Close struct {
	Date  string
	Close float64
}

// Earnings is one stored quarterly earnings report: the release's New York date, its timing ("pre"
// before the open, "post" after the close, "" unknown), the mean analyst EPS estimate and the EPS as
// reported, in the symbol's currency.
type Earnings struct {
	Symbol   string
	Date     string
	Timing   string
	Estimate float64
	EPS      float64
}

// DailyFunc reads the total-return daily closes of symbols from the date from ('YYYY-MM-DD') on, oldest
// first; a symbol without closes is missing from the answer.
type DailyFunc func(ctx context.Context, symbols []string, from string) (map[string][]Close, error)

// EarningsFunc reads the stored earnings reports of symbols that have both an estimate and a reported
// EPS.
type EarningsFunc func(ctx context.Context, symbols []string) ([]Earnings, error)
