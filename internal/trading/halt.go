package trading

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// HaltTrigger is why the server tightened the halt state by itself (docs/trading.md 6).
type HaltTrigger string

const (
	TriggerDailyLoss    HaltTrigger = "daily_loss"         // today's loss reached LimitDailyLoss
	TriggerDailyOrders  HaltTrigger = "daily_orders"       // the orders of the day reached LimitDailyOrders
	TriggerStaleQuotes  HaltTrigger = "stale_quotes"       // a decision's quote was older than LimitQuoteAgeSec
	TriggerDrawdown     HaltTrigger = "drawdown"           // the loss from the peak reached LimitDrawdown
	TriggerMismatch     HaltTrigger = "reconcile_mismatch" // the broker's orders or holdings differ from the ledger
	TriggerUnknownOrder HaltTrigger = "unknown_order"      // an order's outcome could not be settled
	TriggerBrokerErrors HaltTrigger = "broker_errors"      // broker calls failed in a row
	TriggerTokenRevoked HaltTrigger = "token_revoked"      // the broker token was revoked again and again
	TriggerClockSkew    HaltTrigger = "clock_skew"         // the server clock is off the broker's
	// The data and market checks (guard.go, docs/trading.md 6 '데이터 이상과 시장 조치').
	TriggerFeedDown   HaltTrigger = "feed_down"          // quote reads kept failing (Guard.FeedDownMin)
	TriggerQuoteStall HaltTrigger = "quote_stall"        // no symbol of a market traded (Guard.QuoteStallMin)
	TriggerPriceJump  HaltTrigger = "price_jump"         // a price jumped within a session (Guard.PriceJump)
	TriggerBadPrice   HaltTrigger = "price_invalid"      // a price at or below zero
	TriggerNoFX       HaltTrigger = "fx_missing"         // the USD/KRW rate kept failing (Guard.FXMissingMin)
	TriggerDailyStale HaltTrigger = "daily_stale"        // stored daily bars fell behind (Guard.DailyLagSessions)
	TriggerKRBreaker  HaltTrigger = "kr_circuit_breaker" // KOSPI or KOSDAQ fell to a KRX circuit breaker (estimated)
	TriggerUSBreaker  HaltTrigger = "us_circuit_breaker" // SPY fell to a US market-wide circuit breaker (estimated)
)

// Halt is the state t calls for: REDUCING for the daily loss, the daily order count and stale quotes,
// which stop new buys but let positions be sold; HALTED for the rest.
func (t HaltTrigger) Halt() Halt {
	switch t {
	case TriggerDailyLoss, TriggerDailyOrders, TriggerStaleQuotes:
		return HaltReducing
	}
	return HaltHalted
}

// level orders the halt states from loosest to tightest; -1 for an unknown one.
func (h Halt) level() int {
	switch h {
	case HaltActive:
		return 0
	case HaltReducing:
		return 1
	case HaltHalted:
		return 2
	}
	return -1
}

// Allows reports whether an order on side may be sent under h: any when active, sells only when
// reducing, none when halted. Cancels are always allowed.
func (h Halt) Allows(side string) bool {
	switch h {
	case HaltActive:
		return side == SideBuy || side == SideSell
	case HaltReducing:
		return side == SideSell
	}
	return false
}

// ErrHalt refuses a halt state change the rules do not allow.
var ErrHalt = errors.New("trading: halt state change not allowed")

// HaltRequest asks to move the halt state to To.
type HaltRequest struct {
	Actor  Actor
	To     Halt
	Reason string // the trigger for ActorAuto, the owner's words otherwise
	// Confirmed and Reconciled gate loosening: the owner confirmed the change on the page with a
	// reason, and the latest reconciliation with the broker passed.
	Confirmed  bool
	Reconciled bool
}

// NextHalt applies the rules of docs/trading.md 6 to r from cur and returns the state after and the
// audit action of the change ("" when the state stays). Tightening is open to the web and to the server
// itself; Discord may only halt. Loosening (resume) is the web's alone, and only with the owner's confirmation
// and a passed reconciliation. A refused request is a wrapped ErrHalt.
func NextHalt(cur Halt, r HaltRequest) (Halt, AuditAction, error) {
	from, to := cur.level(), r.To.level()
	if from < 0 || to < 0 {
		return cur, "", fmt.Errorf("%w: from %q to %q", ErrHalt, cur, r.To)
	}
	switch r.Actor.Kind {
	case ActorWeb, ActorAuto:
	case ActorDiscord:
		if r.To != HaltHalted {
			return cur, "", fmt.Errorf("%w: discord may only halt", ErrHalt)
		}
	default:
		return cur, "", fmt.Errorf("%w: unknown actor %q", ErrHalt, r.Actor.Kind)
	}
	switch {
	case to == from:
		return cur, "", nil
	case to > from && r.To == HaltHalted:
		return r.To, AuditHalt, nil
	case to > from:
		return r.To, AuditReduce, nil
	case r.Actor.Kind != ActorWeb:
		return cur, "", fmt.Errorf("%w: only the web resumes", ErrHalt)
	case !r.Confirmed || !r.Reconciled:
		return cur, "", fmt.Errorf("%w: resume needs the owner's confirmation and a passed reconciliation", ErrHalt)
	}
	return r.To, AuditResume, nil
}

// StartupHalt is the halt state the server runs under after it starts: HALTED until a reconciliation
// with the broker passes, then the saved state (still halted if it was). Nothing is written.
func StartupHalt(saved Halt, reconciled bool) Halt {
	if !reconciled || saved.level() < 0 {
		return HaltHalted
	}
	return saved
}

// ApplyHalt moves the saved halt state as NextHalt allows, keeping the mode, and appends the audit row
// in the same transaction. It returns the state after and whether it changed; an unchanged state
// writes nothing.
func (l *Ledger) ApplyHalt(ctx context.Context, r HaltRequest, at time.Time) (State, bool, error) {
	st, action, err := l.applyHalt(ctx, r, at, eitherWay)
	return st, action != "", err
}

// haltWay is the direction a halt state change must take from the saved state.
type haltWay int

const (
	eitherWay haltWay = iota
	tightenOnly
	loosenOnly
)

// errHaltWay refuses a change against its way: a halt that would loosen the saved state, or a resume
// that would tighten it.
var errHaltWay = errors.New("trading: the halt state change goes the other way")

// applyHalt is ApplyHalt, refusing with errHaltWay a change to a state on the other side of the saved
// one than way allows, and returning the audit action of the change ("" for none).
func (l *Ledger) applyHalt(ctx context.Context, r HaltRequest, at time.Time, way haltWay) (State, AuditAction, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, "", err
	}
	defer tx.Rollback()
	prev, err := stateOf(ctx, tx, l.book)
	if err != nil {
		return State{}, "", err
	}
	if from, to := prev.Halt.level(), r.To.level(); way == tightenOnly && to < from || way == loosenOnly && to > from {
		return prev, "", fmt.Errorf("%w: from %s to %s", errHaltWay, prev.Halt, r.To)
	}
	halt, action, err := NextHalt(prev.Halt, r)
	if err != nil || action == "" {
		return prev, "", err
	}
	next := State{Mode: prev.Mode, Halt: halt, Reason: r.Reason, ChangedAt: at, ChangedBy: r.Actor.Kind}
	if err := writeState(ctx, tx, l.book, prev, next, r.Actor, action, at); err != nil {
		return State{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return State{}, "", err
	}
	return next, action, nil
}
