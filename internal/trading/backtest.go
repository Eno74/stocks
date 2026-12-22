package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

// A backtest (docs/trading.md 11) replays the sleeves' strategies over stored daily bars: each session
// of each market gets one tick at its order window's open, where every sleeve's Decide sees only what
// was known then (closes and grades of finished sessions, today's open, released earnings, filings of
// earlier days, past sessions), and the targets of that market's symbols fill at once at the open, 0.1%
// worse as a paper market order. No risk check, order split or cooldown runs; of the engine's halts
// only the market checks do, on the references' opening gaps (marketChecks). Commissions, the KRX
// transaction tax and the distributions (taxed) are booked, and every order, fill, day-end holding and
// daily profit goes to a ledger in the paper format: a database of its own, never the server's.

// backtestRisk is the risk column of a backtest's intents: no risk check ran.
var backtestRisk = json.RawMessage(`{"backtest":true}`)

// Bar is one stored daily bar of a symbol: its market-local date ('YYYY-MM-DD') and the open and close
// adjusted for splits only, the prices a trade of that day would see. Low is the day's lowest trade on
// the same basis, 0 when the source of the bar has none (the lower of the open and the close stands in).
type Bar struct {
	Date        string
	Open, Close float64
	Volume      float64
	Low         float64
}

// StopRule is the broker stop as a backtest replays it (docs/trading.md 15): a sleeve's holding is sold
// whole on the session its symbol trades Width (a fraction) below the holding's average price, and the
// symbol is not bought again for Reentry calendar days. Width 0: no stop.
type StopRule struct {
	Width   float64
	Reentry int
}

// StopOut is one holding a backtest's stop sold: on the market-local date, at the open when the session
// opened at or below the trigger already (Gap), else at the trigger.
type StopOut struct {
	Date   string `json:"date"`
	Sleeve string `json:"sleeve"`
	Symbol string `json:"symbol"`
	Gap    bool   `json:"gap,omitempty"`
}

// PriceHistory is a symbol's market ("KR" or "US"), its currency and its bars, oldest first.
type PriceHistory struct {
	Market   string
	Currency string
	Bars     []Bar
}

// Dividend is a cash distribution per share in the symbol's currency on its market-local ex-date,
// adjusted for later splits as the bars are.
type Dividend struct {
	Symbol string
	Date   string
	Amount float64
}

// BacktestData is what a backtest replays: the bars of every symbol it reads (fills and valuations),
// their total-return closes (the strategies' Daily), distributions and earnings reports, the daily
// bars of the market references of the circuit breaker checks by name (backtestReferences), oldest
// first, and for the stocks sleeve each candidate's grades by trading day (oldest first), the notices
// of its filings and how far those filings reach (ReadAt is not used: a run takes them as read at every
// tick from From on), and the high-yield spread the dual momentum's credit rule reads by US date,
// oldest first (each reading shown from when the server would have stored it, storedFrom).
type BacktestData struct {
	Prices    map[string]PriceHistory
	Daily     map[string][]Close
	Dividends []Dividend
	Earnings  []Earnings
	Indices   map[string][]Bar
	Grades    map[string][]Grade
	Notices   []Notice
	Filings   map[string]FilingCover
	HighYield []Observation
	// Pool are the stocks a stocks sleeve whose candidates a rule picks picks from each week (their
	// bars, grades, notices and filings in the fields above).
	Pool []string
	// Synthetic are stand-in histories by symbol, read in place of the stored bars and closes up to
	// their last dates (withSynthetic).
	Synthetic map[string]Synthetic
	// Members are, for a point-in-time pool (docs/trading.md 11 '시점별 종목 범위'), the market-local
	// dates each stock of Pool was a member of its market's universe; a week's pick reads only the
	// members of its day. Nil: every stock of Pool is a member throughout (today's universe).
	Members map[string][]Span
	// Delisted are the market-local dates stocks stopped being listed on (the first day without a
	// listing): a holding of one is sold at the first tick of its market from that day on
	// (delistingPrice).
	Delisted map[string]string
}

// Synthetic is a stand-in history of a symbol for a time its stored one lacks (docs/trading.md 11 '가상
// 가격'): its market and currency, the bars a trade of a day would see and the total-return closes, made
// from other series than the symbol's own market data as Source says, oldest first. Only a backtest
// reads one, and only when given (the engine reads the store, where none is ever written).
type Synthetic struct {
	Source   string
	Market   string
	Currency string
	Bars     []Bar
	Closes   []Close
}

// SyntheticSpan is what a run read of a symbol's stand-in history: its source, first and last dates,
// the stored bars it took the place of and the run's trading days up to its last date.
type SyntheticSpan struct {
	Symbol   string `json:"symbol"`
	Source   string `json:"source"`
	From     string `json:"from"`
	To       string `json:"to"`
	Replaced int    `json:"replaced"`
	Days     int    `json:"days"`
}

// withSynthetic is data with the stand-in history of each of symbols (those the run reads) in place of
// its stored bars and closes up to its last date, and the stored ones after it: the two never interleave,
// so a stored bar dated before the stand-in's end (an island before a gap) gives way too. The caller's
// maps stay as they were. A stand-in's bars and closes need ascending dates and prices above 0, and its
// market and currency those of the stored bars.
func withSynthetic(data BacktestData, symbols []string) (BacktestData, []SyntheticSpan, error) {
	if len(data.Synthetic) == 0 {
		return data, nil, nil
	}
	prices, daily := maps.Clone(data.Prices), maps.Clone(data.Daily)
	if prices == nil {
		prices = map[string]PriceHistory{}
	}
	if daily == nil {
		daily = map[string][]Close{}
	}
	var spans []SyntheticSpan
	for _, symbol := range slices.Sorted(maps.Keys(data.Synthetic)) {
		s := data.Synthetic[symbol]
		if !slices.Contains(symbols, symbol) {
			continue
		}
		ph, ok := prices[symbol]
		if !ok || len(ph.Bars) == 0 {
			ph = PriceHistory{Market: s.Market, Currency: s.Currency}
		}
		if ph.Market != s.Market || ph.Currency != s.Currency {
			return data, nil, fmt.Errorf("%w: the stand-in history of %s is of %s %s, its stored bars of %s %s", ErrBacktest, symbol,
				s.Market, s.Currency, ph.Market, ph.Currency)
		}
		if len(s.Bars) == 0 || len(s.Closes) == 0 {
			return data, nil, fmt.Errorf("%w: the stand-in history of %s lacks bars or closes", ErrBacktest, symbol)
		}
		for i, b := range s.Bars {
			if !(b.Open > 0 && b.Close > 0) || i > 0 && b.Date <= s.Bars[i-1].Date {
				return data, nil, fmt.Errorf("%w: the stand-in bars of %s are not ascending bars above 0 at %s", ErrBacktest, symbol, b.Date)
			}
		}
		for i, c := range s.Closes {
			if !(c.Close > 0) || i > 0 && c.Date <= s.Closes[i-1].Date {
				return data, nil, fmt.Errorf("%w: the stand-in closes of %s are not ascending closes above 0 at %s", ErrBacktest, symbol, c.Date)
			}
		}
		last := s.Bars[len(s.Bars)-1].Date
		replaced := sort.Search(len(ph.Bars), func(i int) bool { return ph.Bars[i].Date > last })
		ph.Bars = append(slices.Clone(s.Bars), ph.Bars[replaced:]...)
		prices[symbol] = ph
		stored := daily[symbol]
		lastClose := s.Closes[len(s.Closes)-1].Date
		daily[symbol] = append(slices.Clone(s.Closes), stored[sort.Search(len(stored), func(i int) bool { return stored[i].Date > lastClose }):]...)
		spans = append(spans, SyntheticSpan{Symbol: symbol, Source: s.Source, From: s.Bars[0].Date, To: last, Replaced: replaced})
	}
	data.Prices, data.Daily = prices, daily
	return data, spans, nil
}

// Span is a stretch of market-local dates from From up to To, To itself not included; To "" leaves it
// open.
type Span struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// MemberOn reports whether date falls in one of spans.
func MemberOn(spans []Span, date string) bool {
	return slices.ContainsFunc(spans, func(s Span) bool { return s.From <= date && (s.To == "" || date < s.To) })
}

// delistGap is how long before its delisting a stock's last bar may be for that close to price the
// holding: a later bar is the last of its trading, liquidation trading (KRX 정리매매) included, and a
// merger or a tender pays about that price. A stock halted longer and then delisted without
// liquidation trading in the bars is written off.
const delistGap = 60 * 24 * time.Hour

// delistingPrice is what a holding of a stock delisted on date (market-local) with bars (oldest first)
// is sold at: the close of its last bar before date, or nothing when that bar is more than delistGap
// before date or there is none.
func delistingPrice(bars []Bar, date string) float64 {
	j := sort.Search(len(bars), func(i int) bool { return bars[i].Date >= date }) - 1
	if j < 0 {
		return 0
	}
	last, err1 := time.Parse(shared.DateLayout, bars[j].Date)
	end, err2 := time.Parse(shared.DateLayout, date)
	if err1 != nil || err2 != nil || end.Sub(last) > delistGap {
		return 0
	}
	return bars[j].Close
}

// backtestReferences are the stored indices a backtest's market checks read, by market: the KRX
// indices the engine reads, and the S&P 500 itself for the SPY the engine reads.
var backtestReferences = map[string][]string{"KR": {"KOSPI", "KOSDAQ"}, "US": {"SPX"}}

// Costs are the backtest's cost model, as fractions: the commission of a fill's value by market, the
// transaction tax of a KRX sale (none for the symbols in TaxFree, the ETFs) and the tax withheld from
// a distribution.
//
// GainsTax is the tax of a sale's gain over its average cost of the symbols in GainsTaxed (a domestic
// listing of a foreign index or of bonds pays it on its gain when sold), each sale on its own: a loss
// offsets nothing.
type Costs struct {
	FeeKR, FeeUS float64
	SellTaxKR    float64
	TaxFree      map[string]bool
	DividendTax  float64
	GainsTax     float64
	GainsTaxed   map[string]bool
}

// BacktestConfig is one run: the sleeves, the trading capital in won, the Seoul dates From to To
// (inclusive), the won per dollar of every dollar symbol (no USD/KRW history is stored; 0 refuses them),
// the costs, the symbol held whole from the start as the yardstick ("" for none), the thresholds of
// the market checks (zero fields take their defaults), and the adjuster of the sleeves' new buys (nil:
// none), applied as the engine applies it, how the sleeves' capitals are reset (off: never), and the
// stop that sells a holding under its average price (zero: none).
type BacktestConfig struct {
	Sleeves   []Sleeve
	Capital   float64
	From, To  string
	USDKRW    float64
	Costs     Costs
	Benchmark string
	Guard     Guard
	Adjuster  Adjuster
	Rebalance Rebalance
	Stop      StopRule
}

// BacktestResult sums up a run. Amounts are won; returns, drawdowns and the volatility are fractions.
// Equity is the capital plus every sleeve's realized and unrealized profit, distributions less costs.
// CAGR is the yearly compound return, Volatility the yearly standard deviation of the day-end equity's
// returns, Turnover half the won traded over the mean equity, per year. Taxes include GainsTaxes, the
// tax of the sales' gains. Rebalances are the trading days the sleeves' capitals were reset on.
type BacktestResult struct {
	From          string             `json:"from"`
	To            string             `json:"to"`
	Days          int                `json:"days"`
	Capital       float64            `json:"capital"`
	Equity        float64            `json:"equity"`
	Return        float64            `json:"return"`
	CAGR          float64            `json:"cagr"`
	MaxDrawdown   float64            `json:"maxDrawdown"`
	Volatility    float64            `json:"volatility"`
	Sharpe        float64            `json:"sharpe"`
	Sortino       float64            `json:"sortino"`
	Calmar        float64            `json:"calmar"`
	Turnover      float64            `json:"turnover"`
	Fees          float64            `json:"fees"`
	Taxes         float64            `json:"taxes"`
	GainsTaxes    float64            `json:"gainsTaxes"`
	Distributions float64            `json:"distributions"`
	Orders        int                `json:"orders"`
	Rebalance     string             `json:"rebalance"`
	Rebalances    []string           `json:"rebalances"`
	Sleeves       []SleeveResult     `json:"sleeves"`
	Benchmark     *BenchmarkResult   `json:"benchmark,omitempty"`
	Coverage      []BacktestCoverage `json:"coverage"`
	MarketActions []MarketAction     `json:"marketActions"`
	Credit        *CreditResult      `json:"credit,omitempty"`
	Adjust        *AdjustResult      `json:"adjust,omitempty"`
	Universe      *UniverseResult    `json:"universe,omitempty"`
	Synthetic     []SyntheticSpan    `json:"synthetic,omitempty"`
	// Stops are the holdings the run's stop sold (StopRule), oldest first; nil without a stop.
	Stops    []StopOut         `json:"stops,omitempty"`
	Delisted []DelistedHolding `json:"delisted,omitempty"`
}

// UniverseResult is what a rule picked for a stocks sleeve over a backtest: how many weeks it picked
// on, the picks and the stocks of the pool with bars it picked from a week on average, and how many
// weeks each stock was picked.
type UniverseResult struct {
	Weeks     int            `json:"weeks"`
	MeanPicks float64        `json:"meanPicks"`
	MeanPool  float64        `json:"meanPool"`
	Picked    map[string]int `json:"picked"`
}

// DelistedHolding is a holding a delisting sold: the market-local date of the tick, the sleeve, the
// symbol, its shares and the price a share went at in its currency (0: written off).
type DelistedHolding struct {
	Date   string  `json:"date"`
	Sleeve string  `json:"sleeve"`
	Symbol string  `json:"symbol"`
	Shares float64 `json:"shares"`
	Price  float64 `json:"price"`
}

// AdjustResult is what the adjuster of a run's new buys did (nil without one): each signal it gave a
// multiplier, oldest first.
type AdjustResult struct {
	Source  string       `json:"source"`
	Signals []AdjustSign `json:"signals"`
}

// AdjustSign is one sleeve's adjustment under one key: the multiplier of its new buys.
type AdjustSign struct {
	Sleeve     string  `json:"sleeve"`
	Key        string  `json:"key"`
	Multiplier float64 `json:"multiplier"`
}

// CreditResult is what the dual momentum's credit rule judged over a run (nil without the rule on):
// its thresholds, the span of the spread readings given, and the month ends of the run's sessions under
// stress and without a reading (YYYY-MM-DD).
type CreditResult struct {
	Cut          float64  `json:"cut"`
	Level        float64  `json:"level"`
	Rise         float64  `json:"rise"`
	FirstReading string   `json:"firstReading"`
	LastReading  string   `json:"lastReading"`
	Stressed     []string `json:"stressed"`
	Unread       []string `json:"unread"`
}

// MarketAction is a market check that stopped a backtest's orders: on a market's local date, a circuit
// breaker (its level) that stopped every order of that trading day, or a sidecar that held the market's
// buys, and the reference that moved most at the open and its move from the previous close.
type MarketAction struct {
	Date      string  `json:"date"`
	Market    string  `json:"market"`
	Action    string  `json:"action"` // "circuit_breaker" or "sidecar"
	Level     int     `json:"level,omitempty"`
	Reference string  `json:"reference"`
	Move      float64 `json:"move"`
}

// SleeveResult is one sleeve's part: its capital (weight of the account's), profit, that profit over the
// account's capital (its contribution to Return) and over its own, the market value it holds at the end,
// its orders and why it last rested ("" when it decided).
type SleeveResult struct {
	ID           string  `json:"id"`
	Strategy     string  `json:"strategy"`
	Capital      float64 `json:"capital"`
	Profit       float64 `json:"profit"`
	Contribution float64 `json:"contribution"`
	Return       float64 `json:"return"`
	Value        float64 `json:"value"`
	Orders       int     `json:"orders"`
	Rest         string  `json:"rest"`
}

// BenchmarkResult is the yardstick: the whole capital in one symbol from its first session of the run,
// bought and held under the same costs, its distributions reinvested in whole shares after their tax.
type BenchmarkResult struct {
	Symbol      string  `json:"symbol"`
	Equity      float64 `json:"equity"`
	Return      float64 `json:"return"`
	CAGR        float64 `json:"cagr"`
	MaxDrawdown float64 `json:"maxDrawdown"`
	Volatility  float64 `json:"volatility"`
	Sharpe      float64 `json:"sharpe"`
	Sortino     float64 `json:"sortino"`
	Calmar      float64 `json:"calmar"`
}

// BacktestCoverage is the stored span of a symbol the run reads: its bars and its total-return closes
// ("" without any). Short is set when either starts after the run needs it: bars from From, closes from
// the strategies' lookback before it.
type BacktestCoverage struct {
	Symbol     string `json:"symbol"`
	FirstBar   string `json:"firstBar"`
	LastBar    string `json:"lastBar"`
	FirstClose string `json:"firstClose"`
	LastClose  string `json:"lastClose"`
	Short      bool   `json:"short"`
}

// ErrBacktest refuses a run that cannot start: a bad span, capital or sleeve mix, a symbol without
// stored bars, or a dollar symbol without a rate.
var ErrBacktest = errors.New("trading: backtest")

// flows are a sleeve's distributions, commissions and taxes in won.
type flows struct{ dist, fees, taxes float64 }

type backtest struct {
	cfg      BacktestConfig
	data     BacktestData
	ledger   *Ledger
	account  Limits
	sessions map[string]map[string]bool // market → local dates with a bar
	releases []time.Time                // data.Earnings[i] is known from releases[i]
	books    map[string]*positions
	today    map[string]*flows // the trading day's, by sleeve
	profit   map[string]float64
	paid     []bool // data.Dividends[i] credited
	orders   map[string]int
	rests    map[string]string
	started  time.Time
	traded   float64
	total    flows
	ids      int
	days     []string
	equity   []float64
	bench    *holding
	halted   string // the trading day a circuit breaker stopped
	actions  []MarketAction
	pins     map[sleeveSymbol]adjustPin
	adjusted *AdjustResult
	week     string              // the week of the latest pick of the rule-picked stocks sleeves
	picks    map[string][]string // that pick, by sleeve
	universe *UniverseResult
	stand    []SyntheticSpan // the stand-in histories read in place of stored ones
	// The sleeves' capitals in won, by sleeve: their weights of the starting capital until a reset
	// (Rebalance), then of the equity at the latest reset.
	capital map[string]float64
	// base is each sleeve's profit (realized and unrealized, net of costs) at the latest reset.
	base map[string]float64
	// mark is what a reset added to the cost a sleeve's strategy sees of a holding, by sleeve and
	// symbol; a sale takes its share off.
	mark map[string]map[string]float64
	// caps are the shares a reset leaves a sleeve of a holding, sold down at the symbol's next tick.
	caps       map[string]map[string]float64
	checked    string  // the latest trading day the reset rule was checked on
	month      string  // and its month
	leftover   float64 // the other sleeves' leftovers of the latest tick, the sweep sleeve's extra
	rebalances []string
	moved      map[string]float64 // the won a compounding run's yearly resets moved to each sleeve
	gainsTaxes float64
	// The stop (StopRule): barred is until when a symbol a stop sold is not bought again, stops the
	// holdings sold.
	barred   map[string]time.Time
	stops    []StopOut
	delisted []DelistedHolding
}

// holding is the benchmark: shares of one symbol and the won beside them.
type holding struct {
	symbol string
	shares float64
	cash   float64
	equity []float64
}

// Backtest runs cfg over data, writing its ledger to l (a database of its own), and sums it up.
func Backtest(ctx context.Context, l *Ledger, cfg BacktestConfig, data BacktestData) (BacktestResult, error) {
	from, err := time.ParseInLocation(shared.DateLayout, cfg.From, shared.Seoul)
	if err != nil {
		return BacktestResult{}, fmt.Errorf("%w: from %q is not YYYY-MM-DD", ErrBacktest, cfg.From)
	}
	to, err := time.ParseInLocation(shared.DateLayout, cfg.To, shared.Seoul)
	if err != nil || to.Before(from) {
		return BacktestResult{}, fmt.Errorf("%w: to %q is not a YYYY-MM-DD from %s on", ErrBacktest, cfg.To, cfg.From)
	}
	if !(cfg.Capital > 0) || math.IsInf(cfg.Capital, 0) {
		return BacktestResult{}, fmt.Errorf("%w: capital must be above 0", ErrBacktest)
	}
	if err := checkSleeves(cfg.Sleeves); err != nil {
		return BacktestResult{}, fmt.Errorf("%w: %v", ErrBacktest, err)
	}
	// A rule-picked stocks sleeve's candidates change each week (repick): the caller's sleeves stay.
	cfg.Sleeves = slices.Clone(cfg.Sleeves)
	symbols := SleeveSymbols(cfg.Sleeves)
	if cfg.Benchmark != "" && !containsString(symbols, cfg.Benchmark) {
		symbols = append(symbols, cfg.Benchmark)
	}
	data, stand, err := withSynthetic(data, symbols)
	if err != nil {
		return BacktestResult{}, err
	}
	var missing, dollars []string
	for _, s := range symbols {
		ph, ok := data.Prices[s]
		switch {
		case !ok || len(ph.Bars) == 0:
			missing = append(missing, s)
		case ph.Currency == "USD" && !(cfg.USDKRW > 0):
			dollars = append(dollars, s)
		case ph.Currency != "KRW" && ph.Currency != "USD" || ph.Market != "KR" && ph.Market != "US":
			return BacktestResult{}, fmt.Errorf("%w: %s is neither a KRX won nor a US dollar symbol", ErrBacktest, s)
		}
	}
	if len(missing) > 0 {
		return BacktestResult{}, fmt.Errorf("%w: no stored daily bars of %s", ErrBacktest, strings.Join(missing, ", "))
	}
	if len(dollars) > 0 {
		return BacktestResult{}, fmt.Errorf("%w: %s trade in dollars and no USD/KRW history is stored; give a fixed rate",
			ErrBacktest, strings.Join(dollars, ", "))
	}

	cfg.Guard = cfg.Guard.withDefaults()
	b := &backtest{cfg: cfg, data: data, ledger: l, account: ResolveLimits(nil, PaperDefaults, nil),
		sessions: map[string]map[string]bool{"KR": {}, "US": {}}, books: map[string]*positions{}, today: map[string]*flows{},
		profit: map[string]float64{}, paid: make([]bool, len(data.Dividends)), orders: map[string]int{}, rests: map[string]string{},
		pins: map[sleeveSymbol]adjustPin{}, stand: stand, barred: map[string]time.Time{}}
	if w := cfg.Stop.Width; w != 0 && !(w > 0 && w < 1) || cfg.Stop.Reentry < 0 {
		return BacktestResult{}, fmt.Errorf("%w: the stop's width must be a fraction above 0 and below 1, its re-entry days 0 or more", ErrBacktest)
	}
	if cfg.Adjuster != nil {
		b.adjusted = &AdjustResult{Signals: []AdjustSign{}}
	}
	if _, ok := PoolStocks(cfg.Sleeves); ok {
		b.universe = &UniverseResult{Picked: map[string]int{}}
	}
	b.account[LimitCapitalKRW] = cfg.Capital
	for _, ph := range data.Prices {
		for _, bar := range ph.Bars {
			b.sessions[ph.Market][bar.Date] = true
		}
	}
	for _, r := range data.Earnings {
		b.releases = append(b.releases, released(r))
	}
	b.capital, b.base, b.mark, b.caps = map[string]float64{}, map[string]float64{}, map[string]map[string]float64{},
		map[string]map[string]float64{}
	b.moved = map[string]float64{}
	for _, s := range cfg.Sleeves {
		b.books[s.ID], b.today[s.ID] = newPositions(), &flows{}
		b.capital[s.ID] = s.Weight * cfg.Capital
	}
	if cfg.Benchmark != "" {
		b.bench = &holding{symbol: cfg.Benchmark, cash: cfg.Capital}
	}

	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		y, m, d := day.Date()
		ticked := false
		for _, local := range []time.Time{day, time.Date(y, m, d, 0, 0, 0, 0, shared.NewYork)} {
			market := marketOfLocation(local.Location())
			at, ok := b.tickAt(market, local)
			if !ok {
				continue
			}
			ticked = true
			if err := b.tick(ctx, market, at); err != nil {
				return BacktestResult{}, err
			}
		}
		if ticked {
			if err := b.close(ctx, day.Format(shared.DateLayout), time.Date(y, m, d+1, dayStartHour, 0, 0, 0, shared.Seoul)); err != nil {
				return BacktestResult{}, err
			}
		}
	}
	if len(b.days) == 0 {
		return BacktestResult{}, fmt.Errorf("%w: no session with stored bars from %s to %s", ErrBacktest, cfg.From, cfg.To)
	}
	return b.result(symbols, from), nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// locationOf is market's location and its regular hours.
func locationOf(market string) (*time.Location, shared.Hours) {
	if market == "US" {
		return shared.NewYork, shared.NYSEHours
	}
	return shared.Seoul, shared.KRXHours
}

func marketOfLocation(loc *time.Location) string {
	if loc == shared.NewYork {
		return "US"
	}
	return "KR"
}

// session reports whether market has a session on the local date of day: the calendar's answer on a
// day it covers (shared.MarketDay), else whether a stored bar of the market has that date.
func (b *backtest) session(market string, day time.Time) bool {
	noon := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, day.Location())
	if _, known := shared.MarketDay(market, noon); known {
		_, ok := OrderSession(market, noon)
		return ok
	}
	return b.sessions[market][day.Format(shared.DateLayout)]
}

// calendar is the sessions as known at now: none after now's local date.
func (b *backtest) calendar(now time.Time) Calendar {
	return func(market string, day time.Time) bool {
		loc, _ := locationOf(market)
		if day.Format(shared.DateLayout) > now.In(loc).Format(shared.DateLayout) {
			return false
		}
		return b.session(market, day)
	}
}

// tickAt is when the order window of market opens on local's date (its location's midnight), the
// moment of its tick; ok is false without a session.
func (b *backtest) tickAt(market string, local time.Time) (time.Time, bool) {
	if !b.session(market, local) {
		return time.Time{}, false
	}
	open := minutes(b.account[LimitWindowOpenMin])
	if s, ok := OrderSession(market, local.Add(12*time.Hour)); ok {
		return s.Open.Add(open), true
	}
	_, hours := locationOf(market)
	return local.Add(time.Duration(hours.Open) * time.Minute).Add(open), true
}

// settled is the last local date of market whose session had closed at t (regular hours).
func settled(market string, t time.Time) string {
	loc, hours := locationOf(market)
	local := t.In(loc)
	if local.Hour()*60+local.Minute() >= hours.Close {
		return local.Format(shared.DateLayout)
	}
	return local.AddDate(0, 0, -1).Format(shared.DateLayout)
}

// closedAt is when market's regular session of date closed.
func closedAt(market, date string) time.Time {
	loc, hours := locationOf(market)
	d, _ := time.ParseInLocation(shared.DateLayout, date, loc)
	return d.Add(time.Duration(hours.Close) * time.Minute)
}

// released is when the report r was out: the open of its New York date for one before the open, the
// evening for one after the close, and the next day when its timing is unknown.
func released(r Earnings) time.Time {
	d, err := time.ParseInLocation(shared.DateLayout, r.Date, shared.NewYork)
	if err != nil {
		return time.Unix(math.MaxInt32, 0)
	}
	switch r.Timing {
	case "pre":
		return d.Add(9*time.Hour + 30*time.Minute)
	case "post":
		return d.Add(20 * time.Hour)
	}
	return d.AddDate(0, 0, 1)
}

// quote is symbol's quote at t during market's tick: today's open when symbol trades in market and has
// a bar today (tradable), else its last close settled by t (stale; Suspended when its market is open).
func (b *backtest) quote(symbol, market string, t time.Time) (Quote, bool) {
	ph := b.data.Prices[symbol]
	bars := ph.Bars
	q := Quote{Market: ph.Market, Currency: ph.Currency}
	if ph.Market == market {
		loc, _ := locationOf(market)
		today := t.In(loc).Format(shared.DateLayout)
		if i := sort.Search(len(bars), func(i int) bool { return bars[i].Date >= today }); i < len(bars) && bars[i].Date == today {
			q.Price, q.At = bars[i].Open, t
			return q, q.Price > 0
		}
		q.Suspended = true
	}
	k := settled(ph.Market, t)
	j := sort.Search(len(bars), func(i int) bool { return bars[i].Date > k }) - 1
	if j < 0 {
		return Quote{}, false
	}
	q.Price, q.At = bars[j].Close, closedAt(ph.Market, bars[j].Date)
	return q, q.Price > 0
}

// daily is each symbol's total-return closes settled by t, from dailySpan before it.
func (b *backtest) daily(t time.Time) map[string][]Close {
	lo := t.Add(-dailySpan).In(shared.Seoul).Format(shared.DateLayout)
	out := make(map[string][]Close, len(b.data.Daily))
	for symbol, closes := range b.data.Daily {
		ph, ok := b.data.Prices[symbol]
		if !ok {
			continue
		}
		k := settled(ph.Market, t)
		i := sort.Search(len(closes), func(i int) bool { return closes[i].Date >= lo })
		j := sort.Search(len(closes), func(i int) bool { return closes[i].Date > k })
		if i < j {
			out[symbol] = closes[i:j:j]
		}
	}
	return out
}

// highYield is the spread readings the server would have stored by t.
func (b *backtest) highYield(t time.Time) []Observation {
	points := b.data.HighYield
	j := sort.Search(len(points), func(i int) bool { return storedFrom(points[i].Date).After(t) })
	return points[:j:j]
}

// earnings are the reports released by t.
func (b *backtest) earnings(t time.Time) []Earnings {
	var out []Earnings
	for i, r := range b.data.Earnings {
		if !b.releases[i].After(t) {
			out = append(out, r)
		}
	}
	return out
}

// grades are each symbol's grades of the days whose sessions had closed at t in both markets: a grade
// ranks its symbol against the others, and New York closes a date last.
func (b *backtest) grades(t time.Time) map[string][]Grade {
	out := make(map[string][]Grade, len(b.data.Grades))
	k := settled("US", t)
	for symbol, grades := range b.data.Grades {
		if j := sort.Search(len(grades), func(i int) bool { return grades[i].Date > k }); j > 0 {
			out[symbol] = grades[:j:j]
		}
	}
	return out
}

// notices are the notices public before the day of t in their symbol's market (most filings carry a
// date and no time), and the cover of the filings that reach back to that day, taken as read at t. An
// announced release date (NoticeEarningsDue) is left out: when it became known is not stored.
func (b *backtest) notices(t time.Time) ([]Notice, map[string]FilingCover) {
	today := func(symbol string) (string, bool) {
		ph, ok := b.data.Prices[symbol]
		if !ok {
			return "", false
		}
		loc, _ := locationOf(ph.Market)
		return t.In(loc).Format(shared.DateLayout), true
	}
	var out []Notice
	for _, n := range b.data.Notices {
		if day, ok := today(n.Symbol); ok && n.Date < day && n.Kind != NoticeEarningsDue {
			out = append(out, n)
		}
	}
	covers := make(map[string]FilingCover, len(b.data.Filings))
	for symbol, c := range b.data.Filings {
		if day, ok := today(symbol); ok && c.From <= day {
			covers[symbol] = FilingCover{From: c.From, ReadAt: t, Company: c.Company}
		}
	}
	return out, covers
}

// credit books the distributions of market's symbols whose ex-date has come by t's tick, on the shares
// held before it (the tick's orders come after).
func (b *backtest) credit(market string, t time.Time) {
	loc, _ := locationOf(market)
	today := t.In(loc).Format(shared.DateLayout)
	for i, dv := range b.data.Dividends {
		ph, ok := b.data.Prices[dv.Symbol]
		if b.paid[i] || !ok || ph.Market != market || dv.Date > today {
			continue
		}
		b.paid[i] = true
		per := dv.Amount * wonPer(ph.Currency, b.cfg.USDKRW)
		for _, s := range b.cfg.Sleeves {
			if held := b.books[s.ID].held(dv.Symbol); held > 0 {
				f := b.today[s.ID]
				f.dist += held * per
				f.taxes += held * per * b.cfg.Costs.DividendTax
			}
		}
		if b.bench != nil && b.bench.symbol == dv.Symbol && b.bench.shares > 0 {
			b.bench.cash += b.bench.shares * per * (1 - b.cfg.Costs.DividendTax)
		}
	}
}

// marketChecks are the engine's market checks (docs/trading.md 6) on the day's bars at market's tick at
// t: each stored reference's open against its previous close. A circuit breaker stops every order for
// the rest of the trading day (the owner is taken to resume before the next); a sidecar holds the
// market's buys at this tick. A market without a reference with today's bar and the one before is not
// checked.
func (b *backtest) marketChecks(market string, t time.Time) (halted, holdBuys bool) {
	day := tradingDay(t)
	if b.halted == day {
		return true, false
	}
	loc, _ := locationOf(market)
	today := t.In(loc).Format(shared.DateLayout)
	var levels []IndexLevel
	for _, name := range backtestReferences[market] {
		bars := b.data.Indices[name]
		if i := sort.Search(len(bars), func(i int) bool { return bars[i].Date >= today }); i > 0 && i < len(bars) && bars[i].Date == today {
			levels = append(levels, IndexLevel{Name: name, Last: bars[i].Open, PrevClose: bars[i-1].Close})
		}
	}
	c, ok := b.cfg.Guard.assessMarket(market, levels)
	switch {
	case !ok:
	case c.breaker > 0:
		b.halted = day
		b.actions = append(b.actions, MarketAction{Date: today, Market: market, Action: "circuit_breaker", Level: c.breaker,
			Reference: c.name, Move: c.move})
		return true, false
	case c.sidecar:
		b.actions = append(b.actions, MarketAction{Date: today, Market: market, Action: "sidecar", Reference: c.name, Move: c.move})
		return false, true
	}
	return false, false
}

// tick is one session's check of market at t: distributions, then every sleeve's strategy on what was
// known at t (the sweep sleeve last, its capital raised by the others' leftovers, only when they all
// decided fully), then the fills of the targets that move a holding of a symbol trading now, as the
// market checks allow.
func (b *backtest) tick(ctx context.Context, market string, t time.Time) error {
	if b.started.IsZero() {
		b.started = t
	}
	b.credit(market, t)
	if err := b.delist(ctx, market, t); err != nil {
		return err
	}
	quotes := map[string]Quote{}
	for symbol := range b.data.Prices {
		if q, ok := b.quote(symbol, market, t); ok {
			quotes[symbol] = q
		}
	}
	// A stop stands at the broker whatever the engine does: a holding that opens at or below its
	// trigger is sold before the sleeves decide, a circuit breaker or not.
	if err := b.stopOut(ctx, market, t, quotes, true); err != nil {
		return err
	}
	halted, holdBuys := b.marketChecks(market, t)
	if err := b.rebalance(ctx, market, t, quotes, halted); err != nil {
		return err
	}
	daily, earnings, cal, grades, spread := b.daily(t), b.earnings(t), b.calendar(t), b.grades(t), b.highYield(t)
	notices, filings := b.notices(t)
	b.repick(t, grades, notices, filings)
	sold, err := b.decide(ctx, market, t, quotes, daily, earnings, cal, grades, notices, filings, spread, halted, holdBuys)
	if err == nil && sold && b.cfg.Rebalance.Mode == RebalanceYearly {
		// The engine buys with a sale's won within the day: a compounding run decides once more.
		_, err = b.decide(ctx, market, t, quotes, daily, earnings, cal, grades, notices, filings, spread, halted, holdBuys)
	}
	if err != nil {
		return err
	}
	// The rest of the session: a holding whose low reaches its trigger is sold there.
	if err := b.stopOut(ctx, market, t, quotes, false); err != nil {
		return err
	}
	if b.bench != nil {
		if q, ok := quotes[b.bench.symbol]; ok && q.Market == market && q.At.Equal(t) {
			unit := q.Price * (1 + paperSlippage) * wonPer(q.Currency, b.cfg.USDKRW) * (1 + b.fee(q.Market))
			if shares := math.Floor(b.bench.cash / unit); shares > 0 {
				b.bench.shares += shares
				b.bench.cash -= shares * unit
			}
		}
	}
	return nil
}

// moneys are the sleeves' money at t in a compounding run, in their order, with what they may buy up to
// (spendable, less the slippage and commission a fill adds), and the account's equity.
func (b *backtest) moneys(market string, t time.Time, quotes map[string]Quote) ([]sleeveMoney, []float64, float64, error) {
	profits, equity, err := b.profits(market, t, quotes)
	if err != nil {
		return nil, nil, 0, err
	}
	ms := make([]sleeveMoney, len(b.cfg.Sleeves))
	for i, s := range b.cfg.Sleeves {
		for symbol, l := range b.books[s.ID].lots {
			if l.qty == 0 {
				continue
			}
			q, ok := quotes[symbol]
			if !ok {
				q, _ = b.quote(symbol, market, t)
			}
			ms[i].cost += l.cost
			ms[i].value += l.qty * q.Price * wonPer(l.currency, b.cfg.USDKRW)
		}
		ms[i].capital = b.capital[s.ID] + b.moved[s.ID] + profits[i] - (ms[i].value - ms[i].cost)
	}
	capitals := spendable(ms)
	for i, m := range ms {
		if capitals[i] > m.cost {
			capitals[i] = m.cost + (capitals[i]-m.cost)/((1+paperSlippage)*(1+b.fee(market)))
		}
	}
	return ms, capitals, equity, nil
}

// decide runs every sleeve's strategy on what was known at t and fills the targets that move a holding of a
// symbol trading now. It reports whether one of them was a sale.
func (b *backtest) decide(ctx context.Context, market string, t time.Time, quotes map[string]Quote, daily map[string][]Close,
	earnings []Earnings, cal Calendar, grades map[string][]Grade, notices []Notice, filings map[string]FilingCover,
	spread []Observation, halted, holdBuys bool) (bool, error) {
	var ms []sleeveMoney
	var capitals []float64
	if b.cfg.Rebalance.Mode == RebalanceYearly {
		var err error
		if ms, capitals, _, err = b.moneys(market, t, quotes); err != nil {
			return false, err
		}
	}
	sold := false
	var runs []ran
	leftover, partial, sweep := 0.0, false, -1
	run := func(i int, s Sleeve, extra float64) ran {
		limits := SleeveLimits(b.account, s.ID, (b.capital[s.ID]+extra)/b.cfg.Capital, s.PositionWeight, nil)
		if ms != nil {
			limits = compoundLimits(limits, capitals[i])
		}
		snap := Snapshot{Now: t, Quotes: map[string]Quote{}, Holdings: map[string]float64{}, Cost: map[string]float64{},
			Capital: limits[LimitCapitalKRW], PositionWeight: limits[LimitPositionWeight], USDKRW: b.cfg.USDKRW,
			Started: b.started, Daily: daily, Earnings: earnings, Calendar: cal, Grades: grades, Notices: notices,
			Filings: filings, HighYield: spread}
		if ms != nil {
			snap.Equity = ms[i].equity()
		}
		for _, symbol := range s.Strategy.Symbols() {
			if q, ok := quotes[symbol]; ok {
				snap.Quotes[symbol] = q
			}
		}
		for symbol, l := range b.books[s.ID].lots {
			if l.qty != 0 {
				snap.Holdings[symbol], snap.Cost[symbol] = l.qty, l.cost+b.mark[s.ID][symbol]
			}
		}
		d := decideOn(s.Strategy, snap)
		b.rests[s.ID] = d.Rest
		return ran{index: i, sleeve: s, limits: limits, d: d, adjust: b.adjustment(s.ID, snap)}
	}
	for i, s := range b.cfg.Sleeves {
		if s.Strategy == nil {
			continue
		}
		if s.Sweep {
			sweep = i
			continue
		}
		r := run(i, s, 0)
		leftover += math.Max(0, r.d.Leftover)
		partial = partial || r.d.Partial
		runs = append(runs, r)
	}
	if sweep >= 0 && !partial {
		runs = append(runs, run(sweep, b.cfg.Sleeves[sweep], leftover))
		b.leftover = leftover
	}
	if halted {
		runs = nil
	}
	for _, r := range runs {
		seen := map[string]bool{}
		for _, target := range r.d.Targets {
			if seen[target.Symbol] {
				continue
			}
			seen[target.Symbol] = true
			q, ok := quotes[target.Symbol]
			fx := wonPer(q.Currency, b.cfg.USDKRW)
			if !ok || q.Market != market || !q.At.Equal(t) || !(fx > 0) {
				continue
			}
			want, ok := targetShares(target, q, r.limits, fx)
			if !ok {
				continue
			}
			held := b.books[r.sleeve.ID].held(target.Symbol)
			if want > held && (holdBuys || t.Before(b.barred[target.Symbol])) {
				continue
			}
			want = adjustPinned(b.pins, r.adjust, r.sleeve.ID, target.Symbol, want, held)
			if qty := want - held; qty != 0 {
				sold = sold || qty < 0
				if err := b.fill(ctx, t, r.sleeve, target, q, qty); err != nil {
					return sold, err
				}
			}
		}
	}
	return sold, nil
}

// stopOut sells the holdings of market's symbols trading at its tick at t that the run's stop
// (StopRule) takes out, whole, and bars their symbols from being bought again for its re-entry days.
// The trigger is the holding's average price less the stop's width. With gap, before the sleeves
// decide, a holding whose session opened at or below its trigger is sold at the open; without, after
// their orders, one whose session's low reached its trigger is sold at the trigger. Each fills 0.1%
// worse, as every fill of a run does.
func (b *backtest) stopOut(ctx context.Context, market string, t time.Time, quotes map[string]Quote, gap bool) error {
	w := b.cfg.Stop.Width
	if !(w > 0) {
		return nil
	}
	loc, _ := locationOf(market)
	today := t.In(loc).Format(shared.DateLayout)
	for _, s := range b.cfg.Sleeves {
		lots := b.books[s.ID].lots
		symbols := make([]string, 0, len(lots))
		for symbol := range lots {
			symbols = append(symbols, symbol)
		}
		sort.Strings(symbols)
		for _, symbol := range symbols {
			l, q := lots[symbol], quotes[symbol]
			if l.qty <= 0 || q.Market != market || !q.At.Equal(t) || s.Strategy == nil {
				continue
			}
			trigger, price := l.avg()*(1-w), q.Price
			if !gap {
				bars := b.data.Prices[symbol].Bars
				i := sort.Search(len(bars), func(i int) bool { return bars[i].Date >= today })
				if i == len(bars) || bars[i].Date != today {
					continue
				}
				low := bars[i].Low
				if !(low > 0) {
					low = math.Min(bars[i].Open, bars[i].Close)
				}
				price = math.Max(low, math.Min(trigger, q.Price))
				if low > trigger {
					continue
				}
			} else if q.Price > trigger {
				continue
			}
			sold := Quote{Market: q.Market, Currency: q.Currency, Price: price, At: t}
			if err := b.fill(ctx, t, s, Target{Symbol: symbol, Kind: TargetQuantity, Evidence: map[string]float64{"stop": trigger}},
				sold, -l.qty); err != nil {
				return err
			}
			b.barred[symbol] = t.AddDate(0, 0, b.cfg.Stop.Reentry)
			b.stops = append(b.stops, StopOut{Date: today, Sleeve: s.ID, Symbol: symbol, Gap: gap})
		}
	}
	return nil
}

// profits are each sleeve's profit at t (realized and the day's flows so far, net of costs, and
// unrealized at the tick's quotes), in the order of the sleeves, and the account's equity.
func (b *backtest) profits(market string, t time.Time, quotes map[string]Quote) ([]float64, float64, error) {
	out := make([]float64, len(b.cfg.Sleeves))
	equity := b.cfg.Capital
	day := tradingDay(t)
	for i, s := range b.cfg.Sleeves {
		p, f := b.books[s.ID], b.today[s.ID]
		v := b.profit[s.ID] + p.realized[day] + f.dist - f.fees - f.taxes
		for symbol, l := range p.lots {
			if l.qty == 0 {
				continue
			}
			q, ok := quotes[symbol]
			if !ok {
				if q, ok = b.quote(symbol, market, t); !ok {
					return nil, 0, fmt.Errorf("%w: no price of %s held on %s", ErrBacktest, symbol, day)
				}
			}
			v += l.qty*q.Price*wonPer(l.currency, b.cfg.USDKRW) - l.cost
		}
		out[i] = v
		equity += v
	}
	return out, equity, nil
}

// rebalance checks the run's reset rule at the first tick of each trading day and resets the sleeves'
// capitals when it is due (Rebalance), then, unless a circuit breaker stopped the day, sells the
// holdings trading at this tick down to what a reset left them.
func (b *backtest) rebalance(ctx context.Context, market string, t time.Time, quotes map[string]Quote, halted bool) error {
	r := b.cfg.Rebalance
	if r.Mode == "" {
		return nil
	}
	if r.Mode == RebalanceYearly {
		if market != "KR" {
			return nil
		}
		if b.checked == "" {
			b.checked = tradingDay(t)
		}
		if halted || !newYear(b.checked, t) {
			return nil
		}
		ms, _, equity, err := b.moneys(market, t, quotes)
		if err != nil {
			return err
		}
		weights := make([]float64, len(ms))
		for i, s := range b.cfg.Sleeves {
			weights[i] = s.Weight
		}
		for i, v := range yearlyTransfers(weights, ms, equity) {
			b.moved[b.cfg.Sleeves[i].ID] += v
		}
		b.checked = tradingDay(t)
		b.rebalances = append(b.rebalances, b.checked)
		return nil
	}
	if day := tradingDay(t); day != b.checked {
		newMonth := b.month != "" && day[:7] != b.month
		b.checked, b.month = day, day[:7]
		profits, equity, err := b.profits(market, t, quotes)
		if err != nil {
			return err
		}
		weights, navs := make([]float64, len(b.cfg.Sleeves)), make([]float64, len(b.cfg.Sleeves))
		for i, s := range b.cfg.Sleeves {
			weights[i], navs[i] = s.Weight, b.capital[s.ID]+profits[i]-b.base[s.ID]
		}
		if r.due(newMonth, weights, navs, equity) {
			b.reset(market, t, quotes, profits, equity)
			b.rebalances = append(b.rebalances, day)
		}
	}
	if halted {
		return nil
	}
	for _, s := range b.cfg.Sleeves {
		for symbol, keep := range b.caps[s.ID] {
			q, ok := quotes[symbol]
			if !ok || q.Market != market || !q.At.Equal(t) || !(wonPer(q.Currency, b.cfg.USDKRW) > 0) {
				continue
			}
			delete(b.caps[s.ID], symbol)
			if held := b.books[s.ID].held(symbol); held > keep {
				ev := map[string]float64{"capital_krw": b.capital[s.ID]}
				target := Target{Symbol: symbol, Kind: TargetQuantity, Value: keep, Evidence: ev}
				if err := b.fill(ctx, t, s, target, q, keep-held); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// reset sets every sleeve's capital to its weight of equity and the cost its strategy sees of each
// holding to the holding's value at the tick's quotes; a sleeve holding more than its capital (with
// the latest leftovers for the sweep sleeve) is to sell each holding down in proportion, or under
// Grow counts its holdings at that capital instead.
func (b *backtest) reset(market string, t time.Time, quotes map[string]Quote, profits []float64, equity float64) {
	for i, s := range b.cfg.Sleeves {
		capital := s.Weight * equity
		b.capital[s.ID], b.base[s.ID] = capital, profits[i]
		if s.Sweep {
			capital += b.leftover
		}
		values, held := map[string]float64{}, 0.0
		for symbol, l := range b.books[s.ID].lots {
			if l.qty == 0 {
				continue
			}
			q, ok := quotes[symbol]
			if !ok {
				q, _ = b.quote(symbol, market, t)
			}
			values[symbol] = l.qty * q.Price * wonPer(l.currency, b.cfg.USDKRW)
			held += values[symbol]
		}
		b.mark[s.ID], b.caps[s.ID] = map[string]float64{}, map[string]float64{}
		scale := 1.0
		if held > capital && held > 0 {
			scale = capital / held
		}
		for symbol, value := range values {
			l := b.books[s.ID].lots[symbol]
			if b.cfg.Rebalance.Mode == RebalanceGrow {
				b.mark[s.ID][symbol] = value*scale - l.cost
				continue
			}
			b.mark[s.ID][symbol] = value - l.cost
			if scale < 1 {
				b.caps[s.ID][symbol] = math.Floor(l.qty * scale)
			}
		}
	}
}

// repick sets the candidates of each stocks sleeve whose candidates a rule picks: at the first tick
// of a week (the engine's selector picks once the week's first trading day starts) the rule picks from
// the pool on what was known at t, and every tick the sleeve's candidates are that pick with the stocks
// it holds (UniverseView.candidates; no overrides or reviews in a backtest).
func (b *backtest) repick(t time.Time, grades map[string][]Grade, notices []Notice, filings map[string]FilingCover) {
	if b.universe == nil {
		return
	}
	if week := weekOf(t); week != b.week {
		b.week, b.picks = week, map[string][]string{}
		pool := make(map[string]PriceHistory, len(b.data.Pool))
		for _, symbol := range b.data.Pool {
			ph, ok := b.data.Prices[symbol]
			if !ok {
				continue
			}
			if b.data.Members != nil {
				loc, _ := locationOf(ph.Market)
				if !MemberOn(b.data.Members[symbol], t.In(loc).Format(shared.DateLayout)) {
					continue
				}
			}
			pool[symbol] = ph
		}
		for _, s := range b.cfg.Sleeves {
			j, ok := s.Strategy.(Stocks)
			if !ok || j.Pool == nil {
				continue
			}
			for _, p := range SelectUniverse(*j.Pool, j.MinGrade, j.VetoDays, t, pool, grades, notices, filings, b.cfg.USDKRW) {
				if p.Picked {
					b.picks[s.ID] = append(b.picks[s.ID], p.Symbol)
					b.universe.Picked[p.Symbol]++
				}
			}
			n := float64(b.universe.Weeks)
			b.universe.MeanPicks = (b.universe.MeanPicks*n + float64(len(b.picks[s.ID]))) / (n + 1)
			b.universe.MeanPool = (b.universe.MeanPool*n + float64(len(pool))) / (n + 1)
			b.universe.Weeks++
		}
	}
	for i, s := range b.cfg.Sleeves {
		j, ok := s.Strategy.(Stocks)
		if !ok || j.Pool == nil {
			continue
		}
		var held []string
		for symbol, l := range b.books[s.ID].lots {
			if l.qty != 0 {
				held = append(held, symbol)
			}
		}
		j.Candidates = UniverseView{Picks: b.picks[s.ID]}.candidates(*j.Pool, held)
		b.cfg.Sleeves[i].Strategy = j
	}
}

// delist sells, at a tick of market on or after a stock's delisting date, every sleeve's holding of
// that market's delisted stocks at delistingPrice, as an ordinary sale of the tick (0.1% worse,
// commission and transaction tax), before the strategies decide; a holding priced at nothing is
// written off without an order.
func (b *backtest) delist(ctx context.Context, market string, t time.Time) error {
	if len(b.data.Delisted) == 0 {
		return nil
	}
	loc, _ := locationOf(market)
	today := t.In(loc).Format(shared.DateLayout)
	for _, s := range b.cfg.Sleeves {
		book := b.books[s.ID]
		var gone []string
		for symbol, l := range book.lots {
			if date, ok := b.data.Delisted[symbol]; ok && l.qty > 0 && date <= today && b.data.Prices[symbol].Market == market {
				gone = append(gone, symbol)
			}
		}
		slices.Sort(gone)
		for _, symbol := range gone {
			ph, shares := b.data.Prices[symbol], book.held(symbol)
			price := delistingPrice(ph.Bars, b.data.Delisted[symbol])
			b.delisted = append(b.delisted, DelistedHolding{Date: today, Sleeve: s.ID, Symbol: symbol, Shares: shares, Price: price})
			if !(price > 0) {
				book.writeOff(symbol, t)
				continue
			}
			target := Target{Symbol: symbol, Kind: TargetQuantity, Evidence: map[string]float64{"delisted": 1}}
			q := Quote{Market: ph.Market, Currency: ph.Currency, Price: price, At: t}
			if err := b.fill(ctx, t, s, target, q, -shares); err != nil {
				return err
			}
		}
	}
	return nil
}

// adjustment asks the run's adjuster for the adjustment of sleeve's new buys on snap, as the engine
// does, and keeps each new key's multiplier for the result; nil without an adjuster or an adjustment.
func (b *backtest) adjustment(sleeve string, snap Snapshot) *AdjustRecord {
	if b.cfg.Adjuster == nil {
		return nil
	}
	a := b.cfg.Adjuster.Adjust(sleeve, snap)
	if a == (Adjustment{}) {
		return nil
	}
	rec := checkAdjustment(a)
	if rec.Fallback != "" {
		return &rec
	}
	b.adjusted.Source = rec.Source
	if sign := (AdjustSign{sleeve, rec.Key, rec.Multiplier}); !slices.Contains(b.adjusted.Signals, sign) {
		b.adjusted.Signals = append(b.adjusted.Signals, sign)
	}
	return &rec
}

func (b *backtest) fee(market string) float64 {
	if market == "US" {
		return b.cfg.Costs.FeeUS
	}
	return b.cfg.Costs.FeeKR
}

// fill writes and books the order that moves sleeve s's holding of target's symbol by qty shares
// (a sale when negative) at q's price, 0.1% worse: the signal, the intent and its sent, accepted and
// filled events, as the engine and the paper broker would leave them.
func (b *backtest) fill(ctx context.Context, t time.Time, s Sleeve, target Target, q Quote, qty float64) error {
	side, price := SideBuy, q.Price*(1+paperSlippage)
	if qty < 0 {
		side, price, qty = SideSell, q.Price*(1-paperSlippage), -qty
	}
	evidence := []byte("{}")
	if len(target.Evidence) > 0 {
		var err error
		if evidence, err = json.Marshal(target.Evidence); err != nil {
			return err
		}
	}
	signal, err := b.ledger.RecordSignal(ctx, Signal{Sleeve: s.ID, Strategy: s.Strategy.Name(), Version: s.Strategy.Version(),
		Mode: ModePaper, AsOf: q.At, Symbol: target.Symbol, TargetKind: target.Kind, Target: target.Value, Evidence: evidence,
		CreatedAt: t})
	if err != nil {
		return err
	}
	b.ids++
	key := fmt.Sprintf("backtest-%06d", b.ids)
	id, err := b.ledger.RecordIntent(ctx, Intent{ClientOrderID: key, Sleeve: s.ID, SignalID: signal, Broker: BrokerPaper,
		Mode: ModePaper, Symbol: target.Symbol, Market: q.Market, Currency: q.Currency, Side: side, OrderType: OrderMarket,
		Quantity: qty, ExpectedAmount: qty * q.Price, RiskPassed: true, Risk: backtestRisk, CreatedAt: t})
	if err != nil {
		return err
	}
	fx := wonPer(q.Currency, b.cfg.USDKRW)
	for _, ev := range []OrderEvent{
		{IntentID: id, At: t, Kind: EventSent},
		{IntentID: id, At: t, Kind: EventAccepted, BrokerOrderID: key},
		{IntentID: id, At: t, Kind: EventFilled, FilledQuantity: qty, AvgPrice: price, FX: fx, BrokerOrderID: key},
	} {
		if _, err := b.ledger.AppendEvent(ctx, ev); err != nil {
			return err
		}
	}
	f := b.today[s.ID]
	if l := b.books[s.ID].lots[target.Symbol]; side == SideSell && l != nil && l.qty > 0 {
		if gain := (price*fx - l.cost/l.qty) * qty; gain > 0 && b.cfg.Costs.GainsTaxed[target.Symbol] {
			f.taxes += gain * b.cfg.Costs.GainsTax
			b.gainsTaxes += gain * b.cfg.Costs.GainsTax
		}
		if m, ok := b.mark[s.ID][target.Symbol]; ok {
			b.mark[s.ID][target.Symbol] = m * math.Max(0, l.qty-qty) / l.qty
		}
	}
	b.books[s.ID].apply(fill{intentID: id, sleeve: s.ID, symbol: target.Symbol, currency: q.Currency, side: side,
		quantity: qty, price: price, fx: fx, at: t})
	value := qty * price * fx
	f.fees += value * b.fee(q.Market)
	if side == SideSell && q.Market == "KR" && !b.cfg.Costs.TaxFree[target.Symbol] {
		f.taxes += value * b.cfg.Costs.SellTaxKR
	}
	b.traded += value
	b.orders[s.ID]++
	return nil
}

// close ends the trading day day at t (07:00 Seoul after it): each sleeve's holdings at the closes
// settled by then and its profit of the day go to the ledger, and the day's equity is kept.
func (b *backtest) close(ctx context.Context, day string, t time.Time) error {
	equity := b.cfg.Capital
	for _, s := range b.cfg.Sleeves {
		p := b.books[s.ID]
		var ps []Position
		unrealized := 0.0
		for symbol, l := range p.lots {
			if l.qty == 0 {
				continue
			}
			q, ok := b.quote(symbol, "", t)
			if !ok {
				return fmt.Errorf("%w: no close of %s held on %s", ErrBacktest, symbol, day)
			}
			fx := wonPer(l.currency, b.cfg.USDKRW)
			ps = append(ps, Position{Date: day, Broker: BrokerPaper, Sleeve: s.ID, Symbol: symbol, Currency: l.currency,
				Quantity: l.qty, AvgPrice: l.avg(), Cost: l.cost, Close: q.Price, FX: fx})
			unrealized += l.qty*q.Price*fx - l.cost
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i].Symbol < ps[j].Symbol })
		if len(ps) > 0 {
			if err := b.ledger.RecordPositions(ctx, day, BrokerPaper, s.ID, ps); err != nil {
				return err
			}
		}
		f := b.today[s.ID]
		realized := p.realized[day] + f.dist
		if capital := b.capital[s.ID]; capital > 0 {
			if err := b.ledger.RecordPnL(ctx, DailyPnL{Date: day, Broker: BrokerPaper, Sleeve: s.ID, Realized: realized,
				Unrealized: unrealized, Fees: f.fees, Taxes: f.taxes, Capital: capital}); err != nil {
				return err
			}
		}
		b.profit[s.ID] += realized - f.fees - f.taxes
		equity += b.profit[s.ID] + unrealized
		b.total.dist, b.total.fees, b.total.taxes = b.total.dist+f.dist, b.total.fees+f.fees, b.total.taxes+f.taxes
		*f = flows{}
	}
	b.days, b.equity = append(b.days, day), append(b.equity, equity)
	if b.bench != nil {
		value := b.bench.cash
		if b.bench.shares > 0 {
			q, _ := b.quote(b.bench.symbol, "", t)
			value += b.bench.shares * q.Price * wonPer(q.Currency, b.cfg.USDKRW)
		}
		b.bench.equity = append(b.bench.equity, value)
	}
	return nil
}

// curve is the compound yearly return, the deepest fall from a high and the yearly volatility of the
// day-end equity series from start over years.
func curve(start float64, equity []float64, years float64) (cagr, drawdown, volatility float64) {
	end := equity[len(equity)-1]
	if years > 0 && end > 0 {
		cagr = math.Pow(end/start, 1/years) - 1
	}
	peak, prev := start, start
	var returns []float64
	for _, e := range equity {
		peak = math.Max(peak, e)
		if peak > 0 {
			drawdown = math.Max(drawdown, (peak-e)/peak)
		}
		if prev > 0 {
			returns = append(returns, e/prev-1)
		}
		prev = e
	}
	if len(returns) > 1 && years > 0 {
		mean := 0.0
		for _, r := range returns {
			mean += r
		}
		mean /= float64(len(returns))
		ss := 0.0
		for _, r := range returns {
			ss += (r - mean) * (r - mean)
		}
		volatility = math.Sqrt(ss/float64(len(returns)-1)) * math.Sqrt(float64(len(returns))/years)
	}
	return cagr, drawdown, volatility
}

// ratios are the yearly Sharpe ratio (the mean daily return over its standard deviation, both made
// yearly, against no risk-free return), the Sortino ratio (the same mean over the downside deviation:
// the root mean square of the daily returns below zero) and the Calmar ratio (cagr over drawdown) of the
// day-end equity series from start over years; 0 where a ratio has no denominator.
func ratios(start float64, equity []float64, years, cagr, drawdown float64) (sharpe, sortino, calmar float64) {
	if drawdown > 0 {
		calmar = cagr / drawdown
	}
	prev := start
	var returns []float64
	for _, e := range equity {
		if prev > 0 {
			returns = append(returns, e/prev-1)
		}
		prev = e
	}
	if len(returns) < 2 || !(years > 0) {
		return 0, 0, calmar
	}
	n := float64(len(returns))
	perYear := n / years
	mean, down := 0.0, 0.0
	for _, r := range returns {
		mean += r / n
		if r < 0 {
			down += r * r / n
		}
	}
	ss := 0.0
	for _, r := range returns {
		ss += (r - mean) * (r - mean)
	}
	if sd := math.Sqrt(ss / (n - 1)); sd > 0 {
		sharpe = mean / sd * math.Sqrt(perYear)
	}
	if down > 0 {
		sortino = mean / math.Sqrt(down) * math.Sqrt(perYear)
	}
	return sharpe, sortino, calmar
}

func (b *backtest) result(symbols []string, from time.Time) BacktestResult {
	first, _ := time.ParseInLocation(shared.DateLayout, b.days[0], shared.Seoul)
	last, _ := time.ParseInLocation(shared.DateLayout, b.days[len(b.days)-1], shared.Seoul)
	years := last.AddDate(0, 0, 1).Sub(first).Hours() / 24 / 365.25
	r := BacktestResult{From: b.days[0], To: b.days[len(b.days)-1], Days: len(b.days), Capital: b.cfg.Capital,
		Equity: b.equity[len(b.equity)-1], Fees: b.total.fees, Taxes: b.total.taxes, Distributions: b.total.dist,
		MarketActions: b.actions, Adjust: b.adjusted, GainsTaxes: b.gainsTaxes, Rebalance: b.cfg.Rebalance.String(),
		Rebalances: b.rebalances, Stops: b.stops}
	r.Return = r.Equity/r.Capital - 1
	r.CAGR, r.MaxDrawdown, r.Volatility = curve(r.Capital, b.equity, years)
	r.Sharpe, r.Sortino, r.Calmar = ratios(r.Capital, b.equity, years, r.CAGR, r.MaxDrawdown)
	r.Universe, r.Delisted = b.universe, b.delisted
	if r.Rebalances == nil {
		r.Rebalances = []string{}
	}
	mean := 0.0
	for _, e := range b.equity {
		mean += e / float64(len(b.equity))
	}
	if mean > 0 && years > 0 {
		r.Turnover = b.traded / 2 / mean / years
	}
	at := time.Date(last.Year(), last.Month(), last.Day()+1, dayStartHour, 0, 0, 0, shared.Seoul)
	for _, s := range b.cfg.Sleeves {
		sr := SleeveResult{ID: s.ID, Capital: s.Weight * b.cfg.Capital, Orders: b.orders[s.ID], Rest: b.rests[s.ID]}
		if s.Strategy != nil {
			sr.Strategy = s.Strategy.Name()
		}
		unrealized := 0.0
		for symbol, l := range b.books[s.ID].lots {
			if l.qty == 0 {
				continue
			}
			q, _ := b.quote(symbol, "", at)
			value := l.qty * q.Price * wonPer(l.currency, b.cfg.USDKRW)
			sr.Value += value
			unrealized += value - l.cost
		}
		sr.Profit = b.profit[s.ID] + unrealized
		sr.Contribution = sr.Profit / b.cfg.Capital
		if sr.Capital > 0 {
			sr.Return = sr.Profit / sr.Capital
		}
		r.Orders += sr.Orders
		r.Sleeves = append(r.Sleeves, sr)
		if m, ok := s.Strategy.(DualMomentum); ok && m.Credit.Cut > 0 {
			c := &CreditResult{Cut: m.Credit.Cut, Level: m.Credit.Level, Rise: m.Credit.Rise, Stressed: []string{}, Unread: []string{}}
			if n := len(b.data.HighYield); n > 0 {
				c.FirstReading, c.LastReading = b.data.HighYield[0].Date, b.data.HighYield[n-1].Date
			}
			stressed, unread := CreditStress(m.Credit, b.data.HighYield, first, last,
				func(day time.Time) bool { return b.session("KR", day) })
			c.Stressed, c.Unread = append(c.Stressed, stressed...), append(c.Unread, unread...)
			r.Credit = c
		}
	}
	if b.bench != nil {
		br := &BenchmarkResult{Symbol: b.bench.symbol, Equity: b.bench.equity[len(b.bench.equity)-1]}
		br.Return = br.Equity/b.cfg.Capital - 1
		br.CAGR, br.MaxDrawdown, br.Volatility = curve(b.cfg.Capital, b.bench.equity, years)
		br.Sharpe, br.Sortino, br.Calmar = ratios(b.cfg.Capital, b.bench.equity, years, br.CAGR, br.MaxDrawdown)
		r.Benchmark = br
	}
	for _, s := range b.stand {
		s.Days = sort.Search(len(b.days), func(i int) bool { return b.days[i] > s.To })
		r.Synthetic = append(r.Synthetic, s)
	}
	lookback := from.Add(-dailySpan).Format(shared.DateLayout)
	for _, symbol := range symbols {
		c := BacktestCoverage{Symbol: symbol}
		if bars := b.data.Prices[symbol].Bars; len(bars) > 0 {
			c.FirstBar, c.LastBar = bars[0].Date, bars[len(bars)-1].Date
		}
		if closes := b.data.Daily[symbol]; len(closes) > 0 {
			c.FirstClose, c.LastClose = closes[0].Date, closes[len(closes)-1].Date
		}
		c.Short = c.FirstBar > b.cfg.From || c.FirstClose == "" || c.FirstClose > lookback
		r.Coverage = append(r.Coverage, c)
	}
	return r
}
