package trading

import (
	"context"
	"math"
	"time"

	"stocks/internal/shared"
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
	// Equity is what the sleeve of a compounding book is worth now (compound.go), which PositionWeight
	// is then a fraction of; 0 for any other. Capital holds what the sleeve realized then.
	Equity float64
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
	// Grades holds each symbol's stored composite grades, oldest first, from about gradeSpan before
	// Now; a symbol without a stored grade is missing.
	Grades map[string][]Grade
	// Notices are the stored filings and earnings releases of the strategy's symbols that a strategy
	// vetoes entries on, in no particular order. Filings says how far each symbol's stored filings
	// reach; a symbol whose filings were never read is missing.
	Notices []Notice
	Filings map[string]FilingCover
	// HighYield is the stored ICE BofA US High Yield option-adjusted spread (FRED BAMLH0A0HYM2, percent)
	// by US date, oldest first; nil when none is stored.
	HighYield []Observation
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
	Targets []Target `json:"targets"`
	// Leftover is the won of what the strategy wants invested now that whole shares leave unbought (a
	// share costs more than the room left). The engine adds the other sleeves' leftovers to the capital
	// of the sweep sleeve (docs/trading.md 9).
	Leftover float64 `json:"leftover,omitempty"`
	// Rest says why the strategy holds still in whole or in part ("" when it does not): an input it lacks
	// or its rule's choice. The engine logs it when it changes and the status shows it (outlook.go); it
	// names neither symbols nor amounts. The home card names each text in Korean
	// (web/src/stocks/tradingOutlook.ts REST_LABEL): a new or changed text needs its label there.
	Rest string `json:"rest,omitempty"`
	// Partial is set when an input the strategy needs is missing this tick, so its Leftover is not
	// known: the sweep sleeve then waits for a tick where every other sleeve decided fully.
	Partial bool `json:"partial,omitempty"`
}

// Target is where a strategy wants one symbol: Value shares (TargetQuantity, whole shares count) or a
// fraction 0..1 of the trading capital in the symbol's currency (TargetWeight). Evidence holds the
// indicator values it used, kept with the signal.
type Target struct {
	Symbol   string             `json:"symbol"`
	Kind     TargetKind         `json:"kind"`
	Value    float64            `json:"value"`
	Evidence map[string]float64 `json:"evidence,omitempty"`
}

// Close is one daily close of a symbol: its market-local date ('YYYY-MM-DD') and the close adjusted
// for splits and dividends (dividends reinvested).
type Close struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
}

// Earnings is one stored quarterly earnings report: the release's New York date, its timing ("pre"
// before the open, "post" after the close, "" unknown), the EPS as reported, and the mean analyst EPS
// estimate of the quarter as the server stored it before the release, in the symbol's currency, with
// when it was fetched (EstimateAt; zero: no estimate was stored before the release, Estimate is 0).
type Earnings struct {
	Symbol     string    `json:"symbol"`
	Date       string    `json:"date"`
	Timing     string    `json:"timing,omitempty"`
	Estimate   float64   `json:"estimate"`
	EstimateAt time.Time `json:"estimateAt,omitzero"`
	EPS        float64   `json:"eps"`
}

// estimateKnown reports whether r's estimate was fetched before its release day began in New York, the
// only estimate a surprise is measured against: one fetched later may already know the result.
func estimateKnown(r Earnings) bool {
	day, err := time.ParseInLocation(shared.DateLayout, r.Date, shared.NewYork)
	return err == nil && !r.EstimateAt.IsZero() && r.EstimateAt.Before(day)
}

// Grade is the composite grade of a symbol on its market-local trading day Date ('YYYY-MM-DD'), as
// stored that day (docs/trading.md 9): Grade from +2 (favorable) to -2, Score the 0..1 rank it was cut
// from (1 best).
type Grade struct {
	Date  string  `json:"date"`
	Grade int     `json:"grade"`
	Score float64 `json:"score"`
}

// NoticeKind names what a Notice reports.
type NoticeKind string

const (
	// NoticeEarnings is a results release that came out on the notice's date; NoticeEarningsDue one
	// announced for that date.
	NoticeEarnings    NoticeKind = "earnings"
	NoticeEarningsDue NoticeKind = "earnings_due"
	// The adverse filings: a paid-in capital increase (or an unregistered sale of shares), an audit
	// opinion or restatement warning, a trading halt, and a listing warning (administrative issue,
	// investment warning, delisting, bankruptcy).
	NoticeOffering    NoticeKind = "offering"
	NoticeAudit       NoticeKind = "audit"
	NoticeHalt        NoticeKind = "trading_halt"
	NoticeDesignation NoticeKind = "designation"
)

// adverse reports whether k is one of the adverse filings.
func (k NoticeKind) adverse() bool {
	return k == NoticeOffering || k == NoticeAudit || k == NoticeHalt || k == NoticeDesignation
}

// Notice is one dated public event of a symbol: the market-local date ('YYYY-MM-DD') it became public
// (for NoticeEarningsDue the date the release is announced for) and what it is.
type Notice struct {
	Symbol string     `json:"symbol"`
	Date   string     `json:"date"`
	Kind   NoticeKind `json:"kind"`
}

// FilingCover is how far the stored filings of a symbol reach: every filing public from the
// market-local date From up to the read at ReadAt. Company is false when the source lists no company
// that files periodic reports under the symbol (an ETF, a fund, a preferred share), so it is no stock
// whose filings can be checked.
type FilingCover struct {
	From    string    `json:"from"`
	ReadAt  time.Time `json:"readAt"`
	Company bool      `json:"company,omitempty"`
}

// Observation is one daily reading of a market series: its US date ('YYYY-MM-DD') and value.
type Observation struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// storedFrom is when the server has the reading of a FRED daily series dated date (US): FRED posts a
// day's reading on the next US weekday, and the server collects at 08:00 Seoul (internal/stocks), so
// from 08:00 Seoul on the day after that weekday. A backtest shows a reading from then on.
func storedFrom(date string) time.Time {
	d, err := time.ParseInLocation(shared.DateLayout, date, shared.Seoul)
	if err != nil {
		return time.Unix(math.MaxInt32, 0)
	}
	d = d.AddDate(0, 0, 1)
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, 1)
	}
	return d.AddDate(0, 0, 1).Add(8 * time.Hour)
}

// SeriesFunc reads a stored market series, oldest first; nil when none is stored.
type SeriesFunc func(ctx context.Context) ([]Observation, error)

// DailyFunc reads the total-return daily closes of symbols from the date from ('YYYY-MM-DD') on, oldest
// first; a symbol without closes is missing from the answer.
type DailyFunc func(ctx context.Context, symbols []string, from string) (map[string][]Close, error)

// GradesFunc reads the stored composite grades of symbols from the date from ('YYYY-MM-DD') on, oldest
// first; a symbol without a stored grade is missing from the answer.
type GradesFunc func(ctx context.Context, symbols []string, from string) (map[string][]Grade, error)

// NoticesFunc reads the notices of symbols dated from ('YYYY-MM-DD') on out of their stored filings,
// and how far those filings reach; a symbol whose filings were never read is missing from the cover.
type NoticesFunc func(ctx context.Context, symbols []string, from string) ([]Notice, map[string]FilingCover, error)

// EarningsFunc reads the stored earnings reports of symbols that have both an estimate and a reported
// EPS.
type EarningsFunc func(ctx context.Context, symbols []string) ([]Earnings, error)
