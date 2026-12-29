package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

// weigh is a strategy that keeps symbol at a fraction of its sleeve's capital: a holding of the wrong
// number of shares makes it order.
func weigh(symbol string, weight float64) *fixedTargets {
	return &fixedTargets{targets: []Target{{Symbol: symbol, Kind: TargetWeight, Value: weight}}}
}

// splitStore is a made-up store of splits and split-adjusted closes, and what it was asked to fetch.
type splitStore struct {
	splits      []Split
	toss, yahoo []Close
	asked       []string // "15:04 symbol,symbol"
	now         func() time.Time
}

func (s *splitStore) wire(cfg *Config) {
	cfg.Splits = func(_ context.Context, symbols []string, from string) ([]Split, error) {
		var out []Split
		for _, x := range s.splits {
			if x.Date >= from && slices.Contains(symbols, x.Symbol) {
				out = append(out, x)
			}
		}
		return out, nil
	}
	cfg.Adjusted = func(_ context.Context, _, from string) ([]Close, []Close, error) {
		since := func(list []Close) []Close {
			return slices.DeleteFunc(slices.Clone(list), func(c Close) bool { return c.Date < from })
		}
		return since(s.toss), since(s.yahoo), nil
	}
	cfg.Recollect = func(symbols []string) {
		s.asked = append(s.asked, s.now().Format("15:04 ")+strings.Join(symbols, ","))
	}
}

// splitRig is an API rig whose one sleeve keeps 200,000 won of A000001: 20 shares at 10,000.
type splitRig struct {
	*apiRig
	store  *splitStore
	alerts *Alerts
}

func newSplitRig(t *testing.T, more ...Sleeve) *splitRig {
	t.Helper()
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	a := newAPIRig(t, alerts, append([]Sleeve{{ID: "core", Weight: 0.5, Strategy: weigh("A000001", 0.08)}}, more...)...)
	r := &splitRig{apiRig: a, store: &splitStore{now: func() time.Time { return a.clock }}, alerts: alerts}
	r.store.wire(&a.cfg)
	r.again()
	return r
}

// again restarts the server.
func (r *splitRig) again() {
	r.restart()
	r.api.engine = r.e
}

// keep makes the sleeve's strategy st.
func (r *splitRig) keep(st Strategy) {
	r.cfg.Sleeves[0].Strategy = st
	r.again()
}

// morning is the first check of the trading day date, on the last trade before it: it writes the snapshot
// of the day before.
func (r *splitRig) morning(date string) {
	r.t.Helper()
	r.at(date + " 07:00:00")
	r.tick()
}

// check is one check at s with A000001 last traded at price a second before.
func (r *splitRig) check(s string, price float64) {
	r.t.Helper()
	r.at(s)
	r.quote("A000001", price, time.Second)
	r.tick()
}

// want checks A000001's shares in the ledger and at the paper broker, its average price and won cost, and
// that no order was placed since the first and nothing halted.
func (r *splitRig) want(when string, shares, avg, cost float64) {
	r.t.Helper()
	r.lot(when, shares, avg, cost)
	if n := len(r.intents()); n != 1 || r.state().Halt != HaltActive {
		r.t.Fatalf("%s: %d intents, state %+v", when, n, r.state())
	}
}

func (r *splitRig) lot(when string, shares, avg, cost float64) {
	r.t.Helper()
	books, _, err := r.ledger.books(context.Background(), BrokerPaper)
	if err != nil {
		r.t.Fatal(err)
	}
	l := books["core"].lots["A000001"]
	if !near(l.qty, shares) || !near(l.avg(), avg) || !near(l.cost, cost) || held(r.t, r.e, "A000001") != shares {
		r.t.Fatalf("%s: %+v at %v, the broker %v; want %v shares at %v that cost %v", when, l, l.avg(), held(r.t, r.e, "A000001"), shares, avg, cost)
	}
}

// money is the account's day profit, drawdown and equity gain as the status shows them.
func (r *splitRig) money(when string, day, drawdown, gain float64) {
	r.t.Helper()
	b := r.statusOf().Account
	if !near(*b.DayPnL, day) || !near(*b.Drawdown, drawdown) || !near(b.Realized+*b.Unrealized, gain) {
		r.t.Fatalf("%s: day %v, drawdown %v, gain %v; want %v, %v, %v", when, *b.DayPnL, *b.Drawdown, b.Realized+*b.Unrealized, day, drawdown, gain)
	}
}

// told drains the alerts of A000001 but its fills.
func (r *splitRig) told() []string {
	return slices.DeleteFunc(drain(r.alerts), func(a string) bool { return !strings.Contains(a, "A000001") || strings.HasPrefix(a, "체결") })
}

func titles(alerts []string) string {
	var out []string
	for _, a := range alerts {
		title, _, _ := strings.Cut(a, ":")
		out = append(out, title)
	}
	return strings.Join(out, ", ")
}

// A 2:1 split overnight whose data is there: the ledger counts 40 shares at half the price from the first
// check that sees the new price on. No profit, loss limit or weight moves, the orders and fills stay as
// they were, and a restart and the data coming again change nothing.
func TestSplitDoublesTheSharesAndMovesNoMoney(t *testing.T) {
	r := newSplitRig(t)
	r.keep(weigh("A000001", 0.0804))
	r.startAndFill()
	r.check("2026-12-21 15:00:00", 10_050)
	r.want("the day before", 20, 10_000, 200_000)
	drain(r.alerts)

	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	// Before the open the last trade is of the old shares.
	r.at("2026-12-22 07:30:00")
	r.tick()
	r.want("before the open", 20, 10_000, 200_000)
	r.money("before the open", 0, 0, 1_000)
	if !r.e.stops("A000001", "KR", SideSell) || len(drain(r.alerts)) != 0 {
		t.Fatal("a split that waits for its first trade is held without an alert")
	}

	r.check("2026-12-22 10:00:00", 5_025)
	r.want("after the split", 40, 5_000, 200_000)
	r.money("after the split", 0, 0, 1_000)
	if got := titles(drain(r.alerts)); got != "액면분할 반영" || r.e.stops("A000001", "KR", SideBuy) {
		t.Fatalf("alerts = %s", got)
	}
	if n := r.count(`trade_order_events WHERE filled_quantity = 20 AND avg_price = 10000`); n != 1 {
		t.Fatalf("%d fills of 20 at 10,000", n)
	}
	for _, s := range []string{"2026-12-22 10:01:00", "2026-12-23 10:00:00"} {
		r.again()
		r.check(s, 5_025)
		r.want(s, 40, 5_000, 200_000)
	}
	if n := r.count(`trade_splits`); n != 1 || len(drain(r.alerts)) != 0 {
		t.Fatalf("%d booked splits", n)
	}
	if _, err := r.db.Exec(`UPDATE trade_splits SET numerator = 3`); err == nil {
		t.Error("a booked split changed")
	}
	// The equity curve runs through the split without a step.
	var perf performanceJSON
	r.call("GET", "/api/trading/performance", "", http.StatusOK, &perf)
	for _, p := range perf.Account.Points[1:] {
		if !near(p.Equity, 5_001_000) {
			t.Fatalf("curve = %+v", perf.Account.Points)
		}
	}
}

// The price halves overnight without data: the symbol's orders are held and alerted, its holding is
// valued at the price before, the account neither halts nor buys, and other symbols trade on. The data
// ends it.
func TestSplitWithoutDataHoldsTheSymbolAlone(t *testing.T) {
	other := weigh("A000002", 0)
	r := newSplitRig(t, Sleeve{ID: "other", Weight: 0.4, Strategy: other})
	r.quoteOther(10_000)
	r.startAndFill()
	r.told()

	other.targets[0].Value = 0.01
	r.at("2026-12-22 10:00:00")
	r.quoteOther(10_000)
	r.check("2026-12-22 10:00:00", 5_050)
	r.lot("without data", 20, 10_000, 200_000)
	r.money("without data", 0, 0, 0)
	if got := r.intents(); r.state().Halt != HaltActive || len(got) != 2 || got[1].Symbol != "A000002" {
		for _, in := range got {
			t.Logf("%s %s %v %s %s", in.Symbol, in.Side, in.Quantity, in.State, in.Risk)
		}
		t.Fatalf("%d intents, state %+v", len(got), r.state())
	}
	if got := r.told(); titles(got) != "종목 주문 금지(액면분할·병합 의심)" || !strings.Contains(got[0], "A000001") {
		t.Fatalf("alerts = %q", got)
	}
	// It stays held while the price moves on, over a restart, and the data is asked for every ten minutes.
	r.quoteOther(10_000)
	r.check("2026-12-22 10:05:00", 5_700)
	r.money("later", 0, 0, 0)
	r.again()
	r.quoteOther(10_000)
	r.check("2026-12-22 10:10:00", 5_100)
	r.money("after a restart", 0, 0, 0)
	if n := len(r.store.asked); !strings.HasPrefix(r.store.asked[n-2], "10:00 A000001") || !strings.HasPrefix(r.store.asked[n-1], "10:10 A000001") {
		t.Fatalf("asked %q", r.store.asked)
	}
	r.told()

	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.quoteOther(10_000)
	r.check("2026-12-22 10:11:00", 5_000)
	r.lot("with the data", 40, 5_000, 200_000)
	if got := titles(r.told()); got != "액면분할 반영" || r.e.stops("A000001", "KR", SideBuy) {
		t.Fatalf("alerts = %s", got)
	}
	for _, in := range r.intents()[1:] {
		if in.Symbol != "A000002" {
			t.Fatalf("ordered %+v", in)
		}
	}
}

// quoteOther sets a fresh trade of A000002 at price.
func (r *splitRig) quoteOther(price float64) { r.quote("A000002", price, time.Second) }

// A held symbol in doubt keeps the account from buying when its price as read would end a loss limit,
// and a halt is not called for on it.
func TestUntoldLossHoldsTheAccountsBuys(t *testing.T) {
	other := weigh("A000002", 0)
	r := newSplitRig(t, Sleeve{ID: "other", Weight: 0.4, Strategy: other})
	core := r.cfg.Sleeves[0].Strategy.(*fixedTargets)
	core.targets[0].Value = 0.4 // 100 shares, 1,000,000 won: half of it is over the 2% a day may lose
	r.cfg.Caps = map[string]float64{LimitPositionWeight: 1, LimitOrderAmountKRW: 1_000_000}
	r.again()
	r.quoteOther(10_000)
	r.startAndFill()
	if n := len(r.intents()); n != 1 || held(t, r.e, "A000001") != 100 {
		t.Fatalf("%d intents, held %v", n, held(t, r.e, "A000001"))
	}
	other.targets[0].Value = 0.01
	r.at("2026-12-22 10:00:00")
	r.quoteOther(10_000)
	r.check("2026-12-22 10:00:00", 5_000)
	if n := len(r.intents()); n != 1 || r.state().Halt != HaltActive {
		t.Fatalf("%d intents, state %+v", n, r.state())
	}
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.at("2026-12-22 10:01:00")
	r.quoteOther(10_000)
	r.check("2026-12-22 10:01:00", 5_000)
	if got := r.intents(); len(got) != 2 || got[1].Symbol != "A000002" || r.state().Halt != HaltActive {
		t.Fatalf("intents %+v, state %+v", got, r.state())
	}
}

// A fall that is no split's ratio is a fall: the ledger keeps its shares and the loss limit does its work.
// One that is a split's ratio is held until both sources have the day and still have the jump in the
// closes they adjust for splits; then it is a loss.
func TestFallIsNoSplit(t *testing.T) {
	r := newSplitRig(t)
	r.keep(hold("A000001", 20))
	r.startAndFill()
	r.board.quotes["A000001"] = Quote{Market: "KR", Currency: "KRW", Price: 10_000, At: r.clock}
	r.morning("2026-12-22")
	r.check("2026-12-22 10:00:00", 7_200)
	r.lot("a fall of 28%", 20, 10_000, 200_000)
	r.money("a fall of 28%", -56_000, 56_000, -56_000)
	if r.e.stops("A000001", "KR", SideSell) || r.count(`trade_splits`) != 0 {
		t.Fatal("a fall is held as a split")
	}
	// Within the session it falls on: still no split.
	r.check("2026-12-22 11:00:00", 6_600)
	r.check("2026-12-22 12:00:00", 5_000)
	if r.e.stops("A000001", "KR", SideSell) {
		t.Fatal("a fall within the session is held as a split")
	}
	r.money("a fall within the session", -100_000, 100_000, -100_000)

	r = newSplitRig(t)
	r.keep(hold("A000001", 20))
	r.startAndFill()
	r.board.quotes["A000001"] = Quote{Market: "KR", Currency: "KRW", Price: 10_000, At: r.clock}
	r.morning("2026-12-22")
	drain(r.alerts)
	r.check("2026-12-22 10:00:00", 5_000)
	r.money("half", 0, 0, 0)
	r.store.toss = []Close{{"2026-12-18", 9_900}, {"2026-12-21", 10_000}, {"2026-12-22", 5_000}}
	r.check("2026-12-22 20:40:00", 5_000)
	r.money("one source", 0, 0, 0)
	r.store.yahoo = r.store.toss
	r.check("2026-12-22 20:41:00", 5_000)
	r.money("both sources", -100_000, 100_000, -100_000)
	r.check("2026-12-23 10:00:00", 5_000)
	r.lot("the next day", 20, 10_000, 200_000)
	if got := titles(drain(r.alerts)); !strings.HasPrefix(got, "종목 주문 금지(액면분할·병합 의심), 종목 주문 금지 해제(액면분할·병합)") {
		t.Fatalf("alerts = %s", got)
	}
}

// The shares, average price, won cost and realized profit of fills around splits.
func TestReplayCountsSplits(t *testing.T) {
	buy := func(day string, quantity, price float64) fill {
		return fill{sleeve: "s", symbol: "X", currency: "KRW", side: SideBuy, quantity: quantity, price: price, fx: 1, day: day,
			at: at(t, shared.Seoul, day+" 10:00:00")}
	}
	sell := func(day string, quantity, price float64) fill {
		f := buy(day, quantity, price)
		f.side = SideSell
		return f
	}
	split := func(day string, numerator, denominator, price float64) BookedSplit {
		return BookedSplit{Split: Split{"X", day, numerator, denominator}, Effective: day, Price: price, FX: 1}
	}
	two := split("2026-06-10", 2, 1, 5_000)
	for _, tc := range []struct {
		name           string
		fills          []fill
		splits         []BookedSplit
		qty, avg, cost float64
		realized       map[string]float64
	}{
		{"2:1", []fill{buy("2026-06-09", 20, 10_000)}, []BookedSplit{two}, 40, 5_000, 200_000, nil},
		{"1:10 with half a share paid in cash", []fill{buy("2026-06-09", 25, 1_000)}, []BookedSplit{split("2026-06-10", 1, 10, 12_000)},
			2, 10_000, 20_000, map[string]float64{"2026-06-10": 1_000}},
		{"1:10 of less than a share", []fill{buy("2026-06-09", 5, 1_000)}, []BookedSplit{split("2026-06-10", 1, 10, 12_000)},
			0, 0, 0, map[string]float64{"2026-06-10": 1_000}},
		{"bought before and on the day", []fill{buy("2026-06-09", 20, 10_000), buy("2026-06-10", 10, 5_300)}, []BookedSplit{two}, 50, 5_060, 253_000, nil},
		{"sold in part after", []fill{buy("2026-06-09", 20, 10_000), sell("2026-06-11", 30, 5_500)}, []BookedSplit{two},
			10, 5_000, 50_000, map[string]float64{"2026-06-11": 15_000}},
		{"sold in part before", []fill{buy("2026-06-08", 20, 10_000), sell("2026-06-09", 10, 11_000)}, []BookedSplit{two},
			20, 5_000, 100_000, map[string]float64{"2026-06-09": 10_000}},
		{"split twice", []fill{buy("2026-06-09", 20, 10_000), buy("2026-06-11", 10, 5_000)}, []BookedSplit{two, split("2026-09-01", 5, 1, 1_000)},
			250, 1_000, 250_000, nil},
		{"bought after", []fill{buy("2026-06-11", 20, 5_000)}, []BookedSplit{two}, 20, 5_000, 100_000, nil},
		{"3:2 of an odd holding", []fill{buy("2026-06-09", 5, 9_000)}, []BookedSplit{split("2026-06-10", 3, 2, 6_000)},
			7, 6_000, 42_000, map[string]float64{"2026-06-10": 0}},
	} {
		p := replay(tc.fills, nil, splitsBySymbol(tc.splits, allDays))["s"]
		l := p.lots["X"]
		if !near(l.qty, tc.qty) || !near(l.avg(), tc.avg) || !near(l.cost, tc.cost) || len(p.realized) != len(tc.realized) {
			t.Errorf("%s: %+v at %v, realized %v", tc.name, l, l.avg(), p.realized)
		}
		for day, v := range tc.realized {
			if !near(p.realized[day], v) {
				t.Errorf("%s: realized %v", tc.name, p.realized)
			}
		}
	}
}

// A 1:10 reverse split through the engine: 25 shares are 2 and half a share in cash at the new price, and
// the account's money does not move.
func TestReverseSplitPaysThePart(t *testing.T) {
	r := newSplitRig(t)
	r.keep(weigh("A000001", 0.1)) // 25 shares
	r.startAndFill()
	r.check("2026-12-21 15:00:00", 10_000)
	r.morning("2026-12-22")
	drain(r.alerts)
	r.store.splits = []Split{{"A000001", "2026-12-22", 1, 10}}
	r.check("2026-12-22 10:00:00", 104_000)
	r.want("after", 2, 100_000, 200_000)
	r.money("after", 10_000, 0, 10_000)
	if got := drain(r.alerts); titles(got) != "액면병합 반영" || !strings.Contains(got[0], "25주에서 2주") {
		t.Fatalf("alerts = %q", got)
	}
}

// An order that a book B switched off since left in flight keeps no split from book A.
func TestSplitIsBookedBesideAnOrderOfABookThatIsOff(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.check("2026-12-21 15:10:00", 10_000)
	if _, err := NewBookLedger(r.db, BookB).RecordIntent(context.Background(), Intent{ClientOrderID: "made-up", Sleeve: "core", Broker: BrokerPaper,
		Mode: ModePaper, Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 5, LimitPrice: 10_000,
		ExpectedAmount: 50_000, RiskPassed: true, Risk: json.RawMessage(`{}`), CreatedAt: r.clock}); err != nil {
		t.Fatal(err)
	}
	r.morning("2026-12-22")
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.check("2026-12-22 10:00:00", 5_000)
	r.want("booked", 40, 5_000, 200_000)
}

// The same split under two dates counts once, from the day the price changed; its data withdrawn, moved or
// coming twice changes nothing after. A second real split counts again.
func TestSplitDataThatComesTwiceCountsOnce(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.check("2026-12-22 10:00:00", 10_000)
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}, {"A000001", "2026-12-23", 2, 1}}
	r.morning("2026-12-23")
	r.check("2026-12-23 10:00:00", 5_000)
	r.want("two dates", 40, 5_000, 200_000)
	if n := r.count(`trade_splits WHERE effective = '2026-12-23'`); n != 1 {
		t.Fatalf("%d booked splits from the day of the price", n)
	}
	r.check("2026-12-23 10:01:00", 5_000)
	r.want("again", 40, 5_000, 200_000)
	for _, splits := range [][]Split{nil, {{"A000001", "2026-12-24", 2, 1}}, {{"A000001", "2026-12-23", 4, 2}}} {
		r.store.splits = splits
		r.check("2026-12-24 10:00:00", 5_000)
		r.want(fmt.Sprintf("the data is %v", splits), 40, 5_000, 200_000)
		if r.e.stops("A000001", "KR", SideBuy) {
			t.Fatalf("held on %v", splits)
		}
	}
	r.store.splits = []Split{{"A000001", "2026-12-23", 2, 1}, {"A000001", "2027-01-05", 5, 1}}
	r.check("2026-12-30 10:00:00", 5_000)
	r.check("2027-01-05 10:00:00", 1_000)
	r.want("a second split", 200, 1_000, 200_000)
}

// Data that disagrees with the prices holds the symbol until it is put right: a ratio the price did not
// move by, and a split whose price did not move. A booked ratio corrected later is counted anew.
func TestSplitDataThatDisagreesHoldsTheSymbol(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	drain(r.alerts)
	r.store.splits = []Split{{"A000001", "2026-12-22", 5, 1}}
	r.check("2026-12-22 10:00:00", 5_000)
	r.want("5:1 on half the price", 20, 10_000, 200_000)
	r.money("5:1 on half the price", 0, 0, 0)
	if got := titles(drain(r.alerts)); got != "종목 주문 금지(액면분할·병합 의심)" || !r.e.stops("A000001", "KR", SideSell) {
		t.Fatalf("alerts = %s", got)
	}
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.check("2026-12-22 10:01:00", 5_000)
	r.want("put right", 40, 5_000, 200_000)

	r = newSplitRig(t)
	r.startAndFill()
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.check("2026-12-22 10:00:00", 10_050)
	r.want("a split the price does not show", 20, 10_000, 200_000)
	r.money("a split the price does not show", 0, 0, 1_000)
	if !r.e.stops("A000001", "KR", SideSell) {
		t.Fatal("not held")
	}
	r.store.splits = nil
	r.check("2026-12-22 10:01:00", 10_050)
	if r.e.stops("A000001", "KR", SideSell) {
		t.Fatal("held after the data was withdrawn")
	}

	// 10% more shares booked, corrected to 5%.
	r = newSplitRig(t)
	r.startAndFill()
	r.store.splits = []Split{{"A000001", "2026-12-22", 1.1, 1}}
	r.check("2026-12-22 10:00:00", 9_500)
	r.lot("10%", 22, 200_000.0/22, 200_000)
	r.store.splits = []Split{{"A000001", "2026-12-22", 1.05, 1}}
	r.check("2026-12-22 10:01:00", 9_500) // the order of more shares is taken back first
	r.check("2026-12-22 10:02:00", 9_500)
	r.lot("5%", 21, 200_000.0/21, 200_000)
}

// A small split (a stock dividend) is no more than a day's move: it counts from the data once the symbol
// has traded on its day.
func TestSmallSplitCountsFromTheData(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.store.splits = []Split{{"A000001", "2026-12-22", 1.05, 1}}
	r.at("2026-12-22 08:00:00")
	r.tick()
	r.lot("before the open", 20, 10_000, 200_000)
	r.check("2026-12-22 09:01:00", 9_990)
	r.lot("after its first trade", 21, 200_000.0/21, 200_000)
}

// The data of a split comes days late, once the price has moved on: the broker's adjusted close of the
// day before tells.
func TestLateSplitDataIsToldByTheAdjustedClose(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.check("2026-12-22 10:00:00", 5_000)
	r.check("2026-12-24 10:00:00", 6_900)
	r.lot("no data", 20, 10_000, 200_000)
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.check("2026-12-24 10:01:00", 6_900)
	r.lot("the price does not tell", 20, 10_000, 200_000)
	r.store.toss = []Close{{"2026-12-21", 4_995}, {"2026-12-22", 5_000}, {"2026-12-23", 6_800}}
	r.check("2026-12-24 10:02:00", 6_900)
	r.lot("the adjusted close tells", 40, 5_000, 200_000)
}

// KRX halts a symbol for days around its split: nothing changes until it trades again.
func TestSplitAfterATradingHalt(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	drain(r.alerts)
	r.store.splits = []Split{{"A000001", "2026-12-22", 1, 5}}
	halted := r.board.quotes["A000001"]
	halted.Suspended = true
	for _, s := range []string{"2026-12-22 10:00:00", "2026-12-23 10:00:00", "2026-12-24 10:00:00"} {
		r.at(s)
		r.board.quotes["A000001"] = halted
		r.tick()
		r.want(s, 20, 10_000, 200_000)
	}
	if got := drain(r.alerts); len(got) != 0 {
		t.Fatalf("alerts = %q", got)
	}
	r.check("2026-12-28 10:00:00", 47_000)
	r.want("trading again", 4, 50_000, 200_000)
	if n := r.count(`trade_splits WHERE ex_date = '2026-12-22' AND effective > '2026-12-23'`); n != 1 {
		t.Fatalf("%d splits from the day it traded again", n)
	}
}

// A US split counts from its New York session: the trades after hours of the evening before, on the
// split's date in Seoul, are of the old shares, and a fill of the session before is too even when the
// ledger books it after the day began.
func TestUSSplitFollowsNewYork(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: weigh("ZZZZ", 0.0168)}) // 3 shares at $10
	store := &splitStore{now: func() time.Time { return r.clock }}
	store.wire(&r.cfg)
	r.cfg.Caps = map[string]float64{LimitPositionWeight: 1}
	r.restart()
	step := func(s string, price float64, ago time.Duration) {
		t.Helper()
		r.atNY(s)
		r.quote("ZZZZ", price, ago)
		r.tick()
	}
	step("2026-12-21 15:30:00", 10, time.Second)
	r.resume()
	step("2026-12-21 15:31:00", 10, time.Second)
	// The order fills in the last minute; the server sees it after 07:00 in Seoul.
	step("2026-12-21 18:30:00", 9.9, 2*time.Hour+31*time.Minute)
	store.splits = []Split{{"ZZZZ", "2026-12-22", 4, 1}}
	step("2026-12-21 19:59:00", 10.1, time.Second)
	qty := func() float64 { return held(t, r.e, "ZZZZ") }
	if qty() != 3 || r.count(`trade_splits`) != 0 || !r.e.stops("ZZZZ", "US", SideBuy) {
		t.Fatalf("after hours: %v shares, %d splits", qty(), r.count(`trade_splits`))
	}
	step("2026-12-22 10:00:00", 2.5, time.Second)
	books, err := r.e.books(context.Background())
	if l := books["core"].lots["ZZZZ"]; err != nil || l.qty != 12 || !near(l.avg(), 2.5) || qty() != 12 || len(r.intents()) != 1 {
		t.Fatalf("in the session: %+v at %v, the broker %v, %d intents", l, l.avg(), qty(), len(r.intents()))
	}
}

// The server was down over the split: the snapshot of the day before is written with that day's shares and
// price, and the days after it measure right.
func TestSnapshotOfTheDayBeforeASplit(t *testing.T) {
	r := newSplitRig(t)
	r.keep(weigh("A000001", 0.0816))
	r.startAndFill()
	r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.again()
	r.check("2026-12-22 10:00:00", 5_100)
	got, err := r.ledger.Positions(context.Background(), "2026-12-21", BrokerPaper)
	if err != nil || len(got) != 1 || got[0].Quantity != 20 || got[0].AvgPrice != 10_000 || got[0].Close != 10_200 {
		t.Fatalf("snapshot = %+v (%v)", got, err)
	}
	r.check("2026-12-23 10:00:00", 5_100)
	r.want("the day after", 40, 5_000, 200_000)
	r.money("the day after", 0, 0, 4_000)
}

// A distribution before a split is paid on the shares of its ex-date at the amount of then, which the
// store has adjusted for the split, and one after it on the new shares.
func TestDistributionsAroundASplit(t *testing.T) {
	r := newSplitRig(t)
	r.cfg.Dividends = (&distributions{list: []Dividend{{Symbol: "A000001", Date: "2026-12-22", Amount: 50}, {Symbol: "A000001", Date: "2026-12-28", Amount: 60}}}).read
	r.again()
	r.startAndFill()
	r.check("2026-12-22 10:00:00", 10_000)
	r.store.splits = []Split{{"A000001", "2026-12-23", 2, 1}}
	r.check("2026-12-23 10:00:00", 5_000)
	r.check("2026-12-24 10:00:00", 5_000)
	r.check("2026-12-28 10:00:00", 5_000)
	r.check("2026-12-30 10:00:00", 5_000)
	r.check("2027-01-05 10:00:00", 5_000)
	ds, err := r.ledger.dividends(context.Background(), BrokerPaper, "")
	if err != nil || len(ds) != 2 || ds[0].Shares != 20 || ds[0].Amount != 100 || ds[1].Shares != 40 || ds[1].Amount != 60 {
		t.Fatalf("distributions = %+v (%v)", ds, err)
	}
	r.want("after both", 40, 5_000, 200_000)
}

// Both paper books count one split, each on its own shares, and the pinned base of an adjustment splits
// with them.
func TestBooksShareASplit(t *testing.T) {
	core := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: weigh("A000001", 0.08)}}
	half := &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}}
	p := newBooksRig(t, core, core, half)
	store := &splitStore{now: func() time.Time { return p.clock }}
	store.wire(&p.cfg)
	p.restartBooks(core, half)
	p.step("2026-12-21 10:00:00", 10_000)
	if _, _, err := p.e.ApplyHalt(context.Background(), resume, p.clock); err != nil {
		t.Fatal(err)
	}
	p.step("2026-12-21 10:01:00", 10_000)
	p.step("2026-12-21 10:02:00", 9_990)
	if a, b := held(t, p.e, "A000001"), held(t, p.b, "A000001"); a != 20 || b != 10 {
		t.Fatalf("held %v and %v", a, b)
	}
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	p.step("2026-12-22 10:00:00", 5_000)
	p.step("2026-12-22 11:00:00", 5_000)
	p.restartBooks(core, half)
	p.step("2026-12-22 12:00:00", 5_000)
	if a, b, n := held(t, p.e, "A000001"), held(t, p.b, "A000001"), p.count(`trade_splits`); a != 40 || b != 20 || n != 1 {
		t.Fatalf("held %v and %v, %d splits", a, b, n)
	}
	if a, b := len(p.intentsOf(p.ledger)), len(p.intentsOf(p.lb)); a != 1 || b != 1 {
		t.Fatalf("%d and %d intents", a, b)
	}
}

// The engine asks for its holdings' data before and after their market's open, once a day each.
func TestSplitsAreAskedForAroundTheOpen(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.store.asked = nil
	for _, s := range []string{"07:00", "08:29", "08:30", "08:59", "09:00", "09:10", "09:11", "14:00", "15:30"} {
		r.check("2026-12-22 "+s+":00", 10_000)
	}
	if got := strings.Join(r.store.asked, " / "); got != "08:30 A000001 / 09:10 A000001" {
		t.Fatalf("asked %s", got)
	}
	// A symbol no sleeve reads any more is still collected while it is held.
	r.keep(nil)
	r.check("2026-12-22 15:31:00", 10_000)
	if got := r.e.Symbols(); !slices.Equal(got, []string{"A000001"}) {
		t.Fatalf("symbols = %v", got)
	}
}

// At a real broker the orders of a split symbol wait until it counts the new shares, over a restart too,
// and shares short of what a split explains are still a mismatch.
func TestLiveSplitWaitsForTheBrokersShares(t *testing.T) {
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: weigh("A000001", 0.08)})
	store := &splitStore{now: func() time.Time { return l.clock }}
	store.wire(&l.cfg)
	l.restart()
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 20, 10_000)
	next := func(s string, price float64) {
		t.Helper()
		l.at(s)
		l.fake.At(l.clock)
		l.quote("A000001", price, time.Second)
		l.step()
	}
	next("2026-12-21 10:01:00", 10_000)
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	next("2026-12-22 10:00:00", 5_000)
	shares := func() float64 {
		books, err := l.e.books(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return books["core"].held("A000001")
	}
	if shares() != 40 || !l.e.stops("A000001", "KR", SideSell) {
		t.Fatalf("%v shares", shares())
	}
	l.restart()
	next("2026-12-22 10:02:00", 5_000)
	if !l.e.Reconciled() || l.state().Halt != HaltActive || !l.e.stops("A000001", "KR", SideSell) {
		t.Fatalf("after a restart: reconciled %v, %+v", l.e.Reconciled(), l.state())
	}
	l.fake.Hold("A000001", 20)
	next("2026-12-22 10:13:00", 5_000)
	if l.e.stops("A000001", "KR", SideSell) || len(l.intents()) != 1 {
		t.Fatalf("held with the shares there, %d intents", len(l.intents()))
	}
	l.fake.Hold("A000001", -25)
	l.restart()
	next("2026-12-22 10:14:00", 5_000)
	if l.e.Reconciled() || l.state().Halt != HaltHalted {
		t.Fatalf("15 of 40 shares: reconciled %v, %+v", l.e.Reconciled(), l.state())
	}
}

// The broker's shares and average price alone show a split the ledger has no data of.
func TestBrokerSharesShowASplit(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	for _, tc := range []struct {
		shares, avg float64
		apart       bool
	}{{20, 10_000, false}, {40, 5_010, true}, {4, 50_000, true}, {1, 180_000, true}, {40, 10_000, false},
		{40, 7_500, false}, {10, 10_000, false}, {19, 10_000, false}, {0, 0, false}} {
		got, err := r.e.splitApart(context.Background(), r.clock, []Holding{{Symbol: "A000001", Currency: "KRW", Quantity: tc.shares, AvgPrice: tc.avg}})
		if err != nil || got["A000001"] != tc.apart {
			t.Errorf("%v at %v: %v (%v)", tc.shares, tc.avg, got, err)
		}
	}
}

// recounted is the paper broker with an account that counts what counts says, once it is set.
type recounted struct {
	*PaperBroker
	counts []Holding
}

func (b *recounted) Holdings(ctx context.Context) ([]Holding, error) {
	if b.counts != nil {
		return b.counts, nil
	}
	return b.PaperBroker.Holdings(ctx)
}

// recount puts the rig's engine, started anew, on a broker whose account the test counts.
func (r *splitRig) recount() *recounted {
	b := &recounted{PaperBroker: NewPaperBroker(r.db)}
	r.recountOn(b)
	return b
}

func (r *splitRig) recountOn(b *recounted) {
	e := newEngine(r.db, BookA, b, b.PaperBroker.Match, r.cfg)
	e.defaults = PaperDefaults
	r.use(e)
	r.api.engine = e
	b.PaperBroker.now = e.now
}

// The broker's account shows a reverse split first: the daily comparison and a restart's find fewer
// shares than the ledger's. That holds the symbol and halts nothing, with or without the data; once
// the split is booked the comparison passes on the new shares and the symbol trades again.
func TestDailyComparisonPassesAReverseSplit(t *testing.T) {
	split := []Split{{"A000001", "2026-12-22", 1, 10}}
	setup := func(t *testing.T) (*splitRig, *recounted) {
		r := newSplitRig(t)
		r.cfg.Sleeves[0].Strategy = weigh("A000001", 0.1) // 25 shares
		b := r.recount()
		r.startAndFill()
		drain(r.alerts)
		b.counts = []Holding{{Symbol: "A000001", Currency: "KRW", Quantity: 2, AvgPrice: 100_000}}
		return r, b
	}
	running := func(t *testing.T, r *splitRig, when string, held bool) {
		t.Helper()
		if st := r.state(); st.Halt != HaltActive || !r.e.Reconciled() || r.e.stops("A000001", "KR", SideSell) != held {
			t.Fatalf("%s: state %+v, reconciled %v, held %v", when, st, r.e.Reconciled(), r.e.stops("A000001", "KR", SideSell))
		}
	}
	before := func(r *splitRig, s string) {
		r.at(s)
		r.tick()
	}

	t.Run("the data is there", func(t *testing.T) {
		r, b := setup(t)
		// The data alone explains the shares, whatever average price the broker shows.
		b.counts[0].AvgPrice = 0
		r.store.splits = split
		before(r, "2026-12-22 07:00:00")
		before(r, "2026-12-22 07:01:00")
		running(t, r, "before the open", true)
		r.check("2026-12-22 10:00:00", 100_000)
		running(t, r, "booked", false)
		r.check("2026-12-22 16:00:00", 100_000)
		r.check("2026-12-23 07:00:00", 100_000)
		running(t, r, "the next comparison", false)
		if r.e.compared != "2026-12-23" || len(r.intents()) != 1 {
			t.Fatalf("compared %q, %d intents", r.e.compared, len(r.intents()))
		}
		if got := titles(drain(r.alerts)); strings.Contains(got, "대사 불일치") {
			t.Fatalf("alerts = %s", got)
		}
	})
	t.Run("the data comes later", func(t *testing.T) {
		r, b := setup(t)
		before(r, "2026-12-22 07:00:00")
		before(r, "2026-12-22 07:01:00")
		running(t, r, "before the open", true)
		if got := titles(drain(r.alerts)); got != "종목 주문 금지(액면분할·병합 의심)" {
			t.Fatalf("alerts = %s", got)
		}
		r.recountOn(b)
		before(r, "2026-12-22 07:02:00")
		running(t, r, "after a restart", true)
		r.check("2026-12-22 10:00:00", 100_000)
		running(t, r, "at the new price", true)
		r.money("at the new price", 0, 250, -250) // at 9,990, the last trade before
		r.check("2026-12-23 07:00:00", 100_000)
		r.check("2026-12-23 07:01:00", 100_000)
		running(t, r, "the next day", true)
		r.store.splits = split
		r.check("2026-12-23 10:00:00", 100_000)
		running(t, r, "booked", false)
		r.check("2026-12-24 07:00:00", 100_000)
		running(t, r, "the comparison after", false)
	})
	t.Run("shares sold by hand", func(t *testing.T) {
		r, b := setup(t)
		b.counts[0].AvgPrice = 10_000
		before(r, "2026-12-22 07:00:00")
		before(r, "2026-12-22 07:01:00")
		if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) {
			t.Fatalf("state %+v", st)
		}
	})
	t.Run("shares that turn out sold", func(t *testing.T) {
		r, b := setup(t)
		before(r, "2026-12-22 07:00:00")
		running(t, r, "split shaped", true)
		b.counts[0] = Holding{Symbol: "A000001", Currency: "KRW", Quantity: 3, AvgPrice: 10_000}
		for _, s := range []string{"07:10", "07:11", "07:12"} {
			before(r, "2026-12-22 "+s+":00")
		}
		if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) {
			t.Fatalf("state %+v", st)
		}
	})
}

// A stop placed before a split would sell the wrong shares at the open: it comes down as soon as the data
// is there, halted or not, and a new one follows the split holding.
func TestSplitTakesDownTheOldStop(t *testing.T) {
	s := newStopRig(t, false)
	store := &splitStore{now: func() time.Time { return s.clock }}
	store.wire(&s.cfg)
	s.want.targets = weigh("A000001", 0.08).targets
	s.restart()
	s.held()
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	s.at("2026-12-22 07:30:00")
	s.fake.At(s.clock)
	s.step()
	if n := len(s.fake.Standing()); n != 0 {
		t.Fatalf("%d stops stand before the open", n)
	}
	s.fake.Hold("A000001", 20)
	s.next("2026-12-22 10:00:00", 5_000)
	s.next("2026-12-22 10:01:00", 5_000)
	want := tosstest.Stop{Symbol: "A000001", Quantity: "40", Trigger: "4750", Price: "4655"}
	got := s.fake.Standing()
	if len(got) != 1 || got[0].Quantity != want.Quantity || got[0].Trigger != want.Trigger || got[0].Price != want.Price {
		t.Fatalf("stops = %+v, ledger %s", got, s.stages())
	}
}

// A split the book's own sales contradict is refused whole.
func TestSplitThatLeavesTooFewSharesIsRefused(t *testing.T) {
	r := newSplitRig(t)
	r.startAndFill()
	r.cfg.Sleeves[0].Strategy.(*fixedTargets).targets[0].Value = 0
	r.check("2026-12-22 10:00:00", 10_000)
	r.check("2026-12-22 10:01:00", 10_010)
	if held(t, r.e, "A000001") != 0 {
		t.Fatal("not sold")
	}
	err := r.ledger.bookSplits(context.Background(), []BookedSplit{{Split: Split{"A000001", "2026-12-22", 1, 2}, Effective: "2026-12-22",
		Price: 10_000, FX: 1, PricedAt: r.clock}}, false, r.clock)
	if err != errOversold && (err == nil || !strings.Contains(err.Error(), errOversold.Error())) || r.count(`trade_splits`) != 0 {
		t.Fatalf("err = %v, %d splits", err, r.count(`trade_splits`))
	}
}

func TestNearestRatio(t *testing.T) {
	for f, want := range map[float64]float64{2: 2, 1.9: 2, 0.5: 0.5, 0.098: 0.1, 1.5: 1.5, 1.72: 1.5, 1.75: 2, 0.57: 0.5, 50: 50, 400: 100} {
		if r := nearestRatio(f); math.Abs(r-want) > 1e-9 {
			t.Errorf("nearestRatio(%v) = %v, want %v", f, r, want)
		}
	}
}
