package trading

import (
	"math"
	"time"
)

// Order is an order the executor means to send, before the risk check.
type Order struct {
	Symbol     string  `json:"symbol"`
	Market     string  `json:"market"`   // "KR" or "US"
	Currency   string  `json:"currency"` // "KRW" for KR, "USD" for US
	Side       string  `json:"side"`     // SideBuy or SideSell
	OrderType  string  `json:"type"`     // OrderLimit or OrderMarket
	Quantity   float64 `json:"quantity"`
	LimitPrice float64 `json:"limitPrice,omitempty"` // 0 for a market order
}

// valid reports whether o is an order at all: a known side, a market with its currency, whole shares,
// and a limit price exactly when it is a limit order.
func (o Order) valid() bool {
	return (o.Side == SideBuy || o.Side == SideSell) && o.Symbol != "" &&
		(o.Market == "KR" && o.Currency == "KRW" || o.Market == "US" && o.Currency == "USD") &&
		o.Quantity >= 1 && o.Quantity == math.Trunc(o.Quantity) &&
		(o.OrderType == OrderLimit && o.LimitPrice > 0 || o.OrderType == OrderMarket && o.LimitPrice == 0)
}

// Book is what the risk check knows when an order is decided, for the account or one sleeve. Amounts
// are in won: the capital is one won amount, and a dollar order is changed into won at FX (the
// virtual exchange of the paper mode). The caller builds it from the ledger, the broker and the saved
// halt state; the check reads nothing else. A decision record keeps it without Universe, which is its
// configuration's (decisions.go).
type Book struct {
	Now  time.Time `json:"now"`
	Halt Halt      `json:"halt"`
	// LastPrice is the latest trade price the decision used, in the order's currency, and QuoteAt when
	// it traded. FX is the won per unit of the order's currency: 1 for KRW, the USD/KRW rate for USD.
	LastPrice float64   `json:"lastPrice"`
	QuoteAt   time.Time `json:"quoteAt"`
	FX        float64   `json:"fx"`
	// BookAge is the age in seconds of the quote book that stands in for a trade older than
	// LimitQuoteAgeSec (Orderbook.standsIn); nil when none was read or it does not.
	BookAge *float64 `json:"bookAge,omitempty"`
	// Universe holds the symbols the owner lets the bot trade.
	Universe map[string]bool `json:"-"`
	// Suspended: the symbol does not trade (krxTradingSuspended, nxtTradingSuspended). BuyWarning: the
	// broker shows a buy caution for it (investment warning, delisting trade, VI).
	Suspended  bool `json:"suspended,omitempty"`
	BuyWarning bool `json:"buyWarning,omitempty"`
	// Invested is the cost of the bot's holdings and open buys; Holding the market value of the bot's
	// holding and open buys of this symbol.
	Invested float64 `json:"invested"`
	Holding  float64 `json:"holding"`
	// DayPnL is today's realized and unrealized profit (negative for a loss); Drawdown the loss from the
	// equity peak (positive).
	DayPnL   float64 `json:"dayPnL"`
	Drawdown float64 `json:"drawdown"`
	// OrdersToday counts the trading day's intents that passed; LastOrderAt is this symbol's latest
	// (zero for none).
	OrdersToday int       `json:"ordersToday"`
	LastOrderAt time.Time `json:"lastOrderAt,omitzero"`
	// Equity is what a compounding book is worth now (compound.go), 0 for any other. With it the
	// position weight is a fraction of the equity, the day's loss one of the equity the day began with
	// and the drawdown one of the highest equity, in place of fractions of the capital; and a daily
	// loss at its limit refuses the day's buys without asking for a halt.
	Equity float64 `json:"equity,omitempty"`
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
// failed check rejects except the cooldown and the quote's age, which wait. An unset limit fails its
// check, so with no limits set nothing passes. Amounts are in won (b.FX). A buy over the capital or the
// position weight cap is trimmed to the whole shares that fit, and rejected when none do. A quote older
// than its limit waits like the cooldown, unless a quote book stands in for it (Book.BookAge): it is
// that symbol's alone and moves no halt state. A daily loss and the daily order count call for REDUCING,
// a drawdown for HALTED.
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

	valid := o.valid() && b.LastPrice > 0 && !b.QuoteAt.IsZero() &&
		(o.Currency == "KRW" && b.FX == 1 || o.Currency == "USD" && b.FX > 0)
	record("order", o.Quantity, nil, valid, RiskReject)
	if !valid {
		r.Quantity = 0
		return r
	}
	// price is one share in won.
	price := o.LimitPrice * b.FX
	if o.OrderType == OrderMarket {
		price = b.LastPrice * b.FX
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
	switch {
	case l == nil:
		record("quote_age", age, l, false, RiskReject)
	case age > v && b.BookAge != nil && !b.QuoteAt.After(b.Now):
		record("book_age", *b.BookAge, l, *b.BookAge <= v, RiskWait)
	default:
		record("quote_age", age, l, age <= v, RiskWait)
	}

	v, l = limit(LimitOrderAmountKRW)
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

	capital, capLimit := limit(LimitCapitalKRW)
	whole, dayBase, peak := capital, capital, capital
	if b.Equity > 0 {
		whole, dayBase, peak = b.Equity, b.Equity-b.DayPnL, b.Equity+b.Drawdown
	}
	if capLimit == nil || whole <= 0 {
		record("capital", b.Invested+amount, capLimit, false, RiskReject)
		r.Quantity = 0
		return r
	}
	loss := -b.DayPnL / dayBase
	v, l = limit(LimitDailyLoss)
	breached := l == nil || loss >= v
	record("daily_loss", loss, l, l != nil && (!breached || !buy), RiskReject)
	if l != nil && breached && b.Equity <= 0 {
		escalate(TriggerDailyLoss)
	}
	drawdown := b.Drawdown / peak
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
			weightRoom = w*whole - b.Holding
			room = math.Min(room, weightRoom)
		}
		record("position_weight", (b.Holding+amount)/whole, wl, wl != nil && price <= weightRoom, RiskReject)
		if amount > room {
			r.Quantity = math.Floor(room / price)
		}
	}
	if r.Outcome != RiskPass {
		r.Quantity = 0
	}
	return r
}

// RiskVerdict is the risk check of a sleeve's order (docs/trading.md 5), kept with its intent
// (trade_intents.risk): the order against the sleeve's limits and the sleeve's book, and against the
// account's. It passes only when both pass, with the smaller quantity; a rejection outranks a wait.
// Only the account's check moves the halt state (Escalate, Trigger): a sleeve at its own limits has
// its orders refused and leaves the other sleeves trading. Book is the quote book check of an order
// both passed (Engine.book), which may still hold or skip a buy; nil when it was not read.
type RiskVerdict struct {
	Outcome  Outcome     `json:"outcome"`
	Quantity float64     `json:"quantity"`
	Escalate Halt        `json:"escalate,omitempty"`
	Trigger  HaltTrigger `json:"trigger,omitempty"`
	Sleeve   RiskResult  `json:"sleeve"`
	Account  RiskResult  `json:"account"`
	Book     *BookCheck  `json:"book,omitempty"`
	// Premium is the ETF premium read right before a KRX ETF order was sent (premium.go): recorded
	// only, it decides nothing.
	Premium *PremiumRecord `json:"premium,omitempty"`
	// Stop marks the order a broker stop placed (stops.go): the broker sent it when the stop's trigger
	// was touched, so the verdict passed it with no check.
	Stop *StopRecord `json:"stop,omitempty"`
	// Hand marks a sale the owner made in the broker's app (hands.go): the bot placed no order and no
	// check ran.
	Hand *HandRecord `json:"hand,omitempty"`
}

// waitsOnQuote reports whether the age of the quote is all that keeps v's order.
func (v RiskVerdict) waitsOnQuote() bool {
	if v.Outcome != RiskWait {
		return false
	}
	for _, r := range []RiskResult{v.Sleeve, v.Account} {
		for _, c := range r.Checks {
			if !c.OK && c.Check != "quote_age" {
				return false
			}
		}
	}
	return true
}

// CheckSleeveOrder checks o with CheckOrder twice, for the sleeve and for the account, and combines
// the two results.
func CheckSleeveOrder(o Order, sleeve Book, sleeveLim Limits, account Book, accountLim Limits) RiskVerdict {
	s, a := CheckOrder(o, sleeve, sleeveLim), CheckOrder(o, account, accountLim)
	v := RiskVerdict{Outcome: RiskPass, Quantity: math.Min(s.Quantity, a.Quantity), Escalate: a.Escalate, Trigger: a.Trigger,
		Sleeve: s, Account: a}
	switch {
	case s.Outcome == RiskReject || a.Outcome == RiskReject:
		v.Outcome, v.Quantity = RiskReject, 0
	case s.Outcome == RiskWait || a.Outcome == RiskWait:
		v.Outcome, v.Quantity = RiskWait, 0
	}
	return v
}
