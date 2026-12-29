package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

// releaseRig is a live rig whose sleeve's order of 20 shares got no answer and is stuck under a halt,
// and the API its owner (user 7) releases it through.
type releaseRig struct {
	*liveRig
	alerts *Alerts
	want   *fixedTargets
	symbol string
	price  float64
	stuck  Intent
}

// newReleaseRig makes the stuck order on side: a buy, or the sale of 20 shares bought before it. placed
// says whether the lost order reached Toss.
func newReleaseRig(t *testing.T, symbol, side string, placed bool) *releaseRig {
	t.Helper()
	want := hold(symbol, 20)
	r := &releaseRig{liveRig: newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want}), want: want, symbol: symbol, price: 10_000,
		alerts: NewAlerts(func(context.Context, []byte) error { return nil }, "")}
	r.cfg.Alerts = r.alerts
	r.restart()
	r.at("2026-12-21 10:00:00")
	if symbol == "ZZZZ" {
		r.price = 10
		r.atNY("2026-12-21 10:00:00")
	}
	r.allow()
	r.next(0)
	r.resume()
	if side == SideSell {
		r.next(time.Minute)
		r.fake.Fill(r.last().BrokerOrderID, 20, r.price)
		r.next(time.Minute)
		want.targets[0].Value = 0
	}
	if placed {
		r.fake.LoseAnswers(1)
	} else {
		r.fail(http.MethodPost, "")
	}
	r.next(40 * time.Minute)
	r.fake.Answer(nil)
	if _, _, err := r.e.ApplyHalt(r.ctx, ownersHalt, r.clock); err != nil {
		t.Fatal(err)
	}
	r.next(time.Minute)
	r.stuck = r.last()
	if r.stuck.State != StateStuck || r.stuck.Side != side || r.stuck.Quantity != 20 || r.stuck.BrokerOrderID != "" {
		t.Fatalf("the order without an answer = %+v", r.stuck)
	}
	drain(r.alerts)
	return r
}

// next moves the clock (the made-up Toss's too) on by d, with a fresh trade at the rig's price, and runs
// one check.
func (r *releaseRig) next(d time.Duration) {
	r.t.Helper()
	r.clock = r.clock.Add(d)
	r.fake.At(r.clock)
	r.quote(r.symbol, r.price, time.Second)
	r.step()
}

// fail makes Toss answer 500 to the order requests of method whose query has part.
func (r *releaseRig) fail(method, part string) {
	r.fake.Answer(func(q tosstest.Request) (int, string) {
		if q.Method == method && strings.Contains(q.Path+"?"+q.Query, part) {
			return http.StatusInternalServerError, "internal-error"
		}
		return 0, ""
	})
}

func (r *releaseRig) last() Intent {
	r.t.Helper()
	all := r.intents()
	return all[len(all)-1]
}

// lost is Toss's id of the order whose answer was lost.
func (r *releaseRig) lost() string {
	ids := r.fake.OrderIDs()
	return ids[len(ids)-1]
}

// send posts body to the release route as the owner.
func (r *releaseRig) send(body string) (int, string) {
	return r.ask("POST", "/api/trading/release", body)
}

// ask sends one request to the API as the owner.
func (r *releaseRig) ask(method, target, body string) (int, string) {
	mux := http.NewServeMux()
	api := NewAPI(r.db, r.e, r.alerts, func(*http.Request) []byte { return IdentityRef("a@example.com") })
	api.now = func() time.Time { return r.clock }
	api.Register(mux, func(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) { h(w, req, 7) }
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec.Code, rec.Body.String()
}

// outcome is a confirmed release of the stuck order with these fills.
func (r *releaseRig) outcome(filled, price, fx float64) string {
	return fmt.Sprintf(`{"intentId":%d,"filledQuantity":%v,"avgPrice":%v,"fx":%v,"reason":"made-up check","confirm":true}`, r.stuck.ID,
		filled, price, fx)
}

func (r *releaseRig) held() float64 {
	r.t.Helper()
	books, err := r.e.books(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return books["core"].held(r.symbol)
}

// releases are the release rows of the audit.
func (r *releaseRig) releases() []AuditEntry {
	r.t.Helper()
	all, err := r.ledger.Audit(r.ctx, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []AuditEntry
	for _, a := range all {
		if a.Action == AuditRelease {
			out = append(out, a)
		}
	}
	return out
}

// refused checks that a release with body is refused with status and words, and changes nothing.
func (r *releaseRig) refused(body string, status int, words string) {
	r.t.Helper()
	before, held := r.kinds(r.stuck.ID), r.held()
	if code, text := r.send(body); code != status || !strings.Contains(text, words) {
		r.t.Errorf("release %s = %d %q, want %d %q", body, code, text, status, words)
	}
	if in := r.intent(r.stuck.ID); in.State != StateStuck || r.kinds(r.stuck.ID) != before || len(r.releases()) != 0 || r.held() != held ||
		len(drain(r.alerts)) != 0 {
		r.t.Fatalf("after the refusal of %s: %+v, events %s, audit %+v", body, in, r.kinds(r.stuck.ID), r.releases())
	}
}

// A stuck order ends with what the owner read in the app, once: its fills are in the ledger, the halt
// stays, the order is never sent again, and after the owner's resume the symbol takes orders again, after
// a restart as well.
func TestReleaseEndsAStuckOrderWithItsOutcome(t *testing.T) {
	for _, symbol := range []string{"A000001", "ZZZZ"} {
		for _, side := range []string{SideBuy, SideSell} {
			for _, tc := range []struct {
				name   string
				placed bool
				filled float64
				state  IntentState
			}{
				{"never placed", false, 0, StateCanceled},
				{"canceled without a fill", true, 0, StateCanceled},
				{"filled in part", true, 8, StateCanceled},
				{"filled", true, 20, StateFilled},
			} {
				for _, restart := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s %s, restart %v", symbol, side, tc.name, restart), func(t *testing.T) {
						r := newReleaseRig(t, symbol, side, tc.placed)
						orderID, price, fx, booked := "", 0.0, 0.0, 0.0
						if tc.placed {
							orderID = r.lost()
							if tc.filled > 0 {
								r.fake.Fill(orderID, tc.filled, r.price)
								price, booked = r.price, 1
								if symbol == "ZZZZ" {
									fx, booked = 1_390, 1_390
								}
							}
							if tc.filled < 20 {
								r.fake.Expire(orderID)
							}
						}
						sent, state := r.fake.Count("POST", "/api/v1/orders"), r.state()
						had := r.held()

						if code, text := r.send(r.outcome(tc.filled, price, fx)); code != http.StatusOK || !strings.Contains(text, string(tc.state)) {
							t.Fatalf("release = %d %s", code, text)
						}
						if code, _ := r.send(r.outcome(tc.filled, price, fx)); code != http.StatusConflict {
							t.Fatalf("the second press = %d", code)
						}
						if restart {
							r.restart()
						}
						r.next(time.Minute)
						r.next(time.Minute)

						in := r.intent(r.stuck.ID)
						if in.State != tc.state || in.BrokerOrderID != orderID || r.kinds(in.ID) != "sent,unknown,stuck,"+string(tc.state) {
							t.Fatalf("released = %+v, events %s", in, r.kinds(in.ID))
						}
						events, err := r.ledger.Events(r.ctx, in.ID)
						if err != nil {
							t.Fatal(err)
						}
						if ev := events[3]; ev.FilledQuantity != tc.filled || ev.AvgPrice != price || ev.FX != booked {
							t.Fatalf("event = %+v", ev)
						}
						holds := had + tc.filled
						if side == SideSell {
							holds = had - tc.filled
						}
						if r.held() != holds {
							t.Fatalf("the ledger holds %v, want %v", r.held(), holds)
						}
						audit := r.releases()
						if len(audit) != 1 || audit[0].Actor.Kind != ActorWeb || audit[0].Actor.UserID != 7 || len(audit[0].Actor.Session) == 0 {
							t.Fatalf("audit = %+v", audit)
						}
						var detail releaseDetail
						if err := json.Unmarshal(audit[0].Detail, &detail); err != nil || !reflect.DeepEqual(detail, releaseDetail{Intent: in.ID, Sleeve: "core",
							Symbol: symbol, Side: side, Currency: in.Currency, Quantity: 20, Filled: tc.filled, AvgPrice: price, FX: booked,
							Broker: BrokerToss, BrokerOrderID: orderID, Reason: "made-up check"}) {
							t.Fatalf("audit detail = %+v, %v", detail, err)
						}
						if st := r.state(); st != state || st.Halt != HaltHalted || !r.e.Reconciled() {
							t.Fatalf("state = %+v, want %+v, reconciled %v", st, state, r.e.Reconciled())
						}
						if n := len(drain(r.alerts)); n != 1 {
							t.Fatalf("%d alerts", n)
						}

						// Nothing goes out until the owner resumes; then the sleeve's next target does.
						if n := r.fake.Count("POST", "/api/v1/orders"); n != sent || len(r.intents()) != int(in.ID) {
							t.Fatalf("%d orders sent, %d before the release", n, sent)
						}
						r.want.targets[0].Value = holds + 3
						r.resume()
						r.next(40 * time.Minute)
						if got := r.last(); got.ID == in.ID || got.State != StateAccepted || got.Side != SideBuy || got.Quantity != 3 ||
							r.fake.Count("POST", "/api/v1/orders") != sent+1 || r.state().Halt != HaltActive {
							t.Fatalf("after the resume: %+v, state %+v", got, r.state())
						}
					})
				}
			}
		}
	}
}

// An outcome the order's terms rule out, or a request without the owner's confirmation, is refused before
// the broker is asked.
func TestReleaseRefusesAnOutcomeTheOrderCannotHave(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideBuy, true)
	r.fake.Fill(r.lost(), 8, 10_000)
	r.fake.Expire(r.lost())
	asked := len(r.fake.Requests())
	id := r.stuck.ID
	for _, body := range []string{``, `{}`, `[]`,
		fmt.Sprintf(`{"intentId":%d,"reason":"x","confirm":true}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":null,"reason":"x","confirm":true}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":"8","reason":"x","confirm":true}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":0,"reason":"x","confirm":true,"extra":1}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":0,"reason":"%s","confirm":true}`, id, strings.Repeat("가", maxReason+1)),
	} {
		r.refused(body, http.StatusBadRequest, "bad release request")
	}
	for _, body := range []string{
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":0,"reason":"x"}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":0,"confirm":true}`, id),
		fmt.Sprintf(`{"intentId":%d,"filledQuantity":0,"reason":"  ","confirm":true}`, id),
	} {
		r.refused(body, http.StatusBadRequest, "confirmation")
	}
	for _, tc := range []struct {
		filled, price, fx float64
		words             string
	}{
		{-1, 10_000, 0, "정수"}, {1.5, 10_000, 0, "정수"}, {21, 10_000, 0, "주문 수량(20주)보다"},
		{8, 0, 0, "0보다 커야"}, {8, -1, 0, "0보다 커야"},
		{8, 10_000, 1, "환율을 적지 않습니다"}, {0, 10_000, 0, "체결이 없으면"}, {0, 0, 1_400, "체결이 없으면"},
	} {
		r.refused(r.outcome(tc.filled, tc.price, tc.fx), http.StatusBadRequest, tc.words)
	}
	r.refused(`{"intentId":999,"filledQuantity":0,"reason":"x","confirm":true}`, http.StatusNotFound, "원장에 없는")
	for _, req := range []ReleaseRequest{
		{Actor: webActor, IntentID: id},
		{Actor: Actor{Kind: ActorAuto}, IntentID: id, Confirmed: true},
		{Actor: Actor{Kind: ActorDiscord}, IntentID: id, Confirmed: true},
	} {
		if _, _, err := r.e.Release(r.ctx, req, r.clock); err == nil || r.intent(id).State != StateStuck {
			t.Fatalf("release by %+v: %v", req, err)
		}
	}

	d := newReleaseRig(t, "ZZZZ", SideSell, true)
	d.fake.Fill(d.lost(), 20, 10)
	for _, tc := range []struct {
		price, fx float64
		words     string
	}{
		{10, 0, "환율을 0보다"}, {10, -1_400, "환율을 0보다"}, {10, 140, "10% 넘게"}, {10, 1_600, "10% 넘게"},
	} {
		d.refused(d.outcome(20, tc.price, tc.fx), http.StatusBadRequest, tc.words)
	}
	if n := len(r.fake.Requests()); n != asked {
		t.Fatalf("%d requests to the broker", n-asked)
	}
	// Whether the order was changed in the app is the broker's to say: this one was not.
	r.refused(r.outcome(8, 10_001, 0), http.StatusBadRequest, "지정가(10,000원)보다 높습니다")
	d.refused(d.outcome(20, 9.99, 1_400), http.StatusBadRequest, "지정가($10.00)보다 낮습니다")
}

// Only a stuck order is released: one the engine follows or that ended stays as it is.
func TestReleaseTakesOnlyAStuckOrder(t *testing.T) {
	l := newLiveRig(t, core)
	in := l.start()
	r := &releaseRig{liveRig: l, symbol: "A000001", price: 10_000, stuck: in}
	for _, want := range []IntentState{StateAccepted, StateFilled} {
		if want == StateFilled {
			l.fake.Fill(in.BrokerOrderID, 20, 10_000)
			r.next(time.Minute)
		}
		code, text := r.send(r.outcome(0, 0, 0))
		if got := l.intent(in.ID); code != http.StatusConflict || !strings.Contains(text, "결과를 모르는 상태가 아닙니다") || got.State != want ||
			len(r.releases()) != 0 {
			t.Fatalf("release of an order %s = %d %s, now %s", want, code, text, got.State)
		}
	}
}

// An outcome the broker's orders contradict releases nothing and says what the broker shows.
func TestReleaseRefusesWhatTheBrokersOrdersContradict(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideBuy, true)
	const standing = "아직 서 있습니다"
	r.refused(r.outcome(0, 0, 0), http.StatusConflict, standing)
	r.fake.Fill(r.lost(), 8, 9_990)
	r.refused(r.outcome(8, 9_990, 0), http.StatusConflict, standing)
	r.fake.Expire(r.lost())
	for _, o := range [][2]float64{{0, 0}, {7, 9_990}, {20, 9_990}, {8, 9_900}} {
		r.refused(r.outcome(o[0], o[1], 0), http.StatusConflict, "8주 체결, 평균 9,990원")
	}
	// The app may show the average rounded.
	if code, text := r.send(r.outcome(8, 9_990.4, 0)); code != http.StatusOK {
		t.Fatalf("release = %d %s", code, text)
	}

	n := newReleaseRig(t, "A000001", SideBuy, false)
	n.refused(n.outcome(20, 10_000, 0), http.StatusConflict, "이 주문이 없습니다")
	// The owner bought the same shares in the app afterwards: the ledger may take them for the order's.
	n.fake.Fill(n.fake.PlaceInTheApp("A000001", "BUY", "20", "9900"), 20, 9_900)
	n.refused(n.outcome(0, 0, 0), http.StatusConflict, "20주 체결, 평균 9,900원")

	// Changed in the app, the order went on as another one: both count together.
	c := newReleaseRig(t, "A000001", SideBuy, true)
	c.fake.Fill(c.lost(), 3, 10_000)
	c.fake.SetStatus(c.lost(), "REPLACED", false)
	c.fake.Fill(c.fake.PlaceInTheApp("A000001", "BUY", "17", "9900"), 17, 9_900)
	c.refused(c.outcome(0, 0, 0), http.StatusConflict, "20주 체결, 평균 9,915원")
	c.refused(c.outcome(3, 10_000, 0), http.StatusConflict, "20주 체결, 평균 9,915원")
	if code, text := c.send(c.outcome(20, 9_915, 0)); code != http.StatusOK || c.held() != 20 {
		t.Fatalf("release = %d %s, held %v", code, text, c.held())
	}
}

// Neither is one the broker's holdings contradict, nor any while the broker does not answer.
func TestReleaseNeedsTheBrokersHoldingsAndAnswers(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideBuy, true)
	r.fake.Fill(r.lost(), 20, 10_000)
	full := r.outcome(20, 10_000, 0)
	for _, part := range []string{"/api/v1/holdings", "/api/v1/orders?status=OPEN", "status=CLOSED"} {
		r.fail(http.MethodGet, part)
		r.refused(full, http.StatusBadGateway, "읽지 못해")
	}
	r.fake.Answer(nil)
	r.fake.Hold("A000001", -5)
	r.refused(full, http.StatusConflict, "20주 이상 들고 있어야 하는데 증권사 보유는 15주")
	r.fake.Hold("A000001", 5)
	if code, text := r.send(full); code != http.StatusOK {
		t.Fatalf("release = %d %s", code, text)
	}

	// A sale the order list left out shows in the holdings.
	s := newReleaseRig(t, "A000001", SideSell, false)
	s.fake.Hold("A000001", -20)
	s.refused(s.outcome(0, 0, 0), http.StatusConflict, "20주 이상 들고 있어야 하는데 증권사 보유는 0주")
}

// Requests at once, beside the engine's checks, book one outcome.
func TestReleaseAtOnceIsBookedOnce(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideBuy, true)
	r.fake.Fill(r.lost(), 20, 10_000)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Go(func() { codes[i], _ = r.send(r.outcome(20, 10_000, 0)) })
	}
	wg.Go(func() {
		if err := r.e.step(r.ctx); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	done := 0
	for _, code := range codes {
		if code == http.StatusOK {
			done++
		} else if code != http.StatusConflict {
			t.Errorf("a release beside another = %d", code)
		}
	}
	if done != 1 || r.kinds(r.stuck.ID) != "sent,unknown,stuck,filled" || len(r.releases()) != 1 || r.held() != 20 {
		t.Fatalf("%d releases, events %s, audit %+v, held %v", done, r.kinds(r.stuck.ID), r.releases(), r.held())
	}
}

// Without its audit row nothing of a release is kept.
func TestReleaseIsOneTransaction(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideBuy, true)
	r.fake.Fill(r.lost(), 20, 10_000)
	if _, err := r.db.Exec(`CREATE TRIGGER made_up BEFORE INSERT ON trading_audit WHEN NEW.action = 'release'
		BEGIN SELECT RAISE(ABORT, 'made-up'); END`); err != nil {
		t.Fatal(err)
	}
	r.refused(r.outcome(20, 10_000, 0), http.StatusInternalServerError, "")
	if _, err := r.db.Exec(`DROP TRIGGER made_up`); err != nil {
		t.Fatal(err)
	}
	if code, text := r.send(r.outcome(20, 10_000, 0)); code != http.StatusOK {
		t.Fatalf("release = %d %s", code, text)
	}
}

// The order of a broker stop that triggered waits behind the stuck order to be booked: the shares it
// sold do not keep the stuck order from being released.
func TestReleaseCountsTheSaleOfAWaitingStop(t *testing.T) {
	s := newStopRig(t, true)
	stop := s.held()
	s.want.targets[0].Value = 30
	s.fake.Answer(func(q tosstest.Request) (int, string) {
		if q.Method == http.MethodPost && q.Path == "/api/v1/orders" {
			return http.StatusInternalServerError, "internal-error"
		}
		return 0, ""
	})
	s.next("2026-12-21 10:40:00", 10_000)
	s.fake.Answer(nil)
	if _, _, err := s.e.ApplyHalt(s.ctx, ownersHalt, s.clock); err != nil {
		t.Fatal(err)
	}
	s.next("2026-12-21 10:41:00", 10_000)
	stuck := s.last()
	s.fake.Fill(s.fake.Trigger(stop.ID), 20, 9_490)
	s.next("2026-12-21 10:42:00", 9_490)
	if row := s.rows()[0]; stuck.State != StateStuck || row.Stage != StageTriggered || row.IntentID != 0 {
		t.Fatalf("the stop behind the stuck order: %+v, %+v", stuck, row)
	}
	if _, _, err := s.e.Release(s.ctx, ReleaseRequest{Actor: webActor, IntentID: stuck.ID, Reason: "made-up", Confirmed: true}, s.clock); err != nil {
		t.Fatal(err)
	}
	s.next("2026-12-21 10:43:00", 9_490)
	if row := s.rows()[0]; row.IntentID == 0 || s.intent(row.IntentID).State != StateFilled || !s.e.Reconciled() {
		t.Fatalf("the stop after the release: %+v, reconciled %v", row, s.e.Reconciled())
	}
}

// The paper broker's account is compared the same way, and the status lists the stuck orders.
func TestReleaseOnThePaperBroker(t *testing.T) {
	r := newWatchedRig(t, shares("A000001", 5))
	r.w.lost = true
	r.begin()
	r.halt()
	r.mustStep("2026-12-21 10:02:00")
	api := NewAPI(r.db, r.e, r.alerts, func(*http.Request) []byte { return nil })
	api.now = r.e.now
	st, _, err := api.status(context.Background())
	if err != nil || len(st.Stuck) != 1 || st.Stuck[0].Symbol != "A000001" {
		t.Fatalf("status = %+v, %v", st.Stuck, err)
	}
	req := ReleaseRequest{Actor: webActor, IntentID: st.Stuck[0].ID, Filled: 5, AvgPrice: 10_000, Reason: "made-up", Confirmed: true}
	if _, _, err := r.e.Release(context.Background(), req, r.clock); err == nil {
		t.Fatal("a fill the paper broker does not have was booked")
	}
	req.Filled, req.AvgPrice = 0, 0
	if in, _, err := r.e.Release(context.Background(), req, r.clock); err != nil || in.State != StateCanceled {
		t.Fatalf("release = %+v, %v", in, err)
	}
	if st, _, err = api.status(context.Background()); err != nil || len(st.Stuck) != 0 || st.Halt != HaltHalted {
		t.Fatalf("status after = %+v, %v", st, err)
	}
	r.w.lost = false
	r.resume()
	r.mustStep("2026-12-21 10:40:00")
	if got := r.intents(); len(got) != 2 || got[1].State != StateAccepted || len(r.w.submits) != 2 || r.w.submits[0] == r.w.submits[1] {
		t.Fatalf("after the resume: %+v, submits %v", got, r.w.submits)
	}
}

// splitWhileStuck is a stuck order that filled whole on Monday, and the next day's first look at a trade
// at price: after a split of ratio num for den, known when stored.
func splitWhileStuck(t *testing.T, side string, price, num, den float64, stored bool) (*releaseRig, *splitStore) {
	t.Helper()
	r := newReleaseRig(t, "A000001", side, true)
	r.fake.Fill(r.lost(), 20, 10_000)
	store := &splitStore{now: func() time.Time { return r.clock }}
	store.wire(&r.cfg)
	r.restart()
	r.next(time.Minute)
	if stored {
		store.splits = []Split{{"A000001", "2026-12-22", num, den}}
	}
	r.price = price
	r.next(24 * time.Hour)
	return r, store
}

// A fill released after a split counts as the shares of the day its order went out, written as the broker
// lists the order: the split then changes it once, and a sale before the split leaves nothing behind.
func TestReleaseAfterASplitCountsTheSharesOfTheOrdersDay(t *testing.T) {
	for _, tc := range []struct {
		name, side        string
		price, num, den   float64
		credited          float64 // shares the split added at the broker
		want, avg, profit float64
	}{
		{"buy, 2 for 1", SideBuy, 5_000, 2, 1, 20, 40, 5_000, 0},
		{"buy, 1 for 10", SideBuy, 100_000, 1, 10, -18, 2, 100_000, 0},
		{"sale, 2 for 1", SideSell, 5_000, 2, 1, 0, 0, 0, 0},
		{"sale, 1 for 10", SideSell, 100_000, 1, 10, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := splitWhileStuck(t, tc.side, tc.price, tc.num, tc.den, true)
			r.fake.Hold("A000001", tc.credited)
			drain(r.alerts)
			// The order is written as it was, not as the shares are now.
			if code, text := r.send(r.outcome(20*tc.num/tc.den, tc.price, 0)); code != http.StatusBadRequest && code != http.StatusConflict {
				t.Fatalf("release in the shares after the split = %d %s", code, text)
			}
			if code, text := r.send(r.outcome(20, 10_000, 0)); code != http.StatusOK {
				t.Fatalf("release = %d %s", code, text)
			}
			events, err := r.ledger.Events(r.ctx, r.stuck.ID)
			if err != nil || !events[len(events)-1].At.Equal(r.clock) {
				t.Fatalf("events = %+v, %v; released at %v", events, err, r.clock)
			}
			for _, d := range []time.Duration{time.Minute, 11 * time.Minute} {
				r.next(d)
				books, err := r.e.books(r.ctx)
				if err != nil {
					t.Fatal(err)
				}
				p := books["core"]
				if l := p.lots["A000001"]; l.qty != tc.want || !near(l.avg(), tc.avg) || !near(p.realized["2026-12-22"], tc.profit) ||
					len(p.oversold) != 0 {
					t.Fatalf("the ledger = %+v at %v, realized %v", l, l.avg(), p.realized)
				}
			}
			if !r.e.Reconciled() || r.e.waitsOnSplit("A000001") || r.state().Halt != HaltHalted {
				t.Fatalf("after the release: reconciled %v, splits %+v, state %+v", r.e.Reconciled(), r.e.splits.holds, r.state())
			}
		})
	}
}

// While a split of the symbol is in doubt nothing is released, whatever the outcome; once it is told the
// same outcome is.
func TestReleaseWaitsForASplitInDoubt(t *testing.T) {
	const doubt = "액면분할·병합이 있었는지 확인하는 중"
	// The price halved and no data says why.
	r, store := splitWhileStuck(t, SideBuy, 5_000, 2, 1, false)
	drain(r.alerts)
	r.refused(r.outcome(20, 10_000, 0), http.StatusConflict, doubt)
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.fake.Hold("A000001", 20)
	if code, text := r.send(r.outcome(20, 10_000, 0)); code != http.StatusOK {
		t.Fatalf("release once the split is known = %d %s", code, text)
	}

	// The data has a split the price does not show yet. It is none of the shares sold the day before it.
	for side, want := range map[string]int{SideBuy: http.StatusConflict, SideSell: http.StatusOK} {
		w, _ := splitWhileStuck(t, side, 10_000, 2, 1, true)
		w.board.quotes["A000001"] = Quote{Market: "KR", Currency: "KRW", Price: 10_000, At: w.clock.Add(-24 * time.Hour)}
		if err := w.e.step(w.ctx); err != nil {
			t.Fatal(err)
		}
		if code, text := w.send(w.outcome(20, 10_000, 0)); code != want || want == http.StatusConflict && !strings.Contains(text, doubt) {
			t.Fatalf("release of a %s before a split not seen yet = %d %s", side, code, text)
		}
	}

	// The broker has not credited the shares of a split the ledger counts already.
	h := newReleaseRig(t, "A000001", SideSell, false)
	hs := &splitStore{now: func() time.Time { return h.clock }, splits: []Split{{"A000001", "2026-12-22", 2, 1}}}
	hs.wire(&h.cfg)
	h.restart()
	h.price = 5_000
	h.next(24 * time.Hour)
	drain(h.alerts)
	h.refused(h.outcome(0, 0, 0), http.StatusConflict, "액면분할·병합만큼 다릅니다")
	h.fake.Hold("A000001", 20)
	if code, text := h.send(h.outcome(0, 0, 0)); code != http.StatusOK || h.held() != 40 {
		t.Fatalf("release with the shares there = %d %s, held %v", code, text, h.held())
	}
}

// A day later the splits since have to read: without today's quote or the stored splits nothing is released.
func TestReleaseOfAnEarlierDayNeedsTheQuoteAndTheSplits(t *testing.T) {
	r, _ := splitWhileStuck(t, SideBuy, 10_000, 1, 1, false)
	drain(r.alerts)
	read := r.e.cfg.Splits
	r.e.cfg.Splits = func(context.Context, []string, string) ([]Split, error) { return nil, errMadeUpRead }
	r.refused(r.outcome(20, 10_000, 0), http.StatusBadGateway, "분할·병합 자료를 읽지 못해")
	r.e.cfg.Splits = read
	r.clock = r.clock.Add(24 * time.Hour)
	r.refused(r.outcome(20, 10_000, 0), http.StatusBadGateway, "오늘 시세를 읽지 못해")
	r.next(time.Minute)
	if code, text := r.send(r.outcome(20, 10_000, 0)); code != http.StatusOK {
		t.Fatalf("release = %d %s", code, text)
	}
}

// Beside book B the engine's clock is that of its checks: a release is booked at its own time.
func TestReleaseBesideBookB(t *testing.T) {
	r := newRig(t)
	id, err := r.ledger.RecordIntent(context.Background(), Intent{ClientOrderID: "made-up", Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
		Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 5, LimitPrice: 10_000,
		ExpectedAmount: 50_000, RiskPassed: true, Risk: json.RawMessage(`{}`), CreatedAt: time.UnixMilli(1)})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []EventKind{EventSent, EventStuck} {
		if _, err := r.ledger.AppendEvent(context.Background(), OrderEvent{IntentID: id, At: time.UnixMilli(1), Kind: k}); err != nil {
			t.Fatal(err)
		}
	}
	e, err := NewPaperBooks(r.db, r.cfg, r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.at("2026-12-21 10:00:00")
	if err := r.ledger.SetState(context.Background(), State{Mode: ModePaper, Halt: HaltHalted}, webActor, AuditMode, r.clock); err != nil {
		t.Fatal(err)
	}
	in, _, err := e.Release(context.Background(), ReleaseRequest{Actor: webActor, IntentID: id, Reason: "made-up", Confirmed: true}, r.clock)
	if err != nil || in.State != StateCanceled || !in.UpdatedAt.Equal(r.clock) {
		t.Fatalf("release = %+v, %v", in, err)
	}
}
