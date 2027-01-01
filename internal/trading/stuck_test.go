package trading

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

// Fail the last write of the halt, after the stuck event and the state update. Neither may
// survive alone, and the other buy must wait even when the broker has no order at all.
func TestLiveBuyHaltIsAtomic(t *testing.T) {
	for _, name := range []string{"same process", "restart"} {
		t.Run(name, func(t *testing.T) {
			want := hold("A000001", 20)
			want.targets = append(want.targets, Target{Symbol: "A000002", Kind: TargetQuantity, Value: 5})
			l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
			advance := func() {
				l.clock = l.clock.Add(time.Minute)
				l.quote("A000001", 10_000, time.Second)
				l.quote("A000002", 10_000, time.Second)
			}
			l.at("2026-12-21 10:00:00")
			advance()
			l.allow()
			l.step()
			l.resume()
			alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
			l.cfg.Alerts, l.e.cfg.Alerts = alerts, alerts
			if _, err := l.db.Exec(`CREATE TRIGGER fail_halt BEFORE INSERT ON trading_audit WHEN NEW.action = 'halt'
				BEGIN SELECT RAISE(ABORT, 'halt audit failed'); END`); err != nil {
				t.Fatal(err)
			}
			l.fake.Answer(func(r tosstest.Request) (int, string) {
				if r.Method == http.MethodPost && r.Path == "/api/v1/orders" {
					return http.StatusInternalServerError, "internal-error"
				}
				return 0, ""
			})
			for range 2 {
				advance()
				if err := l.e.step(l.ctx); err == nil || !strings.Contains(err.Error(), "halt audit failed") {
					t.Fatalf("step: %v", err)
				}
				l.fake.Answer(nil)
				got := l.intents()
				if len(got) != 1 || got[0].Symbol != "A000001" || got[0].State != StateUnknown || l.kinds(got[0].ID) != "sent,unknown" ||
					l.state().Halt != HaltActive || l.e.Reconciled() || l.count(`trading_audit WHERE action = 'halt'`) != 0 ||
					l.fake.Count("POST", "/api/v1/orders") != 1 || len(l.fake.OrderIDs()) != 0 || len(alerts.queue) != 0 {
					t.Fatalf("after rollback: intents %+v, state %+v, alerts %v", got, l.state(), drain(alerts))
				}
			}
			if _, err := l.db.Exec(`DROP TRIGGER fail_halt`); err != nil {
				t.Fatal(err)
			}
			if name == "restart" {
				l.restart()
			}
			advance()
			l.step()
			in := l.intents()[0]
			got := drain(alerts)
			if in.State != StateStuck || l.kinds(in.ID) != "sent,unknown,stuck" || !l.e.Reconciled() || l.state().Halt != HaltHalted ||
				l.state().Reason != string(TriggerUnknownOrder) || l.fake.Count("GET", "/api/v1/orders") != 2 ||
				l.fake.Count("GET", "/api/v1/holdings") != 2 || l.fake.Count("POST", "/api/v1/orders") != 1 ||
				len(got) != 2 || !strings.HasPrefix(got[0], "주문 결과 모름:") || !strings.Contains(got[1], "HALTED") {
				t.Fatalf("after recovery: intent %+v, state %+v, alerts %v", in, l.state(), got)
			}
			l.restart()
			l.step()
			if !l.e.Reconciled() || l.fake.Count("POST", "/api/v1/orders") != 1 || l.count(`trading_audit WHERE action = 'halt'`) != 1 || len(alerts.queue) != 0 {
				t.Fatalf("after restart: state %+v, alerts %v", l.state(), drain(alerts))
			}
			// Resume in the same millisecond as the stuck event, then restart again. Only the
			// other symbol may be bought; a resume does not release the first one.
			l.resume()
			l.restart()
			advance()
			l.step()
			orders := l.intents()
			if l.state().Halt != HaltActive || !l.e.Reconciled() || len(orders) != 2 || orders[0].State != StateStuck ||
				orders[1].Symbol != "A000002" || orders[1].State != StateAccepted || l.fake.Count("POST", "/api/v1/orders") != 2 {
				t.Fatalf("after resume: state %+v, orders %+v", l.state(), orders)
			}
		})
	}
}

// Recreate a ledger from before the halt and stuck writes were joined. An automatic lift is
// not an owner's resume. A strictly later owner resume, even without an event cursor, counts.
func TestLiveBuyLegacyStuck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor Actor
		later bool
	}{
		{"no later resume", webActor, false},
		{"automatic lift", autoActor, true},
		{"owner resumed", webActor, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLiveRig(t, core)
			l.at("2026-12-21 10:00:00")
			l.allow()
			in := intent("interrupted", "A000002")
			in.Broker, in.Mode, in.CreatedAt = BrokerToss, ModeLive, l.clock
			id := mustRecord(t, l.ledger, in)
			for _, kind := range []EventKind{EventSent, EventUnknown, EventStuck} {
				mustEvent(t, l.ledger, OrderEvent{IntentID: id, Kind: kind, At: l.clock})
			}
			if tc.later {
				l.clock = l.clock.Add(time.Minute)
			}
			if _, err := l.db.Exec(`UPDATE trading_state SET halt = 'active', changed_by = ?, changed_at = ? WHERE book = 'A'`, tc.actor.Kind, l.clock.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			if _, err := appendAudit(l.ctx, l.db, BookA, AuditEntry{Actor: tc.actor, Action: AuditResume, At: l.clock,
				Detail: []byte(`{"from":{"mode":"live","halt":"halted"},"to":{"mode":"live","halt":"active"}}`)}); err != nil {
				t.Fatal(err)
			}
			l.restart()
			l.quote("A000001", 10_000, time.Second)
			l.quote(in.Symbol, 10_000, time.Second)
			l.step()
			if !l.e.Reconciled() || l.fake.Count("GET", "/api/v1/orders") != 1 || l.fake.Count("GET", "/api/v1/holdings") != 1 ||
				l.intent(id).State != StateStuck || l.kinds(id) != "sent,unknown,stuck" {
				t.Fatalf("reconciliation: state %+v, intents %+v", l.state(), l.intents())
			}
			n := l.fake.Count("POST", "/api/v1/orders")
			if tc.later && tc.actor.Kind == ActorWeb {
				if n != 1 || l.state().Halt != HaltActive || l.intents()[1].Symbol != "A000001" {
					t.Fatalf("owner resume lost: state %+v, orders %d", l.state(), n)
				}
			} else if n != 0 || l.state().Halt != HaltHalted || l.state().Reason != string(TriggerUnknownOrder) {
				t.Fatalf("missing halt: state %+v, orders %d", l.state(), n)
			}
		})
	}
}

// An already halted account still needs the event. Keep an owner's reason, but supersede a
// self-clearing halt so that fresh data alone cannot let the engine order again.
func TestLiveBuyStuckWhileHalted(t *testing.T) {
	for _, r := range []HaltRequest{
		{Actor: webActor, To: HaltHalted, Reason: "owner"},
		{Actor: autoActor, To: HaltHalted, Reason: string(TriggerDailyStale)},
	} {
		t.Run(r.Reason, func(t *testing.T) {
			l := newLiveRig(t, core)
			known := l.start()
			in := intent("interrupted", "A000002")
			in.Broker, in.Mode, in.CreatedAt = BrokerToss, ModeLive, l.clock
			id := mustRecord(t, l.ledger, in)
			if _, changed, err := l.e.ApplyHalt(l.ctx, r, l.clock); err != nil || !changed {
				t.Fatalf("initial halt: %v, %v", changed, err)
			}
			l.restart()
			if _, _, err := l.e.ApplyHalt(l.ctx, resume, l.clock); !errors.Is(err, ErrHalt) {
				t.Fatalf("resume before reconciliation: %v", err)
			}
			l.step()
			l.step()
			reason, halts := r.Reason, 1
			if r.Actor.Kind == ActorAuto {
				reason, halts = string(TriggerUnknownOrder), 2
			}
			path := "/api/v1/orders/" + known.BrokerOrderID
			if !l.e.Reconciled() || l.state().Halt != HaltHalted || l.state().Reason != reason || l.count(`trading_audit WHERE action = 'halt'`) != halts ||
				l.intent(id).State != StateStuck || l.kinds(id) != "stuck" || l.fake.Count("POST", "/api/v1/orders") != 1 ||
				l.fake.Count("GET", path) < 2 || l.fake.Count("POST", path+"/cancel") != 1 || l.intent(known.ID).State != StateCanceled {
				t.Fatalf("state %+v, intents %+v, requests %+v", l.state(), l.intents(), l.fake.Requests())
			}
		})
	}
}
