package trading

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

const stopsPath = "/api/v1/conditional-orders"

// stopRig is a live rig whose engine keeps broker stops 5% under the average price and holds back
// what a stop sold for two hours. Its one sleeve wants shares of A000001.
type stopRig struct {
	*liveRig
	want *fixedTargets
}

// newStopRig is a stop rig whose stops are market orders (the account allows them) or limit orders the
// price band (2%) under their trigger.
func newStopRig(t *testing.T, market bool) *stopRig {
	t.Helper()
	want := hold("A000001", 20)
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
	l.cfg.Stop = BrokerStop{On: true, Width: 0.05, Reentry: 2 * time.Hour}
	if market {
		l.cfg.Caps[LimitMarketOrders] = 1
	}
	l.restart()
	return &stopRig{l, want}
}

// next moves the clock (the made-up Toss's too) to at, with a fresh trade of A000001 at price, and
// runs one check.
func (s *stopRig) next(at string, price float64) {
	s.t.Helper()
	s.at(at)
	s.fake.At(s.clock)
	s.quote("A000001", price, time.Second)
	s.step()
}

// bought starts the engine and fills its buy of 20 shares at 10,000 won.
func (s *stopRig) bought() {
	s.t.Helper()
	in := s.start()
	s.fake.Fill(in.BrokerOrderID, 20, 10_000)
}

// held is bought and the check after it, which places the holding's stop: that stop at Toss.
func (s *stopRig) held() tosstest.Stop {
	s.t.Helper()
	s.bought()
	s.next("2026-12-21 10:01:00", 10_000)
	standing := s.fake.Standing()
	if len(standing) != 1 {
		s.t.Fatalf("stops standing after the buy = %+v, ledger %s", s.fake.Stops(), s.stages())
	}
	return standing[0]
}

func (s *stopRig) rows() []Stop {
	s.t.Helper()
	rows, err := s.ledger.Stops(context.Background(), time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		s.t.Fatal(err)
	}
	return rows
}

// stages are the stages of the ledger's stops in order, by commas.
func (s *stopRig) stages() string {
	var out []string
	for _, r := range s.rows() {
		out = append(out, string(r.Stage))
	}
	return strings.Join(out, ",")
}

// last is the newest intent.
func (s *stopRig) last() Intent {
	s.t.Helper()
	all := s.intents()
	return all[len(all)-1]
}

// refuse makes the made-up Toss answer method on the conditional order endpoints with status and code.
func (s *stopRig) refuse(method string, status int, code string) {
	s.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Method == method && strings.HasPrefix(r.Path, stopsPath) {
			return status, code
		}
		return 0, ""
	})
}

// calls counts the requests of method to the conditional order endpoints.
func (s *stopRig) calls(method string) int {
	n := 0
	for _, r := range s.fake.Requests() {
		if r.Method == method && strings.HasPrefix(r.Path, stopsPath) {
			n++
		}
	}
	return n
}

// Each holding keeps one stop at the broker, of its shares and under its average price: placed when the
// holding appears, replaced when its shares or average change, taken down before the sleeve's own sale
// and placed again for what is left, and gone when all is sold.
func TestBrokerStopFollowsTheHolding(t *testing.T) {
	s := newStopRig(t, false)
	first := s.held()
	want := tosstest.Stop{ID: first.ID, Key: first.Key, Type: "SINGLE", Symbol: "A000001", Quantity: "20", Trigger: "9500", Price: "9310",
		OrderType: "LIMIT", Expire: "2027-06-19", Status: "WATCHING"}
	if first != want {
		t.Fatalf("the stop at the broker = %+v, want %+v", first, want)
	}
	rows := s.rows()
	if r := rows[0]; len(rows) != 1 || r.Stage != StageWatching || r.BrokerID != first.ID || r.ClientOrderID != first.Key || r.Sleeve != "core" ||
		r.Quantity != 20 || r.AvgPrice != 10_000 || r.Width != 0.05 || r.Trigger != 9_500 || r.LimitPrice != 9_310 || r.Broker != BrokerToss {
		t.Fatalf("the ledger's stop = %+v", rows)
	}
	// The stop's body confirms no high-value order and names one condition.
	for _, r := range s.fake.Requests() {
		if r.Method == http.MethodPost && r.Path == stopsPath && (strings.Contains(r.Body, "confirmHighValueOrder") || strings.Contains(r.Body, "second")) {
			t.Fatalf("stop body = %s", r.Body)
		}
	}

	// Nothing is sent while the holding stays as it is.
	s.next("2026-12-21 10:02:00", 10_100)
	if s.calls("POST") != 1 || s.calls("DELETE") != 0 || s.stages() != "watching" {
		t.Fatalf("an unchanged holding: %d placed, %d canceled, %s", s.calls("POST"), s.calls("DELETE"), s.stages())
	}

	// More shares at another price: the stop is replaced by one of the new holding's terms.
	s.want.targets[0].Value = 30
	s.next("2026-12-21 10:40:00", 10_500)
	s.fake.Fill(s.last().BrokerOrderID, 10, 10_500)
	if len(s.fake.Standing()) != 1 || s.fake.Standing()[0].ID != first.ID {
		t.Fatalf("while the buy is in flight the stop stands: %+v", s.fake.Stops())
	}
	s.next("2026-12-21 10:41:00", 10_500)
	standing := s.fake.Standing()
	if len(standing) != 1 || standing[0].Quantity != "30" || standing[0].Trigger != "9650" || standing[0].Price != "9450" ||
		!s.fake.Stops()[0].Gone || s.stages() != "canceled,watching" {
		t.Fatalf("after the second buy: %+v, ledger %s", s.fake.Stops(), s.stages())
	}

	// The sleeve sells a part itself: its stop comes down before that order goes out.
	s.want.targets[0].Value = 10
	s.next("2026-12-21 11:20:00", 10_500)
	sale := s.last()
	if sale.Side != SideSell || sale.Quantity != 20 || sale.State != StateAccepted || len(s.fake.Standing()) != 0 || s.stages() != "canceled,canceled" {
		t.Fatalf("the sale = %+v, stops %+v, ledger %s", sale, s.fake.Stops(), s.stages())
	}
	reqs := s.fake.Requests()
	down := slices.IndexFunc(reqs, func(r tosstest.Request) bool {
		return r.Method == http.MethodDelete && r.Path == stopsPath+"/"+standing[0].ID
	})
	out := slices.IndexFunc(reqs, func(r tosstest.Request) bool { return strings.Contains(r.Body, sale.ClientOrderID) })
	if down < 0 || out < down {
		t.Fatalf("the stop came down at request %d, the sale went out at %d", down, out)
	}
	// While that sale is in flight no stop stands beside it; once it ended the rest has its stop again.
	s.next("2026-12-21 11:21:00", 10_500)
	if len(s.fake.Standing()) != 0 {
		t.Fatalf("a stop beside the sleeve's own sale: %+v", s.fake.Standing())
	}
	s.fake.Fill(sale.BrokerOrderID, 20, 10_500)
	s.next("2026-12-21 11:22:00", 10_500)
	if standing = s.fake.Standing(); len(standing) != 1 || standing[0].Quantity != "10" || standing[0].Trigger != "9650" {
		t.Fatalf("after the sale: %+v", s.fake.Stops())
	}

	// All sold: the stop is canceled and none follows.
	s.want.targets[0].Value = 0
	s.next("2026-12-21 12:00:00", 10_500)
	s.fake.Fill(s.last().BrokerOrderID, 10, 10_500)
	s.next("2026-12-21 12:01:00", 10_500)
	s.next("2026-12-21 12:02:00", 10_500)
	if len(s.fake.Standing()) != 0 || s.stages() != "canceled,canceled,canceled" || s.calls("POST") != 3 || s.state().Halt != HaltActive {
		t.Fatalf("after everything is sold: %+v, ledger %s, state %+v", s.fake.Stops(), s.stages(), s.state())
	}
}

// A stop that triggers sells at the broker; the ledger books the order it placed as the sleeve's own,
// fill by fill, a halt does not cancel that order, and the sleeve does not buy back what its stop sold
// before the re-entry time is over.
func TestBrokerStopSellsAndTheLedgerBooksIt(t *testing.T) {
	ctx := context.Background()
	s := newStopRig(t, true)
	stop := s.held()
	if stop.OrderType != "MARKET" || stop.Price != "" || stop.Trigger != "9500" {
		t.Fatalf("the stop at the broker = %+v", stop)
	}
	s.at("2026-12-21 10:05:00")
	s.fake.At(s.clock)
	order := s.fake.Trigger(stop.ID)
	s.fake.Fill(order, 5, 9_490)
	s.next("2026-12-21 10:06:00", 9_490)
	row := s.rows()[0]
	if row.Stage != StageTriggered || row.OrderID != order || row.IntentID == 0 || !row.TriggeredAt.Equal(s.clock) {
		t.Fatalf("the triggered stop = %+v", row)
	}
	in := s.intent(row.IntentID)
	var verdict RiskVerdict
	if err := json.Unmarshal(in.Risk, &verdict); err != nil {
		t.Fatal(err)
	}
	if in.Sleeve != "core" || in.Side != SideSell || in.OrderType != OrderMarket || in.Quantity != 20 || in.BrokerOrderID != order ||
		in.State != StatePartiallyFilled || !in.RiskPassed || in.SignalID != 0 || s.kinds(in.ID) != "accepted,partially_filled" ||
		verdict.Stop == nil || verdict.Stop.ID != row.ID || verdict.Stop.Trigger != 9_500 || !strings.Contains(string(in.Risk), `"checks":[]`) {
		t.Fatalf("the stop's intent = %+v, events %s, risk %s", in, s.kinds(in.ID), in.Risk)
	}
	// No order of the engine's own went out for the stop, and none follows while its sale is in flight.
	if n := s.fake.Count("POST", "/api/v1/orders"); n != 1 || len(s.intents()) != 2 || len(s.fake.Standing()) != 0 {
		t.Fatalf("%d orders placed, %d intents, stops %+v", n, len(s.intents()), s.fake.Stops())
	}

	// A halt cancels the engine's open orders, not the sale of a stop.
	if _, _, err := s.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}, s.clock); err != nil {
		t.Fatal(err)
	}
	s.next("2026-12-21 10:07:00", 9_490)
	if n := s.fake.Count("POST", "/api/v1/orders/"+order+"/cancel"); n != 0 {
		t.Fatalf("the halt asked %d times to cancel the stop's order", n)
	}
	s.resume()
	s.fake.Fill(order, 15, 9_480)
	s.next("2026-12-21 10:08:00", 9_480)
	events, err := s.ledger.Events(ctx, in.ID)
	if in = s.intent(in.ID); err != nil || in.State != StateFilled || s.kinds(in.ID) != "accepted,partially_filled,filled" ||
		events[2].FilledQuantity != 20 || events[2].AvgPrice != (5*9_490+15*9_480)/20.0 {
		t.Fatalf("the filled intent = %+v, events %+v, %v", in, events, err)
	}

	// The sleeve still wants 20 shares: it buys again only after the re-entry time (two hours here).
	s.next("2026-12-21 10:50:00", 9_500)
	s.next("2026-12-21 12:05:00", 9_500)
	if len(s.intents()) != 2 || s.calls("POST") != 1 || s.state().Halt != HaltActive {
		t.Fatalf("before the re-entry time: %d intents, %d stops placed, state %+v", len(s.intents()), s.calls("POST"), s.state())
	}
	if w := s.e.watched(); w == nil || !slices.Contains(w.flagged["A000001"], FlagStopLoss) {
		t.Fatalf("the status does not name the symbol's wait: %+v", w)
	}
	s.next("2026-12-21 12:07:00", 9_500)
	if again := s.last(); len(s.intents()) != 3 || again.Side != SideBuy || again.Quantity != 20 || again.State != StateAccepted {
		t.Fatalf("after the re-entry time: %+v", s.intents())
	}
}

// A refusal of a stop is kept with Toss's code and tried again after half an hour; a stop whose answer
// is lost is sent again with its key, and settled from Toss's open stops once the key no longer answers.
func TestBrokerStopSurvivesRefusalsAndLostAnswers(t *testing.T) {
	s := newStopRig(t, false)
	s.bought()
	s.refuse(http.MethodPost, http.StatusUnprocessableEntity, "stock-restricted")
	s.next("2026-12-21 10:01:00", 10_000)
	s.next("2026-12-21 10:02:00", 10_000)
	rows := s.rows()
	if len(rows) != 1 || rows[0].Stage != StageRejected || rows[0].ErrorCode != "stock-restricted" || rows[0].RequestID == "" ||
		s.calls("POST") != 1 || s.state().Halt != HaltActive {
		t.Fatalf("a refused stop: %+v, %d sent, state %+v", rows, s.calls("POST"), s.state())
	}
	s.fake.Answer(nil)
	s.next("2026-12-21 10:20:00", 10_000)
	if s.calls("POST") != 1 {
		t.Fatal("a refused stop was tried again within half an hour")
	}
	s.next("2026-12-21 10:32:00", 10_000)
	if len(s.fake.Standing()) != 1 || s.stages() != "rejected,watching" {
		t.Fatalf("after half an hour: %+v, ledger %s", s.fake.Stops(), s.stages())
	}

	// Toss placed the stop and its answer was lost: the same key again is that stop.
	m := newStopRig(t, false)
	m.bought()
	m.fake.LoseStopAnswers(1)
	m.next("2026-12-21 10:01:00", 10_000)
	if m.stages() != "placing" || len(m.fake.Stops()) != 1 {
		t.Fatalf("after the lost answer: ledger %s, broker %+v", m.stages(), m.fake.Stops())
	}
	m.next("2026-12-21 10:02:00", 10_000)
	if row := m.rows()[0]; row.Stage != StageWatching || row.BrokerID != m.fake.Stops()[0].ID || len(m.fake.Stops()) != 1 || m.calls("POST") != 2 ||
		m.state().Halt != HaltActive {
		t.Fatalf("the stop sent again: %+v, broker %+v, state %+v", row, m.fake.Stops(), m.state())
	}

	// Every sending fails though Toss placed the first: past the resend window the stop is Toss's open
	// stop of the same terms, and it was no mismatch meanwhile.
	n := newStopRig(t, false)
	n.bought()
	n.fake.LoseStopAnswers(1)
	n.next("2026-12-21 10:01:00", 10_000)
	n.refuse(http.MethodPost, http.StatusInternalServerError, "internal-error")
	n.next("2026-12-21 10:02:00", 10_000)
	n.next("2026-12-21 10:05:00", 10_000)
	if n.stages() != "placing" || n.calls("POST") != 3 || n.state().Halt != HaltActive || !n.e.Reconciled() {
		t.Fatalf("while the stop does not settle: ledger %s, %d sent, state %+v", n.stages(), n.calls("POST"), n.state())
	}
	n.next("2026-12-21 10:10:00", 10_000)
	if row := n.rows()[0]; row.Stage != StageWatching || row.BrokerID != n.fake.Stops()[0].ID || n.calls("POST") != 3 || len(n.fake.Stops()) != 1 {
		t.Fatalf("past the resend window: %+v, %d sent, broker %+v", row, n.calls("POST"), n.fake.Stops())
	}

	// A stop that never reached Toss ends unplaced; another follows after half an hour.
	p := newStopRig(t, false)
	p.bought()
	p.refuse(http.MethodPost, http.StatusBadGateway, "")
	p.next("2026-12-21 10:01:00", 10_000)
	p.next("2026-12-21 10:10:00", 10_000)
	if row := p.rows()[0]; row.Stage != StageRejected || row.ErrorCode != rejectUnplaced || len(p.fake.Stops()) != 0 || p.state().Halt != HaltActive {
		t.Fatalf("a stop that was never placed: %+v, broker %+v", row, p.fake.Stops())
	}
	p.fake.Answer(nil)
	p.next("2026-12-21 10:45:00", 10_000)
	if len(p.fake.Standing()) != 1 || p.stages() != "rejected,watching" {
		t.Fatalf("after half an hour: %+v, ledger %s", p.fake.Stops(), p.stages())
	}
}

// No stop is placed for a holding that trades at its stop's trigger or below already, nor while the
// engine is halted; a stop canceled in the app is placed again; a conditional order the ledger does
// not know halts the engine.
func TestBrokerStopWaitsBelowItsLineAndHaltsOnAStranger(t *testing.T) {
	ctx := context.Background()
	s := newStopRig(t, false)
	s.bought()
	s.next("2026-12-21 10:01:00", 9_500)
	s.next("2026-12-21 10:02:00", 9_400)
	if s.calls("POST") != 0 || s.stages() != "" || s.state().Halt != HaltActive {
		t.Fatalf("at or below the trigger: %d stops sent, ledger %s", s.calls("POST"), s.stages())
	}
	// Halted, the engine places none either, though the price is back above the line.
	if _, _, err := s.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}, s.clock); err != nil {
		t.Fatal(err)
	}
	s.next("2026-12-21 10:03:00", 9_800)
	if s.calls("POST") != 0 {
		t.Fatal("a halted engine placed a stop")
	}
	s.resume()
	s.next("2026-12-21 10:04:00", 9_800)
	standing := s.fake.Standing()
	if len(standing) != 1 || standing[0].Trigger != "9500" {
		t.Fatalf("back above the line: %+v", s.fake.Stops())
	}

	// A halt leaves the stop standing.
	if _, _, err := s.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}, s.clock); err != nil {
		t.Fatal(err)
	}
	s.next("2026-12-21 10:05:00", 9_800)
	if len(s.fake.Standing()) != 1 || s.calls("DELETE") != 0 {
		t.Fatalf("a halt took the stop down: %+v", s.fake.Stops())
	}
	s.resume()

	// The owner cancels it in the app: the ledger ends it as gone and places another.
	s.fake.CancelStopInTheApp(standing[0].ID)
	s.next("2026-12-21 10:06:00", 9_800)
	if again := s.fake.Standing(); len(again) != 1 || again[0].ID == standing[0].ID || s.stages() != "gone,watching" {
		t.Fatalf("after the cancel in the app: %+v, ledger %s", s.fake.Stops(), s.stages())
	}

	// A conditional order of the symbol the ledger never placed could sell the bot's shares: a mismatch.
	s.fake.PlaceStopInTheApp("OCO", "A000001", "20", "9000")
	s.next("2026-12-21 10:07:00", 9_800)
	if st := s.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || s.e.Reconciled() || len(s.fake.Standing()) != 2 {
		t.Fatalf("a stranger's conditional order: state %+v, reconciled %v, stops %+v", st, s.e.Reconciled(), s.fake.Stops())
	}
}

// Toss cancels a stop that placed its order a moment before and keeps the order: the engine finds that
// order after its cancel, books the stop as triggered and does not send its own sale.
func TestBrokerStopThatFiredFirstIsBookedNotCanceled(t *testing.T) {
	s := newStopRig(t, true)
	stop := s.held()
	s.at("2026-12-21 10:05:00")
	s.fake.At(s.clock)
	order := s.fake.Trigger(stop.ID)
	clear, err := s.e.clearStop(s.ctx, s.clock, "core", "A000001", 0)
	if err != nil || clear {
		t.Fatalf("clearing a stop that fired first: %v, %v", clear, err)
	}
	row := s.rows()[0]
	if row.Stage != StageTriggered || row.OrderID != order || row.IntentID == 0 || s.calls("DELETE") != 1 {
		t.Fatalf("the stop = %+v, %d cancels", row, s.calls("DELETE"))
	}
	s.fake.Fill(order, 20, 9_490)
	s.want.targets[0].Value = 0
	s.next("2026-12-21 10:06:00", 9_490)
	if in := s.intent(row.IntentID); in.State != StateFilled || in.BrokerOrderID != order || len(s.intents()) != 2 ||
		s.fake.Count("POST", "/api/v1/orders") != 1 || s.state().Halt != HaltActive {
		t.Fatalf("the stop's intent = %+v, %d intents, state %+v", in, len(s.intents()), s.state())
	}

	// A sell order of the symbol nobody can place for the stop is a mismatch, not the stop's order.
	m := newStopRig(t, true)
	stop = m.held()
	m.at("2026-12-21 10:05:00")
	m.fake.At(m.clock)
	m.fake.PlaceInTheApp("A000001", "SELL", "7", "9900")
	m.fake.CancelStopInTheApp(stop.ID)
	m.next("2026-12-21 10:06:00", 10_000)
	if st := m.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || m.stages() != "watching" {
		t.Fatalf("an unknown sale beside a vanished stop: state %+v, ledger %s", st, m.stages())
	}
}

// A stop that fired while the server was down is booked when it starts again, before the holdings are
// compared: the start reconciles and the engine runs on.
func TestBrokerStopThatFiredWhileTheServerWasDownIsBookedAtTheStart(t *testing.T) {
	s := newStopRig(t, true)
	stop := s.held()
	s.at("2026-12-21 13:00:00")
	s.fake.At(s.clock)
	order := s.fake.Trigger(stop.ID)
	s.fake.Fill(order, 20, 9_480)
	s.restart()
	s.next("2026-12-21 13:30:00", 9_480)
	row := s.rows()[0]
	if !s.e.Reconciled() || s.state().Halt != HaltActive || row.Stage != StageTriggered || row.IntentID == 0 {
		t.Fatalf("after the restart: reconciled %v, state %+v, stop %+v", s.e.Reconciled(), s.state(), row)
	}
	if in := s.intent(row.IntentID); in.State != StateFilled || s.kinds(in.ID) != "accepted,filled" || len(s.intents()) != 2 ||
		len(s.fake.Standing()) != 0 {
		t.Fatalf("the stop's intent = %+v, events %s, %d intents", in, s.kinds(in.ID), len(s.intents()))
	}
}

// The sleeve's own sale waits while the cancel of its stop does not settle.
func TestSaleWaitsForItsStopToComeDown(t *testing.T) {
	s := newStopRig(t, false)
	s.held()
	s.want.targets[0].Value = 0
	s.refuse(http.MethodDelete, http.StatusInternalServerError, "internal-error")
	s.next("2026-12-21 10:40:00", 10_000)
	if len(s.intents()) != 1 || s.stages() != "canceling" || len(s.fake.Standing()) != 1 {
		t.Fatalf("while the cancel does not settle: %d intents, ledger %s, broker %+v", len(s.intents()), s.stages(), s.fake.Stops())
	}
	s.fake.Answer(nil)
	s.next("2026-12-21 10:41:00", 10_000)
	if sale := s.last(); len(s.intents()) != 2 || sale.Side != SideSell || sale.Quantity != 20 || sale.State != StateAccepted ||
		s.stages() != "canceled" || len(s.fake.Standing()) != 0 {
		t.Fatalf("once it settled: %+v, ledger %s, broker %+v", s.intents(), s.stages(), s.fake.Stops())
	}
}

// Without the flag a live engine calls no conditional order endpoint, a paper engine keeps no stop
// with it, and a live engine started without it takes down the stops the ledger still has.
func TestBrokerStopIsOffUnlessOnAndLive(t *testing.T) {
	want := hold("A000001", 20)
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
	in := l.start()
	l.fake.Fill(in.BrokerOrderID, 20, 10_000)
	l.at("2026-12-21 10:01:00")
	l.quote("A000001", 10_000, time.Second)
	l.step()
	for _, r := range l.fake.Requests() {
		if strings.HasPrefix(r.Path, stopsPath) {
			t.Fatalf("a live engine without the flag sent %s %s", r.Method, r.Path)
		}
	}
	if n := l.count("trade_stops"); n != 0 {
		t.Fatalf("%d stops in the ledger", n)
	}

	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.cfg.Stop = BrokerStop{On: true, Width: 0.05, Reentry: time.Hour}
	r.restart()
	r.startAndFill()
	if n, held := r.count("trade_stops"), r.count("trade_intents WHERE state = 'filled'"); n != 0 || held != 1 {
		t.Fatalf("a paper engine with the flag: %d stops, %d filled intents", n, held)
	}

	s := newStopRig(t, false)
	s.held()
	s.cfg.Stop = BrokerStop{}
	s.restart()
	s.next("2026-12-21 10:30:00", 10_000)
	if len(s.fake.Standing()) != 0 || s.stages() != "canceled" || !s.e.Reconciled() || s.state().Halt != HaltActive {
		t.Fatalf("started without the flag: broker %+v, ledger %s, state %+v", s.fake.Stops(), s.stages(), s.state())
	}
	reads := s.calls("GET")
	s.next("2026-12-21 10:31:00", 10_000)
	if s.calls("GET") != reads || s.calls("POST") != 1 {
		t.Fatalf("with nothing left the engine still read the conditional orders: %d reads", s.calls("GET")-reads)
	}
}

func TestBrokerStopFromEnv(t *testing.T) {
	for _, c := range []struct {
		flag, width, days string
		want              BrokerStop
		problems          int
	}{
		{want: BrokerStop{}},
		{flag: "off", width: "0.2", want: BrokerStop{}},
		{flag: "on", want: BrokerStop{}, problems: 1},
		{flag: "on", width: "0.2", want: BrokerStop{On: true, Width: 0.2, Reentry: 30 * 24 * time.Hour}},
		{flag: "ON", width: "0.15", days: "0", want: BrokerStop{On: true, Width: 0.15}},
		{flag: "on", width: "0.15", days: "7", want: BrokerStop{On: true, Width: 0.15, Reentry: 7 * 24 * time.Hour}},
		{flag: "on", width: "0.15", days: "-1", want: BrokerStop{On: true, Width: 0.15, Reentry: 30 * 24 * time.Hour}, problems: 1},
		{flag: "on", width: "20", want: BrokerStop{}, problems: 1},
		{flag: "on", width: "0", want: BrokerStop{}, problems: 1},
		{flag: "yes", width: "0.2", want: BrokerStop{}, problems: 1},
	} {
		t.Setenv("STOCKS_TRADING_BROKER_STOP", c.flag)
		t.Setenv("STOCKS_TRADING_BROKER_STOP_WIDTH", c.width)
		t.Setenv("STOCKS_TRADING_BROKER_STOP_REENTRY_DAYS", c.days)
		got, problems := BrokerStopFromEnv()
		if got != c.want || len(problems) != c.problems {
			t.Errorf("%+v: %+v, %v", c, got, problems)
		}
		for _, p := range problems {
			if strings.ContainsAny(p, "=") || !strings.HasPrefix(p, "STOCKS_TRADING_BROKER_STOP") {
				t.Errorf("problem %q does not name its variable alone", p)
			}
		}
	}
}

// The stop's prices sit on the tick, below the average by the width, and its order is the one the
// account's limits allow: a market order, or a limit order the price band under the trigger.
func TestStopTerms(t *testing.T) {
	limit, market := Limits{LimitPriceBand: 0.02}, Limits{LimitPriceBand: 0.02, LimitMarketOrders: 1}
	for _, c := range []struct {
		avg, width     float64
		q              Quote
		account        Limits
		trigger, price float64
		ok             bool
	}{
		{10_000, 0.05, Quote{Market: "KR"}, limit, 9_500, 9_310, true},
		{10_333.333333333334, 0.1, Quote{Market: "KR"}, limit, 9_300, 9_110, true},
		{21_457, 0.2, Quote{Market: "KR", ETF: true}, limit, 17_165, 16_820, true},
		{21_457, 0.2, Quote{Market: "KR"}, limit, 17_160, 16_810, true},
		{153_200, 0.15, Quote{Market: "KR"}, market, 130_200, 0, true},
		{123.456, 0.1, Quote{Market: "US"}, limit, 111.11, 108.88, true},
		{10_000, 0.05, Quote{Market: "KR"}, Limits{}, 0, 0, false},
		{0, 0.05, Quote{Market: "KR"}, market, 0, 0, false},
	} {
		trigger, price, ok := stopTerms(c.avg, c.width, c.q, c.account)
		if ok != c.ok || !samePrice(trigger, c.trigger) || !samePrice(price, c.price) {
			t.Errorf("stopTerms(%v, %v, %+v) = %v, %v, %v; want %v, %v, %v", c.avg, c.width, c.q, trigger, price, ok, c.trigger, c.price, c.ok)
		}
	}
}
