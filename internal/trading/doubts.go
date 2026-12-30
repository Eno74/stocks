package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The doubts whether a symbol split, for the owner's bot (docs/trading.md 8 '봇의 분할 조사'). The checks hold
// a symbol's orders when its price jumped and nothing says why (splits.go). The engine keeps each such
// doubt as a row of trade_split_doubts over both books and tells the bot when one begins or ends (SplitHook);
// the bot lists them, looks into them and may say that one is no split (verdict.go).

// splitDoubt is a row of trade_split_doubts. ref is the known price a missing split's price jumped from, as it
// was read, and price the first one in doubt.
type splitDoubt struct {
	id     int64
	symbol string
	why    string
	ref    splitMark
	price  float64
	opened time.Time
}

func (d splitDoubt) same(o splitDoubt) bool {
	return d.symbol == o.symbol && d.why == o.why && d.ref == o.ref
}

// doubtRank orders why a symbol is held by how little a verdict of the bot could end it: of two books' reasons
// the first in it is the doubt's.
var doubtRank = []string{splitBroker, splitMismatch, splitMissing}

// engines are e and its book B, checked together under e's busy.
func (e *Engine) engines() []*Engine {
	if e.trial == nil {
		return []*Engine{e}
	}
	return []*Engine{e, e.trial}
}

// trackDoubts brings trade_split_doubts in step with what the check just ended holds for a split in either
// book, and tells the hook what began and ended. What fails is logged and left to the next check.
func (e *Engine) trackDoubts(ctx context.Context) {
	if err := e.keepDoubts(ctx, e.now()); err != nil && ctx.Err() == nil {
		log.Printf("trading: the doubts of splits: %v", err)
	}
}

func (e *Engine) keepDoubts(ctx context.Context, now time.Time) error {
	open, err := e.ledger.openDoubts(ctx)
	if err != nil {
		return err
	}
	started := true
	held := map[string]splitDoubt{}
	for _, x := range e.engines() {
		started = started && x.splits.started
		for symbol, why := range x.splits.holds {
			d := splitDoubt{symbol: symbol, why: why, opened: now}
			if before, ok := held[symbol]; why == splitWaits || ok && slices.Index(doubtRank, before.why) <= slices.Index(doubtRank, why) {
				continue
			}
			if why == splitMissing {
				marks, err := e.ledger.marks(ctx, symbol, allDays, 1)
				if err != nil {
					return err
				}
				if len(marks) == 0 || marks[0].jump == 0 {
					continue
				}
				d.ref, d.price = marks[0], x.priceRead(symbol)
				if was, ok := open[symbol]; ok && was.same(d) {
					d.price = was.price
				}
				if !(d.price > 0) {
					continue
				}
			}
			held[symbol] = d
		}
	}
	for _, symbol := range slices.Sorted(maps.Keys(held)) {
		d := held[symbol]
		was, ok := open[symbol]
		if ok && was.same(d) {
			continue
		}
		if d.id, err = e.ledger.openDoubt(ctx, d, was.id); err != nil {
			return err
		}
		e.cfg.SplitHook.tell(splitEvent{Event: "opened", ID: d.id, Symbol: symbol, Why: d.why, Replaces: was.id, At: now})
	}
	if !started {
		// A book that has not looked yet may still hold what the ledger has in doubt.
		return nil
	}
	for _, symbol := range slices.Sorted(maps.Keys(open)) {
		if _, ok := held[symbol]; ok {
			continue
		}
		d := open[symbol]
		outcome, err := e.ledger.closeDoubt(ctx, d, now)
		if err != nil {
			return err
		}
		e.cfg.SplitHook.tell(splitEvent{Event: "closed", ID: d.id, Symbol: symbol, Why: d.why, Outcome: outcome, At: now})
	}
	return nil
}

// doubtedOn are the prices read of the symbols that were in doubt at the end of the trading day day. When the
// server was off then, the latest price is of a day after it, and the one the doubt began with counts.
func (e *Engine) doubtedOn(ctx context.Context, day string) (map[string]float64, error) {
	if len(e.splits.raw) == 0 {
		return nil, nil
	}
	open, err := e.ledger.openDoubts(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for symbol, raw := range e.splits.raw {
		if opened, _ := openedDay(raw.Market, raw.At); opened <= day {
			out[symbol] = raw.Price
		} else if d := open[symbol]; d.why == splitMissing && tradingDay(d.opened) <= day {
			out[symbol] = d.price
		}
	}
	return out, nil
}

// priceRead is the price of symbol the latest check read, not the one it is valued at while in doubt.
func (e *Engine) priceRead(symbol string) float64 {
	if q, ok := e.splits.raw[symbol]; ok {
		return q.Price
	}
	quotes, _, _ := e.Seen()
	return quotes[symbol].Price
}

const doubtColumns = `id, symbol, why, coalesce(ref_day, ''), coalesce(ref_price, 0), coalesce(jump, 0), coalesce(price, 0), opened_at`

// openDoubts are the doubts not ended, by symbol.
func (l *Ledger) openDoubts(ctx context.Context) (map[string]splitDoubt, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+doubtColumns+` FROM trade_split_doubts WHERE closed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]splitDoubt{}
	for rows.Next() {
		var d splitDoubt
		var at int64
		if err := rows.Scan(&d.id, &d.symbol, &d.why, &d.ref.day, &d.ref.price, &d.ref.jump, &d.price, &at); err != nil {
			return nil, err
		}
		d.opened = time.UnixMilli(at)
		out[d.symbol] = d
	}
	return out, rows.Err()
}

// openDoubt writes the doubt d, in the place of the open one replaces (0: none), and returns its id.
func (l *Ledger) openDoubt(ctx context.Context, d splitDoubt, replaces int64) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE trade_split_doubts SET closed_at = ?, outcome = 'replaced' WHERE id = ? AND closed_at IS NULL`,
		d.opened.UnixMilli(), replaces); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_split_doubts (symbol, why, ref_day, ref_price, jump, price, opened_at)
		VALUES (?, ?, nullif(?, ''), nullif(?, 0.0), nullif(?, 0.0), nullif(?, 0.0), ?)`,
		d.symbol, d.why, d.ref.day, d.ref.price, d.ref.jump, d.price, d.opened.UnixMilli())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// closeDoubt ends d, which the checks no longer hold, and returns how: a split was booked since, or anything
// else told it.
func (l *Ledger) closeDoubt(ctx context.Context, d splitDoubt, now time.Time) (outcome string, err error) {
	err = l.db.QueryRowContext(ctx, `UPDATE trade_split_doubts SET closed_at = ?1, outcome = CASE WHEN EXISTS (SELECT 1 FROM trade_splits s
			WHERE s.symbol = trade_split_doubts.symbol AND s.at >= opened_at) THEN 'split' ELSE 'cleared' END
		WHERE id = ?2 RETURNING outcome`, now.UnixMilli(), d.id).Scan(&outcome)
	return outcome, err
}

// releasedAt is the known price before a jump the bot told to be no split, about date, on the shares of
// c.booked, and the day the prices after it are known from.
func (e *Engine) releasedAt(ctx context.Context, c *splitCheck, date string) (ref splitMark, day string, ok bool, err error) {
	list, err := e.ledger.readMarks(ctx, `SELECT ref_day, ref_price, 0 FROM trade_split_doubts
		WHERE symbol = ? AND outcome = 'released' AND ref_day >= ? AND ref_day <= ? ORDER BY id DESC LIMIT 1`,
		c.symbol, addDays(date, -splitTwin), addDays(date, splitTwin))
	if err != nil || len(list) == 0 {
		return ref, "", false, err
	}
	var after sql.NullString
	if err := e.ledger.db.QueryRowContext(ctx, `SELECT min(day) FROM trade_marks WHERE symbol = ? AND day > ?`, c.symbol, list[0].day).
		Scan(&after); err != nil || !after.Valid {
		return ref, "", false, err
	}
	latestShares(list, c.booked)
	return list[0], after.String, true, nil
}

// The messages to the bot.
const (
	// splitHookQueue bounds the messages waiting to be sent; one past it is dropped and logged.
	splitHookQueue = 16
	// splitHookTimeout is how long one try may take.
	splitHookTimeout = 10 * time.Second
)

// splitHookPauses are the waits before the tries after the first: a message is given up after the last.
var splitHookPauses = []time.Duration{5 * time.Second, 30 * time.Second}

// splitEvent is a message to the bot that a doubt began or ended. It names no price, share or amount: the bot
// asks for the list (DoubtView).
type splitEvent struct {
	Event    string    `json:"event"` // "opened" or "closed"
	ID       int64     `json:"id"`
	Symbol   string    `json:"symbol"`
	Why      string    `json:"why"`
	Replaces int64     `json:"replaces,omitempty"` // the doubt of the symbol this one takes the place of
	Outcome  string    `json:"outcome,omitempty"`  // of a closed one: "split", "released" or "cleared"
	At       time.Time `json:"at"`
}

// SplitHook posts a short JSON (splitEvent) to the bot when a doubt whether a symbol split begins or ends, so
// it wakes to look into it. The messages go out one at a time in the background (Run), each once and tried
// again a few times when it fails; the engine never waits for them. The address is a secret: no log or error
// names it. A nil *SplitHook sends nothing.
type SplitHook struct {
	url    string
	client *http.Client
	pauses []time.Duration
	queue  chan splitEvent
}

// NewSplitHook posts to url; nil without one.
func NewSplitHook(url string) *SplitHook {
	if url == "" {
		return nil
	}
	return &SplitHook{url: url, pauses: splitHookPauses, queue: make(chan splitEvent, splitHookQueue), client: &http.Client{Timeout: splitHookTimeout,
		// The address is given: another one it points to is none of the owner's.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// TellSplits has e, before it runs, tell h of the doubts of both books. A nil engine tells nobody.
func (e *Engine) TellSplits(h *SplitHook) {
	if e != nil {
		e.cfg.SplitHook = h
	}
}

func (h *SplitHook) tell(ev splitEvent) {
	if h == nil {
		return
	}
	select {
	case h.queue <- ev:
	default:
		log.Print("trading: a message to the split webhook is dropped: the queue is full")
	}
}

// Run sends the queued messages until ctx ends.
func (h *SplitHook) Run(ctx context.Context) {
	if h == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-h.queue:
			h.send(ctx, ev)
		}
	}
}

func (h *SplitHook) send(ctx context.Context, ev splitEvent) {
	body, err := json.Marshal(ev)
	if err != nil {
		log.Printf("trading: split webhook: %v", err)
		return
	}
	for try := 0; ; try++ {
		if err = h.post(ctx, body); err == nil || ctx.Err() != nil {
			return
		}
		if try >= len(h.pauses) {
			log.Printf("trading: a message to the split webhook is given up after %d tries: %v", try+1, err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(h.pauses[try]):
		}
	}
}

// post is one try. Its errors name neither the address nor the answer.
func (h *SplitHook) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, strings.NewReader(string(body)))
	if err != nil {
		return errors.New("it is not a URL")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := h.client.Do(req)
	if err != nil {
		return errors.New("it did not answer")
	}
	_, _ = io.CopyN(io.Discard, res.Body, 4096)
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("it answered %d", res.StatusCode)
	}
	return nil
}
