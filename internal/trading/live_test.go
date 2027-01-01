package trading

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/brokerapi/toss/tosstest"
)

// liveRig runs a live engine against the made-up Toss API. Its limits are caps (a live engine has no
// defaults), its market hours the holiday table's unless hours is set, and armed counts how often the
// engine built its order capability.
type liveRig struct {
	*rig
	fake   *tosstest.Server
	ctx    context.Context
	armed  int
	stream bool // let the engine follow the order stream
	hours  CalendarFunc
	asked  atomic.Int64 // reads of the market hours
}

// quiet is an adapter without its order stream: its orders, its stops and its cash.
type quiet struct {
	Adapter
	Stopper
	Casher
}

func newLiveRig(t *testing.T, sleeves ...Sleeve) *liveRig {
	t.Helper()
	l := &liveRig{rig: newRig(t, sleeves...), fake: tosstest.New(t)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	l.ctx = ctx
	l.cfg.Caps = maps.Clone(PaperDefaults)
	l.cfg.Calendar = func(ctx context.Context, market string, at time.Time) (Session, bool, error) {
		l.asked.Add(1)
		if l.hours != nil {
			return l.hours(ctx, market, at)
		}
		s, ok := OrderSession(market, at)
		return s, ok, nil
	}
	l.restart()
	return l
}

// restart builds a new live engine on the same database and a new Toss client, as a server restart does.
func (l *liveRig) restart() {
	l.t.Helper()
	l.armed = 0
	client := toss.New("made-up-id", "made-up-secret", l.fake.URL)
	e, err := NewLiveEngine(l.db, l.cfg, func() (Adapter, error) {
		l.armed++
		tr, err := client.Trader(tosstest.Account)
		if err != nil {
			return nil, err
		}
		b := NewTossBroker(tr, l.fake.WS)
		if l.stream {
			return b, nil
		}
		return quiet{b, b, b}, nil
	})
	if err != nil {
		l.t.Fatal(err)
	}
	l.use(e)
}

// step is one tick as the engine's loop runs it.
func (l *liveRig) step() {
	l.t.Helper()
	if err := l.e.step(l.ctx); err != nil {
		l.t.Fatal(err)
	}
}

func (l *liveRig) allow() {
	l.t.Helper()
	st, changed, err := l.e.AllowLive(l.ctx, LiveRequest{Actor: webActor, Reason: "made-up reason", Confirmed: true}, l.clock)
	if err != nil || !changed || st.Mode != ModeLive || st.Halt != HaltHalted {
		l.t.Fatalf("allow live = %+v, %v, %v", st, changed, err)
	}
}

// start allows live orders, lets the engine reconcile, resumes it and lets its strategy order A000001
// at 10,000 won on Monday 2026-12-21.
func (l *liveRig) start() Intent {
	l.t.Helper()
	l.at("2026-12-21 10:00:00")
	l.quote("A000001", 10_000, time.Second)
	l.allow()
	l.step()
	l.resume()
	l.step()
	got := l.intents()
	if len(got) != 1 || got[0].State != StateAccepted {
		l.t.Fatalf("intents after the start = %+v", got)
	}
	return got[0]
}

func (l *liveRig) intent(id int64) Intent {
	l.t.Helper()
	in, err := l.ledger.Intent(context.Background(), id)
	if err != nil {
		l.t.Fatal(err)
	}
	return in
}

var core = Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}

// A live engine holds no order capability and calls nothing at Toss until the owner allows live orders
// on the web; allowed, it reconciles and still waits for the resume before its first order.
func TestLiveEngineBuildsNoOrderCapabilityUntilTheOwnerAllowsIt(t *testing.T) {
	l := newLiveRig(t, core)
	ctx := context.Background()
	l.at("2026-12-21 10:00:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	l.step()
	if l.armed != 0 || len(l.fake.Requests()) != 0 || l.board.reads != 0 || !l.state().ChangedAt.IsZero() || l.e.Reconciled() {
		t.Fatalf("before the owner allowed live: armed %d, %d requests, %d quote reads, state %+v", l.armed, len(l.fake.Requests()),
			l.board.reads, l.state())
	}
	if _, _, err := l.e.ApplyHalt(ctx, resume, l.clock); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume before live is allowed: %v", err)
	}
	for _, r := range []LiveRequest{
		{Actor: webActor},
		{Actor: Actor{Kind: ActorAuto}, Confirmed: true},
		{Actor: Actor{Kind: ActorDiscord}, Confirmed: true},
	} {
		if _, changed, err := l.e.AllowLive(ctx, r, l.clock); !errors.Is(err, ErrLive) || changed {
			t.Fatalf("allow live by %+v: %v, %v", r, changed, err)
		}
	}
	l.step()
	if l.armed != 0 || len(l.fake.Requests()) != 0 {
		t.Fatal("a refused permission armed the engine")
	}

	l.allow()
	if _, changed, err := l.e.AllowLive(ctx, LiveRequest{Actor: webActor, Confirmed: true}, l.clock); err != nil || changed {
		t.Fatalf("allowing twice: %v, %v", changed, err)
	}
	audit, err := l.ledger.Audit(ctx, 10)
	if err != nil || len(audit) != 1 || audit[0].Action != AuditMode || audit[0].Actor.Kind != ActorWeb || audit[0].Actor.UserID != webActor.UserID {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	if len(l.fake.Requests()) != 0 {
		t.Fatal("allowing live called the broker")
	}

	// The next check builds the capability, reads the account and reconciles; halted, it orders nothing.
	l.step()
	l.step()
	if l.armed != 1 || !l.e.Reconciled() || l.fake.Count("GET", "/api/v1/holdings") != 1 || l.fake.Count("GET", "/api/v1/orders") != 1 ||
		l.fake.Count("POST", "/api/v1/orders") != 0 || len(l.intents()) != 0 {
		t.Fatalf("after the permission: armed %d, reconciled %v, requests %+v", l.armed, l.e.Reconciled(), l.fake.Requests())
	}
	for _, r := range l.fake.Requests() {
		if r.Path != "/oauth2/token" && r.Account != tosstest.Account {
			t.Fatalf("%s %s without the account", r.Method, r.Path)
		}
	}
	if st := l.state(); st.Mode != ModeLive || st.Halt != HaltHalted || st.ChangedBy != ActorWeb {
		t.Fatalf("state = %+v", st)
	}

	l.resume()
	l.step()
	in := l.intents()[0]
	var body struct {
		ClientOrderID string `json:"clientOrderId"`
		Quantity      string `json:"quantity"`
		Price         string `json:"price"`
	}
	reqs := l.fake.Requests()
	if err := json.Unmarshal([]byte(reqs[len(reqs)-1].Body), &body); err != nil {
		t.Fatal(err)
	}
	if in.State != StateAccepted || in.Broker != BrokerToss || in.Mode != ModeLive || in.BrokerOrderID != l.fake.OrderIDs()[0] ||
		body.ClientOrderID != in.ClientOrderID || body.Quantity != "20" || body.Price != "10000" || l.kinds(in.ID) != "sent,accepted" {
		t.Fatalf("intent = %+v, events %s, body %+v", in, l.kinds(in.ID), body)
	}
}

// A ledger the paper engine saved its mode in does not allow live: the live engine idles on it, and the
// permission halts whatever the saved halt state was.
func TestLiveEngineIdlesOnAPaperLedger(t *testing.T) {
	l := newLiveRig(t, core)
	l.at("2026-12-21 10:00:00")
	l.quote("A000001", 10_000, time.Second)
	if err := l.ledger.SetState(context.Background(), State{Mode: ModePaper, Halt: HaltActive}, Actor{Kind: ActorAuto}, AuditMode, l.clock); err != nil {
		t.Fatal(err)
	}
	l.step()
	if l.armed != 0 || len(l.fake.Requests()) != 0 || l.state().Mode != ModePaper {
		t.Fatalf("armed %d, %d requests, state %+v", l.armed, len(l.fake.Requests()), l.state())
	}
	l.allow()
	l.step()
	if st := l.state(); l.armed != 1 || st.Mode != ModeLive || st.Halt != HaltHalted || len(l.intents()) != 0 {
		t.Fatalf("armed %d, state %+v, intents %+v", l.armed, st, l.intents())
	}
}

// The ledger follows the fills Toss reports for the order, up to an order that ended with a part filled.
func TestLiveEngineBooksWhatTossReports(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 5, 9_990)
	l.at("2026-12-21 10:01:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	l.fake.Fill(in.BrokerOrderID, 15, 10_000)
	l.at("2026-12-21 10:02:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	if in = l.intent(in.ID); in.State != StateFilled || l.kinds(in.ID) != "sent,accepted,partially_filled,filled" {
		t.Fatalf("intent = %+v, events %s", in, l.kinds(in.ID))
	}
	events, err := l.ledger.Events(context.Background(), in.ID)
	if last := events[len(events)-1]; err != nil || last.FilledQuantity != 20 || last.AvgPrice != (5*9_990+15*10_000)/20.0 || last.FX != 1 {
		t.Fatalf("the fill = %+v, %v", last, err)
	}
	if len(l.fake.OrderIDs()) != 1 || l.state().Halt != HaltActive {
		t.Fatalf("orders %v, state %+v", l.fake.OrderIDs(), l.state())
	}

	// Another sleeve's order fills in part and its day ends: the intent ends with those shares.
	m := newLiveRig(t, core)
	in = m.start()
	m.fake.Fill(in.BrokerOrderID, 5, 9_990)
	m.fake.Expire(in.BrokerOrderID)
	m.at("2026-12-21 15:40:00")
	m.quote("A000001", 10_000, time.Second)
	m.step()
	if in = m.intent(in.ID); in.State != StateCanceled || m.kinds(in.ID) != "sent,accepted,canceled" || m.state().Halt != HaltActive {
		t.Fatalf("intent = %+v, events %s, state %+v", in, m.kinds(in.ID), m.state())
	}
	if events, err := m.ledger.Events(context.Background(), in.ID); err != nil || events[2].FilledQuantity != 5 || events[2].AvgPrice != 9_990 {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

// Both a failure before placement and a lost answer after placement look like a 500. Neither may
// cause another buy, even after a restart, a resume, a new trading day or a different sleeve's turn.
func TestLiveBuyWithoutAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		placed bool
	}{
		{"not placed", false},
		{"answer lost", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const symbol = "A000001"
			l := newLiveRig(t, core, Sleeve{ID: "other", Weight: 0.5, Strategy: hold(symbol, 5)})
			l.at("2026-12-21 10:00:00")
			l.quote(symbol, 10_000, time.Second)
			l.allow()
			l.step()
			l.resume()
			if tc.placed {
				l.fake.LoseAnswers(1)
			} else {
				l.fake.Answer(func(r tosstest.Request) (int, string) {
					if r.Method == http.MethodPost && r.Path == "/api/v1/orders" {
						return http.StatusInternalServerError, "internal-error"
					}
					return 0, ""
				})
			}
			l.step()
			l.fake.Answer(nil)
			in := l.intents()[0]
			if in.State != StateStuck || l.kinds(in.ID) != "sent,unknown,stuck" || l.state().Halt != HaltHalted ||
				l.state().Reason != string(TriggerUnknownOrder) || (len(l.fake.OrderIDs()) == 1) != tc.placed {
				t.Fatalf("intent = %+v, state %+v, events %s, orders %v", in, l.state(), l.kinds(in.ID), l.fake.OrderIDs())
			}

			l.at("2026-12-21 10:01:00")
			l.board.fail = errors.New("no quotes")
			l.step()
			l.board.fail = nil
			l.restart()
			l.at("2026-12-21 10:02:00")
			l.quote(symbol, 10_000, time.Second)
			l.step()
			if l.e.Reconciled() == tc.placed {
				t.Fatalf("reconciled = %v, orders %v", l.e.Reconciled(), l.fake.OrderIDs())
			}
			if tc.placed {
				id := l.fake.OrderIDs()[0]
				if l.fake.Count("POST", "/api/v1/orders/"+id+"/cancel") != 0 {
					t.Fatal("canceled an unidentified order")
				}
				l.fake.Expire(id)
			}
			l.at("2026-12-21 10:03:00")
			l.quote(symbol, 10_000, time.Second)
			l.step()
			l.resume()
			for _, at := range []string{"2026-12-21 10:45:00", "2026-12-22 10:00:00"} {
				l.at(at)
				l.quote(symbol, 10_000, time.Second)
				l.step()
			}
			if n := l.fake.Count("POST", "/api/v1/orders"); n != 1 || len(l.intents()) != 1 ||
				l.intent(in.ID).State != StateStuck || l.kinds(in.ID) != "sent,unknown,stuck" || l.state().Halt != HaltActive {
				t.Fatalf("%d order requests, intents %+v, state %+v", n, l.intents(), l.state())
			}
		})
	}
}

// The canceled first order must not make a replacement eligible again after its own answer is
// lost. Even seeing the exact share count at the broker does not book it or release the symbol.
func TestLiveReplacementBuyWithoutAnAnswer(t *testing.T) {
	l := newLiveRig(t, core)
	l.cfg.Orderbook = func(context.Context, string) (Orderbook, error) {
		return Orderbook{At: l.clock, Bid: 10_000, Ask: 10_010, BidVolume: 5_000, AskVolume: 5_000}, nil
	}
	l.restart()
	first := l.start()
	next := func() {
		l.fake.At(l.clock)
		l.quote(first.Symbol, 10_000, time.Second)
		l.step()
	}
	l.at("2026-12-21 10:40:00")
	next()
	l.fake.LoseAnswers(1)
	l.at("2026-12-21 10:41:00")
	next()
	orders := l.fake.Orders()
	if len(orders) != 2 || orders[1].Price != "10010" || l.intent(first.ID).State != StateCanceled ||
		l.fake.Count("POST", "/api/v1/orders/"+first.BrokerOrderID+"/cancel") != 1 {
		t.Fatalf("replacement orders = %+v", orders)
	}
	l.fake.Fill(orders[1].ID, 20, 10_010)
	l.restart()
	l.at("2026-12-21 10:42:00")
	next()
	l.resume()
	l.at("2026-12-21 11:30:00")
	next()
	if got := l.intents(); len(got) != 2 || got[1].State != StateStuck || got[1].BrokerOrderID != "" ||
		l.fake.Count("POST", "/api/v1/orders") != 2 || len(l.fake.Orders()) != 2 {
		t.Fatalf("intents %+v, orders %+v", got, l.fake.Orders())
	}
}

// Recover each durable boundary of a buy. Keeping an unrelated known order open tests the
// first-reconciliation rule: read it even on mismatch, but cancel it only once the books agree.
func TestLiveBuyInterruptedAtSubmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []EventKind
		placed bool
	}{
		{"before sent", nil, false},
		{"before POST", []EventKind{EventSent}, false},
		{"before accepted", []EventKind{EventSent}, true},
		{"before stuck", []EventKind{EventSent, EventUnknown}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLiveRig(t, core)
			known := l.start()
			const symbol = "A000002"
			buy := Order{Symbol: symbol, Side: SideBuy, Market: "KR", Currency: "KRW", OrderType: OrderLimit, Quantity: 5, LimitPrice: 10_000}
			id, err := l.ledger.RecordIntent(l.ctx, Intent{ClientOrderID: "interrupted", Sleeve: "core", Broker: BrokerToss, Mode: ModeLive,
				Symbol: symbol, Side: buy.Side, Market: buy.Market, Currency: buy.Currency, OrderType: buy.OrderType, Quantity: buy.Quantity,
				LimitPrice: buy.LimitPrice, ExpectedAmount: 50_000, RiskPassed: true, Risk: json.RawMessage(`{}`), CreatedAt: l.clock})
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range tc.events {
				mustEvent(t, l.ledger, OrderEvent{IntentID: id, At: l.clock, Kind: kind})
			}
			if tc.placed {
				if _, err := l.e.broker.Submit(l.ctx, buy, "interrupted"); err != nil {
					t.Fatal(err)
				}
			}
			before := l.fake.Count("POST", "/api/v1/orders")
			l.restart()
			l.at("2026-12-21 10:01:00")
			l.quote("A000001", 10_000, time.Second)
			l.quote(symbol, 10_000, time.Second)
			l.step()
			path := "/api/v1/orders/" + known.BrokerOrderID
			if l.intent(id).State != StateStuck || l.state().Halt != HaltHalted || l.e.Reconciled() == tc.placed ||
				l.fake.Count("GET", path) == 0 || l.fake.Count("GET", "/api/v1/holdings") != 2 || l.fake.Count("GET", "/api/v1/orders") != 2 {
				t.Fatalf("intent %+v, state %+v, reconciled %v", l.intent(id), l.state(), l.e.Reconciled())
			}
			if tc.placed {
				if _, _, err := l.e.ApplyHalt(l.ctx, resume, l.clock); !errors.Is(err, ErrHalt) || l.fake.Count("POST", path+"/cancel") != 0 {
					t.Fatalf("resume before reconciliation: %v", err)
				}
				r := &releaseRig{liveRig: l, stuck: l.intent(id), symbol: symbol}
				if code, _ := r.send(r.outcome(0, 0, 0)); code != http.StatusConflict {
					t.Fatalf("release while open = %d", code)
				}
				l.fake.Expire(l.fake.OrderIDs()[1])
				if code, text := r.send(r.outcome(0, 0, 0)); code != http.StatusOK || l.e.Reconciled() || l.state().Halt != HaltHalted {
					t.Fatalf("owner release before reconciliation = %d %s", code, text)
				}
			}
			for range 2 {
				l.clock = l.clock.Add(time.Minute)
				l.step()
			}
			if n := l.fake.Count("POST", "/api/v1/orders"); n != before || !l.e.Reconciled() || l.fake.Count("POST", path+"/cancel") != 1 ||
				l.intent(known.ID).State != StateCanceled || !tc.placed && l.intent(id).State != StateStuck {
				t.Fatalf("orders %d -> %d, intents %+v", before, n, l.intents())
			}
		})
	}
}

// A reduction still retries the exact sell within the broker's idempotency window.
func TestLiveSellRetriesWithItsKey(t *testing.T) {
	want := hold("A000001", 20)
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 20, 10_000)
	l.at("2026-12-21 10:01:00")
	l.quote(in.Symbol, 10_000, time.Second)
	l.step()
	want.targets[0].Value = 10
	if _, _, err := l.e.ApplyHalt(l.ctx, HaltRequest{Actor: webActor, To: HaltReducing, Reason: "reduce"}, l.clock); err != nil {
		t.Fatal(err)
	}
	l.fake.LoseAnswers(1)
	l.at("2026-12-21 10:40:00")
	l.quote(in.Symbol, 10_000, time.Second)
	l.step()
	sell := l.intents()[1]
	if sell.Side != SideSell || sell.State != StateUnknown {
		t.Fatalf("unanswered sale = %+v", sell)
	}
	l.at("2026-12-21 10:41:00")
	l.quote(in.Symbol, 10_000, time.Second)
	l.step()
	if got := l.intent(sell.ID); got.State != StateAccepted || len(l.fake.OrderIDs()) != 2 || got.BrokerOrderID != l.fake.OrderIDs()[1] ||
		l.fake.Count("POST", "/api/v1/orders") != 3 || l.state().Halt != HaltReducing {
		t.Fatalf("sale = %+v, orders %v, state %+v", got, l.fake.OrderIDs(), l.state())
	}
}

func TestLiveEngineRecordsADefiniteRefusal(t *testing.T) {
	m := newLiveRig(t, core)
	m.at("2026-12-21 10:00:00")
	m.quote("A000001", 10_000, time.Second)
	m.allow()
	m.step()
	m.resume()
	m.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Method == http.MethodPost {
			return http.StatusUnprocessableEntity, "insufficient-buying-power"
		}
		return 0, ""
	})
	m.step()
	in := m.intents()[0]
	events, err := m.ledger.Events(context.Background(), in.ID)
	if err != nil || in.State != StateRejected || len(events) != 2 || events[1].ErrorCode != "insufficient-buying-power" ||
		events[1].RequestID == "" || len(m.fake.OrderIDs()) != 0 {
		t.Fatalf("intent = %+v, events %+v, %v", in, events, err)
	}
}

// After a restart the engine builds its capability again, reads what happened to its orders while it
// was down and runs on under the saved halt state. An order or a holding it cannot account for halts it.
func TestLiveEngineReconcilesAfterARestart(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 20, 9_990)
	l.restart()
	l.at("2026-12-21 10:05:00")
	l.quote("A000001", 9_990, time.Second)
	l.step()
	if in = l.intent(in.ID); l.armed != 1 || !l.e.Reconciled() || in.State != StateFilled || l.state().Halt != HaltActive {
		t.Fatalf("after the restart: armed %d, reconciled %v, intent %+v, state %+v", l.armed, l.e.Reconciled(), in, l.state())
	}

	// The owner sold 5 of the engine's 20 shares in the app: the account holds less than the ledger.
	l.fake.Hold("A000001", -5)
	l.restart()
	l.at("2026-12-21 10:06:00")
	l.quote("A000001", 9_990, time.Second)
	l.step()
	if st := l.state(); l.e.Reconciled() || st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) {
		t.Fatalf("with shares missing: reconciled %v, state %+v", l.e.Reconciled(), st)
	}
	if _, _, err := l.e.ApplyHalt(context.Background(), resume, l.clock); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume on a mismatch: %v", err)
	}
	// Bought back, and an order of the owner's own open: still not the ledger's account.
	l.fake.Hold("A000001", 5)
	l.fake.PlaceInTheApp("A000002", "BUY", "1", "500")
	l.at("2026-12-21 10:07:00")
	l.quote("A000001", 9_990, time.Second)
	l.step()
	if l.e.Reconciled() || l.state().Halt != HaltHalted {
		t.Fatalf("with an order of the owner's: reconciled %v, state %+v", l.e.Reconciled(), l.state())
	}
	if n := l.fake.Count("POST", "/api/v1/orders"); n != 1 {
		t.Fatalf("%d orders sent", n)
	}
}

// An order the owner modified in the app is one the ledger cannot follow: the engine halts.
func TestLiveEngineHaltsOnAnOrderItCannotFollow(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	l.fake.SetStatus(in.BrokerOrderID, "MADE_UP", false)
	l.at("2026-12-21 10:01:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	if st := l.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || l.intent(in.ID).State != StateAccepted {
		t.Fatalf("state = %+v, intent %+v", st, l.intent(in.ID))
	}
}

// A halt cancels the open order at Toss.
func TestLiveHaltCancelsTheOpenOrder(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	if _, changed, err := l.e.ApplyHalt(l.ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}, l.clock); err != nil || !changed {
		t.Fatalf("halt: %v, %v", changed, err)
	}
	l.at("2026-12-21 10:01:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	if n := l.fake.Count("POST", "/api/v1/orders/"+in.BrokerOrderID+"/cancel"); n != 1 {
		t.Fatalf("%d cancels", n)
	}
	l.at("2026-12-21 10:02:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	if in = l.intent(in.ID); in.State != StateCanceled || len(l.fake.OrderIDs()) != 1 {
		t.Fatalf("intent = %+v", in)
	}
}

// A live engine lifts its own daily_stale halt as a paper one does: the halt cancels the open order at
// Toss, and once the stored daily bars are back for two checks the engine orders again.
func TestLiveEngineLiftsItsDailyStaleHalt(t *testing.T) {
	l := newLiveRig(t, core)
	bars := &storedBars{bars: map[string]Collected{"A000001": barsBack}}
	l.cfg.Collected = bars.read
	l.restart()
	in := l.start()
	step := func(clock string) {
		t.Helper()
		l.at("2026-12-21 " + clock + ":00")
		l.quote("A000001", 10_000, time.Second)
		l.step()
	}
	bars.bars["A000001"] = barsBehind
	step("10:10")
	l.wantHalt(TriggerDailyStale)
	step("10:11")
	if in = l.intent(in.ID); in.State != StateCanceled || l.fake.Count("POST", "/api/v1/orders/"+in.BrokerOrderID+"/cancel") != 1 {
		t.Fatalf("the open order under the halt = %+v", in)
	}
	bars.bars["A000001"] = barsBack
	step("10:20")
	l.wantHalt(TriggerDailyStale)
	step("10:30")
	if st := l.state(); st.Mode != ModeLive || st.Halt != HaltActive || st.Reason != "daily_stale_cleared" || st.ChangedBy != ActorAuto {
		t.Fatalf("state after the lift = %+v", st)
	}
	if n := len(l.fake.OrderIDs()); n != 1 {
		t.Fatalf("%d orders before the first check after the lift", n)
	}
	step("10:31")
	if got := l.intents(); len(got) != 2 || got[1].State != StateAccepted || len(l.fake.OrderIDs()) != 2 {
		t.Fatalf("intents after the lift = %+v, orders %v", got, l.fake.OrderIDs())
	}
}

// The order stream books a fill without waiting for the next tick, and after a lost connection the
// engine reads its orders again.
func TestLiveEngineFollowsTheOrderStream(t *testing.T) {
	l := newLiveRig(t, core)
	l.stream = true
	l.restart()
	in := l.start()
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	subscribed := func() bool { _, n := l.fake.Streams(); return n == 1 }
	wait("the order stream", subscribed)
	l.fake.Fill(in.BrokerOrderID, 5, 9_990)
	wait("the part fill", func() bool { return l.intent(in.ID).State == StatePartiallyFilled })

	// The connection is lost and the rest fills meanwhile: no event tells, the new connection's read does.
	l.fake.DropStreams()
	l.fake.Fill(in.BrokerOrderID, 15, 10_000)
	wait("the fill after the connection came back", func() bool { return l.intent(in.ID).State == StateFilled })
	if got := l.kinds(in.ID); got != "sent,accepted,partially_filled,filled" {
		t.Fatalf("events = %s", got)
	}
	if dials, _ := l.fake.Streams(); dials < 2 {
		t.Fatalf("%d stream connections", dials)
	}
}

// Live orders need Toss's own market hours to have the session open too; a paper engine only reports
// a disagreement and trades on by the holiday table.
func TestLiveEngineOrdersOnlyInTossMarketHours(t *testing.T) {
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	for name, hours := range map[string]CalendarFunc{
		"a holiday at Toss": func(context.Context, string, time.Time) (Session, bool, error) { return Session{}, false, nil },
		"hours that cannot be read": func(context.Context, string, time.Time) (Session, bool, error) {
			return Session{}, false, errors.New("made-up failure")
		},
		"a late open": func(_ context.Context, market string, at time.Time) (Session, bool, error) {
			s, _ := OrderSession(market, at)
			s.Open = s.Open.Add(time.Hour)
			return s, true, nil
		},
	} {
		l := newLiveRig(t, core)
		l.cfg.Alerts = alerts
		l.restart()
		l.hours = hours
		l.at("2026-12-21 09:30:00")
		l.quote("A000001", 10_000, time.Second)
		l.allow()
		l.step()
		l.resume()
		drain(alerts)
		l.step()
		l.at("2026-12-21 09:31:00")
		l.quote("A000001", 10_000, time.Second)
		l.step()
		if len(l.intents()) != 0 || l.fake.Count("POST", "/api/v1/orders") != 0 || l.asked.Load() != 1 || l.state().Halt != HaltActive {
			t.Fatalf("%s: intents %+v, %d reads of the hours, state %+v", name, l.intents(), l.asked.Load(), l.state())
		}
		if got := drain(alerts); len(got) != 1 {
			t.Fatalf("%s: alerts = %q", name, got)
		}
		if name != "a late open" {
			continue
		}
		// Once Toss has the session open, the order goes.
		l.at("2026-12-21 10:00:00")
		l.quote("A000001", 10_000, time.Second)
		l.step()
		if got := l.intents(); len(got) != 1 || got[0].State != StateAccepted || l.asked.Load() != 2 {
			t.Fatalf("after Toss's open: intents %+v, %d reads of the hours", got, l.asked.Load())
		}
	}

	r := newRig(t, core)
	asked := 0
	r.cfg.Calendar = func(context.Context, string, time.Time) (Session, bool, error) {
		asked++
		return Session{}, false, nil
	}
	r.restart()
	r.startAndFill()
	if got := r.intents(); len(got) != 1 || got[0].State != StateFilled || asked != 1 {
		t.Fatalf("the paper engine: intents %+v, %d reads of the hours", got, asked)
	}
}

// A live engine has no default limits: without caps nothing is decided.
func TestLiveEngineHasNoDefaultLimits(t *testing.T) {
	l := newLiveRig(t, core)
	l.cfg.Caps = nil
	l.restart()
	l.at("2026-12-21 10:00:00")
	l.quote("A000001", 10_000, time.Second)
	l.allow()
	l.step()
	l.resume()
	l.step()
	if len(l.intents()) != 0 || l.fake.Count("POST", "/api/v1/orders") != 0 {
		t.Fatalf("intents = %+v", l.intents())
	}
	if _, err := NewLiveEngine(l.db, l.cfg, nil); err == nil {
		t.Fatal("a live engine without a broker to arm")
	}
	cfg := l.cfg
	cfg.Calendar = nil
	if _, err := NewLiveEngine(l.db, cfg, func() (Adapter, error) { return nil, nil }); err == nil {
		t.Fatal("a live engine without the broker's market hours")
	}
}

// A paper engine cannot be told to allow live orders.
func TestOnlyALiveEngineAllowsLive(t *testing.T) {
	r := newRig(t, core)
	if _, changed, err := r.e.AllowLive(context.Background(), LiveRequest{Actor: webActor, Confirmed: true}, r.clock); !errors.Is(err, ErrLive) || changed {
		t.Fatalf("allow live on a paper engine: %v, %v", changed, err)
	}
	if st := r.state(); st.Mode != ModeOff || !st.ChangedAt.IsZero() {
		t.Fatalf("state = %+v", st)
	}
}

// RevokeLive takes a saved live mode back, halted; any other mode stays.
func TestRevokeLive(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.at("2026-12-21 10:00:00")
	if changed, err := r.ledger.RevokeLive(ctx, r.clock); err != nil || changed || !r.state().ChangedAt.IsZero() {
		t.Fatalf("nothing saved: %v, %v", changed, err)
	}
	if err := r.ledger.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, Actor{Kind: ActorAuto}, AuditMode, r.clock); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.ledger.RevokeLive(ctx, r.clock); err != nil || changed || r.state().Halt != HaltActive {
		t.Fatalf("paper saved: %v, %v", changed, err)
	}
	if err := r.ledger.SetState(ctx, State{Mode: ModeLive, Halt: HaltActive}, webActor, AuditMode, r.clock); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.ledger.RevokeLive(ctx, r.clock); err != nil || !changed {
		t.Fatalf("live saved: %v, %v", changed, err)
	}
	if st := r.state(); st.Mode != ModePaper || st.Halt != HaltHalted || st.ChangedBy != ActorAuto {
		t.Fatalf("state = %+v", st)
	}
	audit, err := r.ledger.Audit(ctx, 10)
	if err != nil || len(audit) != 3 || audit[0].Action != AuditMode || audit[0].Actor.Kind != ActorAuto {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
}
