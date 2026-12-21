package trading

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

const (
	// maxSymbolFills is how many of a symbol's fills GET /api/trading/fills reads from each book.
	maxSymbolFills = 300
	// maxSymbolLength bounds the symbol of GET /api/trading/fills.
	maxSymbolLength = 16
	// reviewReach is how long before a stocks sleeve's buy the reviewer's verdict on its symbol counts as
	// the one of the candidates the buy came from: a week's candidates apply until the next week's.
	reviewReach = 14 * 24 * time.Hour
)

// Fill is an intent with a share filled: the shares filled and their average price in the intent's
// currency as of its last fill event, and when that event happened.
type Fill struct {
	Intent   Intent
	Quantity float64
	AvgPrice float64
	At       time.Time
}

// withMore scans a row's leading columns into the destinations its caller passes and the rest into more.
type withMore struct {
	row  scanner
	more []any
}

func (w withMore) Scan(dest ...any) error { return w.row.Scan(append(dest, w.more...)...) }

// SymbolFills reads broker's intents of symbol with a share filled, the latest fill first, at most n.
func (l *Ledger) SymbolFills(ctx context.Context, broker Broker, symbol string, n int) ([]Fill, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+intentColumns+`, filled, avg, fill_at FROM (
			SELECT i.*, e.filled_quantity AS filled, e.avg_price AS avg, e.at AS fill_at
			FROM trade_intents i JOIN trade_order_events e ON e.id = (SELECT MAX(id) FROM trade_order_events
				WHERE intent_id = i.id AND filled_quantity > 0)
			WHERE i.book = ? AND i.broker = ? AND i.symbol = ?)
		ORDER BY fill_at DESC, id DESC LIMIT ?`, l.book, broker, symbol, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Fill
	for rows.Next() {
		var f Fill
		var at int64
		if f.Intent, err = scanIntent(withMore{rows, []any{&f.Quantity, &f.AvgPrice, &at}}); err != nil {
			return nil, err
		}
		f.At = time.UnixMilli(at)
		out = append(out, f)
	}
	return out, rows.Err()
}

// signalsByID reads the signals of ids by id; an id of no signal of l's book is missing.
func (l *Ledger) signalsByID(ctx context.Context, ids []int64) (map[int64]Signal, error) {
	out := make(map[int64]Signal, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	list, err := l.signals(ctx, `id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		out[s.ID] = s
	}
	return out, nil
}

// reviewBefore is the reviewer's latest verdict on symbol at or before at, within reviewReach; nil
// when there is none.
func reviewBefore(ctx context.Context, db *sql.DB, symbol string, at time.Time) (*UniverseReview, error) {
	r := UniverseReview{Symbol: symbol}
	var when int64
	err := db.QueryRowContext(ctx, `SELECT verdict, reason, at FROM trading_universe_reviews WHERE symbol = ? AND at <= ? AND at > ?
		ORDER BY at DESC LIMIT 1`, symbol, at.UnixMilli(), at.Add(-reviewReach).UnixMilli()).Scan(&r.Verdict, &r.Reason, &when)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.At = time.UnixMilli(when)
	return &r, nil
}

// marketDate is the date of t in market's location ("KR" Seoul, else New York): the date of the daily
// bar a fill at t falls in.
func marketDate(market string, t time.Time) string {
	loc := shared.NewYork
	if market == "KR" {
		loc = shared.Seoul
	}
	return t.In(loc).Format(shared.DateLayout)
}

// fillJSON is one intent of a symbol with a share filled, for the stock chart's marks: its book, the
// market-local date and the time of its last fill, the shares filled and their average price in the
// intent's currency, the intent with its signal (Intent.Signal; its note says what blocked or cut the
// order), and for a buy of the stocks sleeve the reviewer's latest verdict on the symbol before it.
type fillJSON struct {
	Book     BookID          `json:"book"`
	Date     string          `json:"date"`
	At       string          `json:"at"`
	Quantity float64         `json:"quantity"`
	Price    float64         `json:"price"`
	Intent   intentJSON      `json:"intent"`
	Review   *UniverseReview `json:"review"`
}

// getFills is the fills of the symbol of the query in books A and B, the latest first: the engine's
// broker's in book A, the paper broker's in book B.
func (a *API) getFills(w http.ResponseWriter, r *http.Request, _ int64) {
	symbol := r.URL.Query().Get("symbol")
	if symbol == "" || len(symbol) > maxSymbolLength || strings.TrimSpace(symbol) != symbol {
		http.Error(w, "bad symbol", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	out := struct {
		Symbol string     `json:"symbol"`
		Fills  []fillJSON `json:"fills"`
	}{symbol, []fillJSON{}}
	for _, b := range []struct {
		ledger *Ledger
		broker Broker
	}{{a.ledger, a.broker()}, {NewBookLedger(a.ledger.db, BookB), BrokerPaper}} {
		fills, err := b.ledger.SymbolFills(ctx, b.broker, symbol, maxSymbolFills)
		if err != nil {
			shared.InternalError(w, "read fills", err)
			return
		}
		ids := make([]int64, 0, len(fills))
		for _, f := range fills {
			if f.Intent.SignalID != 0 {
				ids = append(ids, f.Intent.SignalID)
			}
		}
		signals, err := b.ledger.signalsByID(ctx, ids)
		if err != nil {
			shared.InternalError(w, "read signals", err)
			return
		}
		for _, f := range fills {
			j := intentOut(f.Intent, f.Quantity)
			fj := fillJSON{Book: b.ledger.book, Date: marketDate(f.Intent.Market, f.At), At: *stamp(f.At), Quantity: f.Quantity,
				Price: f.AvgPrice}
			if s, ok := signals[f.Intent.SignalID]; ok {
				j.Signal = new(signalOut(s))
				if s.Strategy == (Stocks{}).Name() && f.Intent.Side == SideBuy {
					if fj.Review, err = reviewBefore(ctx, a.ledger.db, symbol, s.CreatedAt); err != nil {
						shared.InternalError(w, "read reviews", err)
						return
					}
				}
			}
			fj.Intent = j
			out.Fills = append(out.Fills, fj)
		}
	}
	sort.SliceStable(out.Fills, func(i, j int) bool { return out.Fills[i].At > out.Fills[j].At })
	shared.WriteJSON(w, http.StatusOK, out)
}
