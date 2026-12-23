package trading

import (
	"context"
	"errors"
	"log"
	"math"
	"slices"
	"time"
)

// Pricing an order that does not fill again (docs/trading.md 7 '미체결 주문 다시 내기'). An order goes out at
// the last trade, so one whose price then moves away rests until the session ends, and nothing else of
// its symbol is ordered meanwhile. Once such an order has rested for repriceAfter, the engine asks the
// broker to cancel it, when the order that would take its place passes the same checks. The next check
// books what the cancel found, fills included, and only then does the sleeve's target ask for what is
// still missing: that order goes through the risk check and the quote book check like any other, priced
// at the best offer. What was ordered before is read from the ledger, so a restart changes nothing.

const (
	// repriceAfter is how long an order rests before it is priced again: PaperDefaults' cooldown of a
	// symbol's orders. A longer cooldown waits it out, as the replacement has to pass it.
	repriceAfter = 30 * time.Minute
	// repriceMost is how many times one order is priced again.
	repriceMost = 3
	// repriceBand is how far from the first order's price the later ones may go, as a fraction of it.
	repriceBand = 0.01
	// repriceOrders is the part of the day's order limit up to which orders are priced again: reaching
	// that limit stops the account's buys (TriggerDailyOrders), so the rest is left to the first orders.
	repriceOrders = 0.75
)

// unfilledOrders are the limit orders a sleeve placed in a row for one side of a symbol this trading
// day of which none filled whole: how many, the first one's limit price, and the one still in flight
// (0 for none).
type unfilledOrders struct {
	side   string
	first  float64
	orders int
	open   int64
}

// pending reports whether an order of side goes on from u's: they ended without filling whole.
func (u unfilledOrders) pending(side string) bool {
	return u.orders > 0 && u.open == 0 && u.side == side
}

// unfilled are the unfilled orders of each sleeve's symbol since since, without the orders of broker
// stops and those the broker rejected. A whole fill ends them.
func (l *Ledger) unfilled(ctx context.Context, broker Broker, since time.Time) (map[sleeveSymbol]unfilledOrders, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, sleeve, symbol, side, limit_price, state FROM trade_intents
		WHERE book = ? AND broker = ? AND created_at >= ? AND risk_passed = 1 AND order_type = 'limit' AND state <> 'rejected'
			AND json_extract(risk, '$.stop') IS NULL
		ORDER BY id`, l.book, broker, max(since.UnixMilli(), l.since.Load()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[sleeveSymbol]unfilledOrders{}
	for rows.Next() {
		var id int64
		var key sleeveSymbol
		var side string
		var price float64
		var state IntentState
		if err := rows.Scan(&id, &key.sleeve, &key.symbol, &side, &price, &state); err != nil {
			return nil, err
		}
		if state == StateFilled {
			delete(out, key)
			continue
		}
		u := out[key]
		if u.orders == 0 || u.side != side {
			u = unfilledOrders{side: side, first: price}
		}
		u.orders++
		if u.open = 0; state != StateCanceled {
			u.open = id
		}
		out[key] = u
	}
	return out, rows.Err()
}

// RepriceRecord is an order priced again, or about to be: the limit price of the first of the unfilled
// orders before it and how many they are. Cancel is the resting intent this check asked the broker to
// cancel; 0 in the record of the order that takes the place of one.
type RepriceRecord struct {
	First  float64 `json:"first"`
	Orders int     `json:"orders"`
	Cancel int64   `json:"cancel,omitempty"`
}

// reprice is o, an order at the quote q, priced to fill: at the best offer of top (the ask for a buy,
// the bid for a sell), or at q's trade when the book cannot be trusted at now. Its price stays within
// repriceBand of first; within is false when that held it back. Its shares are cut again to the order
// amount limits.
func reprice(o Order, first float64, q Quote, top *Orderbook, now time.Time, fx float64, sleeve, account Limits) (Order, bool) {
	if top != nil && top.sound() && now.Sub(top.At).Abs() <= bookMaxAge {
		if o.LimitPrice = top.Ask; o.Side == SideSell {
			o.LimitPrice = top.Bid
		}
	}
	within := true
	if o.Side == SideBuy {
		if bound := toTick(o.Market, first*(1+repriceBand), q.ETF, math.Floor); o.LimitPrice > bound {
			o.LimitPrice, within = bound, false
		}
	} else if bound := toTick(o.Market, first*(1-repriceBand), q.ETF, math.Ceil); o.LimitPrice < bound {
		o.LimitPrice, within = bound, false
	}
	if most, ok := orderShares(sleeve, account, o.LimitPrice*fx); ok && most >= 1 && o.Quantity > most {
		o.Quantity = most
	}
	return o, within
}

// toTick is price on market's tick grid, rounded by way (math.Floor or math.Ceil).
func toTick(market string, price float64, etf bool, way func(float64) float64) float64 {
	tick := tickSize(market, price, etf)
	if tick <= 0 {
		return price
	}
	// The products of a tick grid are off by float error: a price on the grid must stay on it.
	return round(way(round(price/tick, 6))*tick, 4)
}

// readBook reads the top of the book of symbol into rec, once a record.
func (e *Engine) readBook(ctx context.Context, symbol string, rec *CheckRecord) {
	if rec.Book || e.cfg.Orderbook == nil {
		return
	}
	if ob, err := e.cfg.Orderbook(ctx, symbol); err != nil {
		log.Printf("trading: order book: %v", err)
	} else {
		rec.Orderbook = &ob
	}
	rec.Book, rec.BookAt = true, e.now()
}

// cancelResting asks the broker to cancel c's order in flight, one of open and the last of the
// unfilled orders u, when it has rested for repriceAfter and an order of c's target priced now would
// take its place: at a better price than it has, within repriceBand, and passing the risk check and the
// quote book check as if it were gone. Otherwise it is left to rest: it may still fill. Nothing is sent
// in its place before the ledger has what became of it. It returns nil when it asked nothing.
func (e *Engine) cancelResting(ctx context.Context, now time.Time, halt Halt, c candidate, u unfilledOrders, open []Intent,
	books map[string]*positions, mkt market, account Limits, rows []DailyPnL, counts map[string]int,
	last map[sleeveSymbol]lastIntent) *RepriceRecord {
	i := slices.IndexFunc(open, func(in Intent) bool { return in.ID == u.open })
	if i < 0 || u.side != c.order.Side || u.orders > repriceMost {
		return nil
	}
	in := open[i]
	// The replacement goes out a check later: a window about to close would leave neither order.
	if in.State != StateAccepted && in.State != StatePartiallyFilled || now.Sub(in.CreatedAt) < repriceAfter ||
		!now.Add(2*tradeEvery).Before(c.closes) {
		return nil
	}
	passed := 1.0
	for _, n := range counts {
		passed += float64(n)
	}
	if passed > account[LimitDailyOrders]*repriceOrders {
		return nil
	}
	rest := slices.Concat(open[:i], open[i+1:])
	sleeveBook, accountBook, ok := e.riskBooks(now, halt, c, rest, books, mkt, rows, counts, last)
	if !ok {
		return nil
	}
	rec := CheckRecord{Sleeve: sleeveBook, Account: accountBook}
	e.readBook(ctx, in.Symbol, &rec)
	o, within := reprice(c.order, u.first, c.quote, rec.Orderbook, now, wonPer(c.order.Currency, mkt.usdkrw), c.limits, account)
	better := o.LimitPrice > in.LimitPrice
	if o.Side == SideSell {
		better = o.LimitPrice < in.LimitPrice
	}
	if !within || !better {
		return nil
	}
	c.order = o
	v := e.check(ctx, now, c, account, &rec)
	if v.Outcome != RiskPass {
		return nil
	}
	o.Quantity = v.Quantity
	if rec.Book && CheckBook(o, rec.Orderbook, c.quote.ETF, now, e.cfg.Guard, false).Outcome != RiskPass {
		return nil
	}
	var rejection *Rejection
	if err := e.broker.Cancel(ctx, in.BrokerOrderID); err != nil && !errors.As(err, &rejection) && !errors.Is(err, ErrNoOrder) {
		log.Printf("trading: intent %d: canceling the resting order: %v", in.ID, err)
		return nil
	}
	log.Printf("trading: intent %d has rested unfilled: cancel asked, to price it again (%d of %d)", in.ID, u.orders, repriceMost)
	return &RepriceRecord{First: u.first, Orders: u.orders, Cancel: in.ID}
}
