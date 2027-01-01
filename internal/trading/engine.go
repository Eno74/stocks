package trading

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"stocks/internal/shared"
)

const (
	// tradeEvery is how often the engine checks its orders and its strategies.
	tradeEvery = time.Minute
	// resubmitWindow bounds retries of eligible intents (never a live buy) and broker stops.
	// Toss answers a repeated clientOrderId with its first result for 10 minutes and takes one
	// after them as a new order, so the engine stops 2 minutes short. After it the intent is stuck.
	resubmitWindow = 8 * time.Minute
	// retryRejected is how long a sleeve's symbol whose latest decision the risk check rejected waits
	// before it is decided again, so a standing rejection is written once in a while, not every tick.
	retryRejected = 30 * time.Minute
	// inputsEvery is how often the engine reads the strategies' daily closes, earnings, grades and
	// notices again; they change after each market's daily collection and with each read of the filings.
	inputsEvery = 10 * time.Minute
	// compareAfter is how long both markets must have been closed before the day's comparison of the
	// holdings (compareDaily): the closing auction is over and the last fills are in the account.
	compareAfter = 30 * time.Minute
	// compareRetry is how long a comparison whose broker reads failed waits before it is tried again.
	compareRetry = 10 * time.Minute
)

// Sleeve is one part of the trading capital (docs/trading.md 5): Weight of the capital (0..1) run by
// one strategy under the sleeve's own limits as well as the account's. A sleeve without a strategy
// keeps its part in cash. PositionWeight, when above 0, is the sleeve's own position_weight in place of
// the account's (in either direction; the sleeve's trading_limits row still only tightens it). The
// Sweep sleeve's capital takes the other sleeves' leftovers (Decision.Leftover) each tick.
type Sleeve struct {
	ID             string
	Weight         float64
	Strategy       Strategy
	PositionWeight float64
	Sweep          bool
}

var sleeveIDRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// checkSleeves refuses sleeves whose ids are not unique lower-case names, whose weights are not 0..1
// adding up to at most 1, whose position weights are not 0..1, or more than one sweep sleeve.
func checkSleeves(sleeves []Sleeve) error {
	seen := map[string]bool{}
	sum := 0.0
	sweeps := 0
	for _, s := range sleeves {
		if !sleeveIDRe.MatchString(s.ID) || seen[s.ID] {
			return fmt.Errorf("trading: sleeve id %q is not a unique lower-case name", s.ID)
		}
		if !(s.Weight >= 0 && s.Weight <= 1) {
			return fmt.Errorf("trading: sleeve %s weight %v is not 0 to 1", s.ID, s.Weight)
		}
		if !(s.PositionWeight >= 0 && s.PositionWeight <= 1) {
			return fmt.Errorf("trading: sleeve %s position weight %v is not 0 to 1", s.ID, s.PositionWeight)
		}
		if s.Sweep {
			sweeps++
		}
		seen[s.ID] = true
		sum += s.Weight
	}
	if sweeps > 1 {
		return errors.New("trading: more than one sweep sleeve")
	}
	if sum > 1+1e-9 {
		return fmt.Errorf("trading: sleeve weights add up to %v, over 1", sum)
	}
	return nil
}

// Config is what an engine trades with: quotes and the USD/KRW rate, the broker's own market hours
// (nil: only the holiday table decides), the strategies' daily closes, earnings, stored grades and
// notices (nil: none), the sleeves (none: the engine only follows its orders), the
// STOCKS_TRADING_MAX_* caps by limit key, the symbols the owner lets it trade, and where its alerts go
// (nil: nowhere). The data and market checks (guard.go) run on Guard (zero fields take their defaults)
// and read the market references, the KRX symbols' warnings (each tick) and status (every statusEvery)
// and the newest stored daily bars; a nil reader skips its checks. Orderbook reads the top of a
// symbol's book right before its order is sent (spread.go); nil skips the book check.
type Config struct {
	Quotes    QuoteFunc
	Orderbook OrderbookFunc
	USDKRW    func(context.Context) (float64, error)
	Calendar  CalendarFunc
	Daily     DailyFunc
	Earnings  EarningsFunc
	Grades    GradesFunc
	Notices   NoticesFunc
	Sleeves   []Sleeve
	Caps      map[string]float64
	Universe  map[string]bool
	Alerts    *Alerts
	Guard     Guard
	Indices   IndexFunc
	Warnings  FlagFunc
	Status    FlagFunc
	Collected CollectedFunc
	// Backfill asks the daily collections to fetch now, in the background, the bars of sleeve symbols
	// that have none stored yet (nil: they wait for the next collection). It must not block.
	Backfill func(symbols []string)
	// HighYield reads the stored high-yield spread the dual momentum's credit rule judges (nil: none).
	HighYield SeriesFunc
	// SP500 names the index of each listing that adds up to the account's S&P 500 exposure, which the
	// status shows (nil: none).
	SP500 map[string]string
	// Funds names the fund type of each ETF listing (fundTypes), which the status shows on the
	// holdings for the screen's account tax comparison (nil: none).
	Funds map[string]string
	// Adjuster gives the sleeves' decisions their adjustment of new buys (adjust.go; nil: none).
	Adjuster Adjuster
	// Compound and Round are book B's alone (docs/trading.md 14); any other engine drops them. Compound
	// reinvests what the book earns and resets its sleeves to their weights each year (compound.go);
	// its loss limits are then of its equity, and a daily loss at its limit refuses the day's buys
	// without a halt. Round is the round the book is to run: one later than the ledger's starts anew at
	// the next KRX order window (rounds.go; 0: the round in progress).
	Compound bool
	Round    int
	// Decisions is how much of the decision ledger the engine keeps (decisions.go), EnvHash the hash of
	// the environment the configuration came from that its records name.
	Decisions DecisionRetention
	EnvHash   string
	// Premiums reads the KRX ETFs' premiums (premium.go): the engine records the one read before an
	// ETF order is sent, Run starts its watch, and the status shows the latest on the holdings (nil: none).
	Premiums *PremiumWatch
	// Dividends reads the stored distributions the ledger books on the shares its sleeves held before
	// their ex-dates (dividends.go; nil: none are booked).
	Dividends DividendFunc
	// Splits reads the stored splits the ledger counts its shares by (splits.go; nil: none are known), and
	// Adjusted the stored closes that tell a split from a trade when the prices alone do not (nil: they
	// are not asked). Recollect asks the daily collections to fetch the symbols' data anew, now and in
	// the background (nil: it waits for the next collection). It must not block.
	Splits    SplitFunc
	Adjusted  AdjustedFunc
	Recollect func(symbols []string)
	// SplitHook is told when a doubt whether a symbol split begins or ends (doubts.go; nil: nobody is).
	SplitHook *SplitHook
	// Pool reads the rule's pick in effect and the owner's overrides (universe.go), which a stocks
	// sleeve whose candidates a rule picks composes its candidates from (nil: such a sleeve's
	// candidates are what it holds).
	Pool func(ctx context.Context) (UniverseView, error)
	// Stop is the stop loss kept at the broker for each holding (stops.go). Only an engine whose
	// broker keeps stops has any: the live one. Off by default.
	Stop BrokerStop
	// Dollars is how the account's dollars are minded (cash.go): read before a dollar buy is sent, and
	// held against a target the owner is reminded of (off by default). Only an engine whose broker
	// tells its cash reads any: the live one.
	Dollars DollarCash
}

// Engine is the auto-trading loop of one process (docs/trading.md 2, 7): it reads quotes, settles the
// orders in flight with its broker, and turns each sleeve's targets into orders behind the risk check
// (the sleeve's and the account's) and the halt state, writing each intent to the ledger before the
// order is sent.
//
// It starts halted: until the broker reconciles with the ledger after the start, it places no order
// and nothing resumes it. Then it runs under the saved halt state.
//
// A live engine (NewLiveEngine) starts without a broker: arm builds its order capability at the first
// check that finds the saved mode live, which only the owner's AllowLive saves.
type Engine struct {
	ledger *Ledger
	// The paper books (books.go): trial is book B's engine, checked right after each of this one's
	// checks at the same time on the same readings, and lead book A's engine on book B's. wall is the
	// clock a pair's checks are timed by, and onClose what book B does once its trading day is snapshot.
	trial   *Engine
	lead    *Engine
	pair    *tickFeed
	wall    func() time.Time
	onClose func(ctx context.Context, day string, now time.Time)
	name    Broker  // the ledger's name of the broker
	broker  Adapter // nil until a live engine is armed
	arm     func() (Adapter, error)
	// match lets a simulated broker fill against the tick's quotes; nil for a real broker.
	match    func(context.Context, map[string]Quote) error
	mode     Mode
	defaults map[string]float64
	cfg      Config
	now      func() time.Time
	newID    func() string

	// busy is held through a tick and through a halt state change of the API, so once a halt returns
	// no tick that read the state before it is still deciding. halting counts the halts waiting for it:
	// the tick in progress sends nothing more (haltNow).
	busy    chan struct{}
	halting atomic.Int32
	// sleeves is cfg.Sleeves for the API, which reads it between ticks: a rule-picked stocks sleeve's
	// candidates change at a tick (compose).
	sleeves atomic.Pointer[[]Sleeve]
	// The rule-picked stocks sleeves (compose): allowed is the configured Universe the candidates are
	// added to, view the latest pick and overrides read and poolAt when; pooled is set when a sleeve's
	// candidates are picked by a rule.
	pooled  bool
	allowed map[string]bool
	view    *UniverseView
	poolAt  time.Time
	// seen is what the latest tick that read quotes saw, for the API.
	seen atomic.Pointer[seenMarket]
	// watch is the data and market checks' state after the latest tick, for the API (guard.go).
	watch atomic.Pointer[watchState]
	// next is the outlook of the latest check that decided, for the API (outlook.go).
	next atomic.Pointer[Outlook]

	reconciled atomic.Bool
	matched    bool                       // a reconciliation has passed since the start: a halt cancels from then on
	compared   string                     // the trading day the holdings were last compared on (compare)
	compareAt  time.Time                  // when the day's comparison last failed to read the broker
	doubted    bool                       // the check before found the broker short in the day's comparison
	mismatch   bool                       // the latest reconciliation failed, logged and alerted once
	rejected   map[sleeveSymbol]string    // the failed checks of the latest alerted risk rejection
	closed     map[string]bool            // trading days whose snapshot is written
	waiting    map[sleeveSymbol]time.Time // since when a sleeve has wanted to order a symbol
	holds      map[sleeveSymbol]BookHold  // the buys the book check holds (spread.go), this trading day
	aged       map[sleeveSymbol]bool      // the orders waiting on an old quote, logged once a wait

	hours map[string]brokerHours // the broker's market hours as last read, by market

	// The data and market checks (guard.go).
	failing     map[HaltTrigger]time.Time // since when the input behind a trigger has kept failing
	prev        map[string]Quote          // each symbol's latest quote, for the price jump check
	status      map[string][]string       // Config.Status's flags as last read (nil: unread)
	statusAt    time.Time                 // when status was read
	statusFor   []string                  // the symbols status was read for
	dailyAt     time.Time                 // when the stored daily bars were last checked
	dailyOK     int                       // checks in a row that found them back under a daily_stale halt
	dailyNote   string                    // why the latest check kept that halt, as logged ("": it did not)
	awaiting    map[string]bool           // sleeve symbols waiting for their first stored daily bars: buys held
	awaitLogged int                       // how many of them the log names
	flagged     map[string]flagged        // symbols whose orders are blocked, by symbol
	held        map[string]string         // markets whose buys are held, and why

	started     time.Time                // the first saved trading state, zero until read
	inputsAt    time.Time                // when the strategies' inputs were last read
	inputsRead  time.Time                // when that read ended
	daily       map[string][]Close       // the strategies' total-return daily closes
	earnings    []Earnings               // the strategies' earnings reports
	grades      map[string][]Grade       // the strategies' stored composite grades
	notices     []Notice                 // the strategies' filings and earnings releases
	filings     map[string]FilingCover   // how far each symbol's stored filings reach
	spread      []Observation            // the stored high-yield spread
	slow        map[string]*sleeveInputs // each sleeve's part of the inputs, by sleeve
	rests       map[string]string        // each sleeve's latest logged Decision.Rest
	fillsAt     time.Time                // the newest fill the latest books count
	dividendsAt time.Time                // when the distributions due were last booked

	// The decision ledger (decisions.go) and the adjustment of new buys (adjust.go).
	decisionConfig *hashed                    // the configuration's document, once a record needs it
	configStored   bool                       // the ledger has it
	prunedAt       time.Time                  // when the decision ledger was last pruned
	pins           map[sleeveSymbol]adjustPin // the base holdings of the adjustments' keys
	pinned         map[string]bool            // sleeves whose pins were read from the ledger since the start
	fallbacks      map[string]string          // each sleeve's latest logged fallback of its adjustment

	splits splitWatch // the splits of the symbols held (splits.go)

	// The sales the owner made in the app (hands.go).
	unmeasured []handDay // booked late, the days since them not measured anew yet
	handsRead  bool      // the ones booked before the start are in unmeasured

	// The broker stops (stops.go).
	cooling   map[string]bool         // symbols a stop sold within Config.Stop.Reentry: their buys are held
	firing    map[string]bool         // symbols whose stop triggered and whose order is not booked yet
	named     map[string]string       // the orders the broker's stops named at the last read, by the stop
	oversold  map[string]float64      // the shares of a symbol sold beyond the bot's that were told (tellOversold)
	stopFills map[int64]sleeveSymbol  // newly booked stop events awaiting the next spill check
	stopNotes map[sleeveSymbol]string // why a holding's stop does not stand, as last logged and alerted

	// The account's dollars (cash.go).
	cashDown  bool                    // the dollar buying power did not read, logged and alerted once
	cashShort map[sleeveSymbol]string // the trading day a sleeve's dollar buy was last alerted as not covered
	remindAt  time.Time               // the dollar target is not checked again before this

	// The compounding book and its rounds (compound.go, rounds.go).
	own     *compounded  // the book's money at the check in progress; nil without Config.Compound
	round   atomic.Int64 // the round in progress
	pending atomic.Bool  // the configured round waits to start: nothing is decided before it does
}

// sleeveInputs are one sleeve's part of the inputs the engine read (inputsFor) and, once a record
// named them, their document and whether the ledger has it.
type sleeveInputs struct {
	in     DecisionInputs
	doc    *hashed
	stored bool
}

// NewPaperEngine is the engine of the paper mode on db: its broker is the paper broker and the limits
// without a cap are PaperDefaults.
func NewPaperEngine(db *sql.DB, cfg Config) (*Engine, error) {
	if err := checkSleeves(cfg.Sleeves); err != nil {
		return nil, err
	}
	return newPaperEngine(db, BookA, cfg), nil
}

// newPaperEngine is the paper engine of book on db: its orders go to the book's own paper broker and
// its rows to the book's own ledger.
func newPaperEngine(db *sql.DB, book BookID, cfg Config) *Engine {
	paper := NewBookPaperBroker(db, book)
	e := newEngine(db, book, paper, paper.Match, cfg)
	paper.since = &e.ledger.since
	e.defaults = PaperDefaults
	paper.now = func() time.Time { return e.now() }
	return e
}

func newEngine(db *sql.DB, book BookID, broker Adapter, match func(context.Context, map[string]Quote) error, cfg Config) *Engine {
	cfg.Guard = cfg.Guard.withDefaults()
	if book != BookB {
		cfg.Compound, cfg.Round = false, 0
	}
	_, pooled := PoolStocks(cfg.Sleeves)
	e := &Engine{ledger: NewBookLedger(db, book), name: broker.Broker(), broker: broker, match: match, mode: ModePaper, cfg: cfg,
		now: time.Now, newID: newClientOrderID, busy: make(chan struct{}, 1), closed: map[string]bool{},
		waiting: map[sleeveSymbol]time.Time{}, holds: map[sleeveSymbol]BookHold{}, aged: map[sleeveSymbol]bool{}, rests: map[string]string{},
		rejected: map[sleeveSymbol]string{}, hours: map[string]brokerHours{}, failing: map[HaltTrigger]time.Time{},
		prev: map[string]Quote{}, flagged: map[string]flagged{}, held: map[string]string{}, slow: map[string]*sleeveInputs{},
		pins: map[sleeveSymbol]adjustPin{}, pinned: map[string]bool{}, fallbacks: map[string]string{},
		awaiting: map[string]bool{}, pooled: pooled, allowed: cfg.Universe, stopNotes: map[sleeveSymbol]string{},
		cashShort: map[sleeveSymbol]string{}, oversold: map[string]float64{},
		splits: splitWatch{asked: map[string]time.Time{}, rounds: map[string]string{}}}
	sleeves := cfg.Sleeves
	e.sleeves.Store(&sleeves)
	return e
}

// Sleeves are the engine's sleeves as its latest tick decided with them.
func (e *Engine) Sleeves() []Sleeve { return *e.sleeves.Load() }

// Symbols are the symbols the sleeves of e and of its book B read now (SleeveSymbols), a rule-picked
// stocks sleeve's candidates among them, and the ones their ledgers hold whatever the sleeves read
// (followed): what the daily collections must cover. Safe between ticks.
func (e *Engine) Symbols() []string {
	sleeves, held := slices.Clone(e.Sleeves()), slices.Clone(e.followed())
	if e.trial != nil {
		sleeves, held = append(sleeves, e.trial.Sleeves()...), append(held, e.trial.followed()...)
	}
	out := append(SleeveSymbols(sleeves), held...)
	slices.Sort(out)
	return slices.Compact(out)
}

// compose sets the candidates of each stocks sleeve whose candidates a rule picks (docs/trading.md 9
// '종목 자동 선정'): the pick in effect and the owner's overrides, read at most every inputsEvery (the
// last read when a read fails; none before the first, which leaves only the holdings), with the
// stocks the sleeve holds (UniverseView.candidates). The risk check lets the engine trade them and the
// sleeve's holdings (an excluded one is sold) beside the configured symbols. A change reads the
// strategies' inputs again at once and records the configuration anew. A candidate new to the sleeve
// that it does not hold has its buys held until the next check of the stored daily bars tells its
// bars are there (storedDaily).
func (e *Engine) compose(ctx context.Context, now time.Time, books map[string]*positions) {
	if !e.pooled {
		return
	}
	if e.cfg.Pool != nil && (e.poolAt.IsZero() || now.Sub(e.poolAt) >= inputsEvery || now.Before(e.poolAt)) {
		e.poolAt = now
		if v, err := e.cfg.Pool(ctx); err != nil {
			log.Printf("trading: universe: %v", err)
		} else {
			e.view = &v
		}
	}
	var view UniverseView
	if e.view != nil {
		view = *e.view
	}
	sleeves := slices.Clone(e.cfg.Sleeves)
	allowed := maps.Clone(e.allowed)
	if allowed == nil {
		allowed = map[string]bool{}
	}
	changed := false
	for i, s := range sleeves {
		j, ok := s.Strategy.(Stocks)
		if !ok || j.Pool == nil {
			continue
		}
		var held []string
		if p := books[s.ID]; p != nil {
			for symbol, l := range p.lots {
				if l.qty != 0 {
					held = append(held, symbol)
					allowed[symbol] = true
				}
			}
		}
		candidates := view.candidates(*j.Pool, held)
		for _, symbol := range candidates {
			allowed[symbol] = true
			if e.cfg.Collected != nil && !slices.Contains(j.Candidates, symbol) && !slices.Contains(held, symbol) {
				e.awaiting[symbol] = true
			}
		}
		if !slices.Equal(candidates, j.Candidates) {
			j.Candidates = candidates
			sleeves[i].Strategy = j
			changed = true
		}
	}
	if changed {
		e.cfg.Sleeves = sleeves
		e.sleeves.Store(&sleeves)
		e.inputsAt = time.Time{}
	}
	if changed || !maps.Equal(allowed, e.cfg.Universe) {
		e.cfg.Universe = allowed
		e.decisionConfig, e.configStored = nil, false
	}
}

// NewLiveEngine is the engine of the live mode on db (docs/trading.md 5): its orders go to the real
// account at Toss, and its limits are the caps alone (a limit without a cap blocks). It holds no
// broker. arm builds the adapter, and with it the order capability, once: at the first check that
// finds the saved mode live, which only the owner's AllowLive saves. The engine cross-checks the
// broker's market hours, so cfg needs Calendar.
func NewLiveEngine(db *sql.DB, cfg Config, arm func() (Adapter, error)) (*Engine, error) {
	if err := checkSleeves(cfg.Sleeves); err != nil {
		return nil, err
	}
	if arm == nil || cfg.Calendar == nil {
		return nil, errors.New("trading: a live engine needs a broker to arm and the broker's market hours")
	}
	e := newEngine(db, BookA, liveBroker{}, nil, cfg)
	e.mode, e.broker, e.arm = ModeLive, nil, arm
	return e, nil
}

// liveBroker names the broker of a live engine before it is armed.
type liveBroker struct{ Adapter }

func (liveBroker) Broker() Broker { return BrokerToss }

// seenMarket is a tick's market and when it was read.
type seenMarket struct {
	at  time.Time
	mkt market
}

// Mode is the engine's mode: the cap of the saved one.
func (e *Engine) Mode() Mode { return e.mode }

// newClientOrderID is a random UUID, the 36 characters a Toss clientOrderId takes.
func newClientOrderID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Run checks every tradeEvery until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	go e.cfg.Premiums.Run(ctx)
	ticker := time.NewTicker(tradeEvery)
	defer ticker.Stop()
	for {
		if err := e.step(ctx); err != nil && ctx.Err() == nil {
			log.Printf("trading: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// step is one tick under busy.
func (e *Engine) step(ctx context.Context) error {
	if err := e.hold(ctx); err != nil {
		return err
	}
	defer func() { <-e.busy }()
	defer e.publishWatch()
	defer e.trackDoubts(ctx)
	if e.trial == nil {
		return e.tick(ctx)
	}
	return e.tickBooks(ctx)
}

// hold takes busy, waiting for a tick in progress to end.
func (e *Engine) hold(ctx context.Context) error {
	select {
	case e.busy <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrLive refuses to allow live orders: the process was not started in live mode, or the request is not
// the owner's confirmed request from the web.
var ErrLive = errors.New("trading: live orders cannot be allowed")

// LiveRequest asks to allow live orders: the web half of the live lock.
type LiveRequest struct {
	Actor     Actor
	Reason    string
	Confirmed bool // the owner confirmed it on the page, with a reason
}

// AllowLive saves the mode live, halted (docs/trading.md 5): the next check arms the broker and
// reconciles with it, and the engine then waits for the owner's resume. Only an engine started in live
// mode takes it, from the web with the owner's confirmation; anything else is a wrapped ErrLive. A saved mode
// already live stays as it is. It waits for a tick in progress and reports whether the state changed.
func (e *Engine) AllowLive(ctx context.Context, r LiveRequest, at time.Time) (State, bool, error) {
	switch {
	case e.mode != ModeLive:
		return State{}, false, fmt.Errorf("%w: the process is not started in live mode", ErrLive)
	case r.Actor.Kind != ActorWeb || !r.Confirmed:
		return State{}, false, fmt.Errorf("%w: it needs the web and the owner's confirmation", ErrLive)
	}
	if err := e.hold(ctx); err != nil {
		return State{}, false, err
	}
	defer func() { <-e.busy }()
	st, changed, err := e.ledger.allowLive(ctx, r.Actor, r.Reason, at)
	if changed {
		log.Print("trading: live orders are allowed; halted until the broker reconciles and the owner resumes")
		e.cfg.Alerts.liveAllowed(at)
	}
	return st, changed, err
}

// ApplyHalt changes the saved halt state as Ledger.ApplyHalt does, with the engine's reconciliation as
// the gate of a resume: nothing resumes before the broker reconciled with the ledger since the start.
// It waits for a tick in progress, which sends no more orders once a halt waits for it, so no order
// follows a halt it applied, and alerts a change.
func (e *Engine) ApplyHalt(ctx context.Context, r HaltRequest, at time.Time) (State, bool, error) {
	st, action, err := e.applyHalt(ctx, r, at, eitherWay)
	return st, action != "", err
}

func (e *Engine) applyHalt(ctx context.Context, r HaltRequest, at time.Time, way haltWay) (State, AuditAction, error) {
	if r.To == HaltHalted {
		e.halting.Add(1)
	}
	err := e.hold(ctx)
	if r.To == HaltHalted {
		// With busy held no tick runs before the halt is saved.
		e.halting.Add(-1)
	}
	if err != nil {
		return State{}, "", err
	}
	defer func() { <-e.busy }()
	r.Reconciled = e.reconciled.Load()
	st, action, err := e.ledger.applyHalt(ctx, r, at, way)
	if action != "" {
		e.cfg.Alerts.haltChanged(st, r.Actor.Kind, action, at)
	}
	if err == nil {
		e.haltTrial(ctx, r, at, way)
	}
	return st, action, err
}

// Reconciled reports whether the broker reconciled with the ledger since the start and has matched
// it since: what a resume needs.
func (e *Engine) Reconciled() bool { return e.reconciled.Load() }

// Seen is the latest tick's quotes by symbol and USD/KRW rate (0 when no dollar symbol needed one) and
// when they were read; zero time before any tick read quotes.
func (e *Engine) Seen() (map[string]Quote, float64, time.Time) {
	s := e.seen.Load()
	if s == nil {
		return nil, 0, time.Time{}
	}
	return s.mkt.quotes, s.mkt.usdkrw, s.at
}

// rank orders the modes by how far orders go: off, paper, mock, live.
func (m Mode) rank() int {
	switch m {
	case ModePaper:
		return 1
	case ModeMock:
		return 2
	case ModeLive:
		return 3
	}
	return 0
}

// market is what a tick read: the quotes and the USD/KRW rate (0 when no dollar symbol needed it), and
// when the read ended.
type market struct {
	quotes map[string]Quote
	usdkrw float64
	at     time.Time
}

// tick is one check at e.now(): work, then the cancels of a halt (cancelHalted), whatever came of work.
func (e *Engine) tick(ctx context.Context) error {
	return errors.Join(e.work(ctx, e.now()), e.cancelHalted(ctx))
}

// work is a check up to the cancels of a halt: quotes, the data checks on them and the splits of the
// symbols held (watchSplits), the paper fills, the intents in flight (reconciled with the broker first after a start), the distributions due, the day's
// snapshot and comparison of the holdings, then either the check that lifts a daily_stale halt or the
// market checks and the sleeves' strategies.
func (e *Engine) work(ctx context.Context, now time.Time) error {
	e.prune(ctx, now)
	st, err := e.state(ctx, now)
	if err != nil {
		return err
	}
	// The saved mode is below the engine's when the owner lowered it, or has not allowed live yet; the
	// environment is the cap.
	if st.Mode.rank() < e.mode.rank() {
		return nil
	}
	if e.broker == nil {
		// Both halves of the live lock hold: only now is the order capability built.
		broker, err := e.arm()
		if err != nil {
			return err
		}
		e.broker = broker
		log.Printf("trading: the %s order capability is built", e.name)
		if n, ok := broker.(Notifier); ok {
			go n.Events(ctx, func(got OrderStatus) { e.orderChanged(ctx, got) }, func() { e.resync(ctx) })
		}
	}
	e.remindDollars(ctx, now)
	open, err := e.openIntents(ctx)
	if err != nil {
		return err
	}
	books, err := e.books(ctx)
	if err != nil {
		return err
	}
	if err := e.measureHands(ctx, now); err != nil {
		return err
	}
	e.compose(ctx, now, books)
	mkt, err := e.read(ctx, open, books)
	quoted := err == nil
	if !quoted {
		// Orders are still followed; nothing is filled, decided or snapshot without quotes.
		log.Printf("trading: quotes: %v", err)
	}
	if err := e.watchFeed(ctx, now, err); err != nil {
		return err
	}
	var stalled []string
	anomaly := false
	if mkt.quotes != nil {
		if open, err = e.followLate(ctx, now, open, mkt.usdkrw); err != nil {
			return err
		}
		if stalled, anomaly, err = e.watchQuotes(ctx, now, mkt.quotes); err != nil {
			return err
		}
		if err := e.watchSplits(ctx, now, mkt); err != nil {
			return err
		}
	}
	if quoted {
		e.seen.Store(&seenMarket{at: now, mkt: mkt})
		// Nothing fills on quotes the data checks distrust.
		if e.match != nil && !anomaly {
			if err := e.match(ctx, mkt.quotes); err != nil {
				return err
			}
		}
	}
	if !e.reconciled.Load() {
		if ok, err := e.reconcile(ctx, now, open, mkt.usdkrw); err != nil || !ok {
			return err
		}
	} else if agree, err := e.track(ctx, now, open, mkt.usdkrw); err != nil || !agree {
		return err
	}
	if !quoted {
		_, err := e.compareDaily(ctx, now)
		return err
	}
	if agree, err := e.payDividends(ctx, now, mkt.usdkrw); err != nil || !agree {
		return err
	}
	if st, err = e.ledger.State(ctx); err != nil {
		return err
	}
	if open, err = e.openIntents(ctx); err != nil {
		return err
	}
	if books, err = e.books(ctx); err != nil {
		return err
	}
	saved, err := e.ledger.Limits(ctx)
	if err != nil {
		return err
	}
	account := ResolveLimits(e.cfg.Caps, e.defaults, saved)
	if err := e.snapshot(ctx, now, books, mkt, account, saved); err != nil {
		return err
	}
	if agree, err := e.compareDaily(ctx, now); err != nil || !agree {
		return err
	}
	if e.pending.Load() {
		return e.nextRound(ctx, now, mkt.usdkrw, account)
	}
	if st, err = e.liftStaleQuotes(ctx, now, st); err != nil {
		return err
	}
	if st.Halt == HaltHalted {
		// A halt leaves the stops standing at the broker: only one that guards nothing is taken down.
		if err := e.keepStops(ctx, now, mkt, account); err != nil {
			return e.stopsDisagree(ctx, now, err)
		}
		return e.liftDaily(ctx, now, st, mkt, books)
	}
	halted, err := e.watchMarket(ctx, now, mkt, stalled, account)
	if err == nil && !halted {
		halted, err = e.watchDaily(ctx, now, mkt, books)
	}
	if err != nil || halted {
		return err
	}
	if err := e.inputs(ctx, now); err != nil {
		return err
	}
	if err := e.holdReentries(ctx, now); err != nil {
		return err
	}
	if err := e.decide(ctx, now, st.Halt, open, books, mkt, account, saved); err != nil {
		return e.stopsDisagree(ctx, now, err)
	}
	return e.stopsDisagree(ctx, now, e.keepStops(ctx, now, mkt, account))
}

// followLate reads the orders of open that went out on an earlier trading day, which are followed first after
// the server was down, and returns the intents in flight after it. What they filled are shares of their day:
// the splits since are told on them, before the holdings are compared or a loss is counted. One that does not
// agree with the broker is found again when all are followed.
func (e *Engine) followLate(ctx context.Context, now time.Time, open []Intent, usdkrw float64) ([]Intent, error) {
	late := slices.DeleteFunc(slices.Clone(open), func(in Intent) bool {
		return tradingDay(in.CreatedAt) >= tradingDay(now) || in.State != StateAccepted && in.State != StatePartiallyFilled
	})
	if len(late) == 0 {
		return open, nil
	}
	if _, err := e.follow(ctx, now, late, usdkrw, false); err != nil {
		return nil, err
	}
	return e.openIntents(ctx)
}

// inputs reads, at most every inputsEvery, the daily closes, earnings, stored grades and notices of the
// strategies' symbols and the stored high-yield spread, and once the time of the first saved trading
// state. A read that fails keeps what was read before.
func (e *Engine) inputs(ctx context.Context, now time.Time) error {
	if e.started.IsZero() {
		// Book B's strategies count from book A's start, so a schedule (the accumulation's installments)
		// is at the same step in both; a later round counts from its own.
		l := e.ledger
		if e.lead != nil && e.ledger.since.Load() == 0 {
			l = e.lead.ledger
		}
		started, err := l.started(ctx)
		if err != nil {
			return err
		}
		e.started = started
	}
	if !e.inputsAt.IsZero() && now.Sub(e.inputsAt) < inputsEvery && !now.Before(e.inputsAt) {
		return nil
	}
	symbols := SleeveSymbols(e.cfg.Sleeves)
	if len(symbols) == 0 {
		return nil
	}
	e.inputsAt = now
	if e.cfg.Daily != nil {
		from := now.Add(-dailySpan).In(shared.Seoul).Format(shared.DateLayout)
		if daily, err := e.cfg.Daily(ctx, symbols, from); err != nil {
			log.Printf("trading: daily closes: %v", err)
		} else {
			e.daily = daily
		}
	}
	if e.cfg.Earnings != nil {
		if earnings, err := e.cfg.Earnings(ctx, symbols); err != nil {
			log.Printf("trading: earnings: %v", err)
		} else {
			e.earnings = earnings
		}
	}
	if e.cfg.Grades != nil {
		from := now.Add(-gradeSpan).In(shared.Seoul).Format(shared.DateLayout)
		if grades, err := e.cfg.Grades(ctx, symbols, from); err != nil {
			log.Printf("trading: grades: %v", err)
		} else {
			e.grades = grades
		}
	}
	if e.cfg.Notices != nil {
		from := now.Add(-noticeSpan).In(shared.Seoul).Format(shared.DateLayout)
		if notices, filings, err := e.cfg.Notices(ctx, symbols, from); err != nil {
			log.Printf("trading: notices: %v", err)
		} else {
			e.notices, e.filings = notices, filings
		}
	}
	if e.cfg.HighYield != nil {
		if spread, err := e.cfg.HighYield(ctx); err != nil {
			log.Printf("trading: high-yield spread: %v", err)
		} else {
			e.spread = spread
		}
	}
	// Each strategy sees the inputs of its own symbols: what its decision records keep.
	e.inputsRead = e.now()
	e.slow = map[string]*sleeveInputs{}
	for _, s := range e.cfg.Sleeves {
		if s.Strategy != nil {
			e.slow[s.ID] = &sleeveInputs{in: inputsFor(s.Strategy.Symbols(), e.daily, e.earnings, e.grades, e.notices, e.filings,
				e.spread)}
		}
	}
	return nil
}

// track follows the intents open with the broker (follow). A broker that does not agree with the ledger
// is a mismatch: the engine halts and reconciles again. It reports whether they agree.
func (e *Engine) track(ctx context.Context, now time.Time, open []Intent, usdkrw float64) (bool, error) {
	agree, err := e.follow(ctx, now, open, usdkrw, false)
	if err == nil && agree {
		agree, err = e.stopsAgree(ctx, now, usdkrw)
	}
	if err != nil || agree {
		return agree, err
	}
	e.reconciled.Store(false)
	e.mismatched(now)
	return false, e.autoHalt(ctx, now, TriggerMismatch)
}

// running is the intents the engine may settle between ticks: the accepted ones of an engine that
// reconciled and whose mode the saved one allows; none otherwise.
func (e *Engine) running(ctx context.Context) ([]Intent, error) {
	if e.broker == nil || !e.reconciled.Load() {
		return nil, nil
	}
	st, err := e.ledger.State(ctx)
	if err != nil || st.Mode.rank() < e.mode.rank() {
		return nil, err
	}
	open, err := e.openIntents(ctx)
	if err != nil {
		return nil, err
	}
	var out []Intent
	for _, in := range open {
		if in.BrokerOrderID != "" && (in.State == StateAccepted || in.State == StatePartiallyFilled) {
			out = append(out, in)
		}
	}
	return out, nil
}

// orderChanged books what the broker reported of one order (a Notifier's event) on the intent it
// belongs to, between ticks: fills at the latest USD/KRW rate a tick read. An order of no intent in
// flight is not the engine's to book, and one the ledger cannot follow is left to the next tick, which
// reads the order itself and halts on a mismatch.
func (e *Engine) orderChanged(ctx context.Context, got OrderStatus) {
	if e.hold(ctx) != nil {
		return
	}
	defer func() { <-e.busy }()
	open, err := e.running(ctx)
	if i := slices.IndexFunc(open, func(in Intent) bool { return in.BrokerOrderID == got.ID }); err == nil && i >= 0 {
		_, usdkrw, _ := e.Seen()
		var ok bool
		if _, ok, err = e.settle(ctx, e.now(), open[i], got, wonPer(open[i].Currency, usdkrw)); err == nil && !ok {
			log.Printf("trading: intent %d: the broker's event is not one the ledger can follow", open[i].ID)
		}
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("trading: order event: %v", err)
	}
}

// resync reads the accepted intents' orders from the broker between ticks: a Notifier calls it when
// events may have been missed. It does what a tick does with them, a mismatch halting.
func (e *Engine) resync(ctx context.Context) {
	if e.hold(ctx) != nil {
		return
	}
	defer func() { <-e.busy }()
	open, err := e.running(ctx)
	if err == nil && len(open) > 0 {
		_, usdkrw, _ := e.Seen()
		_, err = e.track(ctx, e.now(), open, usdkrw)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("trading: reading the orders again: %v", err)
	}
}

// state reads the saved trading state. The first start of the engine (nothing saved yet) saves its
// mode, halted: the owner resumes it. A live engine saves no mode of its own: only AllowLive does.
func (e *Engine) state(ctx context.Context, now time.Time) (State, error) {
	st, err := e.ledger.State(ctx)
	if err != nil || !st.ChangedAt.IsZero() || e.mode == ModeLive {
		return st, err
	}
	st = State{Mode: e.mode, Halt: HaltHalted, Reason: "STOCKS_TRADING_MODE"}
	if e.lead != nil {
		// Book B starts under book A's halt state: the owner resumed that one, and a resume of an
		// active book A would not reach it.
		a, err := e.lead.ledger.State(ctx)
		if err != nil {
			return State{}, err
		}
		st.Halt, st.Reason = a.Halt, "STOCKS_TRADING_BOOK_B"
	}
	return st, e.ledger.SetState(ctx, st, Actor{Kind: ActorAuto}, AuditMode, now)
}

// openIntents are the engine's broker's intents in flight.
func (e *Engine) openIntents(ctx context.Context) ([]Intent, error) {
	all, err := e.ledger.OpenIntents(ctx)
	if err != nil {
		return nil, err
	}
	var out []Intent
	for _, in := range all {
		if in.Broker == e.name {
			out = append(out, in)
		}
	}
	return out, nil
}

// books are each sleeve's holdings and profit as the ledger's fills and distributions say, by sleeve.
// fillsAt becomes when the newest of those fills was booked.
func (e *Engine) books(ctx context.Context) (map[string]*positions, error) {
	books, fills, err := e.ledger.books(ctx, e.name)
	if err != nil {
		return nil, err
	}
	e.fillsAt = time.Time{}
	for _, f := range fills {
		if f.at.After(e.fillsAt) {
			e.fillsAt = f.at
		}
	}
	return books, nil
}

// read reads the quotes of the sleeves' symbols, the holdings and the intents in flight, and the
// USD/KRW rate when one of them is in dollars. Nothing is read when there are no symbols. An answer
// without any of them is errNoQuotes; a rate that does not read is errNoFX, with the quotes.
func (e *Engine) read(ctx context.Context, open []Intent, books map[string]*positions) (market, error) {
	set := map[string]bool{}
	dollars := false
	for _, s := range e.cfg.Sleeves {
		if s.Strategy != nil {
			for _, symbol := range s.Strategy.Symbols() {
				set[symbol] = true
			}
		}
	}
	for _, p := range books {
		for symbol, l := range p.lots {
			if l.qty != 0 {
				set[symbol] = true
				dollars = dollars || l.currency == "USD"
			}
		}
	}
	for _, in := range open {
		set[in.Symbol] = true
		dollars = dollars || in.Currency == "USD"
	}
	m := market{quotes: map[string]Quote{}}
	if len(set) == 0 {
		return m, nil
	}
	symbols := make([]string, 0, len(set))
	for s := range set {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)
	var err error
	if m.quotes, err = e.cfg.Quotes(ctx, symbols); err != nil {
		return market{}, err
	}
	if len(m.quotes) == 0 {
		return market{}, errNoQuotes
	}
	for _, q := range m.quotes {
		dollars = dollars || q.Currency == "USD"
	}
	if dollars {
		if m.usdkrw, err = e.cfg.USDKRW(ctx); err != nil || !(m.usdkrw > 0) {
			return market{quotes: m.quotes}, fmt.Errorf("%w: %v", errNoFX, err)
		}
	}
	m.at = e.now()
	return m, nil
}

// autoHalt tightens the saved halt state to what t calls for. A state already as tight stays.
func (e *Engine) autoHalt(ctx context.Context, now time.Time, t HaltTrigger) error {
	st, action, err := e.ledger.applyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorAuto}, To: t.Halt(), Reason: string(t)}, now, eitherWay)
	if errors.Is(err, ErrHalt) {
		// Only a loosening is refused to the server: the saved state is tighter already.
		return nil
	}
	e.reportAutoHalt(st, action, now)
	return err
}

func (e *Engine) reportAutoHalt(st State, action AuditAction, now time.Time) {
	if action != "" {
		log.Printf("trading: %s (%s)", st.Halt, st.Reason)
		e.cfg.Alerts.haltChanged(st, ActorAuto, action, now)
	}
}

// mismatched logs and alerts, once until a reconciliation passes, that the broker does not match the
// ledger.
func (e *Engine) mismatched(now time.Time) {
	if e.mismatch {
		return
	}
	e.mismatch = true
	log.Printf("trading: the %s broker does not match the ledger; halted until it does and the owner resumes", e.name)
	e.cfg.Alerts.mismatch(e.name, now)
}

// reconcile is the check after a start (docs/trading.md 8, 재시작 때 복구): it settles the intents in
// flight with the broker, then compares holdings and open orders. On a match the engine runs under the
// saved halt state from now on; on a mismatch it halts (reconcile_mismatch) and checks again next tick.
func (e *Engine) reconcile(ctx context.Context, now time.Time, open []Intent, usdkrw float64) (bool, error) {
	agree, err := e.follow(ctx, now, open, usdkrw, true)
	if err != nil {
		return false, err
	}
	// The stops come before the holdings: one that triggered while the server was down sold shares the
	// ledger still counts until its order is booked.
	if agree {
		if agree, err = e.stopsAgree(ctx, now, usdkrw); err != nil {
			return false, err
		}
	}
	if agree {
		if agree, err = e.compare(ctx, now); err != nil {
			return false, err
		}
	}
	if !agree {
		e.mismatched(now)
		return false, e.autoHalt(ctx, now, TriggerMismatch)
	}
	e.mismatch, e.matched, e.compared = false, true, tradingDay(now)
	e.reconciled.Store(true)
	log.Printf("trading: reconciled with the %s broker", e.name)
	return true, nil
}

// compareDaily compares the broker's holdings and open orders with the ledger (compare) once a trading
// day while the engine runs (docs/trading.md 8 '하루 한 번 대조'): shares sold in the app are found
// without a restart. It waits until both markets have been closed for compareAfter and no order is in
// flight whose fills the ledger may not have yet, the engine's or a broker stop's; one that is stuck, or
// waits behind a stuck one to be booked, stays so and does not hold it up. A reconciliation compares too,
// so its day is done, after a restart as well. A mismatch that the next check finds again halts as any
// does, and compareDaily then reports false: a stop that sold between this check's reads (a US one
// triggers outside the session too) is in the ledger by then. A broker that does not answer is no
// mismatch: the comparison is tried again after compareRetry.
func (e *Engine) compareDaily(ctx context.Context, now time.Time) (bool, error) {
	day := tradingDay(now)
	doubted := e.doubted
	e.doubted = false
	if e.compared == day || sessionOpen(now) || sessionOpen(now.Add(-compareAfter)) ||
		!e.compareAt.IsZero() && now.Sub(e.compareAt) < compareRetry && !now.Before(e.compareAt) {
		return true, nil
	}
	open, err := e.openIntents(ctx)
	if err != nil {
		return false, err
	}
	stuck := map[string]bool{}
	for _, in := range open {
		if in.State != StateStuck {
			return true, nil
		}
		stuck[in.Symbol] = true
	}
	for symbol := range e.firing {
		if !stuck[symbol] {
			return true, nil
		}
	}
	agree, err := e.compare(ctx, now)
	if err != nil {
		e.compareAt = now
		log.Printf("trading: comparing the holdings with the %s broker, to be tried again: %v", e.name, err)
		return true, nil
	}
	if !agree {
		if !doubted {
			e.doubted = true
			return true, nil
		}
		e.reconciled.Store(false)
		e.mismatched(now)
		return false, e.autoHalt(ctx, now, TriggerMismatch)
	}
	e.compared, e.compareAt = day, time.Time{}
	log.Printf("trading: the holdings match the %s broker", e.name)
	return true, nil
}

// stopsAgree settles the stops with the broker (followStops) and reports whether the broker's agree
// with the ledger's.
func (e *Engine) stopsAgree(ctx context.Context, now time.Time, usdkrw float64) (bool, error) {
	err := errors.Join(e.followStops(ctx, now, usdkrw), e.tellOversold(ctx, now))
	if errors.Is(err, errStopMismatch) {
		return false, nil
	}
	return err == nil, err
}

// compare reports whether the broker holds at least the shares the ledger's fills give all sleeves
// together (a difference a split explains holds that symbol's orders instead, splitApart), has no open
// order other than the ledger's intents in flight, and held at least the shares of each distribution due
// by now that the ledger's sleeves held before its ex-date (dividendsAgree).
func (e *Engine) compare(ctx context.Context, now time.Time) (bool, error) {
	open, err := e.openIntents(ctx)
	if err != nil {
		return false, err
	}
	books, err := e.books(ctx)
	if err != nil {
		return false, err
	}
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		return false, err
	}
	orders, err := e.broker.OpenOrders(ctx)
	if err != nil {
		return false, err
	}
	need := map[string]float64{}
	for _, p := range books {
		for symbol, l := range p.lots {
			need[symbol] += l.qty
		}
	}
	for _, h := range holdings {
		need[h.Symbol] -= h.Quantity
	}
	apart, err := e.splitApart(ctx, now, holdings)
	if err != nil {
		return false, err
	}
	for symbol, short := range need {
		if short > 0 && !apart[symbol] {
			return false, nil
		}
	}
	known := map[string]bool{}
	for _, in := range open {
		known[in.BrokerOrderID] = in.BrokerOrderID != ""
	}
	for _, o := range orders {
		if !known[o.ID] {
			return false, nil
		}
	}
	if _, past := e.broker.(pastHoldings); !past {
		return true, nil
	}
	ents, err := e.entitlements(ctx, now)
	if err != nil {
		return false, err
	}
	return e.dividendsAgree(ctx, ents)
}

// follow settles each intent in flight with the broker (docs/trading.md 7, Engine.followOne) and
// reports whether they all agree with the ledger. The first failure ends it, except under a halt: the
// intents after it are still settled, so the ledger learns which orders the halt canceled, and the
// failures come back together.
func (e *Engine) follow(ctx context.Context, now time.Time, open []Intent, usdkrw float64, checked bool) (bool, error) {
	if len(open) == 0 {
		return true, nil
	}
	st, err := e.ledger.State(ctx)
	if err != nil {
		return false, err
	}
	agree := true
	var failed []error
	for _, in := range open {
		ok, err := e.followOne(ctx, now, in, usdkrw, checked)
		if err != nil {
			if st.Halt != HaltHalted {
				return false, err
			}
			failed = append(failed, fmt.Errorf("intent %d: %w", in.ID, err))
		}
		agree = agree && ok
	}
	return agree && len(failed) == 0, errors.Join(failed...)
}

// mayResubmit excludes live buys even inside the idempotency window: if the first request never
// reached Toss, repeating it opens a position without a fresh decision. A recovered submitting
// intent is not a fresh decision either, even if the process stopped before writing the sent event.
func (e *Engine) mayResubmit(in Intent) bool {
	return e.mode != ModeLive || in.Side == SideSell
}

// followOne settles in with the broker: an unanswered order is stuck unless it may be sent again
// with its client order id within resubmitWindow; an accepted one
// gets what the broker reports since, its fills booked at the won rate of usdkrw (a dollar fill waits
// for a rate), and one the owner changed in the app is stuck. It reports false when the broker does not know the order or reports one the ledger
// cannot follow. With checked (after a start) an intent the broker confirms unchanged gets a reconciled
// event.
func (e *Engine) followOne(ctx context.Context, now time.Time, in Intent, usdkrw float64, checked bool) (bool, error) {
	switch in.State {
	case StateSubmitting, StateUnknown:
		if e.mayResubmit(in) && now.Sub(in.CreatedAt) <= resubmitWindow {
			return true, e.send(ctx, now, in)
		}
		return true, e.stick(ctx, now, in, "")
	case StateStuck:
		// Older builds could persist an unanswered buy without the account halt. Repair it
		// before reconciliation can admit new orders, never by releasing the symbol.
		if checked && in.Mode == ModeLive && in.Side == SideBuy && in.BrokerOrderID == "" {
			resumed, err := e.ledger.resumedAfterStuck(ctx, in.ID)
			if err != nil {
				return false, err
			}
			if !resumed {
				return true, e.autoHalt(ctx, now, TriggerUnknownOrder)
			}
		}
	case StateAccepted, StatePartiallyFilled:
		st, err := e.broker.Order(ctx, in.BrokerOrderID)
		if errors.Is(err, ErrNoOrder) {
			log.Printf("trading: intent %d: the broker has no such order", in.ID)
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if st.State == orderReplaced && st.Symbol == in.Symbol && st.Side == in.Side {
			// The owner changed it in the app: it went on as another order, which only he can name.
			return true, e.stick(ctx, now, in, stuckReplaced)
		}
		changed, ok, err := e.settle(ctx, now, in, st, wonPer(in.Currency, usdkrw))
		if err != nil {
			return false, err
		}
		if !ok {
			log.Printf("trading: intent %d: the broker reports an order the ledger cannot follow", in.ID)
			return false, nil
		}
		if !changed && checked {
			return true, e.event(ctx, in, OrderEvent{Kind: EventReconciled}, now)
		}
	}
	return true, nil
}

// stuckReplaced is the error code of the stuck event of an order changed in the app.
const stuckReplaced = "replaced"

// stick leaves in stuck: its outcome cannot be settled and it is never sent again, whatever the halt
// state becomes. The owner looks for its order at the broker (Alerts.stuck) and releases it (Release). code
// is why when the broker took the order ("": its answer was lost). Its symbol takes no other order until then,
// also while the order a changed one went on as still stands.
func (e *Engine) stick(ctx context.Context, now time.Time, in Intent, code string) error {
	ev := OrderEvent{IntentID: in.ID, Kind: EventStuck, ErrorCode: code, At: now}
	st, action, err := e.ledger.stick(ctx, ev)
	if err != nil {
		// Abort this check and require another reconciliation before deciding again.
		e.reconciled.Store(false)
		return err
	}
	e.reportEvent(in, ev)
	e.reportAutoHalt(st, action, now)
	return nil
}

// haltNow reports whether no order may go out right now: the engine is halted, by this very check too,
// or the owner's halt is asked and waits for the check to end (applyHalt; book A takes it for both).
func (e *Engine) haltNow(ctx context.Context) (halted, asked bool, err error) {
	owner := e
	if e.lead != nil {
		owner = e.lead
	}
	if owner.halting.Load() > 0 {
		return false, true, nil
	}
	st, err := e.ledger.State(ctx)
	return st.Halt == HaltHalted, false, err
}

// settle appends the event that takes in to the broker's status st, its fills booked at fx won per
// unit. It reports whether it appended one, and ok false when st contradicts the intent: another
// symbol, side or quantity, or fills the ledger refuses. Fills without a rate (fx 0) wait.
func (e *Engine) settle(ctx context.Context, now time.Time, in Intent, st OrderStatus, fx float64) (changed, ok bool, err error) {
	if st.Symbol != in.Symbol || st.Side != in.Side || st.Quantity != in.Quantity {
		return false, false, nil
	}
	ev := OrderEvent{FilledQuantity: st.FilledQuantity, BrokerOrderID: st.ID}
	if st.FilledQuantity > 0 {
		if fx <= 0 {
			return false, true, nil
		}
		ev.AvgPrice, ev.FX = st.AvgPrice, fx
	}
	switch st.State {
	case OrderFilled:
		ev.Kind = EventFilled
	case OrderCanceled:
		ev.Kind = EventCanceled
	case OrderRejected:
		ev.Kind = EventRejected
	case OrderOpen:
		filled, err := e.ledger.filledOf(ctx, in.ID)
		if err != nil || st.FilledQuantity <= filled {
			return false, err == nil, err
		}
		ev.Kind = EventPartiallyFilled
	default:
		return false, false, nil
	}
	err = e.event(ctx, in, ev, now)
	if errors.Is(err, ErrEvent) || errors.Is(err, ErrTransition) {
		return false, false, nil
	}
	return err == nil, err == nil, err
}

// event appends ev to in at now and logs the intent's id and the event's kind (and error code).
func (e *Engine) event(ctx context.Context, in Intent, ev OrderEvent, now time.Time) error {
	ev.IntentID, ev.At = in.ID, now
	id, err := e.ledger.AppendEvent(ctx, ev)
	if err != nil {
		return err
	}
	// A cancellation can report a last fill, or just repeat the previous cumulative quantity.
	// Only the event that added shares will be in the replay, even across a restart.
	if ev.FilledQuantity > 0 && in.Side == SideSell && in.SignalID == 0 && e.cfg.Alerts != nil && e.stopper() != nil && stopOf(in) != nil {
		if e.stopFills == nil {
			e.stopFills = map[int64]sleeveSymbol{}
		}
		e.stopFills[id] = sleeveSymbol{in.Sleeve, in.Symbol}
	}
	e.reportEvent(in, ev)
	return nil
}

func (e *Engine) reportEvent(in Intent, ev OrderEvent) {
	switch {
	case ev.ErrorCode != "":
		log.Printf("trading: intent %d %s (%s)", in.ID, ev.Kind, ev.ErrorCode)
	case ev.Kind != EventSent && ev.Kind != EventReconciled:
		log.Printf("trading: intent %d %s", in.ID, ev.Kind)
	}
	switch ev.Kind {
	case EventFilled, EventPartiallyFilled:
		e.cfg.Alerts.fill(in, ev, ev.At)
	case EventRejected:
		e.cfg.Alerts.brokerRejected(in, ev.ErrorCode, ev.At)
	case EventStuck:
		e.cfg.Alerts.stuck(in, ev.ErrorCode == stuckReplaced, ev.At)
	}
}

// send sends in's order with its client order id and appends the answer: accepted with the broker's
// order id, rejected with its code, or unknown (once). Every order goes out here, and none while the
// engine is halted (haltNow): one sent before without an answer is stuck at once, as another sending could
// place it now, and one that never went out is canceled. While a halt is only asked for the intent is left
// to the next check, which runs under it.
func (e *Engine) send(ctx context.Context, now time.Time, in Intent) error {
	halted, asked, err := e.haltNow(ctx)
	if err != nil || asked {
		return err
	}
	if halted {
		events, err := e.ledger.Events(ctx, in.ID)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return e.event(ctx, in, OrderEvent{Kind: EventCanceled}, now)
		}
		return e.stick(ctx, now, in, "")
	}
	if err := e.event(ctx, in, OrderEvent{Kind: EventSent}, now); err != nil {
		return err
	}
	id, err := e.broker.Submit(ctx, Order{Symbol: in.Symbol, Market: in.Market, Currency: in.Currency, Side: in.Side,
		OrderType: in.OrderType, Quantity: in.Quantity, LimitPrice: in.LimitPrice}, in.ClientOrderID)
	var rejection *Rejection
	switch {
	case err == nil:
		return e.event(ctx, in, OrderEvent{Kind: EventAccepted, BrokerOrderID: id}, now)
	case errors.As(err, &rejection):
		return e.event(ctx, in, OrderEvent{Kind: EventRejected, ErrorCode: rejection.Code, RequestID: rejection.RequestID}, now)
	}
	log.Printf("trading: intent %d: sending did not settle: %v", in.ID, err)
	if in.State != StateUnknown {
		if err := e.event(ctx, in, OrderEvent{Kind: EventUnknown}, now); err != nil {
			return err
		}
	}
	if !e.mayResubmit(in) {
		return e.stick(ctx, now, in, "")
	}
	return nil
}

// cancelHalted asks the broker to cancel the accepted orders while the saved state is halted
// (docs/trading.md 6). It needs nothing but the ledger, so quotes, a rate, a read or an order that
// disagrees do not keep the orders standing. Before the first reconciliation since the start passes
// nothing is canceled.
func (e *Engine) cancelHalted(ctx context.Context) error {
	if !e.matched {
		return nil
	}
	st, err := e.ledger.State(ctx)
	if err != nil || st.Halt != HaltHalted || st.Mode.rank() < e.mode.rank() {
		return err
	}
	open, err := e.openIntents(ctx)
	if err != nil {
		return err
	}
	return e.cancelOpen(ctx, open)
}

// cancelOpen asks the broker to cancel every accepted order of open, each whatever came of the others,
// and returns the failures together. The next tick records what the broker did. The order a broker stop
// placed is left alone: it is the sale the stop stands for, whatever the halt state (docs/trading.md 15).
func (e *Engine) cancelOpen(ctx context.Context, open []Intent) error {
	var born map[int64]bool
	if e.stopper() != nil {
		var err error
		if born, err = e.ledger.stopIntents(ctx, e.name); err != nil {
			return err
		}
	}
	var failed []error
	for _, in := range open {
		if in.State != StateAccepted && in.State != StatePartiallyFilled || born[in.ID] {
			continue
		}
		var rejection *Rejection
		if err := e.broker.Cancel(ctx, in.BrokerOrderID); err != nil && !errors.As(err, &rejection) && !errors.Is(err, ErrNoOrder) {
			failed = append(failed, fmt.Errorf("canceling intent %d: %w", in.ID, err))
		}
	}
	return errors.Join(failed...)
}

// snapshot writes, once the trading day before now has ended and when either market had a session in
// it, each sleeve's holdings at the latest quotes and its profit of that day (docs/trading.md 8): the
// unrealized at the end of a day is what the next day's profit is measured from. A sleeve without
// capital (no weight, or no capital limit) gets no profit row. A holding without a quote or a dollar
// holding without a rate waits for the next tick.
func (e *Engine) snapshot(ctx context.Context, now time.Time, books map[string]*positions, mkt market,
	account Limits, saved []Limit) error {
	broker := e.name
	day := tradingDay(dayStart(now).Add(-time.Hour))
	if e.closed[day] || day < e.ledger.firstDay() {
		return nil
	}
	date, _ := time.ParseInLocation(shared.DateLayout, day, shared.Seoul)
	_, kr := OrderSession("KR", date.Add(12*time.Hour))
	_, us := OrderSession("US", time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, shared.NewYork))
	rows, err := e.ledger.PnL(ctx, broker, day, day)
	if err != nil {
		return err
	}
	if !kr && !us || len(rows) > 0 {
		e.closed[day] = true
		return nil
	}
	if books, mkt, err = e.booksOn(ctx, day, books, mkt); err != nil {
		return err
	}
	weights := map[string]float64{}
	sleeves := allSleeves(books)
	var ended map[string]float64
	if e.pending.Load() {
		// The configuration is the next round's: this one closes with the sleeves and capitals it had.
		if ended, err = e.roundCapitals(ctx); err != nil {
			return err
		}
		for id := range ended {
			if books[id] == nil {
				sleeves = append(sleeves, id)
			}
		}
	} else {
		for _, s := range e.cfg.Sleeves {
			weights[s.ID] = s.Weight
			if books[s.ID] == nil {
				sleeves = append(sleeves, s.ID)
			}
		}
	}
	doubted, err := e.doubtedOn(ctx, day)
	if err != nil {
		return err
	}
	type sleeveDay struct {
		ps         []Position
		unrealized float64
	}
	days := map[string]sleeveDay{}
	for _, sleeve := range sleeves {
		var d sleeveDay
		if p := books[sleeve]; p != nil {
			for symbol, l := range p.lots {
				if l.qty == 0 {
					continue
				}
				q, ok := mkt.quotes[symbol]
				fx := wonPer(l.currency, mkt.usdkrw)
				if !ok || q.Price <= 0 || fx <= 0 {
					return nil
				}
				// The close is a price read. One in doubt is noted as such, as the profit counts the known price
				// in its place. A trade of a session after the day is not the day's close when that is known.
				closing := q.Price
				if read, ok := doubted[symbol]; ok {
					closing = read
				} else if opened, _ := openedDay(marketOf(l.currency), q.At); opened > day {
					known, err := e.ledger.marks(ctx, symbol, dayAfter(day), 1)
					if err != nil {
						return err
					}
					if len(known) == 1 && known[0].day == day {
						closing, q.Price = known[0].price, known[0].price
					}
				}
				d.ps = append(d.ps, Position{Date: day, Broker: broker, Sleeve: sleeve, Symbol: symbol, Currency: l.currency,
					Quantity: l.qty, AvgPrice: l.avg(), Cost: l.cost, Close: closing, FX: fx})
				d.unrealized += l.qty*q.Price*fx - l.cost
			}
		}
		days[sleeve] = d
	}
	for symbol, read := range doubted {
		if err := e.ledger.doubtDay(ctx, broker, day, symbol, mkt.quotes[symbol].Price, read); err != nil {
			return err
		}
	}
	for _, sleeve := range sleeves {
		if err := e.ledger.RecordPositions(ctx, day, broker, sleeve, days[sleeve].ps); err != nil {
			return err
		}
		capital := SleeveLimits(account, sleeve, weights[sleeve], 0, saved)[LimitCapitalKRW]
		if e.pending.Load() {
			capital = ended[sleeve]
		}
		if capital <= 0 {
			continue
		}
		realized := 0.0
		if p := books[sleeve]; p != nil {
			realized = p.realized[day]
		}
		if err := e.ledger.RecordPnL(ctx, DailyPnL{Date: day, Broker: broker, Sleeve: sleeve, Realized: realized,
			Unrealized: days[sleeve].unrealized, Capital: capital}); err != nil {
			return err
		}
	}
	e.closed[day] = true
	if e.onClose != nil {
		e.onClose(ctx, day, now)
	}
	return nil
}

// ran is one sleeve's strategy run of a tick: its limits, the snapshot it decided on and the stored
// inputs in it, the other sleeves' leftovers its capital took (the sweep sleeve's), its decision, the
// adjustment of its new buys, and the record of each target (decide).
type ran struct {
	index     int
	sleeve    Sleeve
	limits    Limits
	snap      Snapshot
	inputs    *sleeveInputs
	leftovers map[string]float64
	d         Decision
	adjust    *AdjustRecord
	targets   []TargetRecord
}

// sleeveLimits are the limits of sleeve s whose capital takes the leftovers of the sleeves of order
// (the sweep sleeve's; nil for any other).
func sleeveLimits(s SleeveConfig, order []string, leftovers map[string]float64, account Limits, saved []Limit) Limits {
	weight := s.Weight
	if extra, capital := sweepExtra(order, leftovers), account[LimitCapitalKRW]; extra > 0 && capital > 0 {
		weight += extra / capital
	}
	return SleeveLimits(account, s.ID, weight, s.PositionWeight, saved)
}

// snapshotOf is the snapshot a strategy reading symbols decides on at now: the quotes of its symbols,
// the sleeve's holdings and their won cost, the capital and position weight of its limits, the USD/KRW
// rate, when the engine first ran, and the stored inputs of its symbols.
func snapshotOf(symbols []string, now time.Time, quotes map[string]Quote, usdkrw float64, holdings, cost map[string]float64,
	limits Limits, started time.Time, in DecisionInputs) Snapshot {
	snap := Snapshot{Now: now, Quotes: map[string]Quote{}, Holdings: holdings, Cost: cost, Capital: limits[LimitCapitalKRW],
		PositionWeight: limits[LimitPositionWeight], USDKRW: usdkrw, Started: started, Daily: in.Daily, Earnings: in.Earnings,
		Grades: in.Grades, Notices: in.Notices, Filings: in.Filings, HighYield: in.HighYield}
	for _, symbol := range symbols {
		if q, ok := quotes[symbol]; ok {
			snap.Quotes[symbol] = q
		}
	}
	return snap
}

// sleeveOrder is the ids of the configured sleeves in order.
func (e *Engine) sleeveOrder() []string {
	out := make([]string, len(e.cfg.Sleeves))
	for i, s := range e.cfg.Sleeves {
		out[i] = s.ID
	}
	return out
}

// run runs sleeve s's strategy on its snapshot: the quotes of its symbols, its holdings and their cost,
// its capital (its weight of the account's, plus the other sleeves' leftovers for the sweep sleeve) and
// the stored inputs of its symbols; then asks for the adjustment of its new buys.
func (e *Engine) run(now time.Time, i int, s Sleeve, books map[string]*positions, mkt market, account Limits,
	saved []Limit, leftovers map[string]float64) ran {
	limits := sleeveLimits(SleeveConfig{ID: s.ID, Weight: s.Weight, PositionWeight: s.PositionWeight}, e.sleeveOrder(), leftovers,
		account, saved)
	in := e.slow[s.ID]
	if in == nil {
		in = &sleeveInputs{}
		e.slow[s.ID] = in
	}
	holdings, cost := map[string]float64{}, map[string]float64{}
	if p := books[s.ID]; p != nil {
		for symbol, l := range p.lots {
			if l.qty != 0 {
				holdings[symbol], cost[symbol] = l.qty, l.cost
			}
		}
	}
	if e.own != nil {
		limits = compoundLimits(limits, e.own.capitals[s.ID])
	}
	snap := snapshotOf(s.Strategy.Symbols(), now, mkt.quotes, mkt.usdkrw, holdings, cost, limits, e.started, in.in)
	if e.own != nil {
		snap.Equity = e.own.sleeves[s.ID].equity()
	}
	d := decideOn(s.Strategy, snap)
	if e.rests[s.ID] != d.Rest {
		e.rests[s.ID] = d.Rest
		if d.Rest == "" {
			log.Printf("trading: sleeve %s decides again", s.ID)
		} else {
			log.Printf("trading: sleeve %s rests: %s", s.ID, d.Rest)
		}
	}
	return ran{index: i, sleeve: s, limits: limits, snap: snap, inputs: in, leftovers: leftovers, d: d,
		adjust: e.adjustment(s.ID, snap)}
}

// adjustment asks the adjuster for the adjustment of sleeve's new buys on snap; nil without an adjuster
// or when it adjusts nothing. An answer that falls back to the rule is logged when its reason changes.
func (e *Engine) adjustment(sleeve string, snap Snapshot) *AdjustRecord {
	if e.cfg.Adjuster == nil {
		return nil
	}
	a := e.cfg.Adjuster.Adjust(sleeve, snap)
	if a == (Adjustment{}) {
		return nil
	}
	rec := checkAdjustment(a)
	if e.fallbacks[sleeve] != rec.Fallback {
		e.fallbacks[sleeve] = rec.Fallback
		if rec.Fallback != "" {
			log.Printf("trading: sleeve %s: the adjustment of new buys falls back to the rule (%s)", sleeve, rec.Fallback)
		}
	}
	return &rec
}

// loadPins reads, once a sleeve after a start, the pins of the sleeve's newest decision record with an
// adjustment, for each run whose adjustment cuts: the base holdings of its key survive a restart.
func (e *Engine) loadPins(ctx context.Context, runs []ran) error {
	for _, r := range runs {
		id := r.sleeve.ID
		if !r.adjust.cuts() || e.pinned[id] {
			continue
		}
		a, at, err := e.ledger.lastAdjust(ctx, e.name, id)
		if err != nil {
			return err
		}
		splits, err := readSplits(ctx, e.ledger.db)
		if err != nil {
			return err
		}
		e.pinned[id] = true
		if a == nil {
			continue
		}
		for symbol, base := range a.Pins {
			for _, s := range splits {
				if s.Symbol == symbol && s.PricedAt.After(at) {
					base = math.Floor(base*s.ratio() + 1e-9)
				}
			}
			if key := (sleeveSymbol{id, symbol}); e.pins[key] == (adjustPin{}) {
				e.pins[key] = adjustPin{key: a.Key, multiplier: a.Multiplier, base: base}
			}
		}
	}
	return nil
}

// plan is the planning of run r's targets at now under halt, with the engine's gates.
func (e *Engine) plan(ctx context.Context, now time.Time, halt Halt, r *ran, mkt market, account Limits,
	last map[sleeveSymbol]lastIntent) plan {
	id := r.sleeve.ID
	return plan{now: now, halt: halt, quotes: mkt.quotes, usdkrw: mkt.usdkrw, holdings: r.snap.Holdings, limits: r.limits,
		account:    account,
		rejected:   func(symbol string) time.Time { return last[sleeveSymbol{id, symbol}].rejected },
		brokerOpen: func(market string) bool { return e.brokerOpen(ctx, market, now) },
		stopped:    e.stops,
		adjust: func(symbol string, want, held float64) float64 {
			return adjustPinned(e.pins, r.adjust, id, symbol, want, held)
		}}
}

// calendarEvery is how often the broker's market hours are read again within a day.
const calendarEvery = 10 * time.Minute

// brokerHours is the broker's regular session of a market on date, as read at at; open is false when it
// has none or it could not be read. told: the day's disagreement with the holiday table was reported.
type brokerHours struct {
	at      time.Time
	date    string
	session Session
	open    bool
	told    bool
}

// brokerOpen reports whether orders may go to market at now as the broker's own market hours have it
// (docs/trading.md 7): the caller found the holiday table's order window open, and the broker's regular
// session must contain now too. Hours that cannot be read are closed. A disagreement is logged once a
// market and day. In live mode it blocks the market's orders and is alerted; a paper engine only
// reports it and trades on by the table, so the cross-check is seen working before real orders depend
// on it. Without Config.Calendar there is no cross-check.
func (e *Engine) brokerOpen(ctx context.Context, market string, now time.Time) bool {
	if e.cfg.Calendar == nil {
		return true
	}
	loc := shared.Seoul
	if market == "US" {
		loc = shared.NewYork
	}
	date := now.In(loc).Format(shared.DateLayout)
	h := e.hours[market]
	if h.date != date || now.Sub(h.at) >= calendarEvery || now.Before(h.at) {
		session, ok, err := e.cfg.Calendar(ctx, market, now)
		if err != nil {
			log.Printf("trading: the broker's %s market hours: %v", market, err)
		}
		h = brokerHours{at: now, date: date, session: session, open: err == nil && ok, told: h.told && h.date == date}
		e.hours[market] = h
	}
	if h.open && h.session.Contains(now) {
		return true
	}
	live := e.mode == ModeLive
	if !h.told {
		h.told = true
		e.hours[market] = h
		log.Printf("trading: the broker's %s market hours do not have the session open that the holiday table has (blocks orders: %v)", market, live)
		if live {
			e.cfg.Alerts.hoursDisagree(market, now)
		}
	}
	return !live
}

// orderShares is the most whole shares at price won one order may be under the order amount limits of
// the sleeve and the account; ok is false while either is unset.
func orderShares(sleeve, account Limits, price float64) (float64, bool) {
	a, ok := sleeve[LimitOrderAmountKRW]
	b, ok2 := account[LimitOrderAmountKRW]
	if !ok || !ok2 || !(price > 0) {
		return 0, false
	}
	return math.Floor(math.Min(a, b) / price), true
}

// candidate is an order a sleeve's target asks for, waiting since since; its order window closes at
// closes. Its record is target slot of run run.
type candidate struct {
	index  int // the sleeve's place in the configuration
	sleeve Sleeve
	limits Limits
	target Target
	quote  Quote
	order  Order
	since  time.Time
	closes time.Time
	run    int
	slot   int
}

// decide runs each sleeve's strategy and turns the targets that move a holding into intents
// (docs/trading.md 5, 7, 9). The sweep sleeve runs last, its capital raised by the other sleeves'
// leftovers, and only when every other sleeve decided fully. A target counts only with a quote of a
// trade (and the USD/KRW rate for a dollar symbol), no rejection of the sleeve's symbol within
// retryRejected, its market's order window open, and the halt state and the market checks
// (Engine.stops) allowing the side; the order is a limit order at the quote's price, cut to the whole
// shares the order amount limits allow (the rest follows in later orders). Sleeves never net their
// orders: one order of a symbol is in flight at a time, and the sleeve that has wanted the symbol
// longest (then the earlier in the configuration) goes first. The risk check of the sleeve and of the
// account decides, a halt the account's check calls for is applied, an order that passed is checked
// against its quote book (Engine.book), and the intent is written before the order is sent.
//
// Each sleeve whose market has its order window open gets a decision record of the check
// (recordDecisions), written after its orders.
func (e *Engine) decide(ctx context.Context, now time.Time, halt Halt, open []Intent, books map[string]*positions,
	mkt market, account Limits, saved []Limit) error {
	if e.cfg.Compound {
		own, ok, err := e.money(ctx, now, halt, books, mkt, account)
		if err != nil || !ok {
			return err
		}
		e.own, account = own, accountLimits(account, own.capital)
	}
	last, err := e.ledger.lastIntents(ctx, e.name)
	if err != nil {
		return err
	}
	var runs []ran
	leftovers, partial, sweep := map[string]float64{}, false, -1
	for i, s := range e.cfg.Sleeves {
		if s.Strategy == nil {
			continue
		}
		if s.Sweep {
			sweep = i
			continue
		}
		r := e.run(now, i, s, books, mkt, account, saved, nil)
		if r.d.Leftover != 0 {
			leftovers[s.ID] = r.d.Leftover
		}
		partial = partial || r.d.Partial
		runs = append(runs, r)
	}
	if sweep >= 0 && !partial {
		runs = append(runs, e.run(now, sweep, e.cfg.Sleeves[sweep], books, mkt, account, saved, leftovers))
	}
	if err := e.loadPins(ctx, runs); err != nil {
		return err
	}
	var queue []candidate
	seen, queued := map[sleeveSymbol]bool{}, map[sleeveSymbol]bool{}
	plans := make([]plan, len(runs))
	for ri := range runs {
		r := &runs[ri]
		p := e.plan(ctx, now, halt, r, mkt, account, last)
		plans[ri] = p
		for _, t := range r.d.Targets {
			key := sleeveSymbol{r.sleeve.ID, t.Symbol}
			if seen[key] {
				r.targets = append(r.targets, TargetRecord{Symbol: t.Symbol, Skip: skipDuplicate})
				continue
			}
			seen[key] = true
			tr, closes := p.target(t)
			if q, ok := mkt.quotes[t.Symbol]; ok {
				if _, own := r.snap.Quotes[t.Symbol]; !own {
					tr.Quote = &q
				}
			}
			r.targets = append(r.targets, tr)
			if tr.Order == nil || tr.Skip != "" {
				continue
			}
			since, ok := e.waiting[key]
			if !ok {
				since = now
				e.waiting[key] = now
			}
			queued[key] = true
			queue = append(queue, candidate{index: r.index, sleeve: r.sleeve, limits: r.limits, target: t, quote: mkt.quotes[t.Symbol],
				order: *tr.Order, since: since, closes: closes, run: ri, slot: len(r.targets) - 1})
		}
		if r.adjust.cuts() {
			r.adjust.Pins = map[string]float64{}
			for key, pin := range e.pins {
				if key.sleeve == r.sleeve.ID && pin.key == r.adjust.Key && pin.multiplier == r.adjust.Multiplier {
					r.adjust.Pins[key.symbol] = pin.base
				}
			}
		}
	}
	// A sleeve's place in a symbol's line, and the hold of its buy, last while it keeps wanting the symbol.
	for key := range e.waiting {
		if !queued[key] {
			delete(e.waiting, key)
		}
	}
	for key := range e.holds {
		if !queued[key] {
			delete(e.holds, key)
		}
	}
	for key := range e.aged {
		if !queued[key] {
			delete(e.aged, key)
		}
	}
	err = e.order(ctx, now, halt, queue, runs, open, books, mkt, account, last)
	if rerr := e.recordDecisions(ctx, now, halt, runs, mkt, account, saved); rerr != nil {
		err = errors.Join(err, fmt.Errorf("decision ledger: %w", rerr))
	}
	e.next.Store(e.outlookOf(now, halt, runs, plans, mkt, account))
	return err
}

// order decides the candidates of queue in line, marking each one's record: the first of a symbol
// without an intent in flight is checked, the others wait for it. The risk check of the sleeve and of
// the account decides, a halt the account's check calls for is applied, an order that passed is
// checked against its quote book (Engine.book), and the intent is written before the order is sent.
// An order whose quote is too old is not sent this check, unless its quote book stands in for the quote
// (Engine.standIn); the next check decides it anew, and the other symbols' orders go on.
// An order in flight that has rested too long is asked to be canceled (Engine.cancelResting), and the one
// that takes its place is priced at the quote book (reprice).
// A dollar buy that passed the risk check goes on only when the account's dollars cover it
// (Engine.funded): one they do not cover waits, and the next in line of its symbol is decided.
func (e *Engine) order(ctx context.Context, now time.Time, halt Halt, queue []candidate, runs []ran, open []Intent,
	books map[string]*positions, mkt market, account Limits, last map[sleeveSymbol]lastIntent) error {
	if len(queue) == 0 {
		return nil
	}
	broker := e.name
	unfilled, err := e.ledger.unfilled(ctx, broker, dayStart(now))
	if err != nil {
		return err
	}
	for i, c := range queue {
		// The order that takes the place of one that did not fill keeps its place in line.
		if unfilled[sleeveSymbol{c.sleeve.ID, c.target.Symbol}].pending(c.order.Side) {
			queue[i].since = time.Time{}
		}
	}
	sort.SliceStable(queue, func(i, j int) bool {
		a, b := queue[i], queue[j]
		if a.target.Symbol != b.target.Symbol {
			return a.target.Symbol < b.target.Symbol
		}
		if !a.since.Equal(b.since) {
			return a.since.Before(b.since)
		}
		return a.index < b.index
	})
	busy := map[string]bool{}
	for _, in := range open {
		busy[in.Symbol] = true
	}
	// A symbol whose stop triggered takes no order before the stop's own order is booked.
	for symbol := range e.firing {
		busy[symbol] = true
	}
	rows, err := e.ledger.PnL(ctx, broker, "", tradingDay(now))
	if err != nil {
		return err
	}
	counts, err := e.ledger.passedSince(ctx, broker, dayStart(now))
	if err != nil {
		return err
	}
	var usd dollars
	for qi, c := range queue {
		tr := &runs[c.run].targets[c.slot]
		key := sleeveSymbol{c.sleeve.ID, c.target.Symbol}
		before := unfilled[key]
		// The first in line of a symbol is decided; the others wait for it to settle.
		if busy[c.target.Symbol] {
			tr.Skip = skipBusy
			if before.open != 0 && !e.firing[c.target.Symbol] {
				tr.Reprice = e.cancelResting(ctx, now, halt, c, before, open, books, mkt, account, rows, counts, last)
			}
			continue
		}
		busy[c.target.Symbol] = true
		sleeveBook, accountBook, ok := e.riskBooks(now, halt, c, open, books, mkt, rows, counts, last)
		if !ok {
			tr.Skip = skipUnmeasured
			continue
		}
		if e.lossUntold(now, halt, c, open, books, mkt, account, rows, counts, last) {
			tr.Skip, tr.Stopped = skipStopped, true
			continue
		}
		tr.Check = &CheckRecord{Sleeve: sleeveBook, Account: accountBook}
		if before.pending(c.order.Side) {
			e.readBook(ctx, c.target.Symbol, tr.Check)
			c.order, _ = reprice(c.order, before.first, c.quote, tr.Check.Orderbook, now, wonPer(c.order.Currency, mkt.usdkrw),
				c.limits, account)
			tr.Order, tr.Reprice = &c.order, &RepriceRecord{First: before.first, Orders: before.orders}
		}
		v := e.check(ctx, now, c, account, tr.Check)
		if waits := v.waitsOnQuote(); waits != e.aged[key] {
			if waits {
				e.aged[key] = true
				log.Printf("trading: sleeve %s waits on an old quote of a %s symbol", c.sleeve.ID, c.order.Market)
			} else {
				delete(e.aged, key)
			}
		}
		if v.Escalate != "" {
			if err := e.autoHalt(ctx, now, v.Trigger); err != nil {
				return err
			}
		}
		cost := 0.0
		if v.Outcome == RiskPass && c.order.Side == SideBuy && c.order.Currency == "USD" {
			cost = v.Quantity * c.order.LimitPrice
			if !e.funded(ctx, now, c, v.Quantity, cost, &usd) {
				tr.Skip, tr.Check = skipCash, nil
				busy[c.target.Symbol] = false
				continue
			}
		}
		if v.Outcome == RiskPass && e.cfg.Orderbook != nil {
			v = e.book(ctx, now, c, v, tr.Check)
		}
		if v.Outcome == RiskPass {
			// A halt that came during this check holds what it has not sent yet.
			if halted, asked, err := e.haltNow(ctx); err != nil {
				return err
			} else if halted || asked {
				tr.Check = nil
				for _, rest := range queue[qi:] {
					runs[rest.run].targets[rest.slot].Skip = skipHalted
				}
				return nil
			}
		}
		if v.Outcome == RiskPass && c.order.Side == SideSell {
			// The sleeve's stop of the symbol comes down before its own sale goes out: the two together
			// could sell more than the sleeve holds. While it does not, the symbol is busy.
			clear, err := e.clearStop(ctx, now, c.sleeve.ID, c.target.Symbol, mkt.usdkrw)
			if err != nil {
				return err
			}
			if !clear {
				tr.Skip, tr.Check = skipBusy, nil
				continue
			}
		}
		if v.Outcome == RiskPass && c.quote.ETF && c.order.Market == "KR" {
			v.Premium = e.cfg.Premiums.Read(ctx, c.target.Symbol)
		}
		tr.Verdict = &v
		if v.Outcome != RiskWait {
			note := signalNote(runs[c.run], *tr, c.order)
			if tr.Reprice != nil {
				note.Reprice, note.First = tr.Reprice.Orders, tr.Reprice.First
			}
			in, err := e.record(ctx, now, c, v, note)
			if err != nil {
				return err
			}
			tr.Intent = in.ID
			delete(e.waiting, key)
			if in.RiskPassed {
				delete(e.rejected, key)
				counts[c.sleeve.ID]++
				open = append(open, in)
				if err := e.send(ctx, now, in); err != nil {
					return err
				}
				usd.left -= cost
			} else {
				log.Printf("trading: intent %d rejected by the risk check", in.ID)
				// A standing rejection is written every retryRejected; it is alerted when its checks change.
				// A buy the quote book skips is alerted every time: it is once a trading day.
				if failed := failedChecks(v); v.Book != nil && v.Book.Outcome == RiskReject {
					e.cfg.Alerts.bookSkipped(in, failed, now)
				} else if e.rejected[key] != failed {
					e.rejected[key] = failed
					e.cfg.Alerts.riskRejected(in, failed, now)
				}
			}
		}
		if v.Escalate != "" {
			st, err := e.ledger.State(ctx)
			if err != nil {
				return err
			}
			if halt = st.Halt; halt == HaltHalted {
				for _, rest := range queue[qi+1:] {
					runs[rest.run].targets[rest.slot].Skip = skipHalted
				}
				return nil
			}
		}
	}
	return nil
}

// recordDecisions writes, decided now, the decision record of each run whose market has its order
// window open at now (windowOpen; docs/trading.md 13), unless the decision ledger is off.
func (e *Engine) recordDecisions(ctx context.Context, now time.Time, halt Halt, runs []ran, mkt market, account Limits,
	saved []Limit) error {
	if e.cfg.Decisions.Off {
		return nil
	}
	if e.decisionConfig == nil {
		doc, err := hashJSON(DecisionConfigOf(e.cfg, e.defaults))
		if err != nil {
			return err
		}
		e.decisionConfig = &doc
	}
	at := e.now()
	var rows []decisionRow
	var written []*sleeveInputs
	for _, r := range runs {
		if !windowOpen(r, mkt, now, account) {
			continue
		}
		if r.inputs.doc == nil {
			doc, err := hashJSON(r.inputs.in)
			if err != nil {
				return err
			}
			r.inputs.doc = &doc
		}
		var inputs *hashed
		if !r.inputs.stored {
			inputs = r.inputs.doc
			written = append(written, r.inputs)
		}
		var limits []Limit
		for _, l := range saved {
			if l.Sleeve == "" || l.Sleeve == r.sleeve.ID {
				limits = append(limits, l)
			}
		}
		var own *CompoundSnapshot
		if e.own != nil {
			own = &CompoundSnapshot{Equity: r.snap.Equity, AccountEquity: e.own.equity, AccountCapital: e.own.capital}
		}
		rows = append(rows, decisionRow{inputs: inputs, rec: DecisionRecord{At: at, Broker: e.name, Mode: e.mode,
			Sleeve: r.sleeve.ID, Strategy: r.sleeve.Strategy.Name(), Version: r.sleeve.Strategy.Version(),
			Config: e.decisionConfig.hash, Inputs: r.inputs.doc.hash,
			Snapshot: DecisionSnapshot{Now: now, Quotes: r.snap.Quotes, QuotesAt: mkt.at, USDKRW: mkt.usdkrw, Holdings: r.snap.Holdings,
				Cost: r.snap.Cost, FillsAt: e.fillsAt, Capital: r.snap.Capital, PositionWeight: r.snap.PositionWeight,
				Leftovers: r.leftovers, Started: e.started, InputsAt: e.inputsRead, Halt: halt, Limits: limits, Compound: own},
			Output: DecisionOutput{Decision: r.d, Adjust: r.adjust, Targets: r.targets}}})
	}
	if len(rows) == 0 {
		return nil
	}
	var config *hashed
	if !e.configStored {
		config = e.decisionConfig
	}
	if err := e.ledger.recordDecisions(ctx, at, e.cfg.EnvHash, config, rows); err != nil {
		return err
	}
	e.configStored = true
	for _, in := range written {
		in.stored = true
	}
	return nil
}

// windowOpen reports whether a market of r's quotes and targets (any market when it has neither) has its
// order window open at now: a check whose decision could become an order.
func windowOpen(r ran, mkt market, now time.Time, account Limits) bool {
	markets := map[string]bool{}
	for _, q := range r.snap.Quotes {
		markets[q.Market] = true
	}
	for _, t := range r.d.Targets {
		if q, ok := mkt.quotes[t.Symbol]; ok {
			markets[q.Market] = true
		}
	}
	if len(markets) == 0 {
		markets["KR"], markets["US"] = true, true
	}
	for m := range markets {
		if w, ok := OrderWindow(m, now, account); ok && w.Contains(now) {
			return true
		}
	}
	return false
}

// prune deletes, at most every pruneEvery, the decision records the retention does not keep (every
// record while the ledger is off). A failure is logged and leaves trading alone.
func (e *Engine) prune(ctx context.Context, now time.Time) {
	if !e.prunedAt.IsZero() && now.Sub(e.prunedAt) < pruneEvery && !now.Before(e.prunedAt) {
		return
	}
	e.prunedAt = now
	keep := e.cfg.Decisions
	cutoff := now.AddDate(0, 0, -keep.days())
	if keep.Off {
		cutoff = time.UnixMilli(math.MaxInt64)
	}
	deleted, err := e.ledger.pruneDecisions(ctx, cutoff, keep.maxBytes())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("trading: pruning the decision ledger: %v", err)
		}
		return
	}
	if deleted > 0 {
		// The stored inputs of the records that went may have gone with them.
		for _, in := range e.slow {
			in.stored = false
		}
	}
}

// riskBooks are the books of the risk check of c's order: its sleeve's and the account's. ok is false
// while a book's profit cannot be measured (a holding without a quote or rate).
func (e *Engine) riskBooks(now time.Time, halt Halt, c candidate, open []Intent, books map[string]*positions, mkt market,
	rows []DailyPnL, counts map[string]int, last map[sleeveSymbol]lastIntent) (Book, Book, bool) {
	id, symbol, q := c.sleeve.ID, c.target.Symbol, c.quote
	fx := wonPer(q.Currency, mkt.usdkrw)
	all := allSleeves(books)
	var sleeveRows []DailyPnL
	var sleeveOpen []Intent
	for _, r := range rows {
		if r.Sleeve == id {
			sleeveRows = append(sleeveRows, r)
		}
	}
	for _, in := range open {
		if in.Sleeve == id {
			sleeveOpen = append(sleeveOpen, in)
		}
	}
	sleeveDay, sleeveDrawdown, ok := pnl(sleevesOf(books, id), now, mkt.quotes, mkt.usdkrw, sleeveRows)
	accountDay, accountDrawdown, accountOK := pnl(sleevesOf(books, all...), now, mkt.quotes, mkt.usdkrw, rows)
	if !ok || !accountOK {
		return Book{}, Book{}, false
	}
	held, orders := 0.0, 0
	var lastPassed time.Time
	for _, s := range all {
		held += books[s].held(symbol)
		if t := last[sleeveSymbol{s, symbol}].passed; t.After(lastPassed) {
			lastPassed = t
		}
	}
	for _, n := range counts {
		orders += n
	}
	base := Book{Now: now, Halt: halt, LastPrice: q.Price, QuoteAt: q.At, FX: fx, Universe: e.cfg.Universe,
		Suspended: q.Suspended, BuyWarning: q.BuyWarning}
	sleeve, whole := base, base
	sleeve.Invested, sleeve.Holding = invested(sleevesOf(books, id), sleeveOpen, mkt.usdkrw), books[id].held(symbol)*q.Price*fx
	sleeve.DayPnL, sleeve.Drawdown = sleeveDay, sleeveDrawdown
	sleeve.OrdersToday, sleeve.LastOrderAt = counts[id], last[sleeveSymbol{id, symbol}].passed
	whole.Invested, whole.Holding = invested(sleevesOf(books, all...), open, mkt.usdkrw), held*q.Price*fx
	whole.DayPnL, whole.Drawdown = accountDay, accountDrawdown
	whole.OrdersToday, whole.LastOrderAt = orders, lastPassed
	if e.own != nil {
		sleeve.Equity, whole.Equity = e.own.sleeves[id].equity(), e.own.equity
	}
	return sleeve, whole, true
}

// check is the risk check of c's order on the books of rec, for its sleeve and the account. When only the
// quote's age keeps it, the symbol's quote book may stand in for the quote (Engine.standIn): rec keeps
// what was read.
func (e *Engine) check(ctx context.Context, now time.Time, c candidate, account Limits, rec *CheckRecord) RiskVerdict {
	v := CheckSleeveOrder(c.order, rec.Sleeve, c.limits, rec.Account, account)
	if v.waitsOnQuote() {
		if age, ok := e.standIn(ctx, now, c.target.Symbol, c.quote, account, rec); ok {
			rec.Sleeve.BookAge, rec.Account.BookAge = &age, &age
			v = CheckSleeveOrder(c.order, rec.Sleeve, c.limits, rec.Account, account)
		}
	}
	return v
}

// standIn reads the top of the book of symbol, whose quote q is too old, into rec and reports whether it
// stands in for a recent trade under account's quote age limit (Orderbook.standsIn), and its age.
func (e *Engine) standIn(ctx context.Context, now time.Time, symbol string, q Quote, account Limits, rec *CheckRecord) (float64, bool) {
	maxAge, ok := account[LimitQuoteAgeSec]
	if !ok || e.cfg.Orderbook == nil || q.Market != "KR" || !q.ETF {
		return 0, false
	}
	e.readBook(ctx, symbol, rec)
	if rec.Orderbook == nil {
		return 0, false
	}
	return rec.Orderbook.standsIn(q, now, maxAge, e.cfg.Guard)
}

// book reads the top of the book of c's symbol and checks c's order, as v (which passed) lets it be
// sent, against it (CheckBook): the last check before its order window closes skips a buy the book
// still holds. A hold is kept for the trading day while the sleeve keeps wanting the symbol, and the
// intent written at its end (sent or skipped) carries it. The read failing is recorded as no book.
// rec keeps what was read and when; a book it already holds (Engine.standIn) is not read again.
func (e *Engine) book(ctx context.Context, now time.Time, c candidate, v RiskVerdict, rec *CheckRecord) RiskVerdict {
	o := c.order
	o.Quantity = v.Quantity
	e.readBook(ctx, o.Symbol, rec)
	b := CheckBook(o, rec.Orderbook, c.quote.ETF, now, e.cfg.Guard, !now.Add(tradeEvery).Before(c.closes))
	key := sleeveSymbol{c.sleeve.ID, c.target.Symbol}
	h, held := e.holds[key]
	held = held && tradingDay(h.Since) == tradingDay(now)
	if b.Outcome == RiskWait {
		if !held {
			h = BookHold{Since: now, Bid: b.Bid, Ask: b.Ask, SpreadBp: b.SpreadBp, LastPrice: c.quote.Price}
			log.Printf("trading: sleeve %s holds a buy on its quote book: %s", c.sleeve.ID, failedNames(b.Checks))
		}
		h.Checks++
		e.holds[key] = h
	} else {
		if held {
			b.Held = &h
		}
		delete(e.holds, key)
	}
	v.Book = &b
	if b.Outcome != RiskPass {
		v.Outcome, v.Quantity = b.Outcome, 0
	}
	return v
}

// targetShares is the whole shares t asks for at q's price: its Value in shares, or its weight of the
// capital in lim (the sleeve's) changed into q's currency at fx won per unit (not ok while that capital
// is unset).
func targetShares(t Target, q Quote, lim Limits, fx float64) (float64, bool) {
	if !(t.Value >= 0) || math.IsInf(t.Value, 0) {
		return 0, false
	}
	switch t.Kind {
	case TargetQuantity:
		return math.Floor(t.Value), true
	case TargetWeight:
		capital, ok := lim[LimitCapitalKRW]
		if !ok || capital <= 0 || t.Value > 1 {
			return 0, false
		}
		return math.Floor(t.Value * capital / (q.Price * fx)), true
	}
	return 0, false
}

// plan is what turning a sleeve's targets into orders reads (Engine.decide, and a replay from a
// record): the check's time and halt state, the quotes and USD/KRW rate of the check, the sleeve's
// holdings and limits and the account's limits, and the gates the engine keeps, which a replay reads
// from the record.
type plan struct {
	now      time.Time
	halt     Halt
	quotes   map[string]Quote
	usdkrw   float64
	holdings map[string]float64
	limits   Limits // the sleeve's
	account  Limits
	// rejected is when the risk check last rejected the sleeve's symbol (zero for never).
	rejected func(symbol string) time.Time
	// brokerOpen reports whether the broker's own market hours have market open (Engine.brokerOpen).
	brokerOpen func(market string) bool
	// stopped reports whether the market checks stop side of symbol (Engine.stops).
	stopped func(symbol, market, side string) bool
	// adjust is the shares a target of want shares of symbol keeps after the adjustment of new buys.
	adjust func(symbol string, want, held float64) float64
}

// target is the record of target t and the order it asks for (docs/trading.md 7), and when that
// order's window closes. It asks for none (Skip says why) without a quote of a trade (and the USD/KRW
// rate for a dollar symbol), while a risk rejection of the sleeve's symbol stands (retryRejected),
// with its market's order window or the broker's hours closed, when its shares cannot be measured, or
// when it moves nothing; the order it asks for is kept, refused, when the halt state or the market
// checks refuse its side. The order is a limit order at the quote's price for the target's shares,
// after the adjustment of new buys, less the shares held, cut to the whole shares the order amount
// limits allow (the rest follows in later orders).
func (p plan) target(t Target) (TargetRecord, time.Time) {
	rec := TargetRecord{Symbol: t.Symbol, Held: p.holdings[t.Symbol]}
	q, ok := p.quotes[t.Symbol]
	fx := wonPer(q.Currency, p.usdkrw)
	if !ok || q.At.IsZero() || q.Price <= 0 || fx <= 0 {
		rec.Skip = skipQuote
		return rec, time.Time{}
	}
	if rejected := p.rejected(t.Symbol); !rejected.IsZero() && p.now.Sub(rejected) < retryRejected {
		rec.Skip, rec.RejectedAt = skipRejected, rejected
		return rec, time.Time{}
	}
	w, ok := OrderWindow(q.Market, p.now, p.account)
	if !ok || !w.Contains(p.now) {
		rec.Skip = skipWindow
		return rec, time.Time{}
	}
	if !p.brokerOpen(q.Market) {
		rec.Skip = skipBrokerHours
		return rec, time.Time{}
	}
	want, ok := targetShares(t, q, p.limits, fx)
	if !ok {
		rec.Skip = skipTarget
		return rec, time.Time{}
	}
	rec.Want = want
	rec.Shares = p.adjust(t.Symbol, want, rec.Held)
	o := Order{Symbol: t.Symbol, Market: q.Market, Currency: q.Currency, Side: SideBuy, OrderType: OrderLimit,
		Quantity: rec.Shares - rec.Held, LimitPrice: q.Price}
	if o.Quantity < 0 {
		o.Side, o.Quantity = SideSell, -o.Quantity
	}
	// A part of a share the owner sold in the app leaves a part held.
	o.Quantity = math.Floor(o.Quantity + 1e-9)
	if most, ok := orderShares(p.limits, p.account, q.Price*fx); ok && most >= 1 && o.Quantity > most {
		o.Quantity = most
	}
	switch {
	case o.Quantity == 0:
		rec.Skip = skipAtTarget
		return rec, time.Time{}
	case !p.halt.Allows(o.Side):
		rec.Skip = skipHalt
	case p.stopped(t.Symbol, q.Market, o.Side):
		rec.Skip, rec.Stopped = skipStopped, true
	}
	rec.Order = &o
	return rec, w.Close
}

// signalNote is what run r saw around the order o it made of target record tr: the decision's rest,
// the shares, and the adjustment when it cut the target's new buys.
func signalNote(r ran, tr TargetRecord, o Order) SignalNote {
	n := SignalNote{Rest: r.d.Rest, Held: tr.Held, Want: tr.Want, Shares: tr.Shares, Order: o.Quantity}
	if r.adjust.cuts() && tr.Shares < tr.Want {
		n.Multiplier, n.Source = r.adjust.Multiplier, r.adjust.Source
	}
	return n
}

// record writes the signal behind c with note and its intent with the verdict v: submitting when v
// passed, with the quantity v allows; rejected otherwise, with the quantity asked.
func (e *Engine) record(ctx context.Context, now time.Time, c candidate, v RiskVerdict, note SignalNote) (Intent, error) {
	evidence := []byte("{}")
	if len(c.target.Evidence) > 0 {
		var err error
		if evidence, err = json.Marshal(c.target.Evidence); err != nil {
			return Intent{}, err
		}
	}
	noted, err := json.Marshal(note)
	if err != nil {
		return Intent{}, err
	}
	s := c.sleeve.Strategy
	signal, err := e.ledger.RecordSignal(ctx, Signal{Sleeve: c.sleeve.ID, Strategy: s.Name(), Version: s.Version(), Mode: e.mode,
		AsOf: c.quote.At, Symbol: c.target.Symbol, TargetKind: c.target.Kind, Target: c.target.Value, Evidence: evidence,
		CreatedAt: now, Note: noted})
	if err != nil {
		return Intent{}, err
	}
	risk, err := json.Marshal(v)
	if err != nil {
		return Intent{}, err
	}
	o := c.order
	in := Intent{ClientOrderID: e.newID(), Sleeve: c.sleeve.ID, SignalID: signal, Broker: e.name, Mode: e.mode,
		Symbol: o.Symbol, Market: o.Market, Currency: o.Currency, Side: o.Side, OrderType: o.OrderType,
		Quantity: o.Quantity, LimitPrice: o.LimitPrice, RiskPassed: v.Outcome == RiskPass, Risk: risk,
		State: StateRejected, CreatedAt: now}
	if in.RiskPassed {
		in.Quantity, in.State = v.Quantity, StateSubmitting
	}
	in.ExpectedAmount = in.Quantity * o.LimitPrice
	in.ID, err = e.ledger.RecordIntent(ctx, in)
	return in, err
}
