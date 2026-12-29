package trading

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// The rounds of a paper book (docs/trading.md 14 '회차'): a book starts anew without losing its record.
// A round is a start time (trading_rounds): the ledger and the paper broker of a running book read only
// the rows from it on, and the rows before it stay as they were, the record of the rounds that ended.
// A book without a row is in its first round, which holds everything.

// latestRound is the book's round in progress and when it started: round 1 from the beginning when
// none was started since.
func (l *Ledger) latestRound(ctx context.Context) (int, int64, error) {
	round, since := 1, int64(0)
	err := l.db.QueryRowContext(ctx, `SELECT round, started_at FROM trading_rounds WHERE book = ? ORDER BY round DESC LIMIT 1`,
		l.book).Scan(&round, &since)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, 0, nil
	}
	return round, since, err
}

// startRound starts round at at under st, with the mode audit row a book's start leaves.
func (l *Ledger) startRound(ctx context.Context, round int, st State, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_rounds (book, round, started_at) VALUES (?, ?, ?)`,
		l.book, round, at.UnixMilli()); err != nil {
		return err
	}
	prev, err := stateOf(ctx, tx, l.book)
	if err != nil {
		return err
	}
	if err := writeState(ctx, tx, l.book, prev, st, Actor{Kind: ActorAuto}, AuditMode, at); err != nil {
		return err
	}
	return tx.Commit()
}

// joinRound makes a new engine read the round in progress, and marks a later configured one to start
// (nextRound). It runs before the engine does.
func (e *Engine) joinRound(ctx context.Context) error {
	round, since, err := e.ledger.latestRound(ctx)
	if err != nil {
		return fmt.Errorf("trading: book %s: rounds: %w", e.ledger.book, err)
	}
	e.ledger.since.Store(since)
	e.round.Store(int64(round))
	e.pending.Store(e.cfg.Round > round)
	if e.cfg.Round > 0 && e.cfg.Round < round {
		log.Printf("trading: book %s is in round %d already: round %d is not started", e.ledger.book, round, e.cfg.Round)
	}
	return nil
}

// nextRound ends the round in progress and starts the configured one at now: its orders in flight are
// canceled and booked, and the new round starts from the capital limit, empty and active. Nothing of
// the ended round is changed beyond those cancels. It waits for the KRX order window and while book A is
// halted, so a round's first day is one it could trade on, for every order in flight to settle, and while
// the price of a holding, or a day of the ended round, is in doubt (marks.go).
func (e *Engine) nextRound(ctx context.Context, now time.Time, usdkrw float64, account Limits) error {
	if w, ok := OrderWindow("KR", now, account); !ok || !w.Contains(now) {
		return nil
	}
	if a, err := e.lead.ledger.State(ctx); err != nil || a.Halt != HaltActive {
		return err
	}
	if ds, err := e.ledger.dividends(ctx, e.name, `at = ?`, now.UnixMilli()); err != nil || len(ds) > 0 {
		// The distributions booked at this check are the ended round's, as is every row before its end.
		return err
	}
	if doubts, err := e.ledger.dayDoubts(ctx, e.name); err != nil || len(doubts) > 0 || len(e.splits.raw) > 0 {
		// A day in doubt is measured anew once it is told, which no day of an ended round ever is.
		return err
	}
	open, err := e.openIntents(ctx)
	if err != nil {
		return err
	}
	for _, in := range open {
		if in.BrokerOrderID == "" {
			// Never known to have reached the broker: the same key answers the order it did place.
			if in.State != StateStuck {
				if err := e.send(ctx, now, in); err != nil {
					return err
				}
				if in, err = e.ledger.Intent(ctx, in.ID); err != nil {
					return err
				}
			}
			if in.BrokerOrderID == "" {
				if !in.State.Final() {
					if err := e.event(ctx, in, OrderEvent{Kind: EventCanceled}, now); err != nil {
						return err
					}
				}
				continue
			}
		}
		var rejection *Rejection
		if err := e.broker.Cancel(ctx, in.BrokerOrderID); err != nil && !errors.As(err, &rejection) {
			return err
		}
		st, err := e.broker.Order(ctx, in.BrokerOrderID)
		if err != nil {
			return err
		}
		if _, ok, err := e.settle(ctx, now, in, st, wonPer(in.Currency, usdkrw)); err != nil || !ok {
			return errors.Join(err, fmt.Errorf("trading: book %s: intent %d does not settle: the next round waits", e.ledger.book, in.ID))
		}
	}
	if open, err = e.openIntents(ctx); err != nil || len(open) > 0 {
		return err
	}
	st := State{Mode: e.mode, Halt: HaltActive, Reason: "STOCKS_TRADING_B_ROUND"}
	if err := e.ledger.startRound(ctx, e.cfg.Round, st, now); err != nil {
		return err
	}
	e.ledger.since.Store(now.UnixMilli())
	e.round.Store(int64(e.cfg.Round))
	e.pending.Store(false)
	// What the engine kept of the ended round goes with it.
	e.started, e.inputsAt = time.Time{}, time.Time{}
	e.fillsAt, e.dividendsAt = time.Time{}, time.Time{}
	clear(e.closed)
	clear(e.waiting)
	clear(e.holds)
	clear(e.rejected)
	clear(e.aged)
	clear(e.pins)
	clear(e.pinned)
	log.Printf("trading: book %s: round %d started", e.ledger.book, e.cfg.Round)
	return nil
}

// roundCapitals are the capitals the ended round's sleeves last wrote with their daily rows: its last
// day is closed by them, as the configuration is the next round's already. A round that never closed a
// day has none, and closes with its positions alone.
func (e *Engine) roundCapitals(ctx context.Context) (map[string]float64, error) {
	rows, err := e.ledger.PnL(ctx, e.name, "", allDays)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, r := range rows {
		out[r.Sleeve] = r.Capital
	}
	return out, nil
}

// BookPlan is what a paper book runs, for the screen to tell its rules by: its round, its sleeves, its
// drawdown and daily loss limits as fractions, and whether it reinvests what it earns. Start is the
// trading day its round began (nil before the engine's first check); Waiting is set while the round it
// is configured for has not started: the figures are then of the one that ends.
type BookPlan struct {
	Round     int          `json:"round"`
	Start     *string      `json:"start"`
	Waiting   bool         `json:"waiting"`
	Compound  bool         `json:"compound"`
	Drawdown  float64      `json:"drawdown"`
	DailyLoss float64      `json:"dailyLoss"`
	Sleeves   []SleevePlan `json:"sleeves"`
}

// SleevePlan is one sleeve of a BookPlan: its strategy, weight and symbols, the cash symbol a momentum
// sleeve rests in, how many it picks, what a pick must beat (as STOCKS_TRADING_MOMENTUM_FILTER: cash, ma
// or both; "" for any other sleeve) and the months of its moving average (0: none).
type SleevePlan struct {
	ID       string   `json:"id"`
	Strategy string   `json:"strategy"`
	Weight   float64  `json:"weight"`
	Symbols  []string `json:"symbols"`
	Cash     string   `json:"cash"`
	Top      int      `json:"top"`
	Filter   string   `json:"filter"`
	MAMonths int      `json:"maMonths"`
	// Installments is how many months an accumulating sleeve spreads its capital over.
	Installments int `json:"installments"`
}

// planOfBook is e's BookPlan.
func planOfBook(ctx context.Context, e *Engine) (BookPlan, error) {
	saved, err := e.ledger.Limits(ctx)
	if err != nil {
		return BookPlan{}, err
	}
	started, err := e.ledger.started(ctx)
	if err != nil {
		return BookPlan{}, err
	}
	limits := ResolveLimits(e.cfg.Caps, e.defaults, saved)
	out := BookPlan{Round: int(e.round.Load()), Waiting: e.pending.Load(), Compound: e.cfg.Compound, Drawdown: limits[LimitDrawdown],
		DailyLoss: limits[LimitDailyLoss], Sleeves: []SleevePlan{}}
	if !started.IsZero() {
		out.Start = new(tradingDay(started))
	}
	for _, s := range e.Sleeves() {
		p := SleevePlan{ID: s.ID, Weight: s.Weight, Symbols: []string{}}
		if s.Strategy != nil {
			p.Strategy = s.Strategy.Name()
		}
		switch v := s.Strategy.(type) {
		case Accumulate:
			p.Symbols, p.Installments = v.Symbols(), v.Months
		case Park:
			p.Symbols = v.Symbols()
		case DualMomentum:
			p.Symbols, p.Cash, p.Top, p.MAMonths = append(p.Symbols, v.Candidates...), v.Cash, v.Top, v.Trend.Months
			switch {
			case v.Trend.Months == 0:
				p.Filter = "cash"
			case v.Trend.Both:
				p.Filter = "both"
			default:
				p.Filter = "ma"
			}
		}
		out.Sleeves = append(out.Sleeves, p)
	}
	return out, nil
}
