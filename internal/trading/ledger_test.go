package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stocks/internal/store"
)

var t0 = time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)

func newLedger(t *testing.T) (*Ledger, *sql.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewLedger(db), db
}

// intent is a made-up paper limit buy that passed its risk check.
func intent(id, symbol string) Intent {
	return Intent{
		ClientOrderID: id, Broker: BrokerPaper, Mode: ModePaper, Symbol: symbol, Market: "KR", Currency: "KRW",
		Side: SideBuy, OrderType: OrderLimit, Quantity: 10, LimitPrice: 1000, ExpectedAmount: 10000,
		RiskPassed: true, Risk: json.RawMessage(`{"orderAmount":10000,"maxOrderAmount":50000}`), CreatedAt: t0,
	}
}

func mustRecord(t *testing.T, l *Ledger, in Intent) int64 {
	t.Helper()
	id, err := l.RecordIntent(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustEvent(t *testing.T, l *Ledger, e OrderEvent) {
	t.Helper()
	if _, err := l.AppendEvent(context.Background(), e); err != nil {
		t.Fatalf("%s: %v", e.Kind, err)
	}
}

func mustFail(t *testing.T, db *sql.DB, want, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: err = %v, want %q", q, err, want)
	}
}

func TestIntentLifecycle(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	sig, err := l.RecordSignal(ctx, Signal{Strategy: "dca", Version: 1, Mode: ModePaper, AsOf: t0, Symbol: "A000001",
		TargetKind: TargetQuantity, Target: 10, Evidence: json.RawMessage(`{"close":1000}`), CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	in := intent("c-1", "A000001")
	in.SignalID = sig
	id := mustRecord(t, l, in)

	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	mustEvent(t, l, OrderEvent{IntentID: id, At: at(1), Kind: EventSent, RequestID: "req-1"})
	mustEvent(t, l, OrderEvent{IntentID: id, At: at(2), Kind: EventAccepted, BrokerOrderID: "b-1"})
	mustEvent(t, l, OrderEvent{IntentID: id, At: at(3), Kind: EventPartiallyFilled, FilledQuantity: 4, AvgPrice: 990})
	mustEvent(t, l, OrderEvent{IntentID: id, At: at(4), Kind: EventFilled, FilledQuantity: 10, AvgPrice: 995, BrokerOrderID: "b-1"})
	mustEvent(t, l, OrderEvent{IntentID: id, At: at(5), Kind: EventReconciled, FilledQuantity: 10, AvgPrice: 995})

	got, err := l.Intent(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateFilled || got.BrokerOrderID != "b-1" || got.SignalID != sig || !got.UpdatedAt.Equal(at(4)) ||
		got.LimitPrice != 1000 || !got.RiskPassed || string(got.Risk) != string(in.Risk) {
		t.Fatalf("intent = %+v", got)
	}
	events, err := l.Events(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, string(e.Kind))
	}
	if strings.Join(kinds, ",") != "sent,accepted,partially_filled,filled,reconciled" ||
		events[0].RequestID != "req-1" || events[2].FilledQuantity != 4 || events[2].AvgPrice != 990 {
		t.Fatalf("events = %+v", events)
	}
	open, err := l.OpenIntents(ctx)
	if err != nil || len(open) != 0 {
		t.Fatalf("open = %v, %v", open, err)
	}
	signals, err := l.Signals(ctx, t0, t0.Add(time.Second))
	if err != nil || len(signals) != 1 || signals[0].Target != 10 || string(signals[0].Evidence) != `{"close":1000}` {
		t.Fatalf("signals = %+v, %v", signals, err)
	}
}

func TestEventsMustFollowTheIntent(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	id := mustRecord(t, l, intent("c-1", "A000001"))
	mustEvent(t, l, OrderEvent{IntentID: id, At: t0, Kind: EventAccepted, BrokerOrderID: "b-1"})
	mustEvent(t, l, OrderEvent{IntentID: id, At: t0, Kind: EventPartiallyFilled, FilledQuantity: 6, AvgPrice: 1000})

	for _, c := range []struct {
		e    OrderEvent
		want error
	}{
		{OrderEvent{Kind: EventSent}, ErrTransition},     // only a submitting or unknown intent is sent
		{OrderEvent{Kind: EventRejected}, ErrTransition}, // fills happened
		{OrderEvent{Kind: EventUnknown}, ErrTransition},
		{OrderEvent{Kind: EventPartiallyFilled, FilledQuantity: 5, AvgPrice: 1000}, ErrEvent}, // fills shrink
		{OrderEvent{Kind: EventPartiallyFilled, FilledQuantity: 10, AvgPrice: 1000}, ErrEvent},
		{OrderEvent{Kind: EventFilled, FilledQuantity: 9, AvgPrice: 1000}, ErrEvent},
		{OrderEvent{Kind: EventFilled, FilledQuantity: 11, AvgPrice: 1000}, ErrEvent},
		{OrderEvent{Kind: EventCanceled, BrokerOrderID: "b-2"}, ErrEvent},
	} {
		c.e.IntentID, c.e.At = id, t0
		if _, err := l.AppendEvent(ctx, c.e); !errors.Is(err, c.want) {
			t.Errorf("%+v: err = %v, want %v", c.e, err, c.want)
		}
	}

	mustEvent(t, l, OrderEvent{IntentID: id, At: t0, Kind: EventCanceled, FilledQuantity: 6, AvgPrice: 1000})
	if _, err := l.AppendEvent(ctx, OrderEvent{IntentID: id, At: t0, Kind: EventFilled, FilledQuantity: 10, AvgPrice: 1000}); !errors.Is(err, ErrTransition) {
		t.Fatalf("fill after cancel: err = %v", err)
	}
	events, err := l.Events(ctx, id)
	if err != nil || len(events) != 3 {
		t.Fatalf("refused events were stored: %+v, %v", events, err)
	}
	if _, err := l.AppendEvent(ctx, OrderEvent{IntentID: id + 1, At: t0, Kind: EventSent}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("event of a missing intent: err = %v", err)
	}
}

func TestOneIntentInFlightPerSymbol(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	first := mustRecord(t, l, intent("c-1", "A000001"))
	if _, err := l.RecordIntent(ctx, intent("c-2", "A000001")); !errors.Is(err, ErrInFlight) {
		t.Fatalf("second intent: err = %v", err)
	}
	// Another symbol, and a risk-rejected intent of the same one, are recorded.
	mustRecord(t, l, intent("c-3", "A000002"))
	refused := intent("c-4", "A000001")
	refused.RiskPassed = false
	rid := mustRecord(t, l, refused)
	if got, err := l.Intent(ctx, rid); err != nil || got.State != StateRejected {
		t.Fatalf("risk-rejected intent = %+v, %v", got, err)
	}
	if _, err := l.AppendEvent(ctx, OrderEvent{IntentID: rid, At: t0, Kind: EventSent}); !errors.Is(err, ErrTransition) {
		t.Fatalf("sending a risk-rejected intent: err = %v", err)
	}
	// The same client order id is never reused.
	if _, err := l.RecordIntent(ctx, intent("c-1", "A000009")); err == nil {
		t.Fatal("a reused client order id was recorded")
	}

	// An outcome that cannot be settled keeps blocking the symbol until the owner resolves it.
	mustEvent(t, l, OrderEvent{IntentID: first, At: t0, Kind: EventUnknown, ErrorCode: "timeout"})
	mustEvent(t, l, OrderEvent{IntentID: first, At: t0, Kind: EventStuck})
	open, err := l.OpenIntents(ctx)
	if err != nil || len(open) != 2 || open[0].ID != first || open[0].State != StateStuck {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if _, err := l.RecordIntent(ctx, intent("c-5", "A000001")); !errors.Is(err, ErrInFlight) {
		t.Fatalf("intent beside a stuck one: err = %v", err)
	}
	mustEvent(t, l, OrderEvent{IntentID: first, At: t0, Kind: EventCanceled})
	mustRecord(t, l, intent("c-5", "A000001"))

	day, err := l.Intents(ctx, t0, t0.Add(time.Millisecond))
	if err != nil || len(day) != 4 {
		t.Fatalf("intents of the day = %d, %v", len(day), err)
	}
}

func TestLedgerRowsAreKept(t *testing.T) {
	ctx := context.Background()
	l, db := newLedger(t)
	id := mustRecord(t, l, intent("c-1", "A000001"))
	mustEvent(t, l, OrderEvent{IntentID: id, At: t0, Kind: EventSent})
	if _, err := l.RecordSignal(ctx, Signal{Strategy: "dca", Version: 1, Mode: ModePaper, AsOf: t0, Symbol: "A000001",
		TargetKind: TargetWeight, Target: 0.1, Evidence: json.RawMessage(`{}`), CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, Actor{Kind: ActorAuto}, AuditResume, t0); err != nil {
		t.Fatal(err)
	}

	mustFail(t, db, "append-only", `UPDATE trade_order_events SET kind = 'filled'`)
	mustFail(t, db, "append-only", `DELETE FROM trade_order_events`)
	mustFail(t, db, "append-only", `UPDATE trade_signals SET target = 1`)
	mustFail(t, db, "append-only", `DELETE FROM trade_signals`)
	mustFail(t, db, "append-only", `UPDATE trading_audit SET actor = 'discord'`)
	mustFail(t, db, "append-only", `DELETE FROM trading_audit`)
	mustFail(t, db, "never deleted", `DELETE FROM trade_intents`)
	mustFail(t, db, "terms are fixed", `UPDATE trade_intents SET quantity = 100`)
	mustFail(t, db, "terms are fixed", `UPDATE trade_intents SET risk = '{}'`)
	if _, err := db.Exec(`UPDATE trade_intents SET state = 'unknown'`); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "never returns to submitting", `UPDATE trade_intents SET state = 'submitting'`)
	if _, err := db.Exec(`UPDATE trade_intents SET broker_order_id = 'b-1'`); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "broker order id is fixed", `UPDATE trade_intents SET broker_order_id = 'b-2'`)
	if _, err := db.Exec(`UPDATE trade_intents SET state = 'rejected'`); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "is final", `UPDATE trade_intents SET updated_at = 1`)
}

func TestIntentChecks(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	for name, change := range map[string]func(*Intent){
		"market order with a limit price": func(in *Intent) { in.OrderType = OrderMarket },
		"limit order without a price":     func(in *Intent) { in.LimitPrice = 0 },
		"live mode on the paper broker":   func(in *Intent) { in.Mode = ModeLive },
		"off mode":                        func(in *Intent) { in.Mode, in.Broker = ModeOff, BrokerToss },
		"US symbol in KRW":                func(in *Intent) { in.Market = "US" },
		"no quantity":                     func(in *Intent) { in.Quantity = 0 },
		"no risk record":                  func(in *Intent) { in.Risk = nil },
	} {
		in := intent("c-"+name, "A000001")
		change(&in)
		if _, err := l.RecordIntent(ctx, in); err == nil {
			t.Errorf("%s: recorded", name)
		}
	}
	market := intent("c-market", "US.FAKE")
	market.Market, market.Currency, market.OrderType, market.LimitPrice = "US", "USD", OrderMarket, 0
	id := mustRecord(t, l, market)
	if got, err := l.Intent(ctx, id); err != nil || got.LimitPrice != 0 || got.SignalID != 0 || got.State != StateSubmitting {
		t.Fatalf("market intent = %+v, %v", got, err)
	}
}

func TestStateLimitsAndAudit(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	st, err := l.State(ctx)
	if err != nil || st.Mode != ModeOff || st.Halt != HaltHalted || !st.ChangedAt.IsZero() {
		t.Fatalf("unsaved state = %+v, %v", st, err)
	}
	web := Actor{Kind: ActorWeb, UserID: 3, Session: SessionRef([]byte("made-up token hash"))}
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, web, AuditResume, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltHalted, Reason: "daily loss limit"}, Actor{Kind: ActorAuto}, AuditHalt, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	st, err = l.State(ctx)
	if err != nil || st.Halt != HaltHalted || st.Reason != "daily loss limit" || st.ChangedBy != ActorAuto || !st.ChangedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("state = %+v, %v", st, err)
	}
	// A web change needs its session; a refused change leaves the state and the audit as they were.
	if err := l.SetState(ctx, State{Mode: ModeOff, Halt: HaltHalted}, Actor{Kind: ActorWeb, UserID: 3}, AuditMode, t0); err == nil {
		t.Fatal("web change without a session was saved")
	}
	if st, _ := l.State(ctx); st.Mode != ModePaper {
		t.Fatalf("refused change was saved: %+v", st)
	}

	if err := l.SetLimit(ctx, "maxOrderAmount", 50000, web, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.SetLimit(ctx, "maxOrderAmount", 30000, web, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	limits, err := l.Limits(ctx)
	if err != nil || len(limits) != 1 || limits[0].Value != 30000 || !limits[0].ChangedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("limits = %+v, %v", limits, err)
	}
	if _, err := l.AppendAudit(ctx, AuditEntry{At: t0, Actor: web, Action: AuditRelease, Detail: json.RawMessage(`{"symbol":"A000001"}`)}); err != nil {
		t.Fatal(err)
	}

	audit, err := l.Audit(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range audit {
		got = append(got, string(e.Actor.Kind)+" "+string(e.Action)+" "+string(e.Detail))
	}
	want := []string{
		`web release {"symbol":"A000001"}`,
		`web limit {"key":"maxOrderAmount","from":50000,"to":30000}`,
		`web limit {"key":"maxOrderAmount","from":null,"to":50000}`,
		`auto halt {"from":{"mode":"paper","halt":"active","reason":""},"to":{"mode":"paper","halt":"halted","reason":"daily loss limit"}}`,
		`web resume {"from":{"mode":"off","halt":"halted","reason":""},"to":{"mode":"paper","halt":"active","reason":""}}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if audit[0].Actor.UserID != 3 || len(audit[0].Actor.Session) != 32 || audit[3].Actor.Session != nil {
		t.Fatalf("audit actors = %+v, %+v", audit[0].Actor, audit[3].Actor)
	}
}

func TestDailySnapshots(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	pos := func(symbol, currency string, q float64) Position {
		return Position{Date: "2026-12-21", Broker: BrokerPaper, Symbol: symbol, Currency: currency, Quantity: q, AvgPrice: 100, Close: 110}
	}
	if err := l.RecordPositions(ctx, "2026-12-21", BrokerPaper, "KRW", []Position{pos("A000001", "KRW", 5), pos("A000002", "KRW", 1)}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordPositions(ctx, "2026-12-21", BrokerPaper, "USD", []Position{pos("US.FAKE", "USD", 2)}); err != nil {
		t.Fatal(err)
	}
	// A KRW snapshot written again replaces only the KRW rows of that day.
	if err := l.RecordPositions(ctx, "2026-12-21", BrokerPaper, "KRW", []Position{pos("A000001", "KRW", 7)}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordPositions(ctx, "2026-12-21", BrokerPaper, "KRW", []Position{pos("US.FAKE", "USD", 1)}); err == nil {
		t.Fatal("a USD position was written into the KRW snapshot")
	}
	got, err := l.Positions(ctx, "2026-12-21", BrokerPaper)
	if err != nil || len(got) != 2 || got[0].Symbol != "A000001" || got[0].Quantity != 7 || got[1].Symbol != "US.FAKE" {
		t.Fatalf("positions = %+v, %v", got, err)
	}

	day := DailyPnL{Date: "2026-12-21", Broker: BrokerPaper, Currency: "KRW", Realized: 50, Unrealized: -20, Fees: 3, Taxes: 1, Capital: 100000}
	if err := l.RecordPnL(ctx, day); err != nil {
		t.Fatal(err)
	}
	day.Realized = 60
	if err := l.RecordPnL(ctx, day); err != nil {
		t.Fatal(err)
	}
	pnl, err := l.PnL(ctx, BrokerPaper, "2026-12-01", "2026-12-21")
	if err != nil || len(pnl) != 1 || pnl[0] != day {
		t.Fatalf("pnl = %+v, %v", pnl, err)
	}
}
