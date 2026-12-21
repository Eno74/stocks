package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// apiRig serves the API of a rig's engine as the owner (user 7).
type apiRig struct {
	*rig
	api *API
	h   http.Handler
}

func newAPIRig(t *testing.T, alerts *Alerts, sleeves ...Sleeve) *apiRig {
	t.Helper()
	r := newRig(t, sleeves...)
	r.cfg.Alerts = alerts
	r.restart()
	a := &apiRig{rig: r}
	a.api = NewAPI(r.db, r.e, alerts, func(*http.Request) []byte { return IdentityRef("owner@example.com") })
	a.api.now = func() time.Time { return r.clock }
	mux := http.NewServeMux()
	a.api.Register(mux, func(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) { h(w, req, 7) }
	})
	a.h = mux
	return a
}

// call sends one request and decodes a 200 answer into out (when given).
func (a *apiRig) call(method, target, body string, want int, out any) {
	a.t.Helper()
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	if rec.Code != want {
		a.t.Fatalf("%s %s = %d (%q), want %d", method, target, rec.Code, rec.Body.String(), want)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			a.t.Fatalf("%s %s: %v in %s", method, target, err, rec.Body.String())
		}
	}
}

// statusOf reads the status.
func (a *apiRig) statusOf() statusJSON {
	a.t.Helper()
	var st statusJSON
	a.call("GET", "/api/trading/status", "", http.StatusOK, &st)
	return st
}

// drain takes the queued alerts' titles and descriptions.
func drain(a *Alerts) []string {
	var out []string
	for {
		select {
		case m := <-a.queue:
			var msg alertMessage
			_ = json.Unmarshal(a.body(context.Background(), m.msg), &msg)
			out = append(out, msg.Embeds[0].Title+": "+msg.Embeds[0].Description)
		default:
			return out
		}
	}
}

func TestAPIStatusShowsEachSleeveAndTheAccount(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.55, Strategy: hold("A000001", 20)}, Sleeve{ID: "cash", Weight: 0.25})
	a.e.cfg.SP500 = map[string]string{"A000001": "S&P 500", "A000009": "S&P 500"}
	a.e.cfg.Funds = map[string]string{"A000001": fundForeignEquity}
	a.startAndFill()
	a.at("2026-12-21 10:04:00")
	a.quote("A000001", 10_500, time.Second)
	a.tick()

	st := a.statusOf()
	if st.Mode != ModePaper || st.Halt != HaltActive || st.ChangedBy != ActorWeb || !st.Running || !st.Reconciled ||
		st.TradingDay != "2026-12-21" || st.QuotesAt == nil || st.USDKRW != nil || st.Alerts.On {
		t.Fatalf("status = %+v", st)
	}
	if len(st.Sleeves) != 2 || st.Sleeves[0].ID != "core" || st.Sleeves[1].ID != "cash" {
		t.Fatalf("sleeves = %+v", st.Sleeves)
	}
	core := st.Sleeves[0]
	if core.Strategy != "fixed" || *core.Weight != 0.55 || *core.Capital != 2_750_000 || core.Invested != 200_000 ||
		*core.Value != 210_000 || *core.Unrealized != 10_000 || core.Realized != 0 || core.OrdersToday != 1 || len(core.Holdings) != 1 {
		t.Fatalf("core = %+v", core)
	}
	if h := core.Holdings[0]; h.Symbol != "A000001" || h.Quantity != 20 || h.AvgPrice != 10_000 || *h.Price != 10_500 || *h.Unrealized != 10_000 ||
		h.Fund != fundForeignEquity {
		t.Fatalf("holding = %+v", h)
	}
	// Nothing measured yesterday: today's profit is the unrealized gain.
	if *core.DayPnL != 10_000 || *core.Drawdown != 0 {
		t.Fatalf("core profit = %v, drawdown %v", *core.DayPnL, *core.Drawdown)
	}
	if cash := st.Sleeves[1]; cash.Strategy != "" || *cash.Capital != 1_250_000 || len(cash.Holdings) != 0 || *cash.Value != 0 {
		t.Fatalf("cash = %+v", cash)
	}
	if acc := st.Account; *acc.Capital != 5_000_000 || acc.Invested != 200_000 || *acc.Value != 210_000 || acc.OrdersToday != 1 {
		t.Fatalf("account = %+v", acc)
	}
	if len(st.Recent) != 1 || st.Recent[0].State != StateFilled || st.Recent[0].FilledQuantity != 20 || st.Recent[0].Events != nil {
		t.Fatalf("recent intents = %+v", st.Recent)
	}
	// The S&P 500 listings held, over the capital plus the profit.
	if e := st.SP500; *e.Value != 210_000 || *e.Weight != 210_000.0/5_010_000 || len(e.Parts) != 1 || e.Parts[0].Symbol != "A000001" ||
		e.Parts[0].Index != "S&P 500" || *e.Parts[0].Weight != *e.Weight {
		t.Fatalf("S&P 500 exposure = %+v", e)
	}

	// A holding without a quote leaves the values unknown, not zero.
	a.e.seen.Store(&seenMarket{at: a.clock, mkt: market{quotes: map[string]Quote{}}})
	if st := a.statusOf(); st.Sleeves[0].Value != nil || st.Sleeves[0].DayPnL != nil || st.Account.Unrealized != nil ||
		st.Sleeves[0].Holdings[0].Price != nil || st.SP500.Weight != nil || st.SP500.Value != nil || len(st.SP500.Parts) != 1 {
		t.Fatalf("status without quotes = %+v, %+v", st.Sleeves[0], st.SP500)
	}
}

func TestAPIHaltAndResume(t *testing.T) {
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	a := newAPIRig(t, alerts, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	type answer struct {
		Changed bool      `json:"changed"`
		State   stateJSON `json:"state"`
	}
	var got answer

	// Before the first tick reconciles, nothing resumes.
	a.at("2026-12-21 09:59:00")
	a.call("POST", "/api/trading/resume", `{"reason":"checked","confirm":true}`, http.StatusConflict, nil)
	a.quote("A000001", 10_000, time.Second)
	a.tick()
	drain(alerts)

	// A resume needs the owner's confirmation with a reason.
	for _, body := range []string{``, `{}`, `{"reason":"checked"}`, `{"reason":"checked","confirm":false}`, `{"confirm":true}`, `{"reason":"  ","confirm":true}`} {
		a.call("POST", "/api/trading/resume", body, http.StatusBadRequest, nil)
	}
	a.call("POST", "/api/trading/resume", `{"to":"halted","reason":"x","confirm":true}`, http.StatusBadRequest, nil)
	a.call("POST", "/api/trading/resume", `{"to":"active","extra":1}`, http.StatusBadRequest, nil)
	a.call("POST", "/api/trading/resume", `{"reason":"`+strings.Repeat("가", maxReason+1)+`","confirm":true}`, http.StatusBadRequest, nil)
	if st := a.state(); st.Halt != HaltHalted {
		t.Fatalf("a refused resume changed the state: %+v", st)
	}
	a.call("POST", "/api/trading/resume", `{"to":"reducing","reason":"sells first","confirm":true}`, http.StatusOK, &got)
	if !got.Changed || got.State.Halt != HaltReducing || got.State.Reason != "sells first" || got.State.ChangedBy != ActorWeb {
		t.Fatalf("resume to reducing = %+v", got)
	}
	// No "to": active.
	a.call("POST", "/api/trading/resume", `{"reason":"all clear","confirm":true}`, http.StatusOK, &got)
	if !got.Changed || got.State.Halt != HaltActive {
		t.Fatalf("resume = %+v", got)
	}
	a.call("POST", "/api/trading/resume", `{"reason":"all clear","confirm":true}`, http.StatusOK, &got)
	if got.Changed {
		t.Fatalf("resume of an active engine changed it: %+v", got)
	}

	// A halt only tightens; it needs no confirmation.
	a.call("POST", "/api/trading/halt", `{"to":"active"}`, http.StatusBadRequest, nil)
	a.call("POST", "/api/trading/halt", `{"to":"reducing"}`, http.StatusOK, &got)
	a.call("POST", "/api/trading/halt", `{"reason":"check"}`, http.StatusOK, &got)
	if !got.Changed || got.State.Halt != HaltHalted || a.state().Halt != HaltHalted {
		t.Fatalf("halt = %+v", got)
	}
	a.call("POST", "/api/trading/halt", `{"to":"reducing"}`, http.StatusConflict, nil)
	a.call("POST", "/api/trading/resume", `{"reason":"again","confirm":true}`, http.StatusOK, &got)
	a.call("POST", "/api/trading/resume", `{"to":"reducing","reason":"again","confirm":true}`, http.StatusConflict, nil)

	want := []string{"재개: 신규 매수 정지(REDUCING): 주체: 웹 · 이유: sells first", "재개: 정상(ACTIVE): 주체: 웹 · 이유: all clear",
		"정지 상태: 신규 매수 정지(REDUCING): 주체: 웹", "정지 상태: 정지(HALTED): 주체: 웹 · 이유: check", "재개: 정상(ACTIVE): 주체: 웹 · 이유: again"}
	if got := drain(alerts); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("alerts =\n%s", strings.Join(got, "\n"))
	}

	// The audit shows who did what, without the session.
	var audit struct {
		Entries []map[string]any `json:"entries"`
	}
	a.call("GET", "/api/trading/audit?limit=2", "", http.StatusOK, &audit)
	if len(audit.Entries) != 2 || audit.Entries[0]["action"] != "resume" || audit.Entries[0]["actor"] != "web" ||
		audit.Entries[0]["session"] != nil || audit.Entries[0]["detail"] == nil {
		t.Fatalf("audit = %+v", audit.Entries)
	}
	a.call("GET", "/api/trading/audit?limit=0", "", http.StatusBadRequest, nil)
}

// A halt the owner asks for waits for a tick in progress.
func TestAPIHaltWaitsForTheTick(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.e.busy <- struct{}{}
	done := make(chan int)
	go func() {
		rec := httptest.NewRecorder()
		a.h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/trading/halt", strings.NewReader(`{}`)))
		done <- rec.Code
	}()
	select {
	case <-done:
		t.Fatal("the halt did not wait for the tick")
	case <-time.After(50 * time.Millisecond):
	}
	<-a.e.busy
	if code := <-done; code != http.StatusOK {
		t.Fatalf("halt after the tick = %d", code)
	}
}

func TestAPILimitsOnlyTighten(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.cfg.Caps = map[string]float64{LimitDailyLoss: 0.03}
	a.e.cfg.Caps = a.cfg.Caps
	a.at("2026-12-21 10:00:00")

	var lim limitsJSON
	a.call("GET", "/api/trading/limits", "", http.StatusOK, &lim)
	if len(lim.Keys) != len(limitKeys) || lim.Keys[0].Key != LimitCapitalKRW || *lim.Keys[0].Value != 5_000_000 ||
		lim.Keys[0].Cap != nil || *lim.Keys[0].Default != 5_000_000 || lim.Keys[0].Saved != nil || lim.Keys[0].Tighter != "lower" {
		t.Fatalf("limits = %+v", lim.Keys[0])
	}
	if len(lim.Sleeves) != 1 || lim.Sleeves[0].ID != "core" || lim.Sleeves[0].Values[LimitCapitalKRW] != 2_500_000 {
		t.Fatalf("sleeve limits = %+v", lim.Sleeves)
	}
	for _, body := range []string{
		`{"key":"capital_krw","value":6000000}`,                 // looser than the default in force
		`{"key":"daily_loss","value":0.05}`,                     // over its cap
		`{"key":"cooldown_min","value":10}`,                     // a shorter wait is looser
		`{"key":"nothing","value":1}`,                           // unknown key
		`{"key":"capital_krw","value":-1}`,                      // negative
		`{"key":"market_orders","value":0.5}`,                   // neither allowed nor forbidden
		`{"key":"capital_krw"}`,                                 // no value
		`{"sleeve":"other","key":"capital_krw","value":1}`,      // unknown sleeve
		`{"sleeve":"core","key":"capital_krw","value":3000000}`, // looser than the sleeve's share
	} {
		a.call("PUT", "/api/trading/limits", body, http.StatusBadRequest, nil)
	}
	a.call("PUT", "/api/trading/limits", `{"key":"capital_krw","value":4000000}`, http.StatusOK, &lim)
	a.call("PUT", "/api/trading/limits", `{"key":"daily_loss","value":0.01}`, http.StatusOK, &lim)
	a.call("PUT", "/api/trading/limits", `{"key":"cooldown_min","value":45}`, http.StatusOK, &lim)
	a.call("PUT", "/api/trading/limits", `{"sleeve":"core","key":"capital_krw","value":1000000}`, http.StatusOK, &lim)
	if v := lim.Keys[0]; *v.Value != 4_000_000 || *v.Saved != 4_000_000 {
		t.Fatalf("capital after tightening = %+v", v)
	}
	if s := lim.Sleeves[0]; s.Values[LimitCapitalKRW] != 1_000_000 || s.Saved[LimitCapitalKRW] != 1_000_000 {
		t.Fatalf("sleeve after tightening = %+v", s)
	}
	// Tightened, the old value is now looser.
	a.call("PUT", "/api/trading/limits", `{"key":"capital_krw","value":5000000}`, http.StatusBadRequest, nil)
	audit, err := a.ledger.Audit(context.Background(), 10)
	if err != nil || len(audit) != 4 || audit[0].Action != AuditLimit || audit[0].Actor.UserID != 7 {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
}

func TestAPILogReadsTheLedger(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()

	var day struct {
		Date    string       `json:"date"`
		Intents []intentJSON `json:"intents"`
	}
	a.call("GET", "/api/trading/intents", "", http.StatusOK, &day)
	if day.Date != "2026-12-21" || len(day.Intents) != 1 {
		t.Fatalf("intents = %+v", day)
	}
	in := day.Intents[0]
	if in.Sleeve != "core" || in.FilledQuantity != 20 || *in.LimitPrice != 10_000 || in.SignalID == nil || len(in.Events) != 3 ||
		in.Events[2].Kind != EventFilled || *in.Events[2].AvgPrice != 10_000 || *in.Events[2].FX != 1 || len(in.Risk) == 0 {
		t.Fatalf("intent = %+v", in)
	}
	// A trading day starts at 07:00 in Seoul: the day before holds nothing.
	a.call("GET", "/api/trading/intents?date=2026-12-20", "", http.StatusOK, &day)
	if len(day.Intents) != 0 {
		t.Fatalf("intents of the day before = %+v", day)
	}
	a.call("GET", "/api/trading/intents?date=21-12-2026", "", http.StatusBadRequest, nil)

	var signals struct {
		Signals []signalJSON `json:"signals"`
	}
	a.call("GET", "/api/trading/signals?date=2026-12-21", "", http.StatusOK, &signals)
	if len(signals.Signals) != 1 || signals.Signals[0].ID != *in.SignalID || signals.Signals[0].Target != 20 {
		t.Fatalf("signals = %+v", signals)
	}

	// The day's snapshot is written once it ends.
	a.at("2026-12-22 08:00:00")
	a.quote("A000001", 10_100, time.Second)
	a.tick()
	var pnl struct {
		From, To string
		Rows     []pnlJSON `json:"rows"`
	}
	a.call("GET", "/api/trading/pnl", "", http.StatusOK, &pnl)
	if pnl.To != "2026-12-22" || pnl.From != "2026-09-24" || len(pnl.Rows) != 1 || pnl.Rows[0].Date != "2026-12-21" ||
		pnl.Rows[0].Unrealized != 2_000 || pnl.Rows[0].Capital != 2_500_000 {
		t.Fatalf("pnl = %+v", pnl)
	}
	a.call("GET", "/api/trading/pnl?from=2026-12-23&to=2026-12-22", "", http.StatusBadRequest, nil)
}

// The engine alerts fills and a risk rejection once until its checks change.
func TestEngineAlerts(t *testing.T) {
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	a := newAPIRig(t, alerts, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()
	got := drain(alerts)
	if len(got) != 2 || got[1] != "체결: **A000001** 매수 20주 · 묶음 core @ 10,000원" {
		t.Fatalf("alerts = %q", got)
	}

	// The owner lowers the capital below what is invested: every buy is rejected.
	if err := a.ledger.SetLimit(context.Background(), "", LimitCapitalKRW, 100_000, webActor, a.clock); err != nil {
		t.Fatal(err)
	}
	core := a.cfg.Sleeves[0].Strategy.(*fixedTargets)
	core.targets[0].Value = 30
	for _, at := range []string{"2026-12-21 11:00:00", "2026-12-21 11:31:00"} {
		a.at(at)
		a.quote("A000001", 10_000, time.Second)
		a.tick()
	}
	if n := a.count(`trade_intents WHERE risk_passed = 0`); n != 2 {
		t.Fatalf("rejected intents = %d", n)
	}
	got = drain(alerts)
	if len(got) != 1 || !strings.HasPrefix(got[0], "주문 거절(위험 검사): **A000001** 매수 10주 · 묶음 core\n걸린 검사: ") ||
		!strings.Contains(got[0], "capital") {
		t.Fatalf("alerts = %q", got)
	}
}

func TestAlertsCountHaltFailures(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	alerts := NewAlerts(func(context.Context, []byte) error {
		if fail.Load() {
			return context.DeadlineExceeded
		}
		return nil
	}, "https://stocks.example.org")
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { alerts.Run(ctx); close(done) }()
	wait := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(time.Second); alerts.HaltFailures() != n; {
			if time.Now().After(deadline) {
				t.Fatalf("halt failures = %d, want %d", alerts.HaltFailures(), n)
			}
			time.Sleep(time.Millisecond)
		}
	}
	alerts.haltChanged(State{Halt: HaltHalted, Reason: string(TriggerDrawdown)}, ActorAuto, AuditHalt, now)
	alerts.haltChanged(State{Halt: HaltHalted}, ActorWeb, AuditHalt, now)
	wait(2)
	fail.Store(false)
	alerts.haltChanged(State{Halt: HaltActive}, ActorWeb, AuditResume, now)
	wait(0)
	cancel()
	<-done
	var nilAlerts *Alerts
	nilAlerts.haltChanged(State{Halt: HaltHalted}, ActorWeb, AuditHalt, now)
	if nilAlerts.HaltFailures() != 0 {
		t.Fatal("nil alerts count failures")
	}
}

func TestPriceText(t *testing.T) {
	for v, want := range map[float64]string{0: "0원", 999: "999원", 1_000: "1,000원", 1_234_567.4: "1,234,567원", -12_345: "-12,345원"} {
		if got := priceText(v, "KRW"); got != want {
			t.Errorf("priceText(%v) = %q, want %q", v, got, want)
		}
	}
	if got := priceText(41.2, "USD"); got != "$41.20" {
		t.Errorf("dollars = %q", got)
	}
}

// POST /api/trading/live is the web half of the live lock: only an engine started in live mode takes
// it, with the owner's confirmation, and it leaves the engine halted.
func TestAPIAllowsLiveOnlyOnALiveEngineWithTheOwnersConfirmation(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.at("2026-12-21 10:00:00")
	if st := a.statusOf(); st.EngineMode != ModePaper {
		t.Fatalf("engine mode = %q", st.EngineMode)
	}
	// A paper engine: nothing to allow.
	a.call("POST", "/api/trading/live", `{"reason":"x","confirm":true}`, http.StatusConflict, nil)

	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	l.at("2026-12-21 10:00:00")
	a.rig, a.api.ledger, a.api.engine = l.rig, l.ledger, l.e
	if st := a.statusOf(); st.EngineMode != ModeLive || st.Mode != ModeOff || !st.Running || st.Reconciled {
		t.Fatalf("status before the permission = %+v", st)
	}
	a.call("POST", "/api/trading/live", `{"allow":true}`, http.StatusBadRequest, nil)
	a.call("POST", "/api/trading/live", `{"reason":"`+strings.Repeat("가", maxReason+1)+`","confirm":true}`, http.StatusBadRequest, nil)
	a.call("POST", "/api/trading/live", `{"to":"active","reason":"x","confirm":true}`, http.StatusBadRequest, nil)
	for _, body := range []string{``, `{}`, `{"reason":"made-up reason"}`, `{"confirm":true}`} {
		a.call("POST", "/api/trading/live", body, http.StatusBadRequest, nil)
	}
	if st := l.state(); !st.ChangedAt.IsZero() || l.armed != 0 {
		t.Fatalf("a refused permission changed the state: %+v", st)
	}
	var res changeJSON
	a.call("POST", "/api/trading/live", `{"reason":"made-up reason","confirm":true}`, http.StatusOK, &res)
	if !res.Changed || res.State.Mode != ModeLive || res.State.Halt != HaltHalted || res.State.Reason != "made-up reason" || res.State.ChangedBy != ActorWeb {
		t.Fatalf("permission = %+v", res)
	}
	a.call("POST", "/api/trading/live", `{"reason":"again","confirm":true}`, http.StatusOK, &res)
	if res.Changed || res.State.Mode != ModeLive {
		t.Fatalf("a second permission = %+v", res)
	}
	audit, err := l.ledger.Audit(context.Background(), 10)
	if err != nil || len(audit) != 1 || audit[0].Action != AuditMode || audit[0].Actor.UserID != 7 || len(audit[0].Actor.Session) == 0 {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	// Allowed is not resumed: that waits for the reconciliation.
	a.call("POST", "/api/trading/resume", `{"reason":"x","confirm":true}`, http.StatusConflict, nil)
	if l.armed != 0 || len(l.fake.Requests()) != 0 {
		t.Fatal("the permission alone reached the broker")
	}

	off := NewAPI(l.db, nil, nil, func(*http.Request) []byte { return IdentityRef("owner@example.com") })
	rec := httptest.NewRecorder()
	off.postLive(rec, httptest.NewRequest("POST", "/api/trading/live", strings.NewReader(`{"reason":"x","confirm":true}`)), 7)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without an engine: %d", rec.Code)
	}
	if st := a.statusOf(); st.EngineMode != ModeLive || st.Mode != ModeLive || st.Halt != HaltHalted {
		t.Fatalf("status after the permission = %+v", st)
	}
}

func TestAPIStatusShowsTheCash(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()
	st := a.statusOf()
	// The capital less the cost of 20 shares at 10,000 won; the account's includes the unallotted half.
	if core := st.Sleeves[0]; *core.Cash != 2_300_000 || *st.Account.Cash != 4_800_000 {
		t.Fatalf("cash = %v, account %v", *core.Cash, *st.Account.Cash)
	}
}

func TestAPIPerformance(t *testing.T) {
	core := Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}
	// A sleeve without capital buys nothing; its symbol is the benchmark.
	dca := Sleeve{ID: "dca", Strategy: Accumulate{Symbol: "A000002", Day: 1, Months: 12}}
	a := newAPIRig(t, nil, core, dca)
	var got performanceJSON
	a.call("GET", "/api/trading/performance", "", http.StatusOK, &got)
	if got.Start != nil || got.Account != nil || len(got.Sleeves) != 0 || got.Benchmark != nil {
		t.Fatalf("performance before the start = %+v", got)
	}

	closes := []Close{{Date: "2026-12-17", Close: 19_000}, {Date: "2026-12-18", Close: 20_000}, {Date: "2026-12-21", Close: 20_400}}
	a.cfg.Daily = func(_ context.Context, symbols []string, from string) (map[string][]Close, error) {
		// The strategies read theirs too; the benchmark reads its own a month before the start.
		if len(symbols) == 1 && (symbols[0] != "A000002" || from > "2026-11-21") {
			t.Errorf("daily closes of %v from %s", symbols, from)
		}
		return map[string][]Close{"A000002": closes}, nil
	}
	a.restart()
	a.api.engine = a.e
	a.quote("A000002", 20_000, time.Second)
	a.startAndFill()
	a.at("2026-12-22 08:00:00")
	a.quote("A000001", 10_100, time.Second)
	a.quote("A000002", 20_600, time.Second)
	a.tick()

	a.call("GET", "/api/trading/performance", "", http.StatusOK, &got)
	points := func(c []curvePointJSON) string {
		var out []string
		for _, p := range c {
			out = append(out, fmt.Sprintf("%s %s %.0f", p.Date, p.Kind, p.Equity))
		}
		return strings.Join(out, ", ")
	}
	if got.Start == nil || *got.Start != "2026-12-21" || got.Account == nil || got.Account.Capital != 5_000_000 {
		t.Fatalf("performance = %+v", got)
	}
	if p := points(got.Account.Points); p != "2026-12-21 start 5000000, 2026-12-21 close 5002000, 2026-12-22 now 5002000" {
		t.Fatalf("account = %s", p)
	}
	// The sleeve without capital has no curve.
	if len(got.Sleeves) != 1 || got.Sleeves[0].ID != "core" || got.Sleeves[0].Capital != 2_500_000 ||
		points(got.Sleeves[0].Points) != "2026-12-21 start 2500000, 2026-12-21 close 2502000, 2026-12-22 now 2502000" {
		t.Fatalf("sleeves = %+v", got.Sleeves)
	}
	// 5,000,000 won in A000002 at the last close before the start, 20,000 won: 250 shares.
	b := got.Benchmark
	if b == nil || b.Symbol != "A000002" || b.BaseDate != "2026-12-18" || b.BaseClose != 20_000 ||
		points(b.Points) != "2026-12-21 start 5000000, 2026-12-21 close 5100000, 2026-12-22 now 5150000" {
		t.Fatalf("benchmark = %+v", b)
	}

	// Without a close before the start there is nothing to compare with.
	closes = closes[2:]
	a.call("GET", "/api/trading/performance", "", http.StatusOK, &got)
	if got.Benchmark != nil || got.Account == nil {
		t.Fatalf("performance without a base close = %+v", got)
	}
}

func TestAPILogSpansDays(t *testing.T) {
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()
	// The next day a second order is rejected by the price band: it was decided at a price far off the last.
	a.at("2026-12-22 10:00:00")
	if _, err := a.ledger.RecordIntent(context.Background(), Intent{ClientOrderID: "c-x", Sleeve: "core", Broker: BrokerPaper,
		Mode: ModePaper, Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideSell, OrderType: OrderLimit, Quantity: 5,
		LimitPrice: 11_000, ExpectedAmount: 55_000, Risk: []byte(`{"outcome":"reject"}`), CreatedAt: a.clock}); err != nil {
		t.Fatal(err)
	}
	a.call("POST", "/api/trading/halt", `{"reason":"check"}`, http.StatusOK, nil)

	var got struct {
		From, To string
		Intents  []intentJSON `json:"intents"`
		Audit    []auditJSON  `json:"audit"`
	}
	a.call("GET", "/api/trading/log", "", http.StatusOK, &got)
	if got.From != "2026-12-16" || got.To != "2026-12-22" || len(got.Intents) != 2 {
		t.Fatalf("log = %+v", got)
	}
	// Newest first: the rejected sell, then the filled buy with its signal and events.
	if in := got.Intents[0]; in.State != StateRejected || in.Signal != nil || len(in.Events) != 0 {
		t.Fatalf("rejected intent = %+v", in)
	}
	if in := got.Intents[1]; in.State != StateFilled || in.Signal == nil || in.Signal.ID != *in.SignalID || in.Signal.Target != 20 ||
		len(in.Events) != 3 || in.FilledQuantity != 20 {
		t.Fatalf("filled intent = %+v", in)
	}
	var actions []string
	for _, e := range got.Audit {
		actions = append(actions, string(e.Action))
	}
	if strings.Join(actions, ",") != "halt,resume,mode" {
		t.Fatalf("audit = %v", actions)
	}

	a.call("GET", "/api/trading/log?from=2026-12-22&to=2026-12-22", "", http.StatusOK, &got)
	if len(got.Intents) != 1 || len(got.Audit) != 1 {
		t.Fatalf("log of one day = %+v", got)
	}
	a.call("GET", "/api/trading/log?from=2026-12-23&to=2026-12-22", "", http.StatusBadRequest, nil)
	a.call("GET", "/api/trading/log?from=2026-09-21&to=2026-12-22", "", http.StatusBadRequest, nil)
	a.call("GET", "/api/trading/log?from=2026-09-22&to=2026-12-22", "", http.StatusOK, nil)
	a.call("GET", "/api/trading/log?to=12/22", "", http.StatusBadRequest, nil)
}

// The fills of a symbol come from both books, the latest first, each with its signal and the note the
// engine kept; intents without a fill and other symbols are left out.
func TestAPIFills(t *testing.T) {
	ctx := context.Background()
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()

	// Book B: a buy of which 3 shares filled, written without a note, a rejected one and a fill of another
	// symbol.
	b := NewBookLedger(a.db, BookB)
	at := a.clock.Add(time.Hour)
	sig, err := b.RecordSignal(ctx, Signal{Sleeve: "core", Strategy: "fixed", Version: 1, Mode: ModePaper, AsOf: at, Symbol: "A000001",
		TargetKind: TargetQuantity, Target: 5, Evidence: []byte(`{}`), CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	for i, in := range []Intent{
		{ClientOrderID: "b-1", Sleeve: "core", SignalID: sig, Symbol: "A000001", Quantity: 5, RiskPassed: true},
		{ClientOrderID: "b-2", Sleeve: "core", Symbol: "A000001", Quantity: 5},
		{ClientOrderID: "b-3", Sleeve: "core", Symbol: "A000002", Quantity: 5, RiskPassed: true},
	} {
		in.Broker, in.Mode, in.Market, in.Currency, in.Side, in.OrderType = BrokerPaper, ModePaper, "KR", "KRW", SideBuy, OrderLimit
		in.LimitPrice, in.ExpectedAmount, in.Risk, in.CreatedAt = 10_100, in.Quantity*10_100, []byte(`{}`), at
		id, err := b.RecordIntent(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if !in.RiskPassed {
			continue
		}
		for _, e := range []OrderEvent{{Kind: EventSent}, {Kind: EventAccepted, BrokerOrderID: "p"},
			{Kind: EventPartiallyFilled, FilledQuantity: 3, AvgPrice: 10_050, FX: 1, BrokerOrderID: "p"}} {
			e.IntentID, e.At = id, at.Add(time.Duration(i+1)*time.Minute)
			if _, err := b.AppendEvent(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
	}

	var got struct {
		Symbol string     `json:"symbol"`
		Fills  []fillJSON `json:"fills"`
	}
	a.call("GET", "/api/trading/fills?symbol=A000001", "", http.StatusOK, &got)
	if got.Symbol != "A000001" || len(got.Fills) != 2 {
		t.Fatalf("fills = %+v", got)
	}
	if f := got.Fills[0]; f.Book != BookB || f.Quantity != 3 || f.Price != 10_050 || f.Date != "2026-12-21" ||
		f.Intent.Signal == nil || string(f.Intent.Signal.Note) != "null" || f.Review != nil {
		t.Fatalf("book B fill = %+v", f)
	}
	f := got.Fills[1]
	if f.Book != BookA || f.Quantity != 20 || f.Intent.State != StateFilled || f.Intent.Side != SideBuy || f.Intent.Signal == nil {
		t.Fatalf("book A fill = %+v", f)
	}
	var note SignalNote
	if err := json.Unmarshal(f.Intent.Signal.Note, &note); err != nil || note.Held != 0 || note.Want != 20 || note.Shares != 20 ||
		note.Order != f.Intent.Quantity || note.Multiplier != 0 {
		t.Fatalf("note = %s (%v)", f.Intent.Signal.Note, err)
	}

	a.call("GET", "/api/trading/fills?symbol=ZZZZ", "", http.StatusOK, &got)
	if len(got.Fills) != 0 {
		t.Fatalf("fills of a symbol never traded = %+v", got)
	}
	a.call("GET", "/api/trading/fills", "", http.StatusBadRequest, nil)
	a.call("GET", "/api/trading/fills?symbol=%20A", "", http.StatusBadRequest, nil)
	a.call("GET", "/api/trading/fills?symbol="+strings.Repeat("A", 17), "", http.StatusBadRequest, nil)
}
