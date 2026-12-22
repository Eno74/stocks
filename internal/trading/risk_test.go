package trading

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"stocks/internal/shared"
)

// riskLimits are made-up limits under which riskOrder passes.
func riskLimits() Limits {
	return Limits{
		LimitCapitalKRW: 10_000_000, LimitOrderAmountKRW: 1_000_000,
		LimitPositionWeight: 0.2, LimitPriceBand: 0.02, LimitDailyLoss: 0.02, LimitDrawdown: 0.08,
		LimitDailyOrders: 20, LimitCooldownMin: 30, LimitQuoteAgeSec: 10, LimitMarketOrders: 0,
		LimitWindowOpenMin: 5, LimitWindowCloseMin: 5,
	}
}

var riskNow = time.Date(2026, 12, 21, 10, 0, 0, 0, shared.Seoul) // a Monday KRX session

func riskOrder() Order {
	return Order{Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 10, LimitPrice: 10_000}
}

func riskBook() Book {
	return Book{
		Now: riskNow, Halt: HaltActive, LastPrice: 10_000, QuoteAt: riskNow.Add(-2 * time.Second), FX: 1,
		Universe: map[string]bool{"A000001": true}, Invested: 1_000_000,
	}
}

// usOrder makes the order a dollar one at 1,400 won per dollar: two shares of 100 dollars are 280,000 won.
func usOrder(o *Order, b *Book, at time.Time) {
	o.Symbol, o.Market, o.Currency, o.Quantity, o.LimitPrice = "ZZZZ", "US", "USD", 2, 100
	b.Universe = map[string]bool{"ZZZZ": true}
	b.Now, b.LastPrice, b.QuoteAt, b.FX = at, 100, at.Add(-time.Second), 1_400
}

func TestCheckOrder(t *testing.T) {
	seoul := func(s string) time.Time {
		at, err := time.ParseInLocation("2006-01-02 15:04", s, shared.Seoul)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	newYork := func(s string) time.Time {
		at, err := time.ParseInLocation("2006-01-02 15:04", s, shared.NewYork)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, tc := range []struct {
		name     string
		edit     func(*Order, *Book, Limits)
		outcome  Outcome
		quantity float64
		escalate Halt
		failed   []string
	}{
		{name: "pass", outcome: RiskPass, quantity: 10},
		{name: "no limits set blocks everything", edit: func(_ *Order, _ *Book, lim Limits) { clear(lim) },
			outcome: RiskReject, failed: []string{"session", "price_band", "quote_age", "order_amount", "daily_orders", "cooldown", "capital"}},
		{name: "halted", edit: func(_ *Order, b *Book, _ Limits) { b.Halt = HaltHalted }, outcome: RiskReject, failed: []string{"halt"}},
		{name: "halted sell", edit: func(o *Order, b *Book, _ Limits) { b.Halt, o.Side = HaltHalted, SideSell }, outcome: RiskReject, failed: []string{"halt"}},
		{name: "reducing buy", edit: func(_ *Order, b *Book, _ Limits) { b.Halt = HaltReducing }, outcome: RiskReject, failed: []string{"halt"}},
		{name: "reducing sell", edit: func(o *Order, b *Book, _ Limits) { b.Halt, o.Side = HaltReducing, SideSell }, outcome: RiskPass, quantity: 10},
		{name: "unknown halt state", edit: func(_ *Order, b *Book, _ Limits) { b.Halt = "" }, outcome: RiskReject, failed: []string{"halt"}},
		{name: "outside the universe", edit: func(o *Order, _ *Book, _ Limits) { o.Symbol = "A000002" }, outcome: RiskReject, failed: []string{"universe"}},
		{name: "suspended", edit: func(o *Order, b *Book, _ Limits) { b.Suspended, o.Side = true, SideSell }, outcome: RiskReject, failed: []string{"suspended"}},
		{name: "buy warning", edit: func(_ *Order, b *Book, _ Limits) { b.BuyWarning = true }, outcome: RiskReject, failed: []string{"buy_warning"}},
		{name: "buy warning sell", edit: func(o *Order, b *Book, _ Limits) { b.BuyWarning, o.Side = true, SideSell }, outcome: RiskPass, quantity: 10},
		{name: "before the window", edit: func(_ *Order, b *Book, _ Limits) { b.Now = seoul("2026-12-21 09:04"); b.QuoteAt = b.Now }, outcome: RiskReject, failed: []string{"session"}},
		{name: "window opens", edit: func(_ *Order, b *Book, _ Limits) { b.Now = seoul("2026-12-21 09:05"); b.QuoteAt = b.Now }, outcome: RiskPass, quantity: 10},
		{name: "closing auction margin", edit: func(_ *Order, b *Book, _ Limits) { b.Now = seoul("2026-12-21 15:15"); b.QuoteAt = b.Now }, outcome: RiskReject, failed: []string{"session"}},
		{name: "unset window margin", edit: func(_ *Order, _ *Book, lim Limits) { delete(lim, LimitWindowCloseMin) }, outcome: RiskReject, failed: []string{"session"}},
		{name: "holiday", edit: func(_ *Order, b *Book, _ Limits) { b.Now = seoul("2026-12-25 10:00"); b.QuoteAt = b.Now }, outcome: RiskReject, failed: []string{"session"}},
		{name: "year without a holiday list", edit: func(_ *Order, b *Book, _ Limits) { b.Now = seoul("2028-03-02 10:00"); b.QuoteAt = b.Now }, outcome: RiskReject, failed: []string{"session"}},
		{name: "market order forbidden", edit: func(o *Order, _ *Book, _ Limits) { o.OrderType, o.LimitPrice = OrderMarket, 0 }, outcome: RiskReject, failed: []string{"market_orders"}},
		{name: "market order allowed", edit: func(o *Order, _ *Book, lim Limits) {
			o.OrderType, o.LimitPrice, lim[LimitMarketOrders] = OrderMarket, 0, 1
		}, outcome: RiskPass, quantity: 10},
		{name: "price inside the band", edit: func(o *Order, _ *Book, _ Limits) { o.LimitPrice = 9_900 }, outcome: RiskPass, quantity: 10},
		{name: "price off the band", edit: func(o *Order, _ *Book, _ Limits) { o.LimitPrice = 10_250 }, outcome: RiskReject, failed: []string{"price_band"}},
		{name: "stale quote", edit: func(_ *Order, b *Book, _ Limits) { b.QuoteAt = riskNow.Add(-11 * time.Second) }, outcome: RiskWait, failed: []string{"quote_age"}},
		{name: "stale quote a book stands in for", edit: func(_ *Order, b *Book, _ Limits) {
			age := 1.0
			b.QuoteAt, b.BookAge = riskNow.Add(-5*time.Minute), &age
		}, outcome: RiskPass, quantity: 10},
		{name: "stale quote under a halt", edit: func(_ *Order, b *Book, _ Limits) {
			b.QuoteAt, b.Halt = riskNow.Add(-11*time.Second), HaltReducing
		}, outcome: RiskReject, failed: []string{"halt", "quote_age"}},
		{name: "quote from the future", edit: func(_ *Order, b *Book, _ Limits) { b.QuoteAt = riskNow.Add(time.Minute) }, outcome: RiskWait, failed: []string{"quote_age"}},
		{name: "quote from the future with a book", edit: func(_ *Order, b *Book, _ Limits) {
			age := 1.0
			b.QuoteAt, b.BookAge = riskNow.Add(time.Minute), &age
		}, outcome: RiskWait, failed: []string{"quote_age"}},
		{name: "order amount at the cap", edit: func(o *Order, _ *Book, _ Limits) { o.Quantity = 100 }, outcome: RiskPass, quantity: 100},
		{name: "order amount over the cap", edit: func(o *Order, _ *Book, _ Limits) { o.Quantity, o.Side = 101, SideSell }, outcome: RiskReject, failed: []string{"order_amount"}},
		{name: "daily order count", edit: func(_ *Order, b *Book, _ Limits) { b.OrdersToday = 20 }, outcome: RiskReject, escalate: HaltReducing, failed: []string{"daily_orders"}},
		{name: "cooldown", edit: func(_ *Order, b *Book, _ Limits) { b.LastOrderAt = riskNow.Add(-10 * time.Minute) }, outcome: RiskWait, failed: []string{"cooldown"}},
		{name: "cooldown over", edit: func(_ *Order, b *Book, _ Limits) { b.LastOrderAt = riskNow.Add(-30 * time.Minute) }, outcome: RiskPass, quantity: 10},
		{name: "reject outranks wait", edit: func(o *Order, b *Book, _ Limits) {
			b.LastOrderAt, o.Symbol = riskNow.Add(-10*time.Minute), "A000002"
		}, outcome: RiskReject, failed: []string{"universe", "cooldown"}},
		{name: "daily loss stops buys", edit: func(_ *Order, b *Book, _ Limits) { b.DayPnL = -200_000 }, outcome: RiskReject, escalate: HaltReducing, failed: []string{"daily_loss"}},
		{name: "daily loss lets sells", edit: func(o *Order, b *Book, _ Limits) { b.DayPnL, o.Side = -200_000, SideSell }, outcome: RiskPass, quantity: 10, escalate: HaltReducing},
		{name: "drawdown halts", edit: func(o *Order, b *Book, _ Limits) { b.Drawdown, b.DayPnL, o.Side = 800_000, -300_000, SideSell },
			outcome: RiskReject, escalate: HaltHalted, failed: []string{"drawdown"}},
		{name: "capital trims", edit: func(_ *Order, b *Book, _ Limits) { b.Invested = 9_950_000 }, outcome: RiskPass, quantity: 5},
		{name: "capital full", edit: func(_ *Order, b *Book, _ Limits) { b.Invested = 9_995_000 }, outcome: RiskReject, failed: []string{"capital"}},
		{name: "weight trims", edit: func(_ *Order, b *Book, _ Limits) { b.Holding = 1_970_000 }, outcome: RiskPass, quantity: 3},
		{name: "weight full", edit: func(_ *Order, b *Book, _ Limits) { b.Holding = 1_995_000 }, outcome: RiskReject, failed: []string{"position_weight"}},
		{name: "sells ignore capital and weight", edit: func(o *Order, b *Book, _ Limits) { b.Invested, b.Holding, o.Side = 20_000_000, 5_000_000, SideSell }, outcome: RiskPass, quantity: 10},
		{name: "unset weight", edit: func(_ *Order, _ *Book, lim Limits) { delete(lim, LimitPositionWeight) }, outcome: RiskReject, failed: []string{"position_weight"}},
		{name: "unset capital", edit: func(o *Order, _ *Book, lim Limits) { delete(lim, LimitCapitalKRW); o.Side = SideSell }, outcome: RiskReject, failed: []string{"capital"}},
		{name: "fractional quantity", edit: func(o *Order, _ *Book, _ Limits) { o.Quantity = 1.5 }, outcome: RiskReject, failed: []string{"order"}},
		{name: "currency of another market", edit: func(o *Order, _ *Book, _ Limits) { o.Currency = "USD" }, outcome: RiskReject, failed: []string{"order"}},
		{name: "market order with a price", edit: func(o *Order, _ *Book, _ Limits) { o.OrderType = OrderMarket }, outcome: RiskReject, failed: []string{"order"}},
		{name: "no quote", edit: func(_ *Order, b *Book, _ Limits) { b.LastPrice = 0 }, outcome: RiskReject, failed: []string{"order"}},
		{name: "US session", edit: func(o *Order, b *Book, _ Limits) { usOrder(o, b, newYork("2026-11-27 12:54")) }, outcome: RiskPass, quantity: 2},
		{name: "US early close", edit: func(o *Order, b *Book, _ Limits) { usOrder(o, b, newYork("2026-11-27 12:55")) }, outcome: RiskReject, failed: []string{"session"}},
		{name: "US orders count in won", edit: func(o *Order, b *Book, _ Limits) {
			usOrder(o, b, newYork("2026-12-21 11:00"))
			o.Quantity = 8 // 1,120,000 won
		}, outcome: RiskReject, failed: []string{"order_amount"}},
		{name: "US capital trims in won", edit: func(o *Order, b *Book, _ Limits) {
			usOrder(o, b, newYork("2026-12-21 11:00"))
			o.Quantity, b.Invested = 7, 9_700_000 // 300,000 won of room: two shares
		}, outcome: RiskPass, quantity: 2},
		{name: "dollar order without a rate", edit: func(o *Order, b *Book, _ Limits) {
			usOrder(o, b, newYork("2026-12-21 11:00"))
			b.FX = 0
		}, outcome: RiskReject, failed: []string{"order"}},
		{name: "won order at a dollar rate", edit: func(_ *Order, b *Book, _ Limits) { b.FX = 1_400 }, outcome: RiskReject, failed: []string{"order"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, b, lim := riskOrder(), riskBook(), riskLimits()
			if tc.edit != nil {
				tc.edit(&o, &b, lim)
			}
			r := CheckOrder(o, b, lim)
			var failed []string
			for _, c := range r.Checks {
				if !c.OK {
					failed = append(failed, c.Check)
				}
			}
			if r.Outcome != tc.outcome || r.Quantity != tc.quantity || r.Escalate != tc.escalate || !reflect.DeepEqual(failed, tc.failed) {
				t.Fatalf("got %s qty %v escalate %q failed %v, want %s qty %v escalate %q failed %v",
					r.Outcome, r.Quantity, r.Escalate, failed, tc.outcome, tc.quantity, tc.escalate, tc.failed)
			}
		})
	}
}

// The result is what an intent keeps: a rejected one is recorded and never in flight, and an unset limit
// reads as null.
func TestRiskResultInLedger(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	lim := riskLimits()
	delete(lim, LimitDailyLoss)
	r := CheckOrder(riskOrder(), riskBook(), lim)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	in := intent("c-risk", "A000001")
	in.RiskPassed, in.Risk = r.Outcome == RiskPass, raw
	id := mustRecord(t, l, in)
	got, err := l.Intent(ctx, id)
	if err != nil || got.State != StateRejected {
		t.Fatalf("intent = %+v, %v", got, err)
	}
	var back RiskResult
	if err := json.Unmarshal(got.Risk, &back); err != nil {
		t.Fatal(err)
	}
	for _, c := range back.Checks {
		if c.Check == "daily_loss" && (c.Limit != nil || c.OK) {
			t.Fatalf("unset daily loss check = %+v", c)
		}
	}
	if back.Outcome != RiskReject {
		t.Fatalf("outcome = %s", back.Outcome)
	}
}

// A sleeve's order passes only when its sleeve and the account both let it, with the smaller
// quantity; only the account moves the halt state.
func TestCheckSleeveOrder(t *testing.T) {
	sleeveLim := SleeveLimits(riskLimits(), "swing", 0.15, 0, nil) // 1,500,000 won of capital
	sleeve, account := riskBook(), riskBook()
	sleeve.Invested = 1_450_000 // room for five shares
	v := CheckSleeveOrder(riskOrder(), sleeve, sleeveLim, account, riskLimits())
	if v.Outcome != RiskPass || v.Quantity != 5 || v.Sleeve.Quantity != 5 || v.Account.Quantity != 10 || v.Escalate != "" {
		t.Fatalf("trimmed by the sleeve: %+v", v)
	}

	// The sleeve's own daily loss refuses its buy and leaves the halt state alone.
	sleeve.Invested, sleeve.DayPnL = 0, -40_000 // 2.7% of the sleeve, 0.4% of the account
	v = CheckSleeveOrder(riskOrder(), sleeve, sleeveLim, account, riskLimits())
	if v.Outcome != RiskReject || v.Quantity != 0 || v.Sleeve.Escalate != HaltReducing || v.Escalate != "" {
		t.Fatalf("sleeve at its daily loss: %+v", v)
	}

	// The account's daily loss calls for REDUCING whatever the sleeve.
	sleeve.DayPnL, account.DayPnL = 0, -250_000
	v = CheckSleeveOrder(riskOrder(), sleeve, sleeveLim, account, riskLimits())
	if v.Outcome != RiskReject || v.Escalate != HaltReducing || v.Trigger != TriggerDailyLoss {
		t.Fatalf("account at its daily loss: %+v", v)
	}

	// A wait of either waits; a rejection of either outranks it.
	account.DayPnL, sleeve.LastOrderAt = 0, riskNow.Add(-time.Minute)
	if v = CheckSleeveOrder(riskOrder(), sleeve, sleeveLim, account, riskLimits()); v.Outcome != RiskWait || v.Quantity != 0 {
		t.Fatalf("sleeve cooling down: %+v", v)
	}
	account.Halt = HaltHalted
	if v = CheckSleeveOrder(riskOrder(), sleeve, sleeveLim, account, riskLimits()); v.Outcome != RiskReject {
		t.Fatalf("halted account: %+v", v)
	}
}
