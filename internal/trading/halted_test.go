package trading

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

var (
	errMadeUpRead   = errors.New("made-up failure of a read")
	errMadeUpCancel = errors.New("made-up failure of a cancel")
)

// watchedBroker is the paper broker behind a connection that keeps what is asked of it and fails where
// a test says so.
type watchedBroker struct {
	*PaperBroker
	submits, cancels []string
	compared         int             // reads of the holdings
	lost             bool            // orders do not arrive and get no answer
	unread           map[string]bool // orders whose read fails
	refused          map[string]bool // orders whose cancel fails
	holdingsErr      error
	submitting       func() // called while an order is being sent
}

func (w *watchedBroker) Submit(ctx context.Context, o Order, id string) (string, error) {
	w.submits = append(w.submits, id)
	if w.submitting != nil {
		w.submitting()
	}
	if w.lost {
		return "", errors.New("made-up timeout")
	}
	return w.PaperBroker.Submit(ctx, o, id)
}

func (w *watchedBroker) Cancel(ctx context.Context, id string) error {
	w.cancels = append(w.cancels, id)
	if w.refused[id] {
		return errMadeUpCancel
	}
	return w.PaperBroker.Cancel(ctx, id)
}

func (w *watchedBroker) Order(ctx context.Context, id string) (OrderStatus, error) {
	if w.unread[id] {
		return OrderStatus{}, errMadeUpRead
	}
	return w.PaperBroker.Order(ctx, id)
}

func (w *watchedBroker) Holdings(ctx context.Context) ([]Holding, error) {
	w.compared++
	if w.holdingsErr != nil {
		return nil, w.holdingsErr
	}
	return w.PaperBroker.Holdings(ctx)
}

// watchedRig is a rig on a watchedBroker whose sleeve holds the targets.
type watchedRig struct {
	*rig
	w      *watchedBroker
	alerts *Alerts
}

func newWatchedRig(t *testing.T, targets ...Target) *watchedRig {
	t.Helper()
	r := &watchedRig{rig: newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: &fixedTargets{targets: targets}}),
		alerts: NewAlerts(func(context.Context, []byte) error { return nil }, "")}
	r.cfg.Alerts = r.alerts
	r.w = &watchedBroker{PaperBroker: NewPaperBroker(r.db), unread: map[string]bool{}, refused: map[string]bool{}}
	r.restart()
	return r
}

// restart is a new engine on the same database and broker.
func (r *watchedRig) restart() {
	e := newEngine(r.db, BookA, r.w, r.w.Match, r.cfg)
	e.defaults = PaperDefaults
	r.use(e)
	r.w.now = e.now
}

// step is one check at clock with a fresh trade of every symbol at a price that fills no order.
func (r *watchedRig) step(clock string) error {
	r.at(clock)
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.quote("ZZZZ", 10, time.Second)
	return r.e.step(context.Background())
}

func (r *watchedRig) mustStep(clock string) {
	r.t.Helper()
	if err := r.step(clock); err != nil {
		r.t.Fatalf("%s: %v", clock, err)
	}
}

// begin reconciles and resumes the engine at 10:00 on Monday 2026-12-21 and lets it decide at 10:01.
func (r *watchedRig) begin() {
	r.t.Helper()
	r.mustStep("2026-12-21 10:00:00")
	r.resume()
	r.mustStep("2026-12-21 10:01:00")
	drain(r.alerts)
}

var ownersHalt = HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}

func (r *watchedRig) halt() {
	r.t.Helper()
	if _, _, err := r.e.ApplyHalt(context.Background(), ownersHalt, r.clock); err != nil {
		r.t.Fatal(err)
	}
	drain(r.alerts)
}

// alerted counts the alerts since the last drain with this title.
func (r *watchedRig) alerted(title string) int {
	n := 0
	for _, a := range drain(r.alerts) {
		if strings.HasPrefix(a, title+": ") {
			n++
		}
	}
	return n
}

func shares(symbol string, n float64) Target {
	return Target{Symbol: symbol, Kind: TargetQuantity, Value: n}
}

// A halt asks the broker to cancel every accepted order at each check, whatever else of the check
// fails: the quotes, the rate, another order's read, its cancel or its place in the ledger.
func TestHaltCancelsWhateverElseFails(t *testing.T) {
	for name, tc := range map[string]struct {
		fail func(r *watchedRig)
		err  error // of the check
		// open are the orders the next check asks to cancel again.
		open []string
	}{
		"nothing fails":        {fail: func(*watchedRig) {}},
		"no quotes":            {fail: func(r *watchedRig) { r.board.fail = errors.New("made-up outage") }},
		"no USD/KRW rate":      {fail: func(r *watchedRig) { r.board.rateErr = errors.New("made-up outage") }},
		"an order's read":      {fail: func(r *watchedRig) { r.w.unread["1"] = true }, err: errMadeUpRead, open: []string{"1"}},
		"an order's cancel":    {fail: func(r *watchedRig) { r.w.refused["1"] = true }, err: errMadeUpCancel, open: []string{"1"}},
		"every order's cancel": {fail: func(r *watchedRig) { r.w.refused["1"], r.w.refused["2"] = true, true }, err: errMadeUpCancel, open: []string{"1", "2"}},
		"an order the ledger cannot follow": {fail: func(r *watchedRig) {
			if _, err := r.db.Exec(`UPDATE paper_orders SET quantity = 4 WHERE id = 1`); err != nil {
				r.t.Fatal(err)
			}
		}, open: []string{"1"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWatchedRig(t, shares("A000001", 5), shares("A000002", 5), shares("ZZZZ", 0))
			r.begin()
			if len(r.w.submits) != 2 || len(r.w.cancels) != 0 {
				t.Fatalf("before the halt: submits %v, cancels %v", r.w.submits, r.w.cancels)
			}
			r.halt()
			tc.fail(r)
			if err := r.step("2026-12-21 10:02:00"); !errors.Is(err, tc.err) {
				t.Fatalf("the check's error = %v, want %v", err, tc.err)
			}
			if !slices.Equal(r.w.cancels, []string{"1", "2"}) {
				t.Fatalf("cancels = %v", r.w.cancels)
			}
			r.w.cancels = nil
			if err := r.step("2026-12-21 10:03:00"); !errors.Is(err, tc.err) {
				t.Fatalf("the next check's error = %v, want %v", err, tc.err)
			}
			if !slices.Equal(r.w.cancels, tc.open) {
				t.Fatalf("cancels of the next check = %v, want %v", r.w.cancels, tc.open)
			}
			if len(r.w.submits) != 2 || r.state().Halt != HaltHalted {
				t.Fatalf("submits %v, state %+v", r.w.submits, r.state())
			}
		})
	}
}

// The check that halts for want of quotes cancels, though it read none.
func TestFeedDownHaltCancelsAtOnce(t *testing.T) {
	r := newWatchedRig(t, shares("A000001", 5))
	r.begin()
	r.board.fail = errors.New("made-up outage")
	for m := 2; r.state().Halt == HaltActive; m++ {
		if m > 30 {
			t.Fatal("no halt without quotes")
		}
		if len(r.w.cancels) != 0 {
			t.Fatalf("cancels before the halt: %v", r.w.cancels)
		}
		r.mustStep(time.Date(2026, 12, 21, 10, m, 0, 0, time.UTC).Format("2006-01-02 15:04:05"))
	}
	if st := r.state(); st.Reason != string(TriggerFeedDown) || !slices.Equal(r.w.cancels, []string{"1"}) {
		t.Fatalf("state %+v, cancels %v", st, r.w.cancels)
	}
}

// While the engine is not halted a failed read cancels nothing and orders nothing.
func TestAFailedReadWithoutAHaltHoldsOrders(t *testing.T) {
	targets := &fixedTargets{targets: []Target{shares("A000001", 5)}}
	r := newWatchedRig(t)
	r.cfg.Sleeves = []Sleeve{{ID: "core", Weight: 0.5, Strategy: targets}}
	r.restart()
	r.begin()
	targets.targets = append(targets.targets, shares("A000002", 5))
	r.w.unread["1"] = true
	if err := r.step("2026-12-21 10:02:00"); !errors.Is(err, errMadeUpRead) {
		t.Fatalf("err = %v", err)
	}
	if len(r.w.submits) != 1 || len(r.w.cancels) != 0 || r.state().Halt != HaltActive {
		t.Fatalf("submits %v, cancels %v, state %+v", r.w.submits, r.w.cancels, r.state())
	}
	r.w.unread["1"] = false
	r.mustStep("2026-12-21 10:03:00")
	if len(r.w.submits) != 2 || len(r.w.cancels) != 0 {
		t.Fatalf("once it reads: submits %v, cancels %v", r.w.submits, r.w.cancels)
	}
}

// A server that starts halted cancels nothing before its first reconciliation passed.
func TestHaltCancelsNothingBeforeTheFirstReconciliation(t *testing.T) {
	r := newWatchedRig(t, shares("A000001", 5), shares("A000002", 5))
	r.begin()
	r.halt()
	r.restart()
	r.w.unread["1"] = true
	for _, clock := range []string{"2026-12-21 10:02:00", "2026-12-21 10:03:00"} {
		if err := r.step(clock); !errors.Is(err, errMadeUpRead) {
			t.Fatalf("%s: err = %v", clock, err)
		}
	}
	if len(r.w.cancels) != 0 || r.e.Reconciled() {
		t.Fatalf("before the reconciliation: cancels %v, reconciled %v", r.w.cancels, r.e.Reconciled())
	}
	r.w.unread["1"] = false
	r.mustStep("2026-12-21 10:04:00")
	if !slices.Equal(r.w.cancels, []string{"1", "2"}) || !r.e.Reconciled() {
		t.Fatalf("after it: cancels %v, reconciled %v", r.w.cancels, r.e.Reconciled())
	}
}

// Without quotes a halt still cancels the engine's order and leaves the one a broker stop placed.
func TestHaltWithoutQuotesLeavesTheStopsOrder(t *testing.T) {
	s := newStopRig(t, true)
	stop := s.held()
	s.want.targets = append(s.want.targets, shares("A000002", 5))
	s.at("2026-12-21 10:02:00")
	s.quote("A000002", 10_000, time.Second)
	s.next("2026-12-21 10:02:00", 10_000)
	own := s.last()
	if own.Symbol != "A000002" || own.State != StateAccepted {
		t.Fatalf("the engine's order = %+v", own)
	}
	s.at("2026-12-21 10:03:00")
	s.fake.At(s.clock)
	order := s.fake.Trigger(stop.ID)
	s.next("2026-12-21 10:03:00", 9_490)
	if _, _, err := s.e.ApplyHalt(s.ctx, ownersHalt, s.clock); err != nil {
		t.Fatal(err)
	}
	s.board.fail = errors.New("made-up outage")
	s.next("2026-12-21 10:04:00", 9_490)
	s.next("2026-12-21 10:05:00", 9_490)
	cancels := func(id string) int { return s.fake.Count("POST", "/api/v1/orders/"+id+"/cancel") }
	if cancels(own.BrokerOrderID) != 1 || cancels(order) != 0 || len(s.fake.Standing()) != 0 {
		t.Fatalf("cancels: own %d, the stop's %d", cancels(own.BrokerOrderID), cancels(order))
	}
	if in := s.intent(own.ID); in.State != StateCanceled {
		t.Fatalf("the engine's order after the halt = %+v", in)
	}
}

// An order without an answer is not sent again while the engine is halted: it is stuck at once, the
// owner is told once, and neither a resume nor a restart sends it.
func TestHaltSendsNoUnansweredOrderAgain(t *testing.T) {
	for name, restart := range map[string]bool{"running": false, "restarted": true} {
		t.Run(name, func(t *testing.T) {
			r := newWatchedRig(t, shares("A000001", 5))
			r.w.lost = true
			r.begin()
			in := r.intents()[0]
			if in.State != StateUnknown || len(r.w.submits) != 1 {
				t.Fatalf("the unanswered order = %+v, submits %v", in, r.w.submits)
			}
			r.halt()
			r.w.lost = false
			if restart {
				r.restart()
			}
			r.mustStep("2026-12-21 10:02:00")
			if got := r.kinds(in.ID); r.intents()[0].State != StateStuck || got != "sent,unknown,stuck" {
				t.Fatalf("after the halt: %+v, events %s", r.intents()[0], got)
			}
			if st := r.state(); st.Halt != HaltHalted || st.Reason != ownersHalt.Reason || st.ChangedBy != ActorWeb {
				t.Fatalf("state = %+v", st)
			}
			r.mustStep("2026-12-21 10:03:00")
			if n := r.alerted("주문 결과 모름"); n != 1 {
				t.Fatalf("%d alerts", n)
			}
			r.resume()
			for _, clock := range []string{"2026-12-21 10:04:00", "2026-12-21 10:05:00", "2026-12-21 11:00:00"} {
				r.mustStep(clock)
			}
			r.restart()
			r.mustStep("2026-12-21 11:01:00")
			if len(r.w.submits) != 1 || r.count(`paper_orders`) != 0 || len(r.intents()) != 1 || r.kinds(in.ID) != "sent,unknown,stuck" ||
				r.alerted("주문 결과 모름") != 0 {
				t.Fatalf("after the resume: submits %v, intents %+v, events %s", r.w.submits, r.intents(), r.kinds(in.ID))
			}
		})
	}
}

// The halt one order's unsettled outcome calls for holds the orders after it in the same check: one
// that was sent is stuck, and one that never went out ends without a word to the owner.
func TestHaltWithinACheckSendsNothingMore(t *testing.T) {
	ctx := context.Background()
	r := newWatchedRig(t)
	r.at("2026-12-21 10:00:00")
	if err := r.ledger.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, webActor, AuditResume, r.clock); err != nil {
		t.Fatal(err)
	}
	written := func(symbol, clock string, kinds ...EventKind) int64 {
		t.Helper()
		created := r.clock
		r.at(clock)
		defer func() { r.clock = created }()
		id, err := r.ledger.RecordIntent(ctx, Intent{ClientOrderID: "c-" + symbol, Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
			Symbol: symbol, Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 5, LimitPrice: 10_000,
			ExpectedAmount: 50_000, RiskPassed: true, Risk: json.RawMessage(`{}`), CreatedAt: r.clock})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range kinds {
			if _, err := r.ledger.AppendEvent(ctx, OrderEvent{IntentID: id, At: r.clock, Kind: k}); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	old := written("A000001", "2026-12-21 09:50:00", EventSent, EventUnknown)
	sent := written("A000002", "2026-12-21 09:58:00", EventSent, EventUnknown)
	never := written("A000003", "2026-12-21 09:59:00")
	r.mustStep("2026-12-21 10:00:00")
	if len(r.w.submits) != 0 || r.kinds(old) != "sent,unknown,stuck" || r.kinds(sent) != "sent,unknown,stuck" || r.kinds(never) != "canceled" {
		t.Fatalf("submits %v, events %s / %s / %s", r.w.submits, r.kinds(old), r.kinds(sent), r.kinds(never))
	}
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerUnknownOrder) {
		t.Fatalf("state = %+v", st)
	}
	if n := r.alerted("주문 결과 모름"); n != 2 {
		t.Fatalf("%d alerts", n)
	}
}

// A halt the owner asks for while a check is sending its orders holds the ones not sent yet, though it
// is saved only once the check ends.
func TestHaltAskedDuringACheckHoldsItsNextOrders(t *testing.T) {
	r := newWatchedRig(t, shares("A000001", 5), shares("A000002", 5))
	r.mustStep("2026-12-21 10:00:00")
	r.resume()
	halted := make(chan error, 1)
	r.w.submitting = func() {
		r.w.submitting = nil
		at := r.clock
		go func() {
			_, _, err := r.e.ApplyHalt(context.Background(), ownersHalt, at)
			halted <- err
		}()
		for deadline := time.Now().Add(10 * time.Second); r.e.halting.Load() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("the halt does not wait for the check")
				return
			}
		}
	}
	r.mustStep("2026-12-21 10:01:00")
	if err := <-halted; err != nil {
		t.Fatal(err)
	}
	if got := r.intents(); len(r.w.submits) != 1 || len(got) != 1 || got[0].State != StateAccepted || r.state().Halt != HaltHalted {
		t.Fatalf("submits %v, intents %+v, state %+v", r.w.submits, got, r.state())
	}
	r.mustStep("2026-12-21 10:02:00")
	r.resume()
	r.mustStep("2026-12-21 10:03:00")
	if got := r.intents(); got[0].State != StateCanceled || len(got) != 2 || got[1].Symbol != "A000002" || got[1].State != StateAccepted {
		t.Fatalf("after the resume: %+v", got)
	}
}

// sellByHand sells n of the account's A000001 in the app: a fill the ledger does not know.
func (r *watchedRig) sellByHand(n float64) {
	r.t.Helper()
	if _, err := r.db.Exec(`INSERT INTO paper_orders (client_order_id, symbol, market, currency, side, order_type, quantity,
			limit_price, state, avg_price, filled_at, created_at)
		VALUES ('hand', 'A000001', 'KR', 'KRW', 'sell', 'limit', ?, 10000, 'filled', 10000, ?, ?)`, n, r.clock.UnixMilli(),
		r.clock.UnixMilli()); err != nil {
		r.t.Fatal(err)
	}
}

// filled is a rig that holds 20 shares of A000001 since 10:02 on Monday 2026-12-21.
func filledRig(t *testing.T) *watchedRig {
	t.Helper()
	r := newWatchedRig(t, shares("A000001", 20))
	r.begin()
	r.at("2026-12-21 10:02:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
	if got := r.intents(); len(got) != 1 || got[0].State != StateFilled || r.w.compared != 1 {
		t.Fatalf("intents %+v, %d reads of the holdings", got, r.w.compared)
	}
	return r
}

// Shares sold in the app are found without a restart: at the first check of the next trading day,
// not before. One short reading is asked again at the next check.
func TestDailyComparisonFindsSharesSoldByHand(t *testing.T) {
	r := filledRig(t)
	r.at("2026-12-21 11:00:00")
	r.sellByHand(5)
	for _, clock := range []string{"2026-12-21 11:01:00", "2026-12-21 16:30:00", "2026-12-22 03:00:00", "2026-12-22 06:59:00"} {
		r.mustStep(clock)
	}
	if st := r.state(); st.Halt != HaltActive || r.w.compared != 1 {
		t.Fatalf("before the comparison: state %+v, %d reads of the holdings", st, r.w.compared)
	}
	drain(r.alerts)
	r.mustStep("2026-12-22 07:00:00")
	r.mustStep("2026-12-22 07:01:00")
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || r.e.Reconciled() {
		t.Fatalf("after it: state %+v, reconciled %v", st, r.e.Reconciled())
	}
	if n := r.alerted("대사 불일치"); n != 1 {
		t.Fatalf("%d alerts of the mismatch", n)
	}
	if _, _, err := r.e.ApplyHalt(context.Background(), resume, r.clock); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume on a mismatch: %v", err)
	}
}

// Holdings that are short at one check and right at the next halt nothing: a broker stop's sale may
// have come between that check's reads.
func TestDailyComparisonAsksTwiceBeforeItHalts(t *testing.T) {
	r := filledRig(t)
	r.sellByHand(5)
	r.mustStep("2026-12-22 07:00:00")
	if _, err := r.db.Exec(`DELETE FROM paper_orders WHERE client_order_id = 'hand'`); err != nil {
		t.Fatal(err)
	}
	r.mustStep("2026-12-22 07:01:00")
	r.mustStep("2026-12-22 07:02:00")
	if r.w.compared != 3 || r.state().Halt != HaltActive || !r.e.Reconciled() {
		t.Fatalf("%d reads of the holdings, state %+v", r.w.compared, r.state())
	}
}

// More shares at the broker than in the ledger pass, as they do after a start.
func TestDailyComparisonPassesSharesOfTheOwners(t *testing.T) {
	r := filledRig(t)
	if _, err := r.db.Exec(`UPDATE paper_orders SET quantity = 25`); err != nil {
		t.Fatal(err)
	}
	r.mustStep("2026-12-22 07:00:00")
	if r.w.compared != 2 || r.state().Halt != HaltActive || !r.e.Reconciled() {
		t.Fatalf("%d reads of the holdings, state %+v", r.w.compared, r.state())
	}
}

// Holdings that do not read are no mismatch: they are read again, while both markets are closed, until
// the day's comparison is made, and then not before the next day. A restart compares by itself: its
// day is done, and the next one is not.
func TestDailyComparisonRetriesAndRunsOnceADay(t *testing.T) {
	r := filledRig(t)
	at := func(clock string, reads int) {
		t.Helper()
		r.mustStep(clock)
		if r.w.compared != reads || r.state().Halt != HaltActive || !r.e.Reconciled() {
			t.Fatalf("%s: %d reads of the holdings, want %d; state %+v, reconciled %v", clock, r.w.compared, reads, r.state(), r.e.Reconciled())
		}
	}
	r.w.holdingsErr = errMadeUpRead
	at("2026-12-22 07:00:00", 2)
	at("2026-12-22 07:01:00", 2)
	at("2026-12-22 07:10:00", 3)
	at("2026-12-22 10:00:00", 3) // KRX is open
	at("2026-12-22 15:35:00", 3) // and only just closed
	at("2026-12-22 15:51:00", 4)
	at("2026-12-23 00:00:00", 4) // the NYSE is open
	at("2026-12-23 06:15:00", 4)
	at("2026-12-23 06:31:00", 5)
	r.w.holdingsErr = nil
	at("2026-12-23 07:00:00", 6)
	at("2026-12-23 07:30:00", 6)
	at("2026-12-23 16:00:00", 6)
	r.restart()
	at("2026-12-24 06:40:00", 7)
	at("2026-12-24 07:00:00", 8)
	r.restart()
	at("2026-12-24 07:20:00", 9)
	at("2026-12-24 07:40:00", 9)
}

// The comparison waits while an order is in flight, whose fills the ledger may not have yet; one that
// is stuck, and stays so, does not hold it up.
func TestDailyComparisonWaitsForOrdersInFlight(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	reads := func() int { return l.fake.Count("GET", "/api/v1/holdings") }
	step := func(clock string) {
		t.Helper()
		l.at(clock)
		l.quote("A000001", 10_000, time.Second)
		l.step()
	}
	step("2026-12-22 07:00:00")
	if in = l.intent(in.ID); in.State != StateAccepted || reads() != 1 {
		t.Fatalf("with an order in flight: %+v, %d reads of the holdings", in, reads())
	}
	l.fake.Fill(in.BrokerOrderID, 20, 10_000)
	step("2026-12-22 07:01:00")
	if in = l.intent(in.ID); in.State != StateFilled || reads() != 2 || l.state().Halt != HaltActive {
		t.Fatalf("once it ended: %+v, %d reads of the holdings, state %+v", in, reads(), l.state())
	}

	r := newWatchedRig(t, shares("A000001", 5))
	r.w.lost = true
	r.begin()
	r.halt()
	r.mustStep("2026-12-21 10:02:00")
	r.mustStep("2026-12-22 07:00:00")
	if got := r.intents(); got[0].State != StateStuck || r.w.compared != 2 {
		t.Fatalf("with a stuck order: %+v, %d reads of the holdings", got, r.w.compared)
	}
}

// Toss failing to tell the holdings halts nothing either.
func TestDailyComparisonOutlastsATossOutage(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 20, 10_000)
	step := func(clock string) {
		t.Helper()
		l.at(clock)
		l.quote("A000001", 10_000, time.Second)
		l.step()
	}
	step("2026-12-21 10:01:00")
	l.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Path == "/api/v1/holdings" {
			return 500, "internal-error"
		}
		return 0, ""
	})
	step("2026-12-22 07:00:00")
	if l.fake.Count("GET", "/api/v1/holdings") < 2 || l.state().Halt != HaltActive || !l.e.Reconciled() {
		t.Fatalf("%d reads of the holdings, state %+v", l.fake.Count("GET", "/api/v1/holdings"), l.state())
	}
	l.fake.Answer(nil)
	l.fake.Hold("A000001", -5)
	step("2026-12-22 07:11:00")
	step("2026-12-22 07:12:00")
	if st := l.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) {
		t.Fatalf("with shares sold in the app: state %+v", st)
	}
}
