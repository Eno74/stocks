package trading

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
	// resubmitWindow is how long an intent whose sending did not settle is sent again with its client
	// order id. Toss answers a repeated clientOrderId with its first result for 10 minutes and takes one
	// after them as a new order, so the engine stops 2 minutes short. After it the intent is stuck.
	resubmitWindow = 8 * time.Minute
	// retryRejected is how long a sleeve's symbol whose latest decision the risk check rejected waits
	// before it is decided again, so a standing rejection is written once in a while, not every tick.
	retryRejected = 30 * time.Minute
	// inputsEvery is how often the engine reads the strategies' daily closes, earnings, grades and
	// notices again; they change after each market's daily collection and with each read of the filings.
	inputsEvery = 10 * time.Minute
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
	// HighYield reads the stored high-yield spread the dual momentum's credit rule judges (nil: none).
	HighYield SeriesFunc
	// SP500 names the index of each listing that adds up to the account's S&P 500 exposure, which the
	// status shows (nil: none).
	SP500 map[string]string
	// Funds names the fund type of each ETF listing (fundTypes), which the status shows on the
	// holdings for the screen's account tax comparison (nil: none).
	Funds map[string]string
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
	name   Broker  // the ledger's name of the broker
	broker Adapter // nil until a live engine is armed
	arm    func() (Adapter, error)
	// match lets a simulated broker fill against the tick's quotes; nil for a real broker.
	match    func(context.Context, map[string]Quote) error
	mode     Mode
	defaults map[string]float64
	cfg      Config
	now      func() time.Time
	newID    func() string

	// busy is held through a tick and through a halt state change of the API, so once a halt returns
	// no tick that read the state before it is still deciding.
	busy chan struct{}
	// seen is what the latest tick that read quotes saw, for the API.
	seen atomic.Pointer[seenMarket]
	// watch is the data and market checks' state after the latest tick, for the API (guard.go).
	watch atomic.Pointer[watchState]

	reconciled atomic.Bool
	mismatch   bool                       // the latest reconciliation failed, logged and alerted once
	rejected   map[sleeveSymbol]string    // the failed checks of the latest alerted risk rejection
	closed     map[string]bool            // trading days whose snapshot is written
	waiting    map[sleeveSymbol]time.Time // since when a sleeve has wanted to order a symbol
	holds      map[sleeveSymbol]BookHold  // the buys the book check holds (spread.go), this trading day

	hours map[string]brokerHours // the broker's market hours as last read, by market

	// The data and market checks (guard.go).
	failing   map[HaltTrigger]time.Time // since when the input behind a trigger has kept failing
	prev      map[string]Quote          // each symbol's latest quote, for the price jump check
	status    map[string][]string       // Config.Status's flags as last read (nil: unread)
	statusAt  time.Time                 // when status was read
	statusFor []string                  // the symbols status was read for
	dailyAt   time.Time                 // when the stored daily bars were last checked
	flagged   map[string]flagged        // symbols whose orders are blocked, by symbol
	held      map[string]string         // markets whose buys are held, and why

	started  time.Time              // the first saved trading state, zero until read
	inputsAt time.Time              // when the strategies' inputs were last read
	daily    map[string][]Close     // the strategies' total-return daily closes
	earnings []Earnings             // the strategies' earnings reports
	grades   map[string][]Grade     // the strategies' stored composite grades
	notices  []Notice               // the strategies' filings and earnings releases
	filings  map[string]FilingCover // how far each symbol's stored filings reach
	spread   []Observation          // the stored high-yield spread
	rests    map[string]string      // each sleeve's latest logged Decision.Rest
}

// NewPaperEngine is the engine of the paper mode on db: its broker is the paper broker and the limits
// without a cap are PaperDefaults.
func NewPaperEngine(db *sql.DB, cfg Config) (*Engine, error) {
	if err := checkSleeves(cfg.Sleeves); err != nil {
		return nil, err
	}
	paper := NewPaperBroker(db)
	e := newEngine(db, paper, paper.Match, cfg)
	e.defaults = PaperDefaults
	paper.now = func() time.Time { return e.now() }
	return e, nil
}

func newEngine(db *sql.DB, broker Adapter, match func(context.Context, map[string]Quote) error, cfg Config) *Engine {
	cfg.Guard = cfg.Guard.withDefaults()
	return &Engine{ledger: NewLedger(db), name: broker.Broker(), broker: broker, match: match, mode: ModePaper, cfg: cfg,
		now: time.Now, newID: newClientOrderID, busy: make(chan struct{}, 1), closed: map[string]bool{},
		waiting: map[sleeveSymbol]time.Time{}, holds: map[sleeveSymbol]BookHold{}, rests: map[string]string{},
		rejected: map[sleeveSymbol]string{}, hours: map[string]brokerHours{}, failing: map[HaltTrigger]time.Time{},
		prev: map[string]Quote{}, flagged: map[string]flagged{}, held: map[string]string{}}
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
	e := newEngine(db, liveBroker{}, nil, cfg)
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
	return e.tick(ctx)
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
// the owner's from a recent sign-in.
var ErrLive = errors.New("trading: live orders cannot be allowed")

// LiveRequest asks to allow live orders: the web half of the live lock.
type LiveRequest struct {
	Actor       Actor
	Reason      string
	RecentLogin bool // the web session signed in within the recent-login window
}

// AllowLive saves the mode live, halted (docs/trading.md 5): the next check arms the broker and
// reconciles with it, and the engine then waits for the owner's resume. Only an engine started in live
// mode takes it, from the web with a recent sign-in; anything else is a wrapped ErrLive. A saved mode
// already live stays as it is. It waits for a tick in progress and reports whether the state changed.
func (e *Engine) AllowLive(ctx context.Context, r LiveRequest, at time.Time) (State, bool, error) {
	switch {
	case e.mode != ModeLive:
		return State{}, false, fmt.Errorf("%w: the process is not started in live mode", ErrLive)
	case r.Actor.Kind != ActorWeb || !r.RecentLogin:
		return State{}, false, fmt.Errorf("%w: it needs the web and a recent login", ErrLive)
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
// It waits for a tick in progress, so no order follows a halt it applied, and alerts a change.
func (e *Engine) ApplyHalt(ctx context.Context, r HaltRequest, at time.Time) (State, bool, error) {
	st, action, err := e.applyHalt(ctx, r, at, eitherWay)
	return st, action != "", err
}

func (e *Engine) applyHalt(ctx context.Context, r HaltRequest, at time.Time, way haltWay) (State, AuditAction, error) {
	if err := e.hold(ctx); err != nil {
		return State{}, "", err
	}
	defer func() { <-e.busy }()
	r.Reconciled = e.reconciled.Load()
	st, action, err := e.ledger.applyHalt(ctx, r, at, way)
	if action != "" {
		e.cfg.Alerts.haltChanged(st, r.Actor.Kind, action, at)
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

// market is what a tick read: the quotes and the USD/KRW rate (0 when no dollar symbol needed it).
type market struct {
	quotes map[string]Quote
	usdkrw float64
}

// tick is one check at e.now(): quotes and the data checks on them, the paper fills, the intents in
// flight (reconciled with the broker first after a start), the day's snapshot, then either the cancels
// of a halt or the market checks and the sleeves' strategies.
func (e *Engine) tick(ctx context.Context) error {
	now := e.now()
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
	open, err := e.openIntents(ctx)
	if err != nil {
		return err
	}
	books, err := e.books(ctx)
	if err != nil {
		return err
	}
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
		if stalled, anomaly, err = e.watchQuotes(ctx, now, mkt.quotes); err != nil {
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
		return nil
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
	if st.Halt == HaltHalted {
		return e.cancelOpen(ctx, open)
	}
	halted, err := e.watchMarket(ctx, now, mkt, stalled)
	if err == nil && !halted {
		halted, err = e.watchDaily(ctx, now, mkt)
	}
	if err != nil {
		return err
	}
	if halted {
		return e.cancelOpen(ctx, open)
	}
	if err := e.inputs(ctx, now); err != nil {
		return err
	}
	return e.decide(ctx, now, st.Halt, open, books, mkt, account, saved)
}

// inputs reads, at most every inputsEvery, the daily closes, earnings, stored grades and notices of the
// strategies' symbols and the stored high-yield spread, and once the time of the first saved trading
// state. A read that fails keeps what was read before.
func (e *Engine) inputs(ctx context.Context, now time.Time) error {
	if e.started.IsZero() {
		started, err := e.ledger.started(ctx)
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
	return nil
}

// track follows the intents open with the broker (follow). A broker that does not agree with the ledger
// is a mismatch: the engine halts and reconciles again. It reports whether they agree.
func (e *Engine) track(ctx context.Context, now time.Time, open []Intent, usdkrw float64) (bool, error) {
	agree, err := e.follow(ctx, now, open, usdkrw, false)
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

// books are each sleeve's holdings and profit as the ledger's fills say, by sleeve.
func (e *Engine) books(ctx context.Context) (map[string]*positions, error) {
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return nil, err
	}
	return replay(fills), nil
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
	return m, nil
}

// autoHalt tightens the saved halt state to what t calls for. A state already as tight stays.
func (e *Engine) autoHalt(ctx context.Context, now time.Time, t HaltTrigger) error {
	st, action, err := e.ledger.applyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorAuto}, To: t.Halt(), Reason: string(t)}, now, eitherWay)
	if errors.Is(err, ErrHalt) {
		// Only a loosening is refused to the server: the saved state is tighter already.
		return nil
	}
	if action != "" {
		log.Printf("trading: %s (%s)", t.Halt(), t)
		e.cfg.Alerts.haltChanged(st, ActorAuto, action, now)
	}
	return err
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
	if agree {
		if agree, err = e.compare(ctx); err != nil {
			return false, err
		}
	}
	if !agree {
		e.mismatched(now)
		return false, e.autoHalt(ctx, now, TriggerMismatch)
	}
	e.mismatch = false
	e.reconciled.Store(true)
	log.Printf("trading: reconciled with the %s broker", e.name)
	return true, nil
}

// compare reports whether the broker holds at least the shares the ledger's fills give all sleeves
// together, and has no open order other than the ledger's intents in flight.
func (e *Engine) compare(ctx context.Context) (bool, error) {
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
	for _, short := range need {
		if short > 0 {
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
	return true, nil
}

// follow settles each intent in flight with the broker (docs/trading.md 7): one whose sending did not
// settle is sent again with its client order id within resubmitWindow and is stuck after it (which
// halts: unknown_order); an accepted one gets what the broker reports since, its fills booked at the
// won rate of usdkrw (a dollar fill waits for a rate). It reports false when the broker does not know an
// order the ledger has or reports one the ledger cannot follow. With checked (after a start) an intent
// the broker confirms unchanged gets a reconciled event.
func (e *Engine) follow(ctx context.Context, now time.Time, open []Intent, usdkrw float64, checked bool) (bool, error) {
	agree := true
	for _, in := range open {
		switch in.State {
		case StateSubmitting, StateUnknown:
			if now.Sub(in.CreatedAt) <= resubmitWindow {
				if err := e.send(ctx, now, in); err != nil {
					return false, err
				}
				continue
			}
			if err := e.event(ctx, in, OrderEvent{Kind: EventStuck}, now); err != nil {
				return false, err
			}
			if err := e.autoHalt(ctx, now, TriggerUnknownOrder); err != nil {
				return false, err
			}
		case StateAccepted, StatePartiallyFilled:
			st, err := e.broker.Order(ctx, in.BrokerOrderID)
			if errors.Is(err, ErrNoOrder) {
				log.Printf("trading: intent %d: the broker has no such order", in.ID)
				agree = false
				continue
			}
			if err != nil {
				return false, err
			}
			changed, ok, err := e.settle(ctx, now, in, st, wonPer(in.Currency, usdkrw))
			if err != nil {
				return false, err
			}
			if !ok {
				log.Printf("trading: intent %d: the broker reports an order the ledger cannot follow", in.ID)
				agree = false
			} else if !changed && checked {
				if err := e.event(ctx, in, OrderEvent{Kind: EventReconciled}, now); err != nil {
					return false, err
				}
			}
		}
	}
	return agree, nil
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
	if _, err := e.ledger.AppendEvent(ctx, ev); err != nil {
		return err
	}
	switch {
	case ev.ErrorCode != "":
		log.Printf("trading: intent %d %s (%s)", in.ID, ev.Kind, ev.ErrorCode)
	case ev.Kind != EventSent && ev.Kind != EventReconciled:
		log.Printf("trading: intent %d %s", in.ID, ev.Kind)
	}
	switch ev.Kind {
	case EventFilled, EventPartiallyFilled:
		e.cfg.Alerts.fill(in, ev, now)
	case EventRejected:
		e.cfg.Alerts.brokerRejected(in, ev.ErrorCode, now)
	case EventStuck:
		e.cfg.Alerts.stuck(in, now)
	}
	return nil
}

// send sends in's order with its client order id and appends the answer: accepted with the broker's
// order id, rejected with its code, or unknown (once).
func (e *Engine) send(ctx context.Context, now time.Time, in Intent) error {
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
	if in.State == StateUnknown {
		return nil
	}
	return e.event(ctx, in, OrderEvent{Kind: EventUnknown}, now)
}

// cancelOpen asks the broker to cancel every accepted order in flight: a halt stops all orders
// (docs/trading.md 6). The next tick records what the broker did.
func (e *Engine) cancelOpen(ctx context.Context, open []Intent) error {
	for _, in := range open {
		if in.State != StateAccepted && in.State != StatePartiallyFilled {
			continue
		}
		var rejection *Rejection
		if err := e.broker.Cancel(ctx, in.BrokerOrderID); err != nil && !errors.As(err, &rejection) && !errors.Is(err, ErrNoOrder) {
			return err
		}
	}
	return nil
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
	if e.closed[day] {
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
	weights := map[string]float64{}
	sleeves := allSleeves(books)
	for _, s := range e.cfg.Sleeves {
		weights[s.ID] = s.Weight
		if books[s.ID] == nil {
			sleeves = append(sleeves, s.ID)
		}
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
				d.ps = append(d.ps, Position{Date: day, Broker: broker, Sleeve: sleeve, Symbol: symbol, Currency: l.currency,
					Quantity: l.qty, AvgPrice: l.avg(), Cost: l.cost, Close: q.Price, FX: fx})
				d.unrealized += l.qty*q.Price*fx - l.cost
			}
		}
		days[sleeve] = d
	}
	for _, sleeve := range sleeves {
		if err := e.ledger.RecordPositions(ctx, day, broker, sleeve, days[sleeve].ps); err != nil {
			return err
		}
		capital := SleeveLimits(account, sleeve, weights[sleeve], 0, saved)[LimitCapitalKRW]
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
	return nil
}

// ran is one sleeve's strategy run of a tick: its limits and its decision.
type ran struct {
	index  int
	sleeve Sleeve
	limits Limits
	d      Decision
}

// run runs sleeve s's strategy on its snapshot: the quotes of its symbols, its holdings and their cost,
// its capital (its weight of the account's, plus extra won for the sweep sleeve) and the inputs.
func (e *Engine) run(now time.Time, i int, s Sleeve, books map[string]*positions, mkt market, account Limits,
	saved []Limit, extra float64) ran {
	weight := s.Weight
	if capital := account[LimitCapitalKRW]; extra > 0 && capital > 0 {
		weight += extra / capital
	}
	limits := SleeveLimits(account, s.ID, weight, s.PositionWeight, saved)
	snap := Snapshot{Now: now, Quotes: map[string]Quote{}, Holdings: map[string]float64{}, Cost: map[string]float64{},
		Capital: limits[LimitCapitalKRW], PositionWeight: limits[LimitPositionWeight], USDKRW: mkt.usdkrw,
		Started: e.started, Daily: e.daily, Earnings: e.earnings, Grades: e.grades, Notices: e.notices, Filings: e.filings,
		HighYield: e.spread}
	for _, symbol := range s.Strategy.Symbols() {
		if q, ok := mkt.quotes[symbol]; ok {
			snap.Quotes[symbol] = q
		}
	}
	if p := books[s.ID]; p != nil {
		for symbol, l := range p.lots {
			if l.qty != 0 {
				snap.Holdings[symbol], snap.Cost[symbol] = l.qty, l.cost
			}
		}
	}
	d := s.Strategy.Decide(snap)
	if e.rests[s.ID] != d.Rest {
		e.rests[s.ID] = d.Rest
		if d.Rest == "" {
			log.Printf("trading: sleeve %s decides again", s.ID)
		} else {
			log.Printf("trading: sleeve %s rests: %s", s.ID, d.Rest)
		}
	}
	return ran{index: i, sleeve: s, limits: limits, d: d}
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
// closes.
type candidate struct {
	index  int // the sleeve's place in the configuration
	sleeve Sleeve
	limits Limits
	target Target
	quote  Quote
	order  Order
	since  time.Time
	closes time.Time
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
func (e *Engine) decide(ctx context.Context, now time.Time, halt Halt, open []Intent, books map[string]*positions,
	mkt market, account Limits, saved []Limit) error {
	broker := e.name
	last, err := e.ledger.lastIntents(ctx, broker)
	if err != nil {
		return err
	}
	var runs []ran
	leftover, partial, sweep := 0.0, false, -1
	for i, s := range e.cfg.Sleeves {
		if s.Strategy == nil {
			continue
		}
		if s.Sweep {
			sweep = i
			continue
		}
		r := e.run(now, i, s, books, mkt, account, saved, 0)
		leftover += math.Max(0, r.d.Leftover)
		partial = partial || r.d.Partial
		runs = append(runs, r)
	}
	if sweep >= 0 && !partial {
		runs = append(runs, e.run(now, sweep, e.cfg.Sleeves[sweep], books, mkt, account, saved, leftover))
	}
	var queue []candidate
	seen, queued := map[sleeveSymbol]bool{}, map[sleeveSymbol]bool{}
	for _, r := range runs {
		i, s, limits, p := r.index, r.sleeve, r.limits, books[r.sleeve.ID]
		for _, t := range r.d.Targets {
			key := sleeveSymbol{s.ID, t.Symbol}
			if seen[key] {
				continue
			}
			seen[key] = true
			q, ok := mkt.quotes[t.Symbol]
			fx := wonPer(q.Currency, mkt.usdkrw)
			if !ok || q.At.IsZero() || q.Price <= 0 || fx <= 0 ||
				!last[key].rejected.IsZero() && now.Sub(last[key].rejected) < retryRejected {
				continue
			}
			w, ok := OrderWindow(q.Market, now, account)
			if !ok || !w.Contains(now) || !e.brokerOpen(ctx, q.Market, now) {
				continue
			}
			want, ok := targetShares(t, q, limits, fx)
			if !ok {
				continue
			}
			o := Order{Symbol: t.Symbol, Market: q.Market, Currency: q.Currency, Side: SideBuy, OrderType: OrderLimit,
				Quantity: want - p.held(t.Symbol), LimitPrice: q.Price}
			if o.Quantity < 0 {
				o.Side, o.Quantity = SideSell, -o.Quantity
			}
			if most, ok := orderShares(limits, account, q.Price*fx); ok && most >= 1 && o.Quantity > most {
				o.Quantity = most
			}
			if o.Quantity == 0 || !halt.Allows(o.Side) || e.stops(t.Symbol, q.Market, o.Side) {
				continue
			}
			since, ok := e.waiting[key]
			if !ok {
				since = now
				e.waiting[key] = now
			}
			queued[key] = true
			queue = append(queue, candidate{index: i, sleeve: s, limits: limits, target: t, quote: q, order: o, since: since,
				closes: w.Close})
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
	if len(queue) == 0 {
		return nil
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
	rows, err := e.ledger.PnL(ctx, broker, "", tradingDay(now))
	if err != nil {
		return err
	}
	counts, err := e.ledger.passedSince(ctx, broker, dayStart(now))
	if err != nil {
		return err
	}
	for _, c := range queue {
		// The first in line of a symbol is decided; the others wait for it to settle.
		if busy[c.target.Symbol] {
			continue
		}
		busy[c.target.Symbol] = true
		v, ok := e.check(now, halt, c, open, books, mkt, account, rows, counts, last)
		if !ok {
			continue
		}
		if v.Escalate != "" {
			if err := e.autoHalt(ctx, now, v.Trigger); err != nil {
				return err
			}
		}
		if v.Outcome == RiskPass && e.cfg.Orderbook != nil {
			v = e.book(ctx, now, c, v)
		}
		if v.Outcome != RiskWait {
			in, err := e.record(ctx, now, c, v)
			if err != nil {
				return err
			}
			key := sleeveSymbol{c.sleeve.ID, c.target.Symbol}
			delete(e.waiting, key)
			if in.RiskPassed {
				delete(e.rejected, key)
				counts[c.sleeve.ID]++
				open = append(open, in)
				if err := e.send(ctx, now, in); err != nil {
					return err
				}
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
				return nil
			}
		}
	}
	return nil
}

// check is the risk check of c's order against its sleeve's book and limits and the account's. ok is
// false while a book's profit cannot be measured (a holding without a quote or rate).
func (e *Engine) check(now time.Time, halt Halt, c candidate, open []Intent, books map[string]*positions, mkt market,
	account Limits, rows []DailyPnL, counts map[string]int, last map[sleeveSymbol]lastIntent) (RiskVerdict, bool) {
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
		return RiskVerdict{}, false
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
	return CheckSleeveOrder(c.order, sleeve, c.limits, whole, account), true
}

// book reads the top of the book of c's symbol and checks c's order, as v (which passed) lets it be
// sent, against it (CheckBook): the last check before its order window closes skips a buy the book
// still holds. A hold is kept for the trading day while the sleeve keeps wanting the symbol, and the
// intent written at its end (sent or skipped) carries it. The read failing is recorded as no book.
func (e *Engine) book(ctx context.Context, now time.Time, c candidate, v RiskVerdict) RiskVerdict {
	o := c.order
	o.Quantity = v.Quantity
	var top *Orderbook
	if ob, err := e.cfg.Orderbook(ctx, o.Symbol); err != nil {
		log.Printf("trading: order book: %v", err)
	} else {
		top = &ob
	}
	b := CheckBook(o, top, c.quote.ETF, now, e.cfg.Guard, !now.Add(tradeEvery).Before(c.closes))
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

// record writes the signal behind c and its intent with the verdict v: submitting when v passed, with
// the quantity v allows; rejected otherwise, with the quantity asked.
func (e *Engine) record(ctx context.Context, now time.Time, c candidate, v RiskVerdict) (Intent, error) {
	evidence := []byte("{}")
	if len(c.target.Evidence) > 0 {
		var err error
		if evidence, err = json.Marshal(c.target.Evidence); err != nil {
			return Intent{}, err
		}
	}
	s := c.sleeve.Strategy
	signal, err := e.ledger.RecordSignal(ctx, Signal{Sleeve: c.sleeve.ID, Strategy: s.Name(), Version: s.Version(), Mode: e.mode,
		AsOf: c.quote.At, Symbol: c.target.Symbol, TargetKind: c.target.Kind, Target: c.target.Value, Evidence: evidence,
		CreatedAt: now})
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
