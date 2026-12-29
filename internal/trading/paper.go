package trading

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

// PaperBroker is the in-server simulator of the paper mode (docs/trading.md 4). It keeps an account of
// its own in paper_orders, apart from the ledger, so a restart reconciles the two as it would with a
// broker. Orders fill whole against trades after them (Match): a limit order once a trade goes through
// its price, at its price; a market order at the trade plus paperSlippage. An order still open when the
// continuous session it was placed in ends expires (canceled). It holds no cash (the risk check's
// capital limit bounds the buys) and charges no fees or taxes. Each book has an account of its own: a
// broker sees and fills only its book's orders.
type PaperBroker struct {
	db   *sql.DB
	book BookID
	now  func() time.Time
	// since is when the book's round began (Ledger.since): the account holds the orders from it on.
	since *atomic.Int64
}

// paperSlippage is how much worse than the trade a paper market order fills.
const paperSlippage = 0.001

// NewPaperBroker is book A's paper broker of the stocks database db.
func NewPaperBroker(db *sql.DB) *PaperBroker { return NewBookPaperBroker(db, BookA) }

// NewBookPaperBroker is book's paper broker of the stocks database db.
func NewBookPaperBroker(db *sql.DB, book BookID) *PaperBroker {
	return &PaperBroker{db: db, book: book, now: time.Now, since: new(atomic.Int64)}
}

func (p *PaperBroker) Broker() Broker { return BrokerPaper }

// paperOrder is one paper_orders row.
type paperOrder struct {
	id      int64
	order   Order
	state   OrderState
	avg     float64
	created time.Time
	filled  time.Time // zero until it fills
}

const paperColumns = `id, symbol, market, currency, side, order_type, quantity, coalesce(limit_price, 0), state,
	coalesce(avg_price, 0), created_at, filled_at`

func scanPaper(row scanner) (paperOrder, error) {
	var po paperOrder
	var created int64
	var filled sql.NullInt64
	o := &po.order
	if err := row.Scan(&po.id, &o.Symbol, &o.Market, &o.Currency, &o.Side, &o.OrderType, &o.Quantity, &o.LimitPrice,
		&po.state, &po.avg, &created, &filled); err != nil {
		return paperOrder{}, err
	}
	po.created = time.UnixMilli(created)
	if filled.Valid {
		po.filled = time.UnixMilli(filled.Int64)
	}
	return po, nil
}

func (po paperOrder) status() OrderStatus {
	st := OrderStatus{ID: strconv.FormatInt(po.id, 10), Symbol: po.order.Symbol, Side: po.order.Side,
		Quantity: po.order.Quantity, State: po.state, OrderedAt: po.created, FilledAt: po.filled}
	if po.state == OrderFilled {
		st.FilledQuantity, st.AvgPrice = po.order.Quantity, po.avg
	}
	return st
}

func (p *PaperBroker) orders(ctx context.Context, where string, args ...any) ([]paperOrder, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT `+paperColumns+` FROM paper_orders WHERE book = ? AND created_at >= ? AND `+where+
		` ORDER BY id`, append([]any{p.book, p.since.Load()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []paperOrder
	for rows.Next() {
		po, err := scanPaper(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, po)
	}
	return out, rows.Err()
}

// Submit opens a paper order. The same client order id with the same order answers the first order; with
// another order, or an order the risk check would not take as valid, or a sell of more shares than are
// held and not already offered, it is a *Rejection.
func (p *PaperBroker) Submit(ctx context.Context, o Order, clientOrderID string) (string, error) {
	if !o.valid() || clientOrderID == "" {
		return "", &Rejection{Code: "paper-invalid-order"}
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Another book's order under the key is not answered: the key is unique, so the insert fails.
	prev, err := scanPaper(tx.QueryRowContext(ctx, `SELECT `+paperColumns+` FROM paper_orders WHERE book = ? AND client_order_id = ?`,
		p.book, clientOrderID))
	switch {
	case err == nil && prev.order == o:
		return strconv.FormatInt(prev.id, 10), nil
	case err == nil:
		return "", &Rejection{Code: "paper-key-conflict"}
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	if o.Side == SideSell {
		held, err := p.holdings(ctx, tx, allDays, `AND symbol = ?`, o.Symbol)
		if err != nil {
			return "", err
		}
		sellable, offered := 0.0, 0.0
		if len(held) > 0 {
			sellable = held[0].Quantity
		}
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(quantity), 0) FROM paper_orders
			WHERE book = ? AND symbol = ? AND created_at >= ? AND side = 'sell' AND state = 'open'`, p.book, o.Symbol, p.since.Load()).
			Scan(&offered); err != nil {
			return "", err
		}
		if o.Quantity > sellable-offered {
			return "", &Rejection{Code: "paper-insufficient-holding"}
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO paper_orders (client_order_id, symbol, market, currency, side, order_type,
			quantity, limit_price, state, created_at, book)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?)`,
		clientOrderID, o.Symbol, o.Market, o.Currency, o.Side, o.OrderType, o.Quantity,
		sql.NullFloat64{Float64: o.LimitPrice, Valid: o.LimitPrice != 0}, p.now().UnixMilli(), p.book)
	if err != nil {
		return "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 10), tx.Commit()
}

func paperID(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, ErrNoOrder
	}
	return n, nil
}

// Cancel cancels an open paper order at once.
func (p *PaperBroker) Cancel(ctx context.Context, id string) error {
	n, err := paperID(id)
	if err != nil {
		return err
	}
	res, err := p.db.ExecContext(ctx, `UPDATE paper_orders SET state = 'canceled' WHERE book = ? AND id = ? AND state = 'open'`,
		p.book, n)
	if err != nil {
		return err
	}
	if changed, err := res.RowsAffected(); err != nil || changed == 1 {
		return err
	}
	if _, err := p.Order(ctx, id); err != nil {
		return err
	}
	return &Rejection{Code: "paper-not-open"}
}

func (p *PaperBroker) Order(ctx context.Context, id string) (OrderStatus, error) {
	n, err := paperID(id)
	if err != nil {
		return OrderStatus{}, err
	}
	po, err := scanPaper(p.db.QueryRowContext(ctx, `SELECT `+paperColumns+` FROM paper_orders WHERE book = ? AND id = ?`, p.book, n))
	if errors.Is(err, sql.ErrNoRows) {
		return OrderStatus{}, ErrNoOrder
	}
	if err != nil {
		return OrderStatus{}, err
	}
	return po.status(), nil
}

func (p *PaperBroker) OpenOrders(ctx context.Context) ([]OrderStatus, error) {
	open, err := p.orders(ctx, `state = 'open'`)
	if err != nil {
		return nil, err
	}
	out := make([]OrderStatus, len(open))
	for i, po := range open {
		out[i] = po.status()
	}
	return out, nil
}

// OrdersSince reads the paper orders of symbol placed since since, in any state.
func (p *PaperBroker) OrdersSince(ctx context.Context, symbol string, since time.Time) ([]OrderStatus, error) {
	placed, err := p.orders(ctx, `symbol = ? AND created_at >= ?`, symbol, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	out := make([]OrderStatus, len(placed))
	for i, po := range placed {
		out[i] = po.status()
	}
	return out, nil
}

// Holdings are the filled paper orders replayed in fill order, by symbol, with the booked splits: the
// paper account's shares split as a broker's do.
func (p *PaperBroker) Holdings(ctx context.Context) ([]Holding, error) {
	return p.holdings(ctx, p.db, allDays, "")
}

// holdings are the filled paper orders that also meet the SQL condition and (an empty one or one
// starting with AND, its arguments in args) replayed in fill order, by symbol, with the splits in effect
// by the trading day to.
func (p *PaperBroker) holdings(ctx context.Context, q queryer, to, and string, args ...any) ([]Holding, error) {
	splits, err := readSplits(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT symbol, currency, side, quantity, avg_price, filled_at, created_at
		FROM paper_orders WHERE book = ? AND created_at >= ? AND state = 'filled' `+and+` ORDER BY filled_at, id`,
		append([]any{p.book, p.since.Load()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fills []fill
	for rows.Next() {
		var f fill
		var at, created int64
		if err := rows.Scan(&f.symbol, &f.currency, &f.side, &f.quantity, &f.price, &at, &created); err != nil {
			return nil, err
		}
		f.at, f.day, f.fx = time.UnixMilli(at), tradingDay(time.UnixMilli(created)), 1
		fills = append(fills, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Holding
	if p := replay(fills, nil, splitsBySymbol(splits, to))[""]; p != nil {
		for symbol, l := range p.lots {
			if l.qty > 0 {
				out = append(out, Holding{Symbol: symbol, Currency: l.currency, Quantity: l.qty, AvgPrice: l.avg()})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Symbol < out[j].Symbol })
	return out, nil
}

// Match fills and expires the open paper orders at p.now() against quotes: an order fills whole at
// paperFill's price, and one still open once the continuous session it was placed in ends is canceled.
func (p *PaperBroker) Match(ctx context.Context, quotes map[string]Quote) error {
	now := p.now()
	open, err := p.orders(ctx, `state = 'open'`)
	if err != nil {
		return err
	}
	for _, po := range open {
		s, inSession := OrderSession(po.order.Market, po.created)
		price, fills := paperFill(po.order, po.created, s, quotes[po.order.Symbol])
		switch {
		case inSession && fills:
			_, err = p.db.ExecContext(ctx, `UPDATE paper_orders SET state = 'filled', avg_price = ?, filled_at = ?
				WHERE id = ? AND state = 'open'`, price, quotes[po.order.Symbol].At.UnixMilli(), po.id)
		case !inSession || !now.Before(s.Close):
			_, err = p.db.ExecContext(ctx, `UPDATE paper_orders SET state = 'canceled' WHERE id = ? AND state = 'open'`, po.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// paperFill is the price o, placed at created, fills at against the trade q, and whether it fills: only
// a trade after created and inside the session s counts. A limit buy fills when the trade is below its
// price and a limit sell when above, at the limit; a market order at the trade, paperSlippage worse.
func paperFill(o Order, created time.Time, s Session, q Quote) (float64, bool) {
	if q.Price <= 0 || !q.At.After(created) || !s.Contains(q.At) {
		return 0, false
	}
	switch {
	case o.OrderType == OrderMarket && o.Side == SideBuy:
		return q.Price * (1 + paperSlippage), true
	case o.OrderType == OrderMarket:
		return q.Price * (1 - paperSlippage), true
	case o.Side == SideBuy:
		return o.LimitPrice, q.Price < o.LimitPrice
	}
	return o.LimitPrice, q.Price > o.LimitPrice
}
