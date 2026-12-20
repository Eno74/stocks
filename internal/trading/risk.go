package trading

import (
	"math"
	"time"
)

// Order is an order the executor means to send, before the risk check.
type Order struct {
	Symbol     string
	Market     string // "KR" or "US"
	Currency   string // "KRW" for KR, "USD" for US
	Side       string // SideBuy or SideSell
	OrderType  string // OrderLimit or OrderMarket
	Quantity   float64
	LimitPrice float64 // 0 for a market order
}

// Book is what the risk check knows when an order is decided, in the order's currency. The caller
// builds it from the ledger, the broker and the saved halt state; the check reads nothing else.
type Book struct {
	Now  time.Time
	Halt Halt
	// LastPrice is the latest trade price the decision used and QuoteAt when it was taken.
	LastPrice float64
	QuoteAt   time.Time
	// Universe holds the symbols the owner lets the bot trade.
	Universe map[string]bool
	// Suspended: the symbol does not trade (krxTradingSuspended, nxtTradingSuspended). BuyWarning: the
	// broker shows a buy caution for it (investment warning, delisting trade, VI).
	Suspended  bool
	BuyWarning bool
	// Invested is the cost of the bot's holdings and open buys; Holding the market value of the bot's
	// holding and open buys of this symbol.
	Invested float64
	Holding  float64
	// DayPnL is today's realized and unrealized profit (negative for a loss); Drawdown the loss from the
	// equity peak (positive).
	DayPnL   float64
	Drawdown float64
	// OrdersToday counts today's intents; LastOrderAt is this symbol's latest intent (zero for none).
	OrdersToday int
	LastOrderAt time.Time
}

// Outcome is what the risk check decided for an order.
type Outcome string

const (
	RiskPass   Outcome = "pass"   // send Result.Quantity
	RiskReject Outcome = "reject" // record the intent as rejected, send nothing
	RiskWait   Outcome = "wait"   // nothing now; decide again after the cooldown
)

// RiskCheck is one check of an order: the value it measured, the limit (nil when unset, which fails),
// and whether it passed.
type RiskCheck struct {
	Check string   `json:"check"`
	Value float64  `json:"value"`
	Limit *float64 `json:"limit"`
	OK    bool     `json:"ok"`
}

// RiskResult is the risk check of one order, kept with its intent (trade_intents.risk).
type RiskResult struct {
	Outcome  Outcome `json:"outcome"`
	Quantity float64 `json:"quantity"` // to send; less than asked when the capital or weight cap trimmed it
	// Escalate is the halt state the book calls for ("" for none) and Trigger why; the caller applies
	// it with Ledger.ApplyHalt whatever the outcome.
	Escalate Halt        `json:"escalate,omitempty"`
	Trigger  HaltTrigger `json:"trigger,omitempty"`
	Checks   []RiskCheck `json:"checks"`
}

// CheckOrder checks o against lim and b (docs/trading.md 5) and records every check it makes. Any
// failed check rejects except the cooldown, which waits. An unset limit fails its check, so with no
// limits set nothing passes. A buy over the capital or the position weight cap is trimmed to the whole
// shares that fit, and rejected when none do. A daily loss, the daily order count and a stale quote
// call for REDUCING, a drawdown for HALTED.
func CheckOrder(o Order, b Book, lim Limits) RiskResult {
	r := RiskResult{Outcome: RiskPass, Quantity: o.Quantity}
	// record keeps a check and, when it failed, moves the outcome to onFail (reject outranks wait).
	record := func(check string, value float64, limit *float64, ok bool, onFail Outcome) {
		r.Checks = append(r.Checks, RiskCheck{Check: check, Value: value, Limit: limit, OK: ok})
		if !ok && r.Outcome != RiskReject {
			r.Outcome = onFail
		}
	}
	escalate := func(t HaltTrigger) {
		if t.Halt().level() > r.Escalate.level() {
			r.Escalate, r.Trigger = t.Halt(), t
		}
	}
	limit := func(key string) (float64, *float64) {
		v, ok := lim[key]
		if !ok {
			return 0, nil
		}
		return v, &v
	}
	buy := o.Side == SideBuy

	valid := (o.Side == SideBuy || o.Side == SideSell) && o.Symbol != "" &&
		(o.Market == "KR" && o.Currency == "KRW" || o.Market == "US" && o.Currency == "USD") &&
		o.Quantity >= 1 && o.Quantity == math.Trunc(o.Quantity) && b.LastPrice > 0 && !b.QuoteAt.IsZero() &&
		(o.OrderType == OrderLimit && o.LimitPrice > 0 || o.OrderType == OrderMarket && o.LimitPrice == 0)
	record("order", o.Quantity, nil, valid, RiskReject)
	if !valid {
		r.Quantity = 0
		return r
	}
	price := o.LimitPrice
	if o.OrderType == OrderMarket {
		price = b.LastPrice
	}
	amount := o.Quantity * price

	record("halt", float64(b.Halt.level()), nil, b.Halt.Allows(o.Side), RiskReject)
	record("universe", 0, nil, b.Universe[o.Symbol], RiskReject)
	record("suspended", 0, nil, !b.Suspended, RiskReject)
	if buy {
		record("buy_warning", 0, nil, !b.BuyWarning, RiskReject)
	}
	window, ok := OrderWindow(o.Market, b.Now, lim)
	record("session", 0, nil, ok && window.Contains(b.Now), RiskReject)

	if o.OrderType == OrderMarket {
		v, l := limit(LimitMarketOrders)
		record("market_orders", 1, l, l != nil && v >= 1, RiskReject)
	} else {
		v, l := limit(LimitPriceBand)
		off := math.Abs(o.LimitPrice/b.LastPrice - 1)
		record("price_band", off, l, l != nil && off <= v, RiskReject)
	}

	age := math.Abs(b.Now.Sub(b.QuoteAt).Seconds())
	v, l := limit(LimitQuoteAgeSec)
	record("quote_age", age, l, l != nil && age <= v, RiskReject)
	if l != nil && age > v {
		escalate(TriggerStaleQuotes)
	}

	v, l = limit(orderAmountKey(o.Currency))
	record("order_amount", amount, l, l != nil && amount <= v, RiskReject)

	orders := float64(b.OrdersToday + 1)
	v, l = limit(LimitDailyOrders)
	record("daily_orders", orders, l, l != nil && orders <= v, RiskReject)
	if l != nil && orders > v {
		escalate(TriggerDailyOrders)
	}

	since := 0.0
	if !b.LastOrderAt.IsZero() {
		since = b.Now.Sub(b.LastOrderAt).Minutes()
	}
	v, l = limit(LimitCooldownMin)
	if l == nil {
		record("cooldown", since, l, false, RiskReject)
	} else {
		record("cooldown", since, l, b.LastOrderAt.IsZero() || since >= v, RiskWait)
	}

	capital, capLimit := limit(capitalKey(o.Currency))
	if capLimit == nil || capital <= 0 {
		record("capital", b.Invested+amount, capLimit, false, RiskReject)
		r.Quantity = 0
		return r
	}
	loss := -b.DayPnL / capital
	v, l = limit(LimitDailyLoss)
	breached := l == nil || loss >= v
	record("daily_loss", loss, l, l != nil && (!breached || !buy), RiskReject)
	if l != nil && breached {
		escalate(TriggerDailyLoss)
	}
	drawdown := b.Drawdown / capital
	v, l = limit(LimitDrawdown)
	record("drawdown", drawdown, l, l != nil && drawdown < v, RiskReject)
	if l != nil && drawdown >= v {
		escalate(TriggerDrawdown)
	}

	if buy {
		// Trim to the whole shares that fit under the capital and the symbol's weight; fail when none do.
		room := capital - b.Invested
		record("capital", b.Invested+amount, capLimit, price <= room, RiskReject)
		w, wl := limit(LimitPositionWeight)
		weightRoom := 0.0
		if wl != nil {
			weightRoom = w*capital - b.Holding
			room = math.Min(room, weightRoom)
		}
		record("position_weight", (b.Holding+amount)/capital, wl, wl != nil && price <= weightRoom, RiskReject)
		if amount > room {
			r.Quantity = math.Floor(room / price)
		}
	}
	if r.Outcome != RiskPass {
		r.Quantity = 0
	}
	return r
}
