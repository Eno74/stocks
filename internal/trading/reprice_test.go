package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// repriceRig is a resumed paper engine whose sleeve wants 60 shares of A000001, an ETF at 10,000 won:
// two orders under the order amount limit. Its book is a tick wide, the last trade at the bid.
func repriceRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", 60)})
	r.cfg.Orderbook = func(_ context.Context, symbol string) (Orderbook, error) {
		bid := r.board.quotes[symbol].Price
		return Orderbook{At: r.clock, Bid: bid, Ask: bid + 5, BidVolume: 5_000, AskVolume: 5_000}, nil
	}
	r.restart()
	r.bond("10:00:00", 10_000)
	r.resume()
	return r
}

// bond is one check at s on 2026-12-21 with A000001 last traded at price a second before.
func (r *rig) bond(s string, price float64) {
	r.t.Helper()
	r.at("2026-12-21 " + s)
	r.quote("A000001", price, time.Second)
	q := r.board.quotes["A000001"]
	q.ETF = true
	r.board.quotes["A000001"] = q
	r.tick()
}

// orders are the intents as "side shares@price state", in order.
func (r *rig) orders() string {
	r.t.Helper()
	var out []string
	for _, in := range r.intents() {
		out = append(out, fmt.Sprintf("%s %g@%g %s", in.Side, in.Quantity, in.LimitPrice, in.State))
	}
	return strings.Join(out, ", ")
}

func (r *rig) want(when, orders string, shares float64) {
	r.t.Helper()
	if got := r.orders(); got != orders {
		r.t.Fatalf("%s: orders\n%s, want\n%s", when, got, orders)
	}
	books, err := r.e.books(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if got := books["core"].held("A000001"); got != shares {
		r.t.Fatalf("%s: holds %g shares, want %g", when, got, shares)
	}
}

// A buy whose price only creeps up rests for repriceAfter, is canceled, and goes out again at the ask
// the check after, through the same checks; once it fills the next order of the target follows, a new
// order at the last trade.
func TestRestingBuyIsPricedAgain(t *testing.T) {
	r := repriceRig(t)
	r.bond("10:01:00", 10_000)
	r.bond("10:02:00", 10_005)
	r.bond("10:30:00", 10_010)
	r.want("29 minutes later", "buy 50@10000 accepted", 0)
	r.bond("10:31:00", 10_010)
	r.want("once asked to cancel", "buy 50@10000 accepted", 0)
	r.bond("10:32:00", 10_010)
	r.want("the check after", "buy 50@10000 canceled, buy 49@10015 accepted", 0)
	in := r.intents()[1]
	var v RiskVerdict
	if err := json.Unmarshal(in.Risk, &v); err != nil || v.Outcome != RiskPass || len(v.Account.Checks) < 10 || v.Book == nil {
		t.Fatalf("the second order's checks = %s, %v", in.Risk, err)
	}
	var note string
	if err := r.db.QueryRow(`SELECT note FROM trade_signals WHERE id = ?`, in.SignalID).Scan(&note); err != nil ||
		!strings.Contains(note, `"reprice":1,"first":10000`) {
		t.Fatalf("note = %s, %v", note, err)
	}
	r.bond("10:33:00", 10_010)
	r.want("filled", "buy 50@10000 canceled, buy 49@10015 filled", 49)
	r.bond("11:02:00", 10_015)
	r.want("the rest", "buy 50@10000 canceled, buy 49@10015 filled, buy 11@10015 accepted", 49)
	r.bond("11:03:00", 10_010)
	r.want("done", "buy 50@10000 canceled, buy 49@10015 filled, buy 11@10015 filled", 60)
	r.bond("14:00:00", 10_010)
	r.want("at its target", "buy 50@10000 canceled, buy 49@10015 filled, buy 11@10015 filled", 60)
}

// The records of a check that asks the cancel and of the one that sends the next order replay as recorded.
func TestRepriceRecordsReplay(t *testing.T) {
	r := decisionRig(t)
	r.cfg.Orderbook = func(_ context.Context, symbol string) (Orderbook, error) {
		bid := r.board.quotes[symbol].Price
		return Orderbook{At: r.clock, Bid: bid, Ask: bid + 10, BidVolume: 5_000, AskVolume: 5_000}, nil
	}
	r.restart()
	step := func(s string, price float64) {
		r.at("2026-12-21 " + s)
		r.quote("A000001", price, time.Second)
		r.quote("A000002", price, time.Second)
		r.tick()
	}
	step("10:00:00", 10_000)
	r.resume()
	step("10:01:00", 10_000)
	step("10:31:00", 10_010)
	step("10:32:00", 10_010)
	canceled, placed := 0, 0
	for _, d := range r.decisions() {
		for _, target := range d.Output.Targets {
			switch rp := target.Reprice; {
			case rp == nil:
			case rp.Cancel != 0 && target.Skip == skipBusy:
				canceled++
			case target.Intent != 0 && target.Order.LimitPrice == 10_020 && rp.First == 10_000:
				placed++
			}
		}
	}
	report := r.replay(ReplayOptions{})
	for _, res := range report.Results {
		if res.Error != "" || len(res.Differs) > 0 || len(res.Leaks) > 0 {
			t.Errorf("record %d replays as %+v", res.ID, res)
		}
	}
	if canceled != 2 || placed != 2 || len(report.Results) != 6 {
		t.Fatalf("%d cancels, %d orders in their place, %d replayed: %s", canceled, placed, len(report.Results), r.orders())
	}
}

// A sell is priced again at the bid.
func TestRestingSellIsPricedAgain(t *testing.T) {
	r := repriceRig(t)
	core := r.cfg.Sleeves[0].Strategy.(*fixedTargets)
	core.targets[0].Value = 20
	r.bond("10:01:00", 10_000)
	r.bond("10:02:00", 9_995)
	core.targets[0].Value = 0
	r.bond("10:40:00", 10_000)
	r.bond("11:10:00", 9_980)
	r.bond("11:11:00", 9_980)
	r.want("priced again", "buy 20@10000 filled, sell 20@10000 canceled, sell 20@9980 accepted", 20)
	r.bond("11:12:00", 9_985)
	r.want("filled", "buy 20@10000 filled, sell 20@10000 canceled, sell 20@9980 filled", 0)
}

// A price that runs is not followed: beyond repriceBand of the first order the resting order stays, a
// price that jumps between the cancel and the new order leaves that order at the bound, and an order
// is priced again repriceMost times at most.
func TestRepriceIsBounded(t *testing.T) {
	r := repriceRig(t)
	r.bond("10:01:00", 10_000)
	r.bond("10:31:00", 10_100) // the ask is 10,105: past 1%
	r.bond("10:32:00", 10_100)
	r.want("running", "buy 50@10000 accepted", 0)
	r.bond("10:33:00", 10_050)
	r.bond("10:34:00", 10_150)
	r.want("a jump after the cancel", "buy 50@10000 canceled, buy 49@10100 accepted", 0)
	r.bond("11:30:00", 10_150)
	r.bond("11:31:00", 10_150)
	r.want("at the bound", "buy 50@10000 canceled, buy 49@10100 accepted", 0)

	r = repriceRig(t)
	r.bond("10:01:00", 10_000)
	price := 10_000.0
	for i := range 8 {
		price += 10
		m := 31 * (i + 1)
		r.bond(fmt.Sprintf("%02d:%02d:00", 10+(1+m)/60, (1+m)%60), price)
		r.bond(fmt.Sprintf("%02d:%02d:00", 10+(2+m)/60, (2+m)%60), price+5)
	}
	if got := r.intents(); len(got) != 1+repriceMost || got[repriceMost].State != StateAccepted {
		t.Fatalf("orders = %s", r.orders())
	}
}

// The resting order stays when what would replace it would not go out: the window is about to close, the
// halt state refuses buys, the day's orders near their limit, or the book holds the buy.
func TestRestingOrderStaysWithoutAReplacement(t *testing.T) {
	ctx := context.Background()
	r := repriceRig(t)
	r.bond("14:30:00", 10_000)
	r.bond("15:03:00", 10_010)
	r.bond("15:04:00", 10_010)
	r.want("before the close", "buy 50@10000 accepted", 0)

	r = repriceRig(t)
	r.bond("10:01:00", 10_000)
	if _, _, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltReducing, Reason: "made-up"}, r.clock); err != nil {
		t.Fatal(err)
	}
	r.bond("10:40:00", 10_010)
	r.bond("10:41:00", 10_010)
	r.want("reducing", "buy 50@10000 accepted", 0)

	r = repriceRig(t)
	r.bond("10:01:00", 10_000)
	if err := r.ledger.SetLimit(ctx, "", LimitDailyOrders, 2, webActor, r.clock); err != nil {
		t.Fatal(err)
	}
	r.bond("10:40:00", 10_010)
	r.bond("10:41:00", 10_010)
	r.want("near the order limit", "buy 50@10000 accepted", 0)

	r = repriceRig(t)
	r.bond("10:01:00", 10_000)
	r.e.cfg.Orderbook = func(context.Context, string) (Orderbook, error) {
		return Orderbook{At: r.clock, Bid: 10_010, Ask: 10_060, BidVolume: 5_000, AskVolume: 5_000}, nil
	}
	r.bond("10:40:00", 10_010)
	r.bond("10:41:00", 10_010)
	r.want("a wide book", "buy 50@10000 accepted", 0)
}

// racingBroker is a paper broker whose next cancel comes just after the order filled.
type racingBroker struct {
	*PaperBroker
	r *rig
}

func (b racingBroker) Cancel(ctx context.Context, id string) error {
	if _, err := b.r.db.Exec(`UPDATE paper_orders SET state = 'filled', avg_price = limit_price, filled_at = ? WHERE id = ?`,
		b.r.clock.UnixMilli(), id); err != nil {
		return err
	}
	return b.PaperBroker.Cancel(ctx, id)
}

// An order that fills just before its cancel is booked as filled, and only the target's rest is bought.
func TestFillBeatsTheCancel(t *testing.T) {
	r := repriceRig(t)
	paper := NewPaperBroker(r.db)
	e := newEngine(r.db, BookA, racingBroker{paper, r}, paper.Match, r.cfg)
	e.defaults = PaperDefaults
	r.use(e)
	paper.now = e.now
	r.bond("10:01:00", 10_000)
	r.bond("10:31:00", 10_010)
	r.bond("10:32:00", 10_010)
	r.want("filled before the cancel", "buy 50@10000 filled, buy 10@10010 accepted", 50)
	if st := r.state(); st.Halt != HaltActive {
		t.Fatalf("state = %+v", st)
	}
}

// A restart changes nothing of it: the new engine takes over an order that rests, and one whose cancel
// the ledger has not booked yet, and prices the next from the first order's price.
func TestRestartTakesOverARestingOrder(t *testing.T) {
	r := repriceRig(t)
	r.bond("10:01:00", 10_000)
	r.restart()
	r.bond("10:20:00", 10_010)
	r.want("after a restart", "buy 50@10000 accepted", 0)
	r.bond("10:31:00", 10_010)
	r.restart() // the order is canceled at the broker, not in the ledger
	r.bond("10:32:00", 10_010)
	r.want("after a restart amid the cancel", "buy 50@10000 canceled, buy 49@10015 accepted", 0)
	r.restart()
	r.bond("11:02:00", 10_030)
	r.restart()
	r.bond("11:03:00", 10_030)
	r.want("the second time", "buy 50@10000 canceled, buy 49@10015 canceled, buy 49@10035 accepted", 0)
	r.bond("11:04:00", 10_030)
	r.want("filled", "buy 50@10000 canceled, buy 49@10015 canceled, buy 49@10035 filled", 49)
	ledger, err := r.ledger.unfilled(context.Background(), BrokerPaper, dayStart(r.clock))
	if err != nil || len(ledger) != 0 {
		t.Fatalf("unfilled after a fill = %+v, %v", ledger, err)
	}
}

// The order that takes the place of an unfilled one goes before another sleeve that waited for the
// symbol meanwhile.
func TestRepricedOrderKeepsItsPlace(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.4, PositionWeight: 1, Strategy: hold("A000001", 20)},
		Sleeve{ID: "swing", Weight: 0.4, PositionWeight: 1, Strategy: hold("A000001", 10)})
	r.bond("10:00:00", 10_000)
	r.resume()
	r.bond("10:01:00", 10_000)
	r.bond("10:31:00", 10_010)
	r.bond("10:32:00", 10_010)
	got := r.intents()
	if len(got) != 2 || got[0].Sleeve != "core" || got[0].State != StateCanceled || got[1].Sleeve != "core" || got[1].LimitPrice != 10_010 {
		t.Fatalf("orders = %+v", got)
	}
}

// Both paper books price their resting orders again, each its own.
func TestBothBooksPriceAgain(t *testing.T) {
	sleeve := func(shares float64) []Sleeve {
		return []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", shares)}}
	}
	p := newBooksRig(t, sleeve(20), sleeve(30), nil)
	p.step("2026-12-21 10:00:00", 10_000)
	p.resume()
	p.step("2026-12-21 10:01:00", 10_000)
	p.step("2026-12-21 10:31:00", 10_010)
	p.step("2026-12-21 10:32:00", 10_010)
	p.step("2026-12-21 10:33:00", 10_000)
	for l, shares := range map[*Ledger]float64{p.ledger: 20, p.lb: 30} {
		got := p.intentsOf(l)
		if len(got) != 2 || got[0].State != StateCanceled || got[1].State != StateFilled || got[1].Quantity != shares ||
			got[1].LimitPrice != 10_010 {
			t.Fatalf("orders = %+v", got)
		}
	}
	if a, b := held(t, p.e, "A000001"), held(t, p.b, "A000001"); a != 20 || b != 30 {
		t.Fatalf("held %g and %g", a, b)
	}
}

// At a broker that fills orders in part, what filled before the cancel counts, also when it filled after
// the check read the order: the next order buys the rest alone, and none goes out after a whole fill.
func TestFillsBeforeTheCancelCount(t *testing.T) {
	for _, c := range []struct {
		name        string
		seen, races float64 // the shares filled before the check, and between its reads and the cancel
	}{{"booked part", 5, 0}, {"racing part", 0, 5}, {"both", 5, 5}, {"racing whole", 0, 20}} {
		t.Run(c.name, func(t *testing.T) {
			l := newLiveRig(t, core)
			race := func() {}
			l.cfg.Orderbook = func(_ context.Context, symbol string) (Orderbook, error) {
				race()
				bid := l.board.quotes[symbol].Price
				return Orderbook{At: l.clock, Bid: bid, Ask: bid + 10, BidVolume: 5_000, AskVolume: 5_000}, nil
			}
			l.restart()
			step := func(s string) {
				t.Helper()
				l.at("2026-12-21 " + s)
				l.quote("A000001", 10_010, time.Second)
				l.step()
			}
			in := l.start()
			if c.seen > 0 {
				l.fake.Fill(in.BrokerOrderID, c.seen, 10_000)
			}
			if c.races > 0 {
				race = func() {
					race = func() {}
					l.fake.Fill(in.BrokerOrderID, c.races, 10_000)
				}
			}
			step("10:30:00")
			if n := l.fake.Count("POST", "/api/v1/orders/"+in.BrokerOrderID+"/cancel"); n != 1 {
				t.Fatalf("%d cancels", n)
			}
			step("10:31:00")
			rest := 20 - c.seen - c.races
			got := l.intents()
			if rest == 0 {
				if len(got) != 1 || got[0].State != StateFilled {
					t.Fatalf("orders %s", l.orders())
				}
			} else {
				if len(got) != 2 || got[0].State != StateCanceled || got[1].State != StateAccepted || got[1].Quantity != rest ||
					got[1].LimitPrice != 10_020 || lastBody(t, l.fake)["quantity"] != fmt.Sprint(rest) {
					t.Fatalf("orders %s, sent %v", l.orders(), lastBody(t, l.fake))
				}
				l.fake.Fill(got[1].BrokerOrderID, rest, 10_020)
			}
			step("10:32:00")
			step("11:30:00")
			books, err := l.e.books(context.Background())
			if err != nil || books["core"].held("A000001") != 20 || len(l.fake.OrderIDs()) != len(got) || l.state().Halt != HaltActive {
				t.Fatalf("holds %g, %d orders at the broker, state %+v, %v", books["core"].held("A000001"), len(l.fake.OrderIDs()), l.state(), err)
			}
		})
	}
}

func TestReprice(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	lim := Limits{LimitOrderAmountKRW: 500_000}
	order := func(side string, q float64) Order {
		return Order{Symbol: "S", Market: "KR", Currency: "KRW", Side: side, OrderType: OrderLimit, Quantity: q, LimitPrice: 10_000}
	}
	top := func(bid, ask float64, age time.Duration) *Orderbook {
		return &Orderbook{At: now.Add(-age), Bid: bid, Ask: ask, BidVolume: 1, AskVolume: 1}
	}
	usd := Order{Symbol: "S", Market: "US", Currency: "USD", Side: SideBuy, OrderType: OrderLimit, Quantity: 3, LimitPrice: 100.1}
	for _, c := range []struct {
		name   string
		o      Order
		first  float64
		top    *Orderbook
		fx     float64
		price  float64
		shares float64
		within bool
	}{
		{"a buy at the ask, cut to the order amount", order(SideBuy, 50), 10_000, top(10_010, 10_015, 0), 1, 10_015, 49, true},
		{"a sell at the bid", order(SideSell, 50), 10_000, top(9_990, 9_995, 0), 1, 9_990, 50, true},
		{"no book: the last trade", order(SideBuy, 50), 9_990, nil, 1, 10_000, 50, true},
		{"an old book: the last trade", order(SideBuy, 50), 9_990, top(10_010, 10_015, 2*time.Minute), 1, 10_000, 50, true},
		{"a crossed book: the last trade", order(SideBuy, 50), 9_990, top(10_020, 10_010, 0), 1, 10_000, 50, true},
		{"a buy at the bound itself", order(SideBuy, 10), 10_000, top(10_095, 10_100, 0), 1, 10_100, 10, true},
		{"a buy past the bound", order(SideBuy, 10), 10_000, top(10_100, 10_105, 0), 1, 10_100, 10, false},
		{"a bound between ticks", order(SideBuy, 10), 10_015, top(10_200, 10_205, 0), 1, 10_115, 10, false},
		{"a sell past the bound", order(SideSell, 10), 10_015, top(9_800, 9_805, 0), 1, 9_915, 10, false},
		{"in cents", usd, 100, top(101.2, 101.3, 0), 1_400, 101, 3, false},
	} {
		q := Quote{Market: c.o.Market, Price: c.o.LimitPrice, ETF: c.o.Market == "KR"}
		got, within := reprice(c.o, c.first, q, c.top, now, c.fx, lim, lim)
		if math.Abs(got.LimitPrice-c.price) > 1e-9 || got.Quantity != c.shares || within != c.within || !got.valid() {
			t.Errorf("%s: %g@%g, within %v; want %g@%g, %v", c.name, got.Quantity, got.LimitPrice, within, c.shares, c.price, c.within)
		}
	}
	if toTick("KR", 10_115, true, math.Floor) != 10_115 || toTick("US", 101, false, math.Ceil) != 101 {
		t.Error("a price on the grid moved")
	}
}
