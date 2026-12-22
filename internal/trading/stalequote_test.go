package trading

import (
	"context"
	"testing"
	"time"
)

// staleQuoteRig runs two sleeves: core wants A000001, a KRX ETF, and other wants A000002, with order
// books of their own.
func staleQuoteRig(t *testing.T) (*rig, books, *flagSource, *Alerts) {
	t.Helper()
	r, _, warnings, alerts := guardRig(t,
		Sleeve{ID: "core", Weight: 0.4, Strategy: hold("A000001", 20)},
		Sleeve{ID: "other", Weight: 0.4, Strategy: hold("A000002", 20)})
	ob := books{}
	r.cfg.Orderbook = ob.read
	r.restart()
	return r, ob, warnings, alerts
}

// trade sets the ETF's latest trade ago before the clock, and a fresh one of the other symbol.
func (r *rig) trade(clock string, ago time.Duration) {
	r.at("2026-12-21 " + clock)
	r.quote("A000001", 10_000, ago)
	q := r.board.quotes["A000001"]
	q.ETF = true
	r.board.quotes["A000001"] = q
	r.quote("A000002", 5_000, time.Second)
}

func (r *rig) bookOf(ago time.Duration, bid, ask float64) Orderbook {
	return Orderbook{At: r.clock.Add(-ago), Bid: bid, Ask: ask, BidVolume: 5_000, AskVolume: 5_000}
}

func (r *rig) wantOrders(when string, symbols ...string) {
	r.t.Helper()
	got := r.intents()
	ok := len(got) == len(symbols)
	for i := 0; ok && i < len(got); i++ {
		ok = got[i].Symbol == symbols[i] && got[i].RiskPassed
	}
	if !ok {
		r.t.Fatalf("%s: intents = %+v, want sent orders of %v", when, got, symbols)
	}
	r.wantActive()
}

// An ETF whose latest trade is old holds back its own order alone, tried again each minute: the other
// sleeve's order goes out and the account stays active. It goes out once it trades, or once its quote
// book stands in for a trade.
func TestStaleQuoteHoldsItsOrderAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *rig, ob books) // the ETF's book, or its quote, beside a trade 40 seconds old
		sent bool
	}{
		{"no book", func(*rig, books) {}, false},
		{"an old book", func(r *rig, ob books) { ob["A000001"] = r.bookOf(11*time.Second, 9_995, 10_000) }, false},
		{"a book without a time", func(r *rig, ob books) {
			b := r.bookOf(0, 9_995, 10_000)
			b.At = time.Time{}
			ob["A000001"] = b
		}, false},
		{"a crossed book", func(r *rig, ob books) { ob["A000001"] = r.bookOf(time.Second, 10_000, 10_000) }, false},
		{"a book that left the trade's price", func(r *rig, ob books) { ob["A000001"] = r.bookOf(time.Second, 9_900, 9_905) }, false},
		{"a wide book", func(r *rig, ob books) { ob["A000001"] = r.bookOf(time.Second, 9_900, 10_000) }, false},
		{"a thin book", func(r *rig, ob books) {
			b := r.bookOf(time.Second, 9_995, 10_000)
			b.AskVolume = 10
			ob["A000001"] = b
		}, false},
		{"a stock's fresh book", func(r *rig, ob books) {
			ob["A000001"] = r.bookOf(time.Second, 9_990, 10_000)
			r.quote("A000001", 10_000, 40*time.Second)
		}, false},
		{"a fresh book", func(r *rig, ob books) { ob["A000001"] = r.bookOf(time.Second, 9_995, 10_000) }, true},
		{"a book taken after the check began", func(r *rig, ob books) { ob["A000001"] = r.bookOf(-9*time.Second, 9_995, 10_000) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ob, _, _ := staleQuoteRig(t)
			r.trade("10:00:00", time.Second)
			r.tick()
			r.resume()
			r.trade("10:01:00", 40*time.Second)
			tc.edit(r, ob)
			r.tick()
			if tc.sent {
				r.wantOrders("the first check", "A000001", "A000002")
				return
			}
			r.wantOrders("the first check", "A000002")
			// The next minute decides it anew, on a trade this time.
			r.trade("10:02:00", time.Second)
			ob["A000001"] = r.bookOf(time.Second, 9_995, 10_000)
			r.tick()
			r.wantOrders("the next check", "A000002", "A000001")
		})
	}
}

// An ETF without a trade for minutes is no stalled one while its quote book stands in, but a trading
// halt the broker flags, or a book that stopped, still blocks it. Quotes that all stopped still halt.
func TestSeldomTradedETFIsNotStalled(t *testing.T) {
	r, ob, warnings, _ := staleQuoteRig(t)
	r.trade("10:00:00", time.Second)
	r.tick()
	r.resume()
	r.trade("10:01:00", 4*time.Minute)
	r.tick()
	if !r.e.stops("A000001", "KR", SideBuy) {
		t.Fatal("a stalled ETF without a book is not blocked")
	}
	r.trade("10:02:00", 5*time.Minute)
	ob["A000001"] = r.bookOf(time.Second, 9_995, 10_000)
	warnings.flags = map[string][]string{"A000001": {FlagVI}}
	r.tick()
	if !r.e.stops("A000001", "KR", SideSell) {
		t.Fatal("a volatility interruption does not block")
	}
	r.wantOrders("while blocked", "A000002")
	warnings.flags = nil
	r.trade("10:03:00", 6*time.Minute)
	ob["A000001"] = r.bookOf(time.Second, 9_995, 10_000)
	r.tick()
	r.wantOrders("once only seldom traded", "A000002", "A000001")

	r.at("2026-12-21 10:20:00")
	ob["A000001"] = r.bookOf(time.Second, 9_995, 10_000)
	r.tick()
	r.wantHalt(TriggerQuoteStall)
}

// A stale_quotes halt an earlier version saved lifts at the first check, audited and alerted, and that
// check trades again; the owner's halt, another cause, and either on top of it stay.
func TestStaleQuotesHaltLifts(t *testing.T) {
	ctx := context.Background()
	stale := HaltRequest{Actor: autoActor, To: HaltReducing, Reason: string(TriggerStaleQuotes)}
	owner := HaltRequest{Actor: webActor, To: HaltReducing, Reason: "made-up reason"}
	for _, tc := range []struct {
		name   string
		halts  []HaltRequest
		lifted bool
	}{
		{"stale quotes alone", []HaltRequest{stale}, true},
		{"the owner's", []HaltRequest{owner}, false},
		{"the owner's words for it", []HaltRequest{{Actor: webActor, To: HaltReducing, Reason: string(TriggerStaleQuotes)}}, false},
		{"the owner's on it", []HaltRequest{stale, owner}, false},
		{"the owner's stop on it", []HaltRequest{stale, {Actor: discordActor, To: HaltHalted, Reason: "made-up reason"}}, false},
		{"the daily loss", []HaltRequest{{Actor: autoActor, To: HaltReducing, Reason: string(TriggerDailyLoss)}}, false},
		{"the daily loss on it", []HaltRequest{stale, {Actor: autoActor, To: HaltReducing, Reason: string(TriggerDailyLoss)}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _, _, alerts := staleQuoteRig(t)
			r.trade("10:00:00", time.Second)
			r.tick()
			r.resume()
			for _, h := range tc.halts {
				if _, changed, err := r.ledger.ApplyHalt(ctx, h, r.clock); err != nil || !changed {
					t.Fatalf("halt: %v, %v", changed, err)
				}
			}
			before := r.state()
			// As a deployment does: a new engine on the saved state.
			r.restart()
			drain(alerts)
			r.trade("10:01:00", time.Second)
			r.tick()
			st, sent := r.state(), len(r.intents())
			if !tc.lifted {
				if st != before || sent != 0 {
					t.Fatalf("state = %+v with %d orders, want %+v and none", st, sent, before)
				}
				return
			}
			if st.Halt != HaltActive || st.Reason != "stale_quotes_cleared" || st.ChangedBy != ActorAuto || sent != 2 {
				t.Fatalf("state = %+v with %d orders", st, sent)
			}
			audit, err := r.ledger.Audit(ctx, 1)
			if err != nil || len(audit) != 1 || audit[0].Actor.Kind != ActorAuto || audit[0].Action != AuditResume {
				t.Fatalf("audit = %+v, %v", audit, err)
			}
			if got := drain(alerts); len(got) == 0 || got[0] != "자동 해제: 정상(ACTIVE): 주체: 자동 · 이유: 시세 오래됨이 풀려 정지 전 상태로 돌아갑니다." {
				t.Fatalf("alerts = %q", got)
			}
		})
	}
}
