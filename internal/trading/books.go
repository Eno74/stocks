package trading

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
)

// The paper books (docs/trading.md 14): book A runs the rules in use and book B a trial configuration
// beside it. Both are checked at the same time on the same readings (one read a check, handed to
// both), and nothing else is shared: each has its own paper broker, ledger, halt state, limits, holdings,
// profit and decision records. A failed read and the owner's halt or resume reach both; a halt a book's
// own profit, orders or reconciliation call for is that book's alone. Book B sends no alert but one
// summary a trading day.

// tickFeed hands the engines of a pair the same readings within one check: the first to ask reads, the
// other gets that answer (an error too). reset starts the next check.
type tickFeed struct {
	mu       sync.Mutex
	now      time.Time
	answers  map[string]any
	quotes   map[string]*Quote // nil: asked and not quoted
	quoteErr error
}

func (f *tickFeed) reset(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now, f.answers, f.quotes, f.quoteErr = now, map[string]any{}, map[string]*Quote{}, nil
}

// clock is the time of the check in progress.
func (f *tickFeed) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

type answer[V any] struct {
	v   V
	err error
}

// once is read's answer for key within the check.
func once[V any](f *tickFeed, key string, read func() (V, error)) (V, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.answers[key].(answer[V]); ok {
		return a.v, a.err
	}
	v, err := read()
	f.answers[key] = answer[V]{v, err}
	return v, err
}

// readQuotes answers symbols from the quotes read this check, reading the ones nobody asked for yet. A
// read that failed fails every later one of the check.
func (f *tickFeed) readQuotes(ctx context.Context, read QuoteFunc, symbols []string) (map[string]Quote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.quoteErr != nil {
		return nil, f.quoteErr
	}
	var unread []string
	for _, s := range symbols {
		if _, asked := f.quotes[s]; !asked {
			unread = append(unread, s)
		}
	}
	if len(unread) > 0 {
		got, err := read(ctx, unread)
		if err != nil {
			f.quoteErr = err
			return nil, err
		}
		for _, s := range unread {
			if q, ok := got[s]; ok {
				f.quotes[s] = &q
			} else {
				f.quotes[s] = nil
			}
		}
	}
	out := map[string]Quote{}
	for _, s := range symbols {
		if q := f.quotes[s]; q != nil {
			out[s] = *q
		}
	}
	return out, nil
}

// share is cfg with every reader answering through f. The readers' answers are shared as they are: the
// engines do not change them.
func (f *tickFeed) share(cfg Config) Config {
	list := func(symbols []string) string { return strings.Join(symbols, ",") }
	if read := cfg.Quotes; read != nil {
		cfg.Quotes = func(ctx context.Context, symbols []string) (map[string]Quote, error) {
			return f.readQuotes(ctx, read, symbols)
		}
	}
	if read := cfg.USDKRW; read != nil {
		cfg.USDKRW = func(ctx context.Context) (float64, error) {
			return once(f, "usdkrw", func() (float64, error) { return read(ctx) })
		}
	}
	if read := cfg.Orderbook; read != nil {
		cfg.Orderbook = func(ctx context.Context, symbol string) (Orderbook, error) {
			return once(f, "book "+symbol, func() (Orderbook, error) { return read(ctx, symbol) })
		}
	}
	if read := cfg.Calendar; read != nil {
		type hours struct {
			s    Session
			open bool
		}
		cfg.Calendar = func(ctx context.Context, market string, at time.Time) (Session, bool, error) {
			h, err := once(f, "hours "+market+at.Format(time.RFC3339Nano), func() (hours, error) {
				s, open, err := read(ctx, market, at)
				return hours{s, open}, err
			})
			return h.s, h.open, err
		}
	}
	if read := cfg.Indices; read != nil {
		cfg.Indices = func(ctx context.Context, market string, at time.Time) ([]IndexLevel, error) {
			return once(f, "indices "+market+at.Format(time.RFC3339Nano), func() ([]IndexLevel, error) { return read(ctx, market, at) })
		}
	}
	flags := func(name string, read FlagFunc) FlagFunc {
		if read == nil {
			return nil
		}
		return func(ctx context.Context, symbols []string) (map[string][]string, error) {
			return once(f, name+" "+list(symbols), func() (map[string][]string, error) { return read(ctx, symbols) })
		}
	}
	cfg.Warnings, cfg.Status = flags("warnings", cfg.Warnings), flags("status", cfg.Status)
	if read := cfg.Collected; read != nil {
		cfg.Collected = func(ctx context.Context, symbols []string) (map[string]Collected, error) {
			return once(f, "collected "+list(symbols), func() (map[string]Collected, error) { return read(ctx, symbols) })
		}
	}
	if read := cfg.Daily; read != nil {
		cfg.Daily = func(ctx context.Context, symbols []string, from string) (map[string][]Close, error) {
			return once(f, "daily "+from+" "+list(symbols), func() (map[string][]Close, error) { return read(ctx, symbols, from) })
		}
	}
	if read := cfg.Earnings; read != nil {
		cfg.Earnings = func(ctx context.Context, symbols []string) ([]Earnings, error) {
			return once(f, "earnings "+list(symbols), func() ([]Earnings, error) { return read(ctx, symbols) })
		}
	}
	if read := cfg.Grades; read != nil {
		cfg.Grades = func(ctx context.Context, symbols []string, from string) (map[string][]Grade, error) {
			return once(f, "grades "+from+" "+list(symbols), func() (map[string][]Grade, error) { return read(ctx, symbols, from) })
		}
	}
	if read := cfg.Notices; read != nil {
		type notices struct {
			list   []Notice
			covers map[string]FilingCover
		}
		cfg.Notices = func(ctx context.Context, symbols []string, from string) ([]Notice, map[string]FilingCover, error) {
			n, err := once(f, "notices "+from+" "+list(symbols), func() (notices, error) {
				l, c, err := read(ctx, symbols, from)
				return notices{l, c}, err
			})
			return n.list, n.covers, err
		}
	}
	if read := cfg.HighYield; read != nil {
		cfg.HighYield = func(ctx context.Context) ([]Observation, error) {
			return once(f, "high yield", func() ([]Observation, error) { return read(ctx) })
		}
	}
	if read := cfg.Dividends; read != nil {
		cfg.Dividends = func(ctx context.Context, symbols []string, from string) ([]Dividend, error) {
			return once(f, "dividends "+from+" "+list(symbols), func() ([]Dividend, error) { return read(ctx, symbols, from) })
		}
	}
	if read := cfg.Splits; read != nil {
		cfg.Splits = func(ctx context.Context, symbols []string, from string) ([]Split, error) {
			return once(f, "splits "+from+" "+list(symbols), func() ([]Split, error) { return read(ctx, symbols, from) })
		}
	}
	if read := cfg.Adjusted; read != nil {
		cfg.Adjusted = func(ctx context.Context, symbol, from string) ([]Close, []Close, error) {
			got, err := once(f, "adjusted "+from+" "+symbol, func() ([2][]Close, error) {
				toss, yahoo, err := read(ctx, symbol, from)
				return [2][]Close{toss, yahoo}, err
			})
			return got[0], got[1], err
		}
	}
	if ask := cfg.Recollect; ask != nil {
		cfg.Recollect = func(symbols []string) {
			var unasked []string
			for _, s := range symbols {
				_, _ = once(f, "recollect "+s, func() (bool, error) { unasked = append(unasked, s); return true, nil })
			}
			if len(unasked) > 0 {
				ask(unasked)
			}
		}
	}
	return cfg
}

// NewPaperBooks is the paper engine of book A with cfg and, checked in step with it, book B's with
// trial: Run on the engine it returns checks both. trial's readers are cfg's (whatever it names); its
// sleeves, adjuster, caps, symbols, compounding and round are its own, and it alerts nothing but the
// daily summary the API of the pair posts (NewAPI).
func NewPaperBooks(db *sql.DB, cfg, trial Config) (*Engine, error) {
	if err := checkSleeves(cfg.Sleeves); err != nil {
		return nil, err
	}
	if err := checkSleeves(trial.Sleeves); err != nil {
		return nil, err
	}
	own := trial
	trial = cfg
	trial.Sleeves, trial.Adjuster, trial.Caps, trial.Universe, trial.Alerts = own.Sleeves, own.Adjuster, own.Caps, own.Universe, nil
	trial.Compound, trial.Round = own.Compound, own.Round
	feed := &tickFeed{}
	feed.reset(time.Time{})
	a, b := newPaperEngine(db, BookA, feed.share(cfg)), newPaperEngine(db, BookB, feed.share(trial))
	a.trial, b.lead, a.pair, b.pair = b, a, feed, feed
	a.wall, a.now, b.now = time.Now, feed.clock, feed.clock
	if err := b.joinRound(context.Background()); err != nil {
		return nil, err
	}
	return a, nil
}

// Trial is book B's engine checked in step with e, nil without one.
func (e *Engine) Trial() *Engine {
	if e == nil {
		return nil
	}
	return e.trial
}

// Book is the book e trades.
func (e *Engine) Book() BookID { return e.ledger.book }

// tickBooks is one check of both books at the same time on the same readings: book A's, then book B's
// whatever came of A's. Book B's failure is logged and is not book A's.
func (e *Engine) tickBooks(ctx context.Context) error {
	e.pair.reset(e.wall())
	err := e.tick(ctx)
	b := e.trial
	defer b.publishWatch()
	if berr := b.tick(ctx); berr != nil && ctx.Err() == nil {
		log.Printf("trading: book %s: %v", b.Book(), berr)
	}
	return err
}

// haltTrial hands book B the owner's halt state change r that book A took (changed or as it already
// was): the owner's halt and resume are for both books. A resume still waits for book B's own
// reconciliation. e's busy is held, under which alone book B is checked.
func (e *Engine) haltTrial(ctx context.Context, r HaltRequest, at time.Time, way haltWay) {
	b := e.trial
	if b == nil || r.Actor.Kind == ActorAuto {
		return
	}
	r.Reconciled = b.reconciled.Load()
	if _, _, err := b.ledger.applyHalt(ctx, r, at, way); err != nil && !errors.Is(err, errHaltWay) {
		log.Printf("trading: book %s: halt state: %v", b.Book(), err)
	}
}
