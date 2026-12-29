package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
)

// board is a made-up market: quotes by symbol and the USD/KRW rate, and the errors their reads fail
// with (nil: they read).
type board struct {
	quotes  map[string]Quote
	usdkrw  float64
	reads   int
	fail    error
	rateErr error
}

func (b *board) read(_ context.Context, symbols []string) (map[string]Quote, error) {
	b.reads++
	if b.fail != nil {
		return nil, b.fail
	}
	out := map[string]Quote{}
	for _, s := range symbols {
		if q, ok := b.quotes[s]; ok {
			out[s] = q
		}
	}
	return out, nil
}

func (b *board) rate(context.Context) (float64, error) { return b.usdkrw, b.rateErr }

// fixedTargets is the test strategy: the same targets whatever the snapshot.
type fixedTargets struct{ targets []Target }

func (s *fixedTargets) Name() string { return "fixed" }
func (s *fixedTargets) Version() int { return 1 }
func (s *fixedTargets) Symbols() []string {
	var out []string
	for _, t := range s.targets {
		out = append(out, t.Symbol)
	}
	return out
}
func (s *fixedTargets) Decide(Snapshot) Decision { return Decision{Targets: slices.Clone(s.targets)} }

func hold(symbol string, shares float64) *fixedTargets {
	return &fixedTargets{targets: []Target{{Symbol: symbol, Kind: TargetQuantity, Value: shares}}}
}

// rig runs a paper engine on a fresh database, a made-up market and a clock of its own.
type rig struct {
	t      *testing.T
	db     *sql.DB
	ledger *Ledger
	e      *Engine
	board  *board
	cfg    Config
	clock  time.Time
	ids    int
}

func newRig(t *testing.T, sleeves ...Sleeve) *rig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &rig{t: t, db: db, ledger: NewLedger(db), board: &board{quotes: map[string]Quote{}, usdkrw: 1_400}}
	r.cfg = Config{Quotes: r.board.read, USDKRW: r.board.rate, Sleeves: sleeves,
		Universe: map[string]bool{"A000001": true, "A000002": true, "ZZZZ": true}}
	r.restart()
	return r
}

// restart builds a new engine on the same database, as a server restart does.
func (r *rig) restart() {
	r.t.Helper()
	e, err := NewPaperEngine(r.db, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.use(e)
}

func (r *rig) use(e *Engine) {
	e.now = func() time.Time { return r.clock }
	e.newID = func() string { r.ids++; return fmt.Sprintf("c-%d", r.ids) }
	r.e = e
}

func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04:05", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (r *rig) at(s string)   { r.clock = at(r.t, shared.Seoul, s) }
func (r *rig) atNY(s string) { r.clock = at(r.t, shared.NewYork, s) }

// quote sets the latest trade of symbol at price, ago before the clock. ZZZZ trades in New York.
func (r *rig) quote(symbol string, price float64, ago time.Duration) {
	q := Quote{Market: "KR", Currency: "KRW", Price: price, At: r.clock.Add(-ago)}
	if symbol == "ZZZZ" {
		q.Market, q.Currency = "US", "USD"
	}
	r.board.quotes[symbol] = q
}

func (r *rig) tick() {
	r.t.Helper()
	if err := r.e.tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

var resume = HaltRequest{Actor: webActor, To: HaltActive, Confirmed: true}

func (r *rig) resume() {
	r.t.Helper()
	if _, changed, err := r.e.ApplyHalt(context.Background(), resume, r.clock); err != nil || !changed {
		r.t.Fatalf("resume: changed %v, err %v", changed, err)
	}
}

func (r *rig) state() State {
	r.t.Helper()
	st, err := r.ledger.State(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

func (r *rig) intents() []Intent {
	r.t.Helper()
	got, err := r.ledger.Intents(context.Background(), time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) kinds(id int64) string {
	r.t.Helper()
	events, err := r.ledger.Events(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		out = append(out, string(e.Kind))
	}
	return strings.Join(out, ",")
}

func (r *rig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(`SELECT count(*) FROM `+query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// startAndFill starts the engine on Monday 2026-12-21, resumes it, and lets the strategy's buy of
// A000001 at 10,000 won fill by 10:02.
func (r *rig) startAndFill() {
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.at("2026-12-21 10:02:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
}

func TestPaperEngineTradesBehindTheGate(t *testing.T) {
	ctx := context.Background()
	core := hold("A000001", 20)
	core.targets[0].Evidence = map[string]float64{"close": 10_000}
	r := newRig(t, Sleeve{ID: "core", Weight: 0.55, Strategy: core}, Sleeve{ID: "cash", Weight: 0.25})

	r.at("2026-12-21 10:00:00")
	if _, _, err := r.e.ApplyHalt(ctx, resume, r.clock); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume before the reconciliation: err = %v", err)
	}
	r.quote("A000001", 10_000, 2*time.Second)
	r.tick()
	if st := r.state(); st.Mode != ModePaper || st.Halt != HaltHalted || st.ChangedBy != ActorAuto {
		t.Fatalf("first start = %+v", st)
	}
	if got := r.intents(); len(got) != 0 {
		t.Fatalf("a halted engine decided %+v", got)
	}

	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, 2*time.Second)
	r.tick()
	got := r.intents()
	if len(got) != 1 {
		t.Fatalf("intents = %+v", got)
	}
	in := got[0]
	if in.Sleeve != "core" || in.Side != SideBuy || in.Quantity != 20 || in.LimitPrice != 10_000 || in.State != StateAccepted ||
		in.BrokerOrderID != "1" || in.ExpectedAmount != 200_000 || r.kinds(in.ID) != "sent,accepted" {
		t.Fatalf("intent = %+v, events %s", in, r.kinds(in.ID))
	}
	var v RiskVerdict
	if err := json.Unmarshal(in.Risk, &v); err != nil || v.Outcome != RiskPass || v.Sleeve.Outcome != RiskPass || v.Account.Outcome != RiskPass {
		t.Fatalf("risk = %s, %v", in.Risk, err)
	}
	signals, err := r.ledger.Signals(ctx, r.clock, r.clock.Add(time.Second))
	if err != nil || len(signals) != 1 || signals[0].ID != in.SignalID || signals[0].Sleeve != "core" || signals[0].Strategy != "fixed" ||
		string(signals[0].Evidence) != `{"close":10000}` {
		t.Fatalf("signals = %+v, %v", signals, err)
	}

	// A trade at the limit leaves the order open; one through it fills it whole at the limit.
	r.at("2026-12-21 10:02:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	if got := r.intents(); got[0].State != StateAccepted {
		t.Fatalf("filled at the limit: %+v", got[0])
	}
	r.at("2026-12-21 10:03:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
	events, err := r.ledger.Events(ctx, in.ID)
	if err != nil || r.kinds(in.ID) != "sent,accepted,filled" {
		t.Fatalf("events = %s, %v", r.kinds(in.ID), err)
	}
	if last := events[len(events)-1]; last.FilledQuantity != 20 || last.AvgPrice != 10_000 || last.FX != 1 || last.Sleeve != "core" {
		t.Fatalf("fill = %+v", last)
	}

	// The target is met: nothing more. A restart reconciles and runs under the saved state at once.
	r.at("2026-12-21 10:40:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
	if got := r.intents(); len(got) != 1 {
		t.Fatalf("intents with the target met = %+v", got)
	}
	core.targets[0].Value = 30
	r.restart()
	r.at("2026-12-21 10:41:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
	if got := r.intents(); len(got) != 2 || got[1].Quantity != 10 || got[1].LimitPrice != 9_990 || got[1].State != StateAccepted {
		t.Fatalf("intents after the restart = %+v", got)
	}
}

func TestReconcileMismatchHalts(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.startAndFill()

	// The paper broker lost the fill: the ledger's 20 shares are not there.
	if _, err := r.db.Exec(`UPDATE paper_orders SET state = 'canceled', avg_price = NULL, filled_at = NULL`); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.at("2026-12-21 10:05:00")
	r.tick()
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || st.ChangedBy != ActorAuto {
		t.Fatalf("state after the mismatch = %+v", st)
	}
	if _, _, err := r.e.ApplyHalt(ctx, resume, r.clock); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume on a mismatch: err = %v", err)
	}

	// Put right, the broker reconciles; the engine stays halted until the owner resumes.
	if _, err := r.db.Exec(`UPDATE paper_orders SET state = 'filled', avg_price = 10000, filled_at = ?`, r.clock.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	r.at("2026-12-21 10:06:00")
	r.tick()
	if st := r.state(); st.Halt != HaltHalted {
		t.Fatalf("state after the reconciliation = %+v", st)
	}
	r.resume()

	// An open order the ledger does not know is a mismatch too.
	if _, err := r.db.Exec(`INSERT INTO paper_orders (client_order_id, symbol, market, currency, side, order_type, quantity,
			limit_price, state, created_at)
		VALUES ('stray', 'A000002', 'KR', 'KRW', 'buy', 'limit', 1, 100, 'open', ?)`, r.clock.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.at("2026-12-21 10:07:00")
	r.quote("A000001", 9_990, time.Second)
	r.tick()
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) {
		t.Fatalf("state with a stray order = %+v", st)
	}
	if got := r.intents(); len(got) != 1 {
		t.Fatalf("intents = %+v", got)
	}
}

// Without caps or defaults nothing is decided; with only some set, the rejection is written once per
// retryRejected and never sent.
func TestUnsetLimitsBlockOrders(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 1, Strategy: hold("A000001", 20)})
	r.e.defaults = nil
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
	for _, at := range []string{"2026-12-21 10:01:00", "2026-12-21 12:00:00", "2026-12-21 14:59:00"} {
		r.at(at)
		r.quote("A000001", 10_000, time.Second)
		r.tick()
	}
	if got := r.intents(); len(got) != 0 {
		t.Fatalf("intents without limits = %+v", got)
	}

	r.e.cfg.Caps = map[string]float64{LimitWindowOpenMin: 5, LimitWindowCloseMin: 15}
	tickAt := func(at string, want int) {
		t.Helper()
		r.at(at)
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != want {
			t.Fatalf("%s: %d intents, want %d", at, len(got), want)
		}
	}
	tickAt("2026-12-22 10:00:00", 1)
	tickAt("2026-12-22 10:20:00", 1)
	tickAt("2026-12-22 10:31:00", 2)
	for _, in := range r.intents() {
		var v RiskVerdict
		if err := json.Unmarshal(in.Risk, &v); err != nil || in.State != StateRejected || in.RiskPassed || in.Quantity != 20 ||
			v.Outcome != RiskReject || v.Escalate != "" {
			t.Fatalf("intent = %+v, risk %s", in, in.Risk)
		}
	}
	if n := r.count(`paper_orders`); n != 0 || r.state().Halt != HaltActive {
		t.Fatalf("%d paper orders, state %+v", n, r.state())
	}
}

// flakyBroker is the paper broker behind a connection whose answers can be lost.
type flakyBroker struct {
	*PaperBroker
	fail    bool
	submits []string
}

func (f *flakyBroker) Submit(ctx context.Context, o Order, id string) (string, error) {
	f.submits = append(f.submits, id)
	if f.fail {
		return "", errors.New("made-up timeout")
	}
	return f.PaperBroker.Submit(ctx, o, id)
}

func flakyRig(t *testing.T) (*rig, *flakyBroker) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	paper := NewPaperBroker(r.db)
	f := &flakyBroker{PaperBroker: paper, fail: true}
	e := newEngine(r.db, BookA, f, paper.Match, r.cfg)
	e.defaults = PaperDefaults
	r.use(e)
	paper.now = e.now
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	return r, f
}

func TestUnknownOutcomeIsSentAgain(t *testing.T) {
	r, f := flakyRig(t)
	in := r.intents()[0]
	if in.State != StateUnknown || r.kinds(in.ID) != "sent,unknown" {
		t.Fatalf("intent = %+v, events %s", in, r.kinds(in.ID))
	}
	r.at("2026-12-21 10:02:00")
	r.tick()
	f.fail = false
	r.at("2026-12-21 10:05:00")
	r.tick()
	in = r.intents()[0]
	if in.State != StateAccepted || r.kinds(in.ID) != "sent,unknown,sent,sent,accepted" ||
		!slices.Equal(f.submits, []string{in.ClientOrderID, in.ClientOrderID, in.ClientOrderID}) || r.count(`paper_orders`) != 1 {
		t.Fatalf("intent = %+v, events %s, submits %v", in, r.kinds(in.ID), f.submits)
	}
	if st := r.state(); st.Halt != HaltActive {
		t.Fatalf("state = %+v", st)
	}
}

func TestUnsettledOutcomeIsStuckAndHalts(t *testing.T) {
	r, f := flakyRig(t)
	r.at("2026-12-21 10:12:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	in := r.intents()[0]
	if in.State != StateStuck || r.kinds(in.ID) != "sent,unknown,stuck" || len(f.submits) != 1 {
		t.Fatalf("intent = %+v, events %s, submits %v", in, r.kinds(in.ID), f.submits)
	}
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerUnknownOrder) {
		t.Fatalf("state = %+v", st)
	}
	r.at("2026-12-21 10:13:00")
	r.tick()
	if got := r.intents(); len(got) != 1 || len(f.submits) != 1 {
		t.Fatalf("intents after stuck = %+v, submits %v", got, f.submits)
	}
}

// An intent written before a crash and never sent is sent once after the restart with its key; an
// order still open is confirmed unchanged.
func TestRestartSendsAWrittenIntentOnce(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5})
	r.at("2026-12-21 10:00:00")
	// The engine ran before: the saved state is active.
	if err := r.ledger.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, webActor, AuditResume, r.clock); err != nil {
		t.Fatal(err)
	}
	order := Order{Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 5, LimitPrice: 10_000}
	id, err := r.ledger.RecordIntent(ctx, Intent{ClientOrderID: "c-crash", Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
		Symbol: order.Symbol, Market: order.Market, Currency: order.Currency, Side: order.Side, OrderType: order.OrderType,
		Quantity: order.Quantity, LimitPrice: order.LimitPrice, ExpectedAmount: 50_000, RiskPassed: true, Risk: json.RawMessage(`{}`),
		CreatedAt: r.clock})
	if err != nil {
		t.Fatal(err)
	}
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	if r.kinds(id) != "sent,accepted" || r.count(`paper_orders`) != 1 || !r.e.reconciled.Load() {
		t.Fatalf("events %s, %d paper orders", r.kinds(id), r.count(`paper_orders`))
	}
	r.restart()
	r.at("2026-12-21 10:02:00")
	r.tick()
	if r.kinds(id) != "sent,accepted,reconciled" {
		t.Fatalf("events after a restart = %s", r.kinds(id))
	}

	// The paper broker answers the same key with the same order and refuses another order under it.
	p := NewPaperBroker(r.db)
	if got, err := p.Submit(ctx, order, "c-crash"); err != nil || got != "1" {
		t.Fatalf("resubmit = %q, %v", got, err)
	}
	order.Quantity = 6
	var rejection *Rejection
	if _, err := p.Submit(ctx, order, "c-crash"); !errors.As(err, &rejection) || rejection.Code != "paper-key-conflict" {
		t.Fatalf("another order under the key: err = %v", err)
	}
	if n := r.count(`paper_orders`); n != 1 {
		t.Fatalf("%d paper orders", n)
	}
}

func TestPaperOrderExpiresAtTheSessionEnd(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.at("2026-12-21 15:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 15:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	// A trade after the continuous session fills nothing; the order expires with it.
	r.at("2026-12-21 15:21:00")
	r.quote("A000001", 9_000, 0)
	r.tick()
	in := r.intents()
	if len(in) != 1 || in[0].State != StateCanceled || r.kinds(in[0].ID) != "sent,accepted,canceled" {
		t.Fatalf("intents = %+v", in)
	}
}

func TestHaltCancelsOpenOrders(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	if _, _, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up"}, r.clock); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"2026-12-21 10:02:00", "2026-12-21 10:03:00"} {
		r.at(at)
		r.quote("A000001", 10_000, time.Second)
		r.tick()
	}
	in := r.intents()
	if len(in) != 1 || in[0].State != StateCanceled || r.kinds(in[0].ID) != "sent,accepted,canceled" {
		t.Fatalf("intents = %+v", in)
	}
}

// Two sleeves wanting opposite orders of one symbol are not netted: each order goes in turn, the
// first in the configuration first, the other once the symbol is free and the account's cooldown over.
func TestSleevesOrderOneAfterAnother(t *testing.T) {
	long, swing := hold("A000001", 0), hold("A000001", 10)
	r := newRig(t, Sleeve{ID: "long", Weight: 0.55, Strategy: long}, Sleeve{ID: "swing", Weight: 0.15, Strategy: swing})
	r.startAndFill()
	if got := r.intents(); len(got) != 1 || got[0].Sleeve != "swing" || got[0].State != StateFilled {
		t.Fatalf("swing's buy = %+v", got)
	}

	long.targets[0].Value, swing.targets[0].Value = 20, 0
	step := func(at string, price float64) {
		t.Helper()
		r.at(at)
		r.quote("A000001", price, time.Second)
		r.tick()
		if open, err := r.ledger.OpenIntents(context.Background()); err != nil || len(open) > 1 {
			t.Fatalf("%s: in flight %+v, %v", at, open, err)
		}
	}
	step("2026-12-21 10:40:00", 10_000) // both want it: long goes first
	step("2026-12-21 10:41:00", 10_000) // long's order is open: swing waits
	step("2026-12-21 10:42:00", 9_990)  // long fills; swing waits out the cooldown
	if got := r.intents(); len(got) != 2 || got[1].Sleeve != "long" || got[1].Side != SideBuy || got[1].Quantity != 20 ||
		got[1].State != StateFilled {
		t.Fatalf("long's buy = %+v", got)
	}
	step("2026-12-21 11:11:00", 10_000)
	got := r.intents()
	if len(got) != 3 || got[2].Sleeve != "swing" || got[2].Side != SideSell || got[2].Quantity != 10 || got[2].State != StateAccepted {
		t.Fatalf("swing's sell = %+v", got)
	}
	books, err := r.e.books(context.Background())
	if err != nil || books["long"].held("A000001") != 20 || books["swing"].held("A000001") != 10 {
		t.Fatalf("books = %+v, %v", books, err)
	}
}

// A dollar order counts in won at the USD/KRW rate, its fill is booked at the rate of the fill, and the
// day's snapshot values it at the rate of the end of the day.
func TestDollarOrdersAreBookedInWon(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("ZZZZ", 3)}, Sleeve{ID: "cash", Weight: 0.25})
	r.atNY("2026-12-21 10:00:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	r.resume()
	r.atNY("2026-12-21 10:01:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	in := r.intents()
	if len(in) != 1 || in[0].Currency != "USD" || in[0].Quantity != 3 || in[0].ExpectedAmount != 300 || in[0].State != StateAccepted {
		t.Fatalf("intents = %+v", in)
	}
	var v RiskVerdict
	if err := json.Unmarshal(in[0].Risk, &v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Account.Checks {
		if c.Check == "order_amount" && c.Value != 420_000 {
			t.Fatalf("order amount in won = %v", c.Value)
		}
	}
	r.atNY("2026-12-21 10:02:00")
	r.quote("ZZZZ", 99.5, time.Second)
	r.tick()
	events, err := r.ledger.Events(ctx, in[0].ID)
	if err != nil || events[len(events)-1].Kind != EventFilled || events[len(events)-1].FX != 1_400 {
		t.Fatalf("events = %+v, %v", events, err)
	}

	// The trading day of the NYSE session of 2026-12-21 ends at 07:00 Seoul the next day.
	r.board.usdkrw = 1_500
	r.at("2026-12-22 06:59:00")
	r.tick()
	if pnl, _ := r.ledger.PnL(ctx, BrokerPaper, "2026-12-21", "2026-12-21"); len(pnl) != 0 {
		t.Fatalf("snapshot before the day ended: %+v", pnl)
	}
	r.at("2026-12-22 07:01:00")
	r.quote("ZZZZ", 100, time.Hour)
	r.tick()
	ps, err := r.ledger.Positions(ctx, "2026-12-21", BrokerPaper)
	if err != nil || len(ps) != 1 || ps[0] != (Position{Date: "2026-12-21", Broker: BrokerPaper, Sleeve: "core", Symbol: "ZZZZ",
		Currency: "USD", Quantity: 3, AvgPrice: 100, Cost: 420_000, Close: 100, FX: 1_500}) {
		t.Fatalf("positions = %+v, %v", ps, err)
	}
	pnl, err := r.ledger.PnL(ctx, BrokerPaper, "2026-12-21", "2026-12-21")
	want := []DailyPnL{
		{Date: "2026-12-21", Broker: BrokerPaper, Sleeve: "cash", Capital: 1_250_000},
		{Date: "2026-12-21", Broker: BrokerPaper, Sleeve: "core", Unrealized: 30_000, Capital: 2_500_000},
	}
	if err != nil || !slices.Equal(pnl, want) {
		t.Fatalf("pnl = %+v, %v", pnl, err)
	}
}

func TestEngineIdlesWhenTheModeIsLowered(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.at("2026-12-21 10:00:00")
	if err := r.ledger.SetState(context.Background(), State{Mode: ModeOff, Halt: HaltActive}, webActor, AuditMode, r.clock); err != nil {
		t.Fatal(err)
	}
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	if st := r.state(); r.board.reads != 0 || len(r.intents()) != 0 || st.Mode != ModeOff || r.e.reconciled.Load() {
		t.Fatalf("reads %d, intents %d, state %+v", r.board.reads, len(r.intents()), st)
	}
}

func TestCheckSleeves(t *testing.T) {
	ok := []Sleeve{{ID: "dca", Weight: 0.55}, {ID: "cash", Weight: 0.25}, {ID: "dual-momentum", Weight: 0.15}, {ID: "pead", Weight: 0.05}}
	if err := checkSleeves(ok); err != nil {
		t.Fatalf("the owner's mix: %v", err)
	}
	for name, sleeves := range map[string][]Sleeve{
		"over 1":    {{ID: "a", Weight: 0.6}, {ID: "b", Weight: 0.5}},
		"duplicate": {{ID: "a", Weight: 0.1}, {ID: "a", Weight: 0.1}},
		"no id":     {{Weight: 0.1}},
		"upper id":  {{ID: "Core", Weight: 0.1}},
		"negative":  {{ID: "a", Weight: -0.1}},
	} {
		if err := checkSleeves(sleeves); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPaperFill(t *testing.T) {
	created := at(t, shared.Seoul, "2026-12-21 10:00:00")
	s, _ := OrderSession("KR", created)
	limitBuy := Order{Side: SideBuy, OrderType: OrderLimit, LimitPrice: 100}
	limitSell := Order{Side: SideSell, OrderType: OrderLimit, LimitPrice: 100}
	marketBuy := Order{Side: SideBuy, OrderType: OrderMarket}
	marketSell := Order{Side: SideSell, OrderType: OrderMarket}
	later := created.Add(time.Minute)
	for _, tc := range []struct {
		name  string
		o     Order
		q     Quote
		price float64
		fills bool
	}{
		{"buy through the limit", limitBuy, Quote{Price: 99, At: later}, 100, true},
		{"buy at the limit", limitBuy, Quote{Price: 100, At: later}, 0, false},
		{"sell through the limit", limitSell, Quote{Price: 101, At: later}, 100, true},
		{"sell at the limit", limitSell, Quote{Price: 100, At: later}, 0, false},
		{"market buy pays the slippage", marketBuy, Quote{Price: 100, At: later}, 100.1, true},
		{"market sell gives it up", marketSell, Quote{Price: 100, At: later}, 99.9, true},
		{"trade before the order", limitBuy, Quote{Price: 90, At: created.Add(-time.Second)}, 0, false},
		{"trade after the session", limitBuy, Quote{Price: 90, At: s.Close}, 0, false},
		{"no quote", limitBuy, Quote{}, 0, false},
	} {
		price, fills := paperFill(tc.o, created, s, tc.q)
		if fills != tc.fills || fills && fmt.Sprintf("%.6f", price) != fmt.Sprintf("%.6f", tc.price) {
			t.Errorf("%s: %v %v, want %v %v", tc.name, price, fills, tc.price, tc.fills)
		}
	}
}

func TestPnL(t *testing.T) {
	seoul := func(s string) time.Time { return at(t, shared.Seoul, s) }
	books := replay([]fill{
		{intentID: 1, sleeve: "a", symbol: "A000001", currency: "KRW", side: SideBuy, quantity: 10, price: 1_000, fx: 1, at: seoul("2026-12-21 10:00:00")},
		// The NYSE session of 2026-12-21 is still that trading day past midnight in Seoul.
		{intentID: 2, sleeve: "b", symbol: "ZZZZ", currency: "USD", side: SideBuy, quantity: 2, price: 100, fx: 1_400, at: seoul("2026-12-22 01:00:00")},
		{intentID: 3, sleeve: "a", symbol: "A000001", currency: "KRW", side: SideSell, quantity: 4, price: 1_100, fx: 1, at: seoul("2026-12-22 10:00:00")},
	}, nil, nil)
	a, b := books["a"], books["b"]
	if l := a.lots["A000001"]; l.qty != 6 || l.cost != 6_000 || a.realized["2026-12-22"] != 400 || b.lots["ZZZZ"].cost != 280_000 ||
		tradingDay(seoul("2026-12-22 01:00:00")) != "2026-12-21" {
		t.Fatalf("books: a %+v %v, b %+v", l, a.realized, b.lots["ZZZZ"])
	}
	rows := []DailyPnL{
		{Date: "2026-12-21", Sleeve: "a", Unrealized: 500},
		{Date: "2026-12-21", Sleeve: "b", Unrealized: 20_000},
	}
	quotes := map[string]Quote{"A000001": {Price: 900}, "ZZZZ": {Price: 90, Currency: "USD"}}
	now := seoul("2026-12-22 11:00:00")
	// a: realized 400 today, unrealized 6×900−6,000 = −600 against 500 at the last day's end.
	if day, drawdown, ok := pnl([]*positions{a}, now, quotes, 1_300, rows[:1]); !ok || day != -700 || drawdown != 700 {
		t.Fatalf("sleeve a: day %v, drawdown %v, ok %v", day, drawdown, ok)
	}
	// Both: b's unrealized is 2×90×1,300−280,000 = −46,000 against 20,000; the peak was 20,500.
	if day, drawdown, ok := pnl([]*positions{a, b}, now, quotes, 1_300, rows); !ok || day != -66_700 || drawdown != 66_700 {
		t.Fatalf("account: day %v, drawdown %v, ok %v", day, drawdown, ok)
	}
	if _, _, ok := pnl([]*positions{a, b}, now, quotes, 0, rows); ok {
		t.Fatal("a dollar holding was valued without a rate")
	}
	if _, _, ok := pnl([]*positions{a}, now, map[string]Quote{}, 1_300, rows); ok {
		t.Fatal("a holding was valued without a quote")
	}
	open := []Intent{
		{ID: 9, Currency: "KRW", Side: SideBuy, Quantity: 5, ExpectedAmount: 5_000},
		{ID: 10, Currency: "USD", Side: SideBuy, Quantity: 2, ExpectedAmount: 200},
		{ID: 11, Currency: "KRW", Side: SideSell, Quantity: 1, ExpectedAmount: 900},
	}
	if got := invested([]*positions{a, b}, open, 1_300); got != 6_000+280_000+5_000+260_000 {
		t.Fatalf("invested = %v", got)
	}
}
