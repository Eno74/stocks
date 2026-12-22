package trading

import (
	"context"
	"math"
	"time"
)

// The quote book check before an order (docs/trading.md 7 '주문 전 호가 확인'). Right before an order
// that passed the risk check is sent, the engine reads the best bid and ask of its symbol and the
// volume quoted at each, and keeps them with the intent. A buy waits while the spread is wide or the
// best ask too thin for it, and is skipped for the day when it stays so until the last check of its
// order window. Sells are never held, and a book that cannot be read or trusted holds nothing.

// Orderbook is the top of a symbol's order book: the best bid and ask in the symbol's currency, the
// shares quoted at each, and when the broker took it (zero when it did not say).
type Orderbook struct {
	At        time.Time `json:"at,omitzero"`
	Bid       float64   `json:"bid"`
	Ask       float64   `json:"ask"`
	BidVolume float64   `json:"bidVolume"`
	AskVolume float64   `json:"askVolume"`
}

// OrderbookFunc reads the top of the order book of one symbol.
type OrderbookFunc func(ctx context.Context, symbol string) (Orderbook, error)

// bookMaxAge is how far the book's time may be from the check's: an older book is recorded as stale
// and holds nothing.
const bookMaxAge = time.Minute

// sound reports whether b can be traded on: a time, both sides with a volume, and a bid below the ask
// (a single-price auction's expected book crosses).
func (b Orderbook) sound() bool {
	return !b.At.IsZero() && b.Bid > 0 && b.Ask > b.Bid && b.BidVolume > 0 && b.AskVolume > 0 && !math.IsInf(b.Ask, 0)
}

// standsIn reports whether b, read in the check of now, stands in for a recent trade of q, and b's age
// then in seconds (docs/trading.md 5 '거래가 뜸한 ETF'): q is a KRX ETF or ETN, whose liquidity providers
// quote it while nobody trades; b is sound and at most maxAge seconds old; and q's price lies within
// g.SpreadBp of its bid and ask, so that an order at that price is not off the market. A book taken
// after the check began has the age 0.
func (b Orderbook) standsIn(q Quote, now time.Time, maxAge float64, g Guard) (float64, bool) {
	age := now.Sub(b.At).Seconds()
	if q.Market != "KR" || !q.ETF || q.Suspended || !b.sound() || age > maxAge || age < -bookMaxAge.Seconds() {
		return 0, false
	}
	off := g.SpreadBp / 1e4
	return math.Max(0, age), q.Price >= b.Bid*(1-off) && q.Price <= b.Ask*(1+off)
}

// The states of a book check: only BookOK can hold a buy.
const (
	BookOK      = "ok"
	BookNone    = "none"    // the read failed
	BookInvalid = "invalid" // no time, a side without a level, a volume at or below zero, or a bid at or above the ask
	BookStale   = "stale"   // taken more than bookMaxAge from the check
)

// BookCheck is the quote book an order was decided on, kept in its intent's risk verdict ("book").
// Prices are in the order's currency. SpreadBp is ask − bid in basis points of the mid, Tick the
// exchange's tick size at the bid and Ticks the spread in ticks; DepthRatio is the order's shares over
// the volume of the best level it trades against (the ask for a buy, the bid for a sell). Held is the
// wait of a buy that was held before.
type BookCheck struct {
	State      string      `json:"state"`
	At         *time.Time  `json:"at,omitempty"`
	Bid        float64     `json:"bid,omitempty"`
	Ask        float64     `json:"ask,omitempty"`
	BidVolume  float64     `json:"bidVolume,omitempty"`
	AskVolume  float64     `json:"askVolume,omitempty"`
	SpreadBp   float64     `json:"spreadBp,omitempty"`
	Tick       float64     `json:"tick,omitempty"`
	Ticks      float64     `json:"ticks,omitempty"`
	DepthRatio float64     `json:"depthRatio,omitempty"`
	Outcome    Outcome     `json:"outcome"`
	Checks     []RiskCheck `json:"checks,omitempty"`
	Held       *BookHold   `json:"held,omitempty"`
}

// BookHold is the wait of a buy the book check held: since when, for how many checks, and the book and
// last trade at the first hold, against which the price it was sent at measures the wait.
type BookHold struct {
	Since     time.Time `json:"since"`
	Checks    int       `json:"checks"`
	Bid       float64   `json:"bid"`
	Ask       float64   `json:"ask"`
	SpreadBp  float64   `json:"spreadBp"`
	LastPrice float64   `json:"lastPrice"`
}

// CheckBook measures o, as it is to be sent, against top, the top of its symbol's book (nil when it
// could not be read), at now. A buy on a book in BookOK fails spread_bp when the spread is wider than
// g.SpreadBp basis points of the mid and more than one tick (etf: KRX's ETF and ETN ticks), and
// depth_ratio when it asks more shares than g.DepthRatio of the best ask's volume. A failed check
// holds the buy (RiskWait), or skips it (RiskReject) when final, the last check within its order
// window. A sell and any other book are measured and pass.
func CheckBook(o Order, top *Orderbook, etf bool, now time.Time, g Guard, final bool) BookCheck {
	b := BookCheck{State: BookNone, Outcome: RiskPass}
	if top == nil {
		return b
	}
	b.Bid, b.Ask, b.BidVolume, b.AskVolume = top.Bid, top.Ask, top.BidVolume, top.AskVolume
	if !top.At.IsZero() {
		at := top.At
		b.At = &at
	}
	switch {
	case !top.sound():
		b.State = BookInvalid
		return b
	case now.Sub(top.At).Abs() > bookMaxAge:
		b.State = BookStale
		return b
	}
	b.State = BookOK
	spread := top.Ask - top.Bid
	b.SpreadBp = round(spread/((top.Ask+top.Bid)/2)*1e4, 2)
	if b.Tick = tickSize(o.Market, top.Bid, etf); b.Tick > 0 {
		b.Ticks = round(spread/b.Tick, 4)
	}
	against := top.AskVolume
	if o.Side == SideSell {
		against = top.BidVolume
	}
	b.DepthRatio = round(o.Quantity/against, 4)
	if o.Side != SideBuy {
		return b
	}
	spreadLimit, depthLimit := g.SpreadBp, g.DepthRatio
	wide := b.SpreadBp > spreadLimit && (b.Tick == 0 || b.Ticks > 1)
	thin := b.DepthRatio > depthLimit
	b.Checks = []RiskCheck{
		{Check: "spread_bp", Value: b.SpreadBp, Limit: &spreadLimit, OK: !wide},
		{Check: "depth_ratio", Value: b.DepthRatio, Limit: &depthLimit, OK: !thin},
	}
	switch {
	case !wide && !thin:
	case final:
		b.Outcome = RiskReject
	default:
		b.Outcome = RiskWait
	}
	return b
}

// krxStockTicks are KRX's tick sizes of stocks (KOSPI and KOSDAQ alike since 2023): tick below the
// price below. 500,000 won and over is 1,000 won.
var krxStockTicks = []struct{ below, tick float64 }{
	{2_000, 1}, {5_000, 5}, {20_000, 10}, {50_000, 50}, {200_000, 100}, {500_000, 500},
}

// tickSize is the tick of a price in market: KRX's tick of a stock, or of an ETF or ETN (etf: 1 won
// below 2,000 won, else 5), and the US exchanges' cent (a hundredth of a cent below a dollar). 0 for an
// unknown market.
func tickSize(market string, price float64, etf bool) float64 {
	switch market {
	case "KR":
		if etf {
			if price < 2_000 {
				return 1
			}
			return 5
		}
		for _, t := range krxStockTicks {
			if price < t.below {
				return t.tick
			}
		}
		return 1_000
	case "US":
		if price < 1 {
			return 0.0001
		}
		return 0.01
	}
	return 0
}

// round is v rounded to places decimals.
func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}
