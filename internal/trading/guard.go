package trading

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The data and market checks (docs/trading.md 6 '데이터 이상과 시장 조치'). Data the engine cannot trust
// (quotes that stop or jump, a feed or rate that stays away, daily collections that fall behind) and a
// market-wide circuit breaker halt the engine, which only the owner resumes: but for the daily
// collections, whose halt the engine lifts once the stored bars are back (liftDaily). A measure on one symbol
// (VI, a trading halt, an investment warning, a managed issue) or a market's sidecar blocks those
// orders only while it lasts.

// Guard holds the thresholds of the data and market checks. A zero field takes its default
// (guardKeys); GuardFromEnv reads them from STOCKS_TRADING_GUARD_*.
type Guard struct {
	// FeedDownMin: quote reads that keep failing this many minutes while a market is in session halt
	// (feed_down).
	FeedDownMin float64
	// QuoteStallMin: no new trade of any symbol of a market this many minutes into its session halts
	// (quote_stall); SymbolStallMin: one symbol without a new trade this long while others of its
	// market trade blocks its orders (a trading halt or LULD pause the broker does not report).
	QuoteStallMin  float64
	SymbolStallMin float64
	// PriceJump: a price that moved more than this fraction from the previous read within one session
	// halts (price_jump).
	PriceJump float64
	// FXMissingMin: the USD/KRW rate unreadable this many minutes while a dollar symbol needs it and a
	// market is in session halts (fx_missing).
	FXMissingMin float64
	// DailyLagSessions: a sleeve symbol whose newest stored daily bar (Toss or Yahoo) is more than this
	// many finished sessions behind halts (daily_stale).
	DailyLagSessions float64
	// KRBreaker: KOSPI or KOSDAQ this fraction below its previous close is the first level of the KRX
	// circuit breaker and halts; KRSidecar: either this fraction off its previous close (up or down)
	// holds the KRX buys. USBreaker: SPY this fraction below its previous close is the first level of the
	// market-wide circuit breaker of the US exchanges and halts.
	KRBreaker float64
	KRSidecar float64
	USBreaker float64
	// SpreadBp and DepthRatio are the quote book check of a buy (CheckBook): a spread wider than this
	// many basis points of the mid (and more than one tick), or more shares than this fraction of the
	// best ask's volume, holds it.
	SpreadBp   float64
	DepthRatio float64
}

// guardKey is one threshold: its key (the variable is guardEnv of it), its default, whether it is a
// fraction (at most 1), and its field.
type guardKey struct {
	key      string
	fallback float64
	fraction bool
	field    func(*Guard) *float64
}

// guardKeys are the thresholds and their defaults, chosen to stop early: a halt waits for the owner, a
// block clears by itself.
var guardKeys = []guardKey{
	{"feed_down_min", 5, false, func(g *Guard) *float64 { return &g.FeedDownMin }},
	{"quote_stall_min", 5, false, func(g *Guard) *float64 { return &g.QuoteStallMin }},
	{"symbol_stall_min", 3, false, func(g *Guard) *float64 { return &g.SymbolStallMin }},
	{"price_jump", 0.1, true, func(g *Guard) *float64 { return &g.PriceJump }},
	{"fx_missing_min", 5, false, func(g *Guard) *float64 { return &g.FXMissingMin }},
	{"daily_lag_sessions", 2, false, func(g *Guard) *float64 { return &g.DailyLagSessions }},
	{"kr_breaker", 0.08, true, func(g *Guard) *float64 { return &g.KRBreaker }},
	{"kr_sidecar", 0.04, true, func(g *Guard) *float64 { return &g.KRSidecar }},
	{"us_breaker", 0.07, true, func(g *Guard) *float64 { return &g.USBreaker }},
	{"spread_bp", 20, false, func(g *Guard) *float64 { return &g.SpreadBp }},
	{"depth_ratio", 0.5, false, func(g *Guard) *float64 { return &g.DepthRatio }},
}

// guardEnv is the variable of a threshold: STOCKS_TRADING_GUARD_ and the key in upper case.
func guardEnv(key string) string { return "STOCKS_TRADING_GUARD_" + strings.ToUpper(key) }

// withDefaults is g with each zero field at its default.
func (g Guard) withDefaults() Guard {
	for _, k := range guardKeys {
		if p := k.field(&g); *p == 0 {
			*p = k.fallback
		}
	}
	return g
}

// GuardFromEnv reads the thresholds of the data and market checks (guardEnv of each key). An empty
// variable keeps the default; one that is not a number above 0 (at most 1 for a fraction) keeps it too
// and is a problem named by variable.
func GuardFromEnv() (Guard, []string) {
	var g Guard
	var problems []string
	for _, k := range guardKeys {
		raw := strings.TrimSpace(os.Getenv(guardEnv(k.key)))
		if raw == "" {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(v > 0) || math.IsInf(v, 0) || k.fraction && v > 1 {
			problems = append(problems, guardEnv(k.key)+" is not a number above 0 (at most 1 for a fraction): the default is kept")
			continue
		}
		*k.field(&g) = v
	}
	return g.withDefaults(), problems
}

// The flags of a symbol: the market measures and cautions that block its orders while they last. The
// flags of flagStopsAll block every order; any other flag (an unknown one among them) blocks buys.
const (
	FlagVI                = "vi"                 // a volatility interruption (static or dynamic) is on
	FlagInvestmentWarning = "investment_warning" // designated 투자경고
	FlagInvestmentRisk    = "investment_risk"    // designated 투자위험
	FlagManaged           = "managed"            // designated 관리종목
	FlagTradingHalt       = "trading_halt"       // trading stopped for now (KIS temp_stop_yn)
	FlagStall             = "stall"              // no trade for Guard.SymbolStallMin while its market trades
	FlagLiquidation       = "liquidation"        // a delisting trade (정리매매)
	FlagOverheated        = "overheated"         // designated 단기과열
	FlagWarrants          = "warrants"           // a subscription warrant (신주인수권)
	FlagUnknown           = "unknown"            // the symbol's measures could not be read
	// FlagNoDaily is no market flag: the status names with it a sleeve symbol whose buys wait for its
	// first stored daily bars (Engine.await).
	FlagNoDaily = "no_daily"
	// FlagStopLoss is no market flag either: the status names with it a symbol a broker stop sold,
	// whose buys wait for the re-entry time to pass (Engine.holdReentries).
	FlagStopLoss = "stop_loss"
)

var flagStopsAll = map[string]bool{FlagVI: true, FlagInvestmentWarning: true, FlagInvestmentRisk: true, FlagManaged: true,
	FlagTradingHalt: true, FlagStall: true}

// KRXStatus is a domestic symbol's state as KIS's current price quotation (inquire-price) reports it:
// mang_issu_cls_code, temp_stop_yn, sltr_yn, short_over_yn and mrkt_warn_cls_code ("00" none, "01"
// 투자주의, "02" 투자경고, "03" 투자위험).
type KRXStatus struct {
	Managed, Halted, Liquidation, Overheated bool
	Warning                                  string
}

// Flags are the flags s calls for. 투자주의 blocks nothing; a market warning code it does not know is
// FlagUnknown.
func (s KRXStatus) Flags() []string {
	var out []string
	for _, f := range []struct {
		on   bool
		flag string
	}{{s.Managed, FlagManaged}, {s.Halted, FlagTradingHalt}, {s.Liquidation, FlagLiquidation}, {s.Overheated, FlagOverheated}} {
		if f.on {
			out = append(out, f.flag)
		}
	}
	switch s.Warning {
	case "", "00", "01":
	case "02":
		out = append(out, FlagInvestmentWarning)
	case "03":
		out = append(out, FlagInvestmentRisk)
	default:
		out = append(out, FlagUnknown)
	}
	return out
}

// FlagFunc reads the flags of symbols; a symbol without any is missing from the answer.
type FlagFunc func(ctx context.Context, symbols []string) (map[string][]string, error)

// IndexLevel is a market reference of the circuit breaker checks: its latest level and the close of
// its session before today's.
type IndexLevel struct {
	Name      string
	Last      float64
	PrevClose float64
}

// IndexFunc reads market's references ("KR": KOSPI and KOSDAQ, "US": SPY) at at.
type IndexFunc func(ctx context.Context, market string, at time.Time) ([]IndexLevel, error)

// Collected is a symbol's newest stored daily bar: its market-local date at Toss and at Yahoo ("" for
// none).
type Collected struct{ Toss, Yahoo string }

// CollectedFunc reads the newest stored daily bars of symbols; a symbol without any is missing.
type CollectedFunc func(ctx context.Context, symbols []string) (map[string]Collected, error)

// breakerLevels are the falls of the exchanges' later circuit breaker levels: KRX 15% and 20%, the US
// exchanges 13% and 20%. The first level is the guard's.
var breakerLevels = map[string][2]float64{"KR": {0.15, 0.20}, "US": {0.13, 0.20}}

// marketCall is what a market's references call for: the circuit breaker level the steepest fall
// reaches (0 for none), whether a move is wide enough for a KRX sidecar, and the reference that moved
// most and its move from the previous close.
type marketCall struct {
	breaker int
	sidecar bool
	name    string
	move    float64
}

// assessMarket is what market's references call for (docs/trading.md 6). ok is false when they cannot
// tell: none, or one without a level or a previous close.
func (g Guard) assessMarket(market string, levels []IndexLevel) (marketCall, bool) {
	first, later := g.KRBreaker, breakerLevels[market]
	if market == "US" {
		first = g.USBreaker
	}
	var c marketCall
	for _, l := range levels {
		if !(l.Last > 0) || !(l.PrevClose > 0) || math.IsInf(l.Last, 0) || math.IsInf(l.PrevClose, 0) {
			return marketCall{}, false
		}
		move := l.Last/l.PrevClose - 1
		if c.name == "" || math.Abs(move) > math.Abs(c.move) {
			c.name, c.move = l.Name, move
		}
		if drop := -move; drop >= first {
			level := 1
			for _, v := range later {
				if drop >= v {
					level++
				}
			}
			c.breaker = max(c.breaker, level)
		}
		c.sidecar = c.sidecar || market == "KR" && math.Abs(move) >= g.KRSidecar
	}
	return c, len(levels) > 0
}

// quoteFindings is what the quote checks found: the anomaly that halts ("" for none), the symbols
// priced at or below zero (to be dropped) and those whose trades stalled while others of their market
// traded.
type quoteFindings struct {
	trigger HaltTrigger
	invalid []string
	stalled []string
}

// checkQuotes checks a tick's quotes at now against the latest earlier quote of each symbol (prev):
// a price at or below zero (price_invalid); a move over PriceJump from a trade earlier in the same
// session (price_jump; the opening gap is not one); and, for each market in its continuous session,
// no new trade of any of its symbols for QuoteStallMin (quote_stall) or of some for SymbolStallMin
// (stalled). A trade before the session's open counts as one at the open, and a suspended symbol does
// not count.
func (g Guard) checkQuotes(now time.Time, prev, cur map[string]Quote) quoteFindings {
	var f quoteFindings
	symbols := make([]string, 0, len(cur))
	for s := range cur {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)
	sessions := map[string]Session{}
	for _, m := range []string{"KR", "US"} {
		if s, ok := OrderSession(m, now); ok && s.Contains(now) {
			sessions[m] = s
		}
	}
	jumped := false
	stale, counted, trading := map[string][]string{}, map[string]int{}, map[string]int{}
	for _, symbol := range symbols {
		q := cur[symbol]
		if !(q.Price > 0) {
			f.invalid = append(f.invalid, symbol)
			continue
		}
		s, open := sessions[q.Market]
		if !open {
			continue
		}
		if p, ok := prev[symbol]; ok && p.Price > 0 && !p.At.Before(s.Open) && q.At.After(p.At) &&
			math.Abs(q.Price/p.Price-1) > g.PriceJump {
			jumped = true
		}
		if q.Suspended {
			continue
		}
		since := q.At
		if since.Before(s.Open) {
			since = s.Open
		}
		age := now.Sub(since)
		if age > minutes(g.SymbolStallMin) {
			stale[q.Market] = append(stale[q.Market], symbol)
		}
		if age <= minutes(g.QuoteStallMin) {
			trading[q.Market]++
		}
		counted[q.Market]++
	}
	stalledAll := false
	for _, m := range []string{"KR", "US"} {
		stalledAll = stalledAll || counted[m] > 0 && trading[m] == 0
		f.stalled = append(f.stalled, stale[m]...)
	}
	switch {
	case len(f.invalid) > 0:
		f.trigger = TriggerBadPrice
	case jumped:
		f.trigger = TriggerPriceJump
	case stalledAll:
		f.trigger = TriggerQuoteStall
	}
	return f
}

// sessionsBehind counts market's sessions after the local date last that had ended by now, up to
// limit+1; a date that does not read (none stored) is limit+1. A day the holiday table does not list
// counts as none.
func sessionsBehind(market, last string, now time.Time, limit int) int {
	loc := shared.Seoul
	if market == "US" {
		loc = shared.NewYork
	}
	day, err := time.ParseInLocation(shared.DateLayout, last, loc)
	if err != nil {
		return limit + 1
	}
	n := 0
	for d := day.AddDate(0, 0, 1); n <= limit && !d.After(now); d = d.AddDate(0, 0, 1) {
		if s, ok := OrderSession(market, d.Add(12*time.Hour)); ok && !now.Before(s.Close) {
			n++
		}
	}
	return n
}

// sessionOpen reports whether either market is in its continuous session at now.
func sessionOpen(now time.Time) bool {
	for _, m := range []string{"KR", "US"} {
		if s, ok := OrderSession(m, now); ok && s.Contains(now) {
			return true
		}
	}
	return false
}

// errNoFX is a tick whose quotes read but whose USD/KRW rate did not; errNoQuotes a quote read that
// answered for none of the symbols.
var (
	errNoFX     = errors.New("the USD/KRW rate does not read")
	errNoQuotes = errors.New("no symbol was quoted")
)

// statusEvery is how often the engine reads Config.Status again: KIS's designations change daily.
const statusEvery = 10 * time.Minute

// flagged is a symbol whose orders the engine blocks: its market and its flags, sorted.
type flagged struct {
	market string
	flags  []string
}

// down reports how long the input behind t has kept failing at now (0 when it reads, or failed first
// now).
func (e *Engine) down(t HaltTrigger, failed bool, now time.Time) time.Duration {
	if !failed {
		delete(e.failing, t)
		return 0
	}
	since, ok := e.failing[t]
	if !ok || now.Before(since) {
		e.failing[t] = now
		return 0
	}
	return now.Sub(since)
}

// watchFeed halts when the quotes (feed_down) or the USD/KRW rate (fx_missing) have kept failing to
// read past their thresholds while a market is in session. err is the tick's read.
func (e *Engine) watchFeed(ctx context.Context, now time.Time, err error) error {
	g, open := e.cfg.Guard, sessionOpen(now)
	noFX := errors.Is(err, errNoFX)
	if d := e.down(TriggerFeedDown, err != nil && !noFX, now); open && d >= minutes(g.FeedDownMin) {
		return e.autoHalt(ctx, now, TriggerFeedDown)
	}
	if d := e.down(TriggerNoFX, noFX, now); open && d >= minutes(g.FXMissingMin) {
		return e.autoHalt(ctx, now, TriggerNoFX)
	}
	return nil
}

// watchQuotes checks the tick's quotes (Guard.checkQuotes): one priced at or below zero is dropped, and
// an anomaly halts. It returns the symbols whose trades stalled and whether an anomaly was found.
func (e *Engine) watchQuotes(ctx context.Context, now time.Time, quotes map[string]Quote) ([]string, bool, error) {
	f := e.cfg.Guard.checkQuotes(now, e.prev, quotes)
	for _, s := range f.invalid {
		delete(quotes, s)
	}
	for s, q := range quotes {
		e.prev[s] = q
	}
	if f.trigger == "" {
		return f.stalled, false, nil
	}
	return f.stalled, true, e.autoHalt(ctx, now, f.trigger)
}

// dailyLiftChecks is how many checks of the stored daily bars in a row, inputsEvery apart, must find
// none behind before the engine lifts its own daily_stale halt (docs/trading.md 6). One reading can
// catch a collection half written, and a halt lifted on it sends orders that cannot be taken back,
// while strategies that read daily bars lose nothing by waiting ten more minutes.
const dailyLiftChecks = 2

// storedDaily counts, at most every inputsEvery (due is false in between and with nothing to check),
// the sleeve symbols whose newest stored daily bar at Toss or Yahoo is more than DailyLagSessions
// finished sessions of its market behind, and those it cannot tell for want of a quote this tick: the
// quote names the market. A symbol whose trading is suspended is neither: it has no session to
// collect. Nor is one with no stored bar at Toss or at Yahoo that no sleeve of books holds: it is new
// to the sleeves, not left behind by the collections, and waits for its first bars with its buys held
// (await). err is the read's.
func (e *Engine) storedDaily(ctx context.Context, now time.Time, mkt market, books map[string]*positions) (behind, unseen int, due bool, err error) {
	if e.cfg.Collected == nil || !e.dailyAt.IsZero() && now.Sub(e.dailyAt) < inputsEvery && !now.Before(e.dailyAt) {
		return 0, 0, false, nil
	}
	symbols := SleeveSymbols(e.cfg.Sleeves)
	if len(symbols) == 0 {
		return 0, 0, false, nil
	}
	e.dailyAt = now
	got, err := e.cfg.Collected(ctx, symbols)
	if err != nil {
		return 0, 0, true, err
	}
	lag := int(e.cfg.Guard.DailyLagSessions)
	awaiting := map[string]bool{}
	for _, s := range symbols {
		q, ok := mkt.quotes[s]
		switch c := got[s]; {
		case (c.Toss == "" || c.Yahoo == "") && !holds(books, s):
			awaiting[s] = true
		case !ok:
			unseen++
		case q.Suspended:
		case sessionsBehind(q.Market, c.Toss, now, lag) > lag || sessionsBehind(q.Market, c.Yahoo, now, lag) > lag:
			behind++
		}
	}
	e.await(awaiting)
	return behind, unseen, true, nil
}

// holds reports whether a sleeve of books holds symbol.
func holds(books map[string]*positions, symbol string) bool {
	for _, p := range books {
		if p.held(symbol) != 0 {
			return true
		}
	}
	return false
}

// await sets the sleeve symbols waiting for their first stored daily bars to next, logging a change
// of their count, and asks the collections to fetch them now (Config.Backfill). Their buys are held
// (Engine.stops) until a check finds their bars; the account trades on.
func (e *Engine) await(next map[string]bool) {
	if len(next) != e.awaitLogged {
		e.awaitLogged = len(next)
		if len(next) == 0 {
			log.Printf("trading: book %s: every sleeve symbol has stored daily bars", e.Book())
		} else {
			log.Printf("trading: book %s: %d sleeve symbols wait for their first stored daily bars; their buys are held",
				e.Book(), len(next))
		}
	}
	e.awaiting = next
	if len(next) > 0 && e.cfg.Backfill != nil {
		e.cfg.Backfill(slices.Sorted(maps.Keys(next)))
	}
}

// watchDaily halts (daily_stale) when storedDaily finds a sleeve symbol's stored daily bars behind: the
// daily collections are failing. A symbol without a quote this tick is not checked, one waiting for
// its first bars only has its buys held, and a read that fails halts nothing. It reports whether it
// halted.
func (e *Engine) watchDaily(ctx context.Context, now time.Time, mkt market, books map[string]*positions) (bool, error) {
	behind, _, due, err := e.storedDaily(ctx, now, mkt, books)
	if err != nil {
		log.Printf("trading: the stored daily bars: %v", err)
		return false, nil
	}
	if !due || behind == 0 {
		return false, nil
	}
	log.Printf("trading: the stored daily bars of %d sleeve symbols are more than %d sessions behind", behind,
		int(e.cfg.Guard.DailyLagSessions))
	// The checks that lift this halt count from it.
	e.dailyOK, e.dailyNote = 0, ""
	return true, e.autoHalt(ctx, now, TriggerDailyStale)
}

// liftDaily lifts the engine's own daily_stale halt, st of a halted tick, once the stored daily bars
// are back (docs/trading.md 6): dailyLiftChecks checks of storedDaily in a row tell every sleeve symbol
// and find none behind. A check that finds one behind, cannot tell one (unlike watchDaily: a symbol
// left out must not lift a halt) or fails to read starts the count anew. A halt with another cause or
// the owner's own halt on it is not self-clearing and stays. The state returns to the one before the
// halt (Ledger.liftHalt), logged and alerted, and the next tick trades under it.
func (e *Engine) liftDaily(ctx context.Context, now time.Time, st State, mkt market, books map[string]*positions) error {
	if !st.selfClearing() || st.Reason != string(TriggerDailyStale) {
		return nil
	}
	behind, unseen, due, err := e.storedDaily(ctx, now, mkt, books)
	if !due {
		return nil
	}
	stays := ""
	switch {
	case err != nil:
		stays = fmt.Sprintf("the stored daily bars do not read: %v", err)
	case behind > 0 || unseen > 0:
		stays = fmt.Sprintf("%d sleeve symbols are behind and %d have no quote to tell by", behind, unseen)
	case e.dailyOK+1 >= dailyLiftChecks:
		next, lifted, err := e.ledger.liftHalt(ctx, TriggerDailyStale, now)
		if err != nil {
			return err
		}
		if lifted {
			e.dailyOK, e.dailyNote = 0, ""
			log.Printf("trading: book %s: the stored daily bars are back; the daily_stale halt is lifted to %s", e.Book(), next.Halt)
			e.cfg.Alerts.haltLifted(next, TriggerDailyStale, now)
			return nil
		}
		stays = "the audit does not hold the state before it"
	default:
		e.dailyOK, e.dailyNote = e.dailyOK+1, ""
		log.Printf("trading: book %s: the stored daily bars are back (check %d of %d before the daily_stale halt lifts)",
			e.Book(), e.dailyOK, dailyLiftChecks)
		return nil
	}
	// The same outcome is logged once, not every check.
	if e.dailyOK = 0; stays != e.dailyNote {
		e.dailyNote = stays
		log.Printf("trading: book %s: the daily_stale halt stays: %s", e.Book(), stays)
	}
	return nil
}

// liftStaleQuotes lifts a stale_quotes halt an earlier version saved and returns the state after
// (docs/trading.md 6): one symbol's old quote no longer moves the account's state, so nothing is left to
// wait for once the check's quotes read. A halt with another cause or the owner's stays.
func (e *Engine) liftStaleQuotes(ctx context.Context, now time.Time, st State) (State, error) {
	if !st.selfClearing() || st.Reason != string(TriggerStaleQuotes) {
		return st, nil
	}
	next, lifted, err := e.ledger.liftHalt(ctx, TriggerStaleQuotes, now)
	if err != nil {
		return st, err
	}
	if lifted {
		log.Printf("trading: book %s: the stale_quotes halt is lifted to %s", e.Book(), next.Halt)
		e.cfg.Alerts.haltLifted(next, TriggerStaleQuotes, now)
	}
	return next, nil
}

// watchMarket runs, for each market in its continuous session, the market checks before the sleeves
// decide (docs/trading.md 6): a circuit breaker its references show halts; a sidecar, or references
// that do not read, hold its buys; and each of its quoted symbols is blocked as its flags say (stalled,
// Config.Warnings each tick, Config.Status every statusEvery; a source that fails flags them unknown).
// A stalled ETF whose quote book stands in for its trades (Engine.standIn) is only seldom traded: it is
// not flagged stalled, and the other flags still tell a trading halt.
// A market out of session keeps its blocks until its next session. It reports whether it halted.
func (e *Engine) watchMarket(ctx context.Context, now time.Time, mkt market, stalled []string, account Limits) (bool, error) {
	g := e.cfg.Guard
	for _, m := range []string{"KR", "US"} {
		if s, ok := OrderSession(m, now); !ok || !s.Contains(now) {
			continue
		}
		hold := ""
		if e.cfg.Indices != nil {
			levels, err := e.cfg.Indices(ctx, m, now)
			c, ok := g.assessMarket(m, levels)
			switch {
			case err != nil || !ok:
				if err != nil {
					log.Printf("trading: the %s market references: %v", m, err)
				}
				hold = "unknown"
			case c.breaker > 0:
				trigger := TriggerKRBreaker
				if m == "US" {
					trigger = TriggerUSBreaker
				}
				log.Printf("trading: %s circuit breaker level %d estimated: %s %.1f%% from the previous close", m, c.breaker, c.name, c.move*100)
				return true, e.autoHalt(ctx, now, trigger)
			case c.sidecar:
				hold = "sidecar"
			}
		}
		e.holdBuys(m, hold, now)

		var symbols []string
		for s, q := range mkt.quotes {
			if q.Market == m {
				symbols = append(symbols, s)
			}
		}
		sort.Strings(symbols)
		flags := map[string][]string{}
		for _, s := range stalled {
			q := mkt.quotes[s]
			if q.Market != m {
				continue
			}
			if _, quoted := e.standIn(ctx, now, s, q, account, &CheckRecord{}); !quoted {
				flags[s] = append(flags[s], FlagStall)
			}
		}
		if m == "KR" && len(symbols) > 0 {
			if e.cfg.Warnings != nil {
				got, err := e.cfg.Warnings(ctx, symbols)
				if err != nil {
					log.Printf("trading: the KRX symbols' warnings: %v", err)
				}
				addFlags(flags, symbols, got, err)
			}
			if e.cfg.Status != nil {
				if e.statusAt.IsZero() || now.Sub(e.statusAt) >= statusEvery || now.Before(e.statusAt) || !slices.Equal(e.statusFor, symbols) {
					got, err := e.cfg.Status(ctx, symbols)
					if err != nil {
						log.Printf("trading: the KRX symbols' status: %v", err)
						e.status, e.statusAt = nil, time.Time{}
					} else {
						e.status, e.statusAt, e.statusFor = got, now, symbols
					}
				}
				var err error
				if e.status == nil {
					err = errors.New("unread")
				}
				addFlags(flags, symbols, e.status, err)
			}
		}
		e.flag(m, flags, now)
	}
	return false, nil
}

// addFlags adds got's flags of symbols to flags, or FlagUnknown to each when err is not nil.
func addFlags(flags map[string][]string, symbols []string, got map[string][]string, err error) {
	for _, s := range symbols {
		if err != nil {
			flags[s] = append(flags[s], FlagUnknown)
		} else {
			flags[s] = append(flags[s], got[s]...)
		}
	}
}

// holdBuys holds market's buys for reason ("" lifts the hold), logging and alerting a change.
func (e *Engine) holdBuys(market, reason string, now time.Time) {
	if e.held[market] == reason {
		return
	}
	if reason == "" {
		delete(e.held, market)
		log.Printf("trading: %s buys are no longer held", market)
	} else {
		e.held[market] = reason
		log.Printf("trading: %s buys are held (%s)", market, reason)
	}
	e.cfg.Alerts.buysHeld(market, reason, now)
}

// flag sets the blocks of market's symbols to flags, logging and alerting each change: symbols of
// market without flags are cleared.
func (e *Engine) flag(market string, flags map[string][]string, now time.Time) {
	symbols := make([]string, 0, len(flags)+len(e.flagged))
	for s := range flags {
		symbols = append(symbols, s)
	}
	for s, f := range e.flagged {
		if f.market == market {
			if _, ok := flags[s]; !ok {
				symbols = append(symbols, s)
			}
		}
	}
	sort.Strings(symbols)
	for _, s := range slices.Compact(symbols) {
		list := slices.Compact(slices.Sorted(slices.Values(flags[s])))
		if slices.Equal(e.flagged[s].flags, list) {
			continue
		}
		if len(list) == 0 {
			delete(e.flagged, s)
			log.Printf("trading: a %s symbol's orders are no longer blocked", market)
		} else {
			e.flagged[s] = flagged{market: market, flags: list}
			log.Printf("trading: a %s symbol's orders are blocked (%s)", market, strings.Join(list, ", "))
		}
		e.cfg.Alerts.symbolFlagged(s, list, now)
	}
}

// stops reports whether the market checks block an order of symbol in market on side: a buy of a
// market whose buys are held, of a symbol with any flag, of one waiting for its first stored daily
// bars or of one a broker stop sold within the re-entry time; a sell of a symbol with a flag of
// flagStopsAll, and either side of a symbol whose split is not told yet (Engine.watchSplits).
func (e *Engine) stops(symbol, market, side string) bool {
	if side == SideBuy && (e.held[market] != "" || e.awaiting[symbol] || e.cooling[symbol]) || e.waitsOnSplit(symbol) {
		return true
	}
	for _, f := range e.flagged[symbol].flags {
		if side == SideBuy || flagStopsAll[f] {
			return true
		}
	}
	return false
}

// flagsText names flags for an alert.
func flagsText(flags []string) string {
	names := make([]string, len(flags))
	for i, f := range flags {
		if t, ok := flagText[f]; ok {
			names[i] = t
		} else {
			names[i] = fmt.Sprintf("기타(%s)", f)
		}
	}
	return strings.Join(names, ", ")
}

var flagText = map[string]string{
	FlagVI: "VI 발동", FlagInvestmentWarning: "투자경고", FlagInvestmentRisk: "투자위험", FlagManaged: "관리종목",
	FlagTradingHalt: "임시 정지", FlagStall: "체결 멈춤(정지 추정)", FlagLiquidation: "정리매매", FlagOverheated: "단기과열",
	FlagWarrants: "신주인수권", FlagUnknown: "상태를 읽지 못함", FlagNoDaily: "일봉 수집 전",
	FlagStopLoss: "증권사 손절 뒤 재진입 대기", FlagSplit: "액면분할·병합 확인 중",
}

// watchState is what the data and market checks hold after a tick: since when each input behind a
// halt trigger has kept failing, the markets whose buys are held and why, and the symbols whose orders
// are blocked with their flags (FlagNoDaily for one waiting for its first stored daily bars).
type watchState struct {
	at      time.Time
	failing map[HaltTrigger]time.Time
	held    map[string]string
	flagged map[string][]string
}

// publishWatch copies the checks' state for the API; it runs under busy at the end of each tick.
func (e *Engine) publishWatch() {
	w := &watchState{at: e.now(), failing: maps.Clone(e.failing), held: maps.Clone(e.held), flagged: map[string][]string{}}
	for s, f := range e.flagged {
		w.flagged[s] = slices.Clone(f.flags)
	}
	for s := range e.awaiting {
		w.flagged[s] = append(w.flagged[s], FlagNoDaily)
	}
	for s := range e.cooling {
		w.flagged[s] = append(w.flagged[s], FlagStopLoss)
	}
	for s := range e.splits.holds {
		w.flagged[s] = append(w.flagged[s], FlagSplit)
	}
	e.watch.Store(w)
}

// watched is the checks' state after the latest tick; nil before the first.
func (e *Engine) watched() *watchState { return e.watch.Load() }
