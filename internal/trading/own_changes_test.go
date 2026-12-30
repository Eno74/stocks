package trading

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

// newStopHandRig is a live rig that holds 20 shares of A000001 bought at 10,000 won with a broker stop under
// them, for the owner's requests.
func newStopHandRig(t *testing.T) (*releaseRig, *stopRig, tosstest.Stop) {
	t.Helper()
	s := newStopRig(t, true)
	stop := s.held()
	return &releaseRig{liveRig: s.liveRig, want: s.want, symbol: "A000001", price: 9_600, alerts: NewAlerts(nil, "")}, s, stop
}

// after moves the clock of the rig and of the made-up Toss by d, without a check.
func (r *releaseRig) after(d time.Duration) {
	r.clock = r.clock.Add(d)
	r.fake.At(r.clock)
}

// What a broker stop sold is no sale of the owner's, whether the engine has read the stop yet or not: it is
// booked once, by the engine.
func TestHandSaleIsNotTheStopsSale(t *testing.T) {
	for _, down := range []bool{false, true} {
		r, s, stop := newStopHandRig(t)
		r.after(20 * time.Second)
		id := r.fake.Trigger(stop.ID)
		r.fake.Fill(id, 20, 9_490)
		if down {
			// The stops do not read for a while: nothing is told from their sales.
			r.fail(http.MethodGet, stopsPath)
			r.clock = r.clock.Add(time.Minute)
			r.quote(r.symbol, r.price, time.Second)
			if err := r.e.step(r.ctx); err == nil {
				t.Fatal("a check without the stops passed")
			}
			r.handRefused(r.handBody(id, []HandPart{{"core", 20}}, 0), http.StatusBadGateway, "아무것도 바꾸지 않았습니다")
			r.fake.Answer(nil)
		}
		if l := r.hands().Symbols; len(l) != 1 || !strings.Contains(l[0].Blocked, "증권사 손절") || len(l[0].Orders) != 0 {
			t.Fatalf("before the engine read the stop: %+v", l)
		}
		r.handRefused(r.handBody(id, []HandPart{{"core", 20}}, 0), http.StatusConflict, "증권사 손절")
		r.next(time.Minute)
		if in := r.last(); len(r.intents()) != 2 || in.BrokerOrderID != id || in.State != StateFilled || r.held() != 0 || len(r.hands().Symbols) != 0 {
			t.Fatalf("after the check: %+v, held %v, short %+v", r.intents(), r.held(), r.hands())
		}
		r.handRefused(r.handBody(id, []HandPart{{"core", 20}}, 0), http.StatusConflict, "두 번 적을 수 없습니다")
		if s.rows()[0].IntentID != r.last().ID || r.state().Halt != HaltActive {
			t.Fatalf("the stop = %+v, state %+v", s.rows()[0], r.state())
		}
	}
}

// A stop's order an intent has already gets that intent, and no second one.
func TestAStopsOrderIsBookedOnce(t *testing.T) {
	r, s, stop := newStopHandRig(t)
	r.after(20 * time.Second)
	id := r.fake.Trigger(stop.ID)
	r.fake.Fill(id, 20, 9_490)
	if err := r.ledger.bookHandSale(r.ctx, []Intent{{ClientOrderID: "made-up-hand", Sleeve: "core", Broker: BrokerToss, Mode: ModeLive, Symbol: r.symbol,
		Market: "KR", Currency: "KRW", Side: SideSell, OrderType: OrderMarket, Quantity: 20, ExpectedAmount: 189_800, Risk: json.RawMessage(`{"hand":{}}`),
		BrokerOrderID: id, CreatedAt: r.clock}}, 9_490, 1, AuditEntry{At: r.clock, Actor: webActor, Action: AuditRelease, Detail: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	r.next(time.Minute)
	if row := s.rows()[0]; len(r.intents()) != 2 || row.Stage != StageTriggered || row.IntentID != r.last().ID || r.held() != 0 || r.state().Halt != HaltActive {
		t.Fatalf("%d intents, the stop %+v, held %v, state %+v", len(r.intents()), row, r.held(), r.state())
	}
}

// The owner's sales beside a stop that is gone from the broker: of the bot's shares they are booked first, of
// his own they are none of the ledger's.
func TestAStopThatIsGoneBesideTheOwnersSales(t *testing.T) {
	r, s, stop := newStopHandRig(t)
	r.after(20 * time.Second)
	r.fake.CancelStopInTheApp(stop.ID)
	id := r.ownTrade(SideSell, 7, 9_900)
	r.next(time.Minute)
	if r.state().Halt != HaltHalted || r.resumes() == nil {
		t.Fatalf("with 7 of the shares gone: %+v", r.state())
	}
	r.bookShown(id, 0)
	r.next(time.Minute)
	if err := r.resumes(); err != nil || r.held() != 13 || !strings.HasPrefix(s.stages(), "gone") {
		t.Fatalf("booked: resume %v, held %v, stops %s", err, r.held(), s.stages())
	}

	own, s, stop := newStopHandRig(t)
	own.fake.Hold(own.symbol, 10)
	own.after(20 * time.Second)
	own.fake.CancelStopInTheApp(stop.ID)
	own.ownTrade(SideSell, 7, 9_900)
	own.next(time.Minute)
	if own.state().Halt != HaltActive || own.held() != 20 || s.stages() != "gone,watching" {
		t.Fatalf("after the sale of his own shares: %+v, held %v, stops %s", own.state(), own.held(), s.stages())
	}
}

// A stop that turns out to have fired while the engine takes it down for its own sale is followed by no other
// stop: the shares are gone.
func TestNoStopForSharesAStopJustSold(t *testing.T) {
	r, s, stop := newStopHandRig(t)
	r.after(time.Minute)
	r.fake.Fill(r.fake.Trigger(stop.ID), 20, 9_490)
	r.fake.SetStopStatus(stop.ID, "ORDERED") // Toss still cancels it
	if clear, err := r.e.clearStop(r.ctx, r.clock, "core", r.symbol, 0); clear || err != nil || r.held() != 0 {
		t.Fatalf("taking down a stop that fired: %v, %v, held %v", clear, err, r.held())
	}
	if err := r.e.keepStops(r.ctx, r.clock, market{quotes: map[string]Quote{r.symbol: {Market: "KR", Currency: "KRW", Price: r.price, At: r.clock}}, at: r.clock}, r.cfg.Caps); err != nil {
		t.Fatal(err)
	}
	if n := len(r.fake.Standing()); n != 0 || s.stages() != "triggered" {
		t.Fatalf("%d stops stand, ledger %s", n, s.stages())
	}
}

// The owner sold a part of what a sleeve holds, and the bot or its stop then sold all the ledger counted for the
// sleeve: the rest were another sleeve's shares.
func TestABotsSaleOfMoreThanItsSleeveHolds(t *testing.T) {
	buy := func(q float64) fill {
		return fill{sleeve: "a", symbol: "X", currency: "KRW", side: SideBuy, quantity: q, price: 100, fx: 1, at: time.UnixMilli(1)}
	}
	other, hand, stop := buy(20), buy(12), buy(30)
	other.sleeve = "b"
	hand.side, hand.hand, hand.price = SideSell, true, 110
	stop.side, stop.price, stop.intentID = SideSell, 90, 9
	books := replay([]fill{buy(30), other, hand, stop}, nil, nil)
	a, b := books["a"], books["b"]
	if a.held("X") != 0 || b.held("X") != 8 || len(a.oversold)+len(b.oversold) != 0 || a.filled[9] != 30 {
		t.Fatalf("held %v and %v, oversold %v %v, filled %v", a.held("X"), b.held("X"), a.oversold, b.oversold, a.filled)
	}
	day := tradingDay(stop.at)
	if a.realized[day] != 12*10-18*10 || b.realized[day] != -12*10 {
		t.Fatalf("realized %v and %v", a.realized, b.realized)
	}
	// Also when the sleeve bought between the two.
	if books = replay([]fill{buy(30), other, hand, buy(5), func() fill { f := stop; f.quantity = 35; return f }()}, nil, nil); books["a"].held("X") != 0 ||
		books["b"].held("X") != 8 || len(books["a"].oversold) != 0 {
		t.Fatalf("after a buy: %+v and %+v", books["a"], books["b"])
	}
	// Without such a sale the shares contradict the ledger.
	if books = replay([]fill{buy(20), other, stop}, nil, nil); !books["a"].oversold["X"] || books["b"].held("X") != 20 {
		t.Fatalf("a stop that sold more than there was: %+v", books["a"])
	}
}

// A split is refused when only it makes the bot sell more than its sleeve held, also where the owner had sold
// shares in the app.
func TestASplitIsNotExcusedByAHandSale(t *testing.T) {
	r := newHandRig(t, "A000001")
	r.bookShown(r.ownTrade(SideSell, 10, 10_000), 0)
	r.want.targets[0].Value = 0
	r.next(24 * time.Hour)
	_ = r.resumes()
	for r.last().BrokerOrderID == "" || r.last().Side != SideSell || handSold(r.last()) {
		if r.next(5 * time.Minute); r.clock.In(shared.Seoul).Hour() > 13 {
			t.Fatalf("the bot does not sell: %+v, state %+v", r.last(), r.state())
		}
	}
	r.fake.Fill(r.last().BrokerOrderID, 10, 10_000)
	r.next(time.Minute)
	if r.held() != 0 {
		t.Fatalf("held %v", r.held())
	}
	reverse := BookedSplit{Split: Split{"A000001", "2026-12-22", 1, 2}, Effective: "2026-12-22", Price: 20_000, FX: 1, PricedAt: r.clock}
	if err := r.ledger.bookSplits(r.ctx, []BookedSplit{reverse}, false, r.clock); !errors.Is(err, errOversold) || r.count(`trade_splits`) != 0 {
		t.Fatalf("a split that leaves 5 of the 10 shares sold after it: %v", err)
	}
}

// The owner changes the bot's standing order in the app. Its symbol is held until he tells what became of it,
// also while the changed order stands, and what filled before the change is counted once.
func TestTheBotsOrderChangedInTheApp(t *testing.T) {
	for _, tc := range []struct {
		name          string
		side          string
		before        float64 // filled before the change
		read          bool    // by the engine too
		quantity      float64 // of the changed order
		filled, price float64
		total, avg    float64
	}{
		{"a cheaper sale", SideSell, 0, false, 20, 20, 9_900, 20, 9_900},
		{"a dearer buy", SideBuy, 0, false, 20, 20, 10_300, 20, 10_300},
		{"a part filled before, read", SideSell, 5, true, 15, 15, 9_900, 20, 9_925},
		{"a part filled before, not read", SideSell, 5, false, 15, 15, 9_900, 20, 9_925},
		{"a part of a buy", SideBuy, 5, true, 15, 10, 9_900, 15, 9_933.333333333334},
		{"canceled", SideSell, 0, false, 20, 0, 0, 0, 0},
		{"canceled after a part", SideSell, 5, true, 15, 0, 0, 5, 10_000},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %v", tc.name, restart), func(t *testing.T) {
				var r *releaseRig
				had := 0.0
				if tc.side == SideSell {
					r, had = newHandRig(t, "A000001"), 20
					r.want.targets[0].Value = 0
				} else {
					want := hold("A000001", 20)
					r = newReleaseRigWith(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
					r.want = want
				}
				r.next(40 * time.Minute)
				in := r.last()
				if in.State != StateAccepted || in.Side != tc.side || in.Quantity != 20 {
					t.Fatalf("the bot's order = %+v", in)
				}
				r.after(10 * time.Second)
				if tc.before > 0 {
					r.fake.Fill(in.BrokerOrderID, tc.before, 10_000)
				}
				if tc.read {
					r.next(time.Minute)
				}
				id := r.fake.ChangeInTheApp(in.BrokerOrderID, num(tc.quantity), num(max(tc.price, 1)))
				sent := r.fake.Count("POST", "/api/v1/orders")
				r.next(time.Minute)
				if got := r.intent(in.ID); got.State != StateStuck || r.state().Reason != string(TriggerUnknownOrder) {
					t.Fatalf("changed: %+v, state %+v", got, r.state())
				}
				// It stands: nothing is released, and nothing of the symbol is sent though the owner resumes.
				r.stuck = in
				drain(r.alerts)
				r.refused(r.outcome(0, 0, 0), http.StatusConflict, "아직 서 있습니다")
				if err := r.resumes(); err != nil {
					t.Fatal(err)
				}
				r.next(20 * time.Minute)
				if n := r.fake.Count("POST", "/api/v1/orders"); n != sent {
					t.Fatalf("%d orders were sent while the changed one stands", n-sent)
				}
				if tc.filled > 0 {
					r.fake.Fill(id, tc.filled, tc.price)
				}
				if tc.filled < tc.quantity {
					r.fake.Expire(id)
				}
				if restart {
					r.restart()
				}
				r.want.targets = nil
				r.next(time.Minute)
				var list releaseOrders
				r.read(fmt.Sprintf("/api/trading/release?intentId=%d", in.ID), &list)
				if len(list.Orders) != 2 || list.Orders[0].ID != in.BrokerOrderID || list.Orders[0].Maybe || list.Orders[0].Why != "bot" || !list.Orders[1].Maybe {
					t.Fatalf("the orders beside it = %+v", list.Orders)
				}
				drain(r.alerts)
				if tc.total != tc.before {
					r.refused(r.outcome(tc.before, 10_000*min(tc.before, 1), 0), http.StatusConflict, "증권사에는")
				}
				if code, text := r.send(r.outcome(tc.total, tc.avg, 0)); code != http.StatusOK || !strings.Contains(text, `"short":false`) {
					t.Fatalf("release = %d %s", code, text)
				}
				held := had + tc.total
				if tc.side == SideSell {
					held = had - tc.total
				}
				books, err := r.e.books(r.ctx)
				if err != nil || r.held() != held {
					t.Fatalf("held %v, want %v, %v", r.held(), held, err)
				}
				if got := books["core"].realized[tradingDay(r.clock)]; tc.side == SideSell && !near(got, tc.total*(tc.avg-10_000)) {
					t.Fatalf("realized %v", got)
				}
				r.next(time.Minute)
				if err := r.resumes(); err != nil || !r.e.Reconciled() || len(r.hands().Symbols) != 0 {
					t.Fatalf("resume: %v, reconciled %v", err, r.e.Reconciled())
				}
			})
		}
	}
}

// Made larger than the bot's, the changed order sold shares of the owner's own sale too: only those are
// booked as his, once.
func TestTheRestOfAnOrderMadeLargerIsTheOwnersSale(t *testing.T) {
	r := newHandRig(t, "A000001")
	r.want.targets[0].Value = 10
	r.next(40 * time.Minute)
	in := r.last()
	r.fake.Fill(in.BrokerOrderID, 4, 10_000)
	id := r.fake.ChangeInTheApp(in.BrokerOrderID, "16", "9900")
	r.fake.Fill(id, 16, 9_900)
	r.want.targets = nil
	r.next(time.Minute)
	r.stuck = in
	if code, text := r.send(r.outcome(10, 9_940, 0)); code != http.StatusOK || !strings.Contains(text, `"short":true`) {
		t.Fatalf("release = %d %s", code, text)
	}
	l := r.hands().Symbols
	if len(l) != 1 || l[0].Short != 10 || l[0].Unexplained != 0 || len(l[0].Orders) != 1 || l[0].Orders[0].FilledQuantity != 10 {
		t.Fatalf("short = %+v", l)
	}
	r.bookShown(id, 0)
	r.next(time.Minute)
	books, _ := r.e.books(r.ctx)
	if err := r.resumes(); err != nil || r.held() != 0 || !near(books["core"].realized["2026-12-21"], -1_600) {
		t.Fatalf("resume %v, held %v, realized %v", err, r.held(), books["core"].realized)
	}
}

// The order of a broker stop changed in the app is released as any other, though its intent was written long
// after it.
func TestAStopsOrderChangedInTheApp(t *testing.T) {
	r, _, stop := newStopHandRig(t)
	r.after(20 * time.Second)
	id := r.fake.Trigger(stop.ID)
	r.fake.Fill(id, 5, 9_490)
	r.after(20 * time.Minute)
	next := r.fake.ChangeInTheApp(id, "15", "9400")
	r.after(20 * time.Minute)
	r.fake.Fill(next, 15, 9_450)
	r.want.targets = nil
	r.restart()
	r.next(2 * time.Hour)
	if r.stuck = r.last(); r.stuck.State != StateStuck || r.stuck.BrokerOrderID != id {
		t.Fatalf("the stop's intent = %+v", r.stuck)
	}
	r.next(time.Minute)
	if code, text := r.send(r.outcome(20, 9_460, 0)); code != http.StatusOK {
		t.Fatalf("release = %d %s", code, text)
	}
	r.next(time.Minute)
	if err := r.resumes(); err != nil || r.held() != 0 || len(r.intents()) != 2 {
		t.Fatalf("resume %v, held %v, %d intents", err, r.held(), len(r.intents()))
	}
}

// The bot's buy filled and the owner sold it in the app before the engine read the fill, or while the server
// was down: the sale goes after the buy, and its profit counts on its own day.
func TestHandSaleOfSharesTheLedgerLearnedOfLater(t *testing.T) {
	for _, tc := range []struct {
		name  string
		down  time.Duration
		parts bool // the buy filled in two parts around the sale
	}{
		{name: "within the minute"},
		{name: "down for hours", down: 3 * time.Hour},
		{name: "down for a night", down: 23 * time.Hour},
		{name: "a buy in parts", down: 3 * time.Hour, parts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := hold("A000001", 20)
			r := newReleaseRigWith(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
			r.want = want
			r.next(time.Minute)
			buy := r.last().BrokerOrderID
			r.after(10 * time.Second)
			sells := 20.0
			if tc.parts {
				r.fake.Fill(buy, 12, 10_000)
				sells = 12
			} else {
				r.fake.Fill(buy, 20, 10_000)
			}
			r.after(10 * time.Second)
			id := r.ownTrade(SideSell, sells, 10_100)
			if tc.parts {
				r.after(10 * time.Second)
				r.fake.Fill(buy, 8, 10_000)
			}
			r.want.targets = nil
			if tc.down > 0 {
				r.restart()
			}
			r.next(tc.down + 40*time.Second)
			r.next(time.Minute)
			l := r.hands().Symbols
			if len(l) != 1 || l[0].Short != sells || l[0].Unexplained != 0 || len(l[0].Orders) != 1 || !slices.Equal(l[0].Orders[0].Sleeves, []HandPart{{"core", sells}}) {
				t.Fatalf("short = %+v", l)
			}
			r.bookShown(id, 0)
			r.next(time.Minute)
			for range 2 {
				books, err := r.e.books(r.ctx)
				if err != nil || r.held() != 20-sells || len(books["core"].oversold) != 0 || !near(books["core"].realized["2026-12-21"], sells*100) {
					t.Fatalf("held %v, books %+v, %v", r.held(), books["core"], err)
				}
				if err := r.resumes(); err != nil {
					t.Fatal(err)
				}
				rows, err := r.ledger.PnL(r.ctx, BrokerToss, "2026-12-21", "2026-12-22")
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if want := books["core"].realized[row.Date]; !near(row.Realized, want) {
						t.Fatalf("the row of %s has %v realized, want %v", row.Date, row.Realized, want)
					}
				}
				r.restart()
				r.next(24 * time.Hour)
				r.next(time.Minute)
			}
		})
	}
}

// The owner sold the shares the ledger held while a buy of the bot's stood, which he changed in the app and which
// filled after: the sale costs the shares of before.
func TestHandSaleBeforeAChangedBuyFilled(t *testing.T) {
	r := newHandRig(t, "A000001")
	r.want.targets[0].Value = 30
	r.next(40 * time.Minute)
	in := r.last()
	if in.Side != SideBuy || in.State != StateAccepted {
		t.Fatalf("the bot's buy = %+v", in)
	}
	r.after(time.Minute)
	sale := r.ownTrade(SideSell, 20, 10_100)
	next := r.fake.ChangeInTheApp(in.BrokerOrderID, "10", "10400")
	r.after(time.Minute)
	r.fake.Fill(next, 10, 10_400)
	r.want.targets = nil
	r.next(time.Minute)
	r.stuck = in
	if code, text := r.send(r.outcome(10, 10_400, 0)); code != http.StatusOK || !strings.Contains(text, `"short":true`) {
		t.Fatalf("release = %d %s", code, text)
	}
	r.bookShown(sale, 0)
	r.next(time.Minute)
	books, _ := r.e.books(r.ctx)
	if p := books["core"]; r.held() != 10 || !near(p.realized["2026-12-21"], 2_000) || !near(p.lots["A000001"].avg(), 10_400) || r.resumes() != nil {
		t.Fatalf("held %v, realized %v, average %v", r.held(), p.realized, p.lots["A000001"].avg())
	}
}

// places puts a sale after the bot's fills that came before it, by what the broker tells of them.
func TestPlacesOfASale(t *testing.T) {
	day := func(s string) time.Time { return at(t, shared.Seoul, s) }
	b := shareBook{symbol: "X", filledAt: map[string]time.Time{"first": day("2026-12-21 10:05:00"), "second": day("2026-12-21 11:30:00")}}
	for _, f := range []struct{ order, ordered, read string }{
		{"first", "2026-12-21 10:00:00", "2026-12-21 13:00:00"},
		{"second", "2026-12-21 11:00:00", "2026-12-21 13:01:00"},
		{"untimed", "2026-12-21 13:10:00", "2026-12-22 09:30:00"},
	} {
		b.fills = append(b.fills, fill{symbol: "X", side: SideBuy, quantity: 10, order: f.order, ordered: day(f.ordered), day: tradingDay(day(f.ordered)),
			at: day(f.read), placed: day(f.read)})
	}
	for _, tc := range []struct {
		sold string
		want []string
	}{
		{"2026-12-21 09:00:00", []string{"2026-12-21 09:00:00"}},
		{"2026-12-21 10:30:00", []string{"2026-12-21 13:00:00"}},
		{"2026-12-21 11:10:00", []string{"2026-12-21 13:00:00", "2026-12-21 13:01:00"}},
		{"2026-12-21 13:05:00", []string{"2026-12-21 13:05:00"}},
		{"2026-12-21 14:00:00", []string{"2026-12-21 14:00:00", "2026-12-22 09:30:00"}},
		{"2026-12-22 09:10:00", []string{"2026-12-22 09:30:00"}},
	} {
		var got []string
		for _, x := range b.places(OrderStatus{OrderedAt: day(tc.sold)}) {
			got = append(got, x.In(shared.Seoul).Format("2006-01-02 15:04:05"))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("sold %s: placed %v, want %v", tc.sold, got, tc.want)
		}
	}
}

// A stop whose placing got no answer is followed as what the broker made of it, also when it has fired by the time
// the engine asks: its sale is the bot's, once, and the owner can resume.
func TestAStopThatFiredBeforeItsPlacingSettled(t *testing.T) {
	for _, tc := range []string{"stands", "ended", "changed"} {
		t.Run(tc, func(t *testing.T) {
			s := newStopRig(t, true)
			r := &releaseRig{liveRig: s.liveRig, want: s.want, symbol: "A000001", price: 9_600, alerts: NewAlerts(nil, "")}
			s.bought()
			r.fake.LoseStopAnswers(1)
			s.next("2026-12-21 10:01:00", 10_000)
			if s.stages() != "placing" {
				t.Fatalf("after the lost answer: %s", s.stages())
			}
			r.after(30 * time.Second)
			stop := r.fake.Standing()[0]
			id := r.fake.Trigger(stop.ID)
			switch tc {
			case "ended":
				r.fake.Fill(id, 20, 9_490)
			case "changed":
				id = r.fake.ChangeInTheApp(id, "20", "9400")
				r.fake.Fill(id, 20, 9_400)
			}
			r.next(40 * time.Minute) // past resubmitWindow
			row := s.rows()[0]
			if row.Stage != StageTriggered || row.BrokerID != stop.ID || row.IntentID == 0 || len(s.rows()) != 1 || len(r.fake.Stops()) != 1 {
				t.Fatalf("the stop = %+v, broker %+v", row, r.fake.Stops())
			}
			switch tc {
			case "stands":
				if in := r.last(); in.ID != row.IntentID || in.State != StateAccepted || in.BrokerOrderID != id {
					t.Fatalf("its order = %+v", in)
				}
				r.fake.Fill(id, 20, 9_490)
				r.next(time.Minute)
			case "changed":
				if in := r.last(); in.State != StateStuck {
					t.Fatalf("its changed order = %+v", in)
				}
				r.stuck = r.last()
				if code, text := r.send(r.outcome(20, 9_400, 0)); code != http.StatusOK {
					t.Fatalf("the release = %d %s", code, text)
				}
				r.next(time.Minute)
				if err := r.resumes(); err != nil {
					t.Fatal(err)
				}
			}
			if r.held() != 0 || r.last().State != StateFilled || len(r.intents()) != 2 || len(r.hands().Symbols) != 0 || r.state().Halt != HaltActive {
				t.Fatalf("held %v, intents %+v, short %+v, %+v", r.held(), r.intents(), r.hands(), r.state())
			}
		})
	}
}

// A stop that reaches the broker after the engine gave it up is taken back, and the one placed since is taken
// down: the two never stay side by side.
func TestAStopThatArrivesLate(t *testing.T) {
	for _, fired := range []bool{false, true} {
		s := newStopRig(t, true)
		s.bought()
		s.fake.HoldStops(true)
		s.next("2026-12-21 10:01:00", 10_000)
		s.next("2026-12-21 10:12:00", 10_000)
		if s.stages() != "rejected" || s.rows()[0].ErrorCode != rejectUnplaced {
			t.Fatalf("given up: %s", s.stages())
		}
		s.fake.HoldStops(false)
		if fired {
			s.fake.ReleaseStops()
			id := s.fake.Trigger(s.fake.Standing()[0].ID)
			s.next("2026-12-21 10:13:00", 9_600)
			if in := s.last(); s.stages() != "rejected,triggered" || in.BrokerOrderID != id || in.Side != SideSell || s.state().Halt != HaltActive {
				t.Fatalf("a late stop that fired: %s, %+v, %+v", s.stages(), in, s.state())
			}
			s.fake.Fill(id, 20, 9_490)
			s.next("2026-12-21 10:14:00", 9_600)
			if s.last().State != StateFilled || s.state().Halt != HaltActive {
				t.Fatalf("its order = %+v, %+v", s.last(), s.state())
			}
			continue
		}
		// Another request gets through half an hour later; the first arrives after it.
		first := s.rows()[0]
		s.next("2026-12-21 10:45:00", 10_000)
		if s.stages() != "rejected,watching" {
			t.Fatalf("the next one: %s", s.stages())
		}
		s.fake.ReleaseStops()
		s.next("2026-12-21 10:46:00", 10_000)
		standing := s.fake.Standing()
		if len(standing) != 1 || standing[0].Key != first.ClientOrderID || s.stages() != "rejected,canceled,watching" || s.state().Halt != HaltActive ||
			!s.e.Reconciled() {
			t.Fatalf("after it arrived: %+v, ledger %s, %+v", s.fake.Stops(), s.stages(), s.state())
		}
		s.next("2026-12-21 10:47:00", 10_000)
		if again := s.fake.Standing(); len(again) != 1 || again[0].ID != standing[0].ID || len(s.rows()) != 3 {
			t.Fatalf("a check later: %+v, ledger %s", s.fake.Stops(), s.stages())
		}
	}
}

// A stop of the owner's own is never taken for the bot's, however much it looks like one whose placing did not
// settle: the engine halts and leaves it alone.
func TestTheOwnersStopIsNotTheBots(t *testing.T) {
	for _, tc := range []string{"another last day", "placed later", "while it is placed"} {
		t.Run(tc, func(t *testing.T) {
			s := newStopRig(t, true)
			s.bought()
			s.refuse(http.MethodPost, http.StatusInternalServerError, "internal-error") // no stop of the bot's arrives
			s.next("2026-12-21 10:01:00", 10_000)
			row := s.rows()[0]
			like := tosstest.Stop{Type: "SINGLE", Symbol: "A000001", Quantity: "20", Trigger: "9500", OrderType: "MARKET"}
			expire := row.Expire
			switch tc {
			case "another last day":
				expire = "2027-03-31"
				s.next("2026-12-21 10:12:00", 10_000)
			case "placed later":
				s.next("2026-12-21 10:12:00", 10_000)
			case "while it is placed":
				expire = "2027-03-31"
			}
			id := s.fake.PlaceStopLikeInTheApp(like, expire)
			s.next("2026-12-21 10:13:00", 10_000)
			rows := s.rows()
			if last := rows[len(rows)-1]; last.BrokerID != "" || len(rows) != 1 || s.state().Halt != HaltHalted || s.calls("DELETE") != 0 ||
				len(s.fake.Standing()) != 1 {
				t.Fatalf("the ledger = %+v, state %+v, broker %+v", rows, s.state(), s.fake.Stops())
			}
			s.fake.Answer(nil)
			s.fake.CancelStopInTheApp(id)
			s.next("2026-12-21 10:14:00", 10_000)
			if _, _, err := s.e.ApplyHalt(s.ctx, resume, s.clock); err != nil {
				t.Fatalf("after the owner canceled his: %v", err)
			}
		})
	}
}

// The order of a stop of the owner's own is not taken for the one of the bot's stop of as many shares, which was
// still waiting after it went out: the bot takes that down as it would without it.
func TestTheOrderOfTheOwnersStopIsNotTheBots(t *testing.T) {
	for _, restarts := range []bool{false, true} {
		theOrderOfTheOwnersStop(t, restarts)
	}
}

func theOrderOfTheOwnersStop(t *testing.T, restarts bool) {
	t.Helper()
	r, s, stop := newStopHandRig(t)
	r.fake.Hold(r.symbol, 20)
	id := r.fake.PlaceStopLikeInTheApp(stop, "2027-03-31")
	r.fake.Fill(r.fake.Trigger(id), 20, 9_490)
	r.fake.CancelStopInTheApp(id)
	r.next(5 * time.Minute)
	if s.stages() != "watching" || r.state().Halt != HaltActive {
		t.Fatalf("beside the owner's stop: %s, %+v", s.stages(), r.state())
	}
	r.want.targets[0].Value = 0
	if restarts {
		// The bot's stop is gone when the engine asks again.
		r.fake.CancelStopInTheApp(stop.ID)
		r.restart()
		r.next(time.Minute)
		if s.stages() != "gone,watching" || r.held() != 20 || len(r.intents()) != 1 {
			t.Fatalf("after a restart: %s, held %v, %+v", s.stages(), r.held(), r.intents())
		}
		return
	}
	r.next(40 * time.Minute)
	if in := r.last(); s.stages() != "canceled" || r.held() != 20 || in.Side != SideSell || in.State != StateAccepted || in.BrokerOrderID == "" ||
		r.state().Halt != HaltActive {
		t.Fatalf("the bot's own sale: %s, held %v, %+v, %+v", s.stages(), r.held(), in, r.state())
	}
}

// The shares a stop of one sleeve sold for another's, which the owner had sold in the app, are missing from that
// other sleeve when its own stop sells in turn: both sales are the bot's, and the owner's is found and booked,
// beside a stuck order and without one.
func TestHandSaleBehindTheStopsOfTwoSleeves(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("a lost buy %v", lost), func(t *testing.T) {
			core, side := hold("A000001", 20), hold("A000001", 0)
			l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.4, Strategy: core}, Sleeve{ID: "side", Weight: 0.4, Strategy: side})
			l.cfg.Stop = BrokerStop{On: true, Width: 0.05, Reentry: 30 * time.Minute}
			l.cfg.Caps[LimitMarketOrders] = 1
			r := &releaseRig{liveRig: l, want: core, symbol: "A000001", price: 10_000, alerts: NewAlerts(nil, "")}
			r.restart()
			r.at("2026-12-21 10:00:00")
			r.allow()
			r.next(0)
			r.resume()
			buy := func(q float64) {
				r.next(time.Minute)
				r.fake.Fill(r.last().BrokerOrderID, q, 10_000)
				r.next(time.Minute)
			}
			fire := func(q float64) {
				for _, x := range r.fake.Standing() {
					if x.Quantity == num(q) {
						r.after(20 * time.Second)
						r.fake.Fill(r.fake.Trigger(x.ID), q, 9_490)
						return
					}
				}
				t.Fatalf("no stop of %v: %+v", q, r.fake.Stops())
			}
			buy(20)
			r.after(20 * time.Second)
			sale := r.ownTrade(SideSell, 10, 10_100) // of core's, which the ledger does not know
			side.targets[0].Value = 10
			r.next(40 * time.Minute)
			buy(10)
			core.targets = nil
			fire(20) // 10 of core's and side's 10
			r.next(time.Minute)
			core.targets = []Target{{Symbol: "A000001", Kind: TargetQuantity, Value: 10}}
			if lost {
				r.fake.LoseAnswers(1)
				r.next(40 * time.Minute)
				r.fail(http.MethodPost, "")
				r.next(10 * time.Minute)
				r.fake.Answer(nil)
				r.stuck = r.last()
				for _, o := range r.fake.Orders() {
					if o.Open {
						r.fake.Fill(o.ID, 10, 10_000)
					}
				}
			} else {
				r.next(40 * time.Minute)
				buy(10)
			}
			core.targets, side.targets = nil, nil
			for _, x := range r.fake.Standing() {
				if n := len(r.fake.Standing()); n == 2 && x.Key != "" && r.sleeveOf(x.Key) == "core" {
					r.fake.CancelStopInTheApp(x.ID)
				}
			}
			fire(10) // side's, of the 10 core bought
			if lost {
				r.next(time.Minute)
				if r.stuck.State != StateStuck {
					t.Fatalf("the lost buy = %+v", r.stuck)
				}
				if code, text := r.send(r.outcome(10, 10_000, 0)); code != http.StatusOK {
					t.Fatalf("the release = %d %s", code, text)
				}
			}
			r.next(time.Minute)
			if s := r.hands().Symbols; len(s) != 1 || s[0].Ledger != 10 || s[0].Broker != 0 || s[0].Unexplained != 0 || len(s[0].Orders) != 1 ||
				!slices.Equal(s[0].Orders[0].Sleeves, []HandPart{{"core", 10}}) {
				t.Fatalf("lost %v: the sale beside the stops: %+v", lost, s)
			}
			r.bookShown(sale, 0)
			r.next(time.Minute)
			if err := r.resumes(); err != nil || r.held() != 0 {
				t.Fatalf("lost %v: resume: %v, held %v", lost, err, r.held())
			}
			books, err := r.e.books(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			sum := 0.0
			for sleeve, p := range books {
				if p.oversold["A000001"] {
					t.Errorf("%s is oversold", sleeve)
				}
				for _, v := range p.realized {
					sum += v
				}
			}
			// 40 bought at 10,000; 10 sold at 10,100 and 30 at 9,490.
			if !near(sum, 1_000-15_300) {
				t.Errorf("lost %v: realized %v", lost, sum)
			}
		})
	}
}

// sleeveOf is the sleeve of the ledger's stop of the key.
func (r *releaseRig) sleeveOf(key string) string {
	r.t.Helper()
	rows, err := r.ledger.stops(r.ctx, `client_order_id = ?`, key)
	if err != nil || len(rows) != 1 {
		r.t.Fatalf("the stop of %s: %+v, %v", key, rows, err)
	}
	return rows[0].Sleeve
}
