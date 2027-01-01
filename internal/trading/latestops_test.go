package trading

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

// newTwinRig is a live rig whose two sleeves each hold 20 shares of A000001 bought at 10,000 won, and that is
// about to place their stops, of the same terms.
func newTwinRig(t *testing.T) (*releaseRig, *stopRig) {
	t.Helper()
	core, side := hold("A000001", 20), hold("A000001", 20)
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.4, Strategy: core}, Sleeve{ID: "side", Weight: 0.4, Strategy: side})
	l.cfg.Caps[LimitMarketOrders] = 1
	l.cfg.Alerts = NewAlerts(nil, "")
	l.restart()
	r := &releaseRig{liveRig: l, want: core, symbol: "A000001", price: 10_000, alerts: l.cfg.Alerts}
	r.at("2026-12-21 10:00:00")
	r.allow()
	r.next(0)
	r.resume()
	for range 90 {
		r.next(time.Minute)
		if in := r.intents(); len(in) > 0 && in[len(in)-1].State == StateAccepted {
			r.fake.Fill(in[len(in)-1].BrokerOrderID, 20, 10_000)
			if len(in) == 2 {
				break
			}
		}
	}
	r.next(time.Minute)
	if h := r.heldAll(); h != 40 {
		t.Fatalf("the sleeves hold %v", h)
	}
	l.cfg.Stop = BrokerStop{On: true, Width: 0.05, Reentry: 2 * time.Hour}
	l.restart()
	return r, &stopRig{l, core}
}

// heldAll is the shares the ledger counts, no sleeve of which may be oversold.
func (r *releaseRig) heldAll() float64 {
	r.t.Helper()
	books, err := r.e.books(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for sleeve, p := range books {
		if p.oversold[r.symbol] {
			r.t.Errorf("%s is oversold", sleeve)
		}
	}
	return heldBy(books, r.symbol)
}

// placings answers 500 to the placings of stops lost names, by their number from 1 on, which do not arrive.
func (r *releaseRig) placings(lost func(n int) bool) {
	n := 0
	r.fake.Answer(func(q tosstest.Request) (int, string) {
		if q.Method == http.MethodPost && strings.HasPrefix(q.Path, stopsPath) {
			if n++; lost(n) {
				return http.StatusInternalServerError, "internal-error"
			}
		}
		return 0, ""
	})
}

// Two sleeves that hold the same at the same price place the same stop. When one of the two placings gets lost and
// the other's answer, each sleeve ends with a stop of its own.
func TestTwoSleevesDoNotShareAStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost func(n int) bool
		wait time.Duration
	}{
		{"the first does not arrive", func(n int) bool { return n == 1 }, 0},
		{"the second does not arrive", func(n int) bool { return n == 2 }, 0},
		{"none is answered again in time", func(n int) bool { return n != 2 }, 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := newTwinRig(t)
			r.fake.LoseStopAnswers(1)
			r.placings(tc.lost)
			r.next(time.Minute)
			if s.stages() != "placing,placing" {
				t.Fatalf("both sent: %s", s.stages())
			}
			r.next(time.Minute)
			if tc.wait > 0 {
				if s.stages() != "placing,placing" || r.state().Halt != HaltActive {
					t.Fatalf("while neither key answers: %s, %+v", s.stages(), r.state())
				}
				drain(r.alerts)
				r.next(tc.wait)
				if told := strings.Join(drain(r.alerts), "\n"); s.stages() != "watching,rejected" || !strings.Contains(told, "손절 등록 확인 안 됨") ||
					!strings.Contains(told, "묶음 side") {
					t.Fatalf("given up: %s, told %q", s.stages(), told)
				}
				r.fake.Answer(nil)
				r.next(25 * time.Minute)
			}
			ids := map[string]string{}
			for _, row := range s.rows() {
				if row.Stage == StageWatching {
					ids[row.Sleeve] = row.BrokerID
				}
			}
			standing := r.fake.Standing()
			if len(standing) != 2 || len(ids) != 2 || ids["core"] == ids["side"] || r.state().Halt != HaltActive {
				t.Fatalf("stops %+v, ledger %+v, %+v", standing, s.rows(), r.state())
			}
			for _, x := range standing {
				r.fake.Fill(r.fake.Trigger(x.ID), 20, 9_490)
			}
			r.price = 9_400
			r.next(time.Minute)
			r.next(time.Minute)
			if r.heldAll() != 0 || r.state().Halt != HaltActive {
				t.Fatalf("after the fall: held %v, %+v", r.heldAll(), r.state())
			}
		})
	}
}

// A stop of the broker's is one row's: no other gets it, whatever answers.
func TestABrokersStopIsOneRows(t *testing.T) {
	r, s := newTwinRig(t)
	r.next(time.Minute)
	rows := s.rows()
	id, err := r.ledger.recordStop(r.ctx, Stop{ClientOrderID: "made-up", Broker: BrokerToss, Sleeve: "other", Symbol: "A000001", Market: "KR", Currency: "KRW",
		Quantity: 20, AvgPrice: 10_000, Width: 0.05, Trigger: 9_500, Expire: rows[0].Expire, CreatedAt: r.clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ledger.moveStop(r.ctx, id, stopChange{stage: StageWatching, brokerID: rows[0].BrokerID}, r.clock); err != errStopTaken {
		t.Fatalf("another row got the stop: %v", err)
	}
	if row := s.rows()[2]; row.Stage != StagePlacing || row.BrokerID != "" {
		t.Fatalf("the row = %+v", row)
	}
}

// Stops of the same terms sent minutes apart are told by their age: the older row does not take the younger one's and
// leave its own to nobody, whatever the order the broker lists them in.
func TestStopsOfTheSameTermsGoByAge(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 21, 1, m, 0, 0, time.UTC) }
	row := func(id int64, m int) Stop {
		return Stop{ID: id, Symbol: "X", Quantity: 20, Trigger: 9_500, Expire: "2027-06-19", CreatedAt: at(m)}
	}
	stop := func(id string, m int) StopStatus {
		return StopStatus{ID: id, Symbol: "X", Single: true, Quantity: 20, Trigger: 9_500, Expire: "2027-06-19", CreatedAt: at(m)}
	}
	for _, tc := range []struct {
		rows []Stop
		list []StopStatus
		want string
	}{
		{[]Stop{row(1, 0), row(2, 8)}, []StopStatus{stop("b", 8), stop("a", 0)}, "map[1:a 2:b]"},
		{[]Stop{row(2, 8), row(1, 0)}, []StopStatus{stop("b", 8)}, "map[1:b]"},
		{[]Stop{row(1, 0), row(2, 8)}, []StopStatus{stop("c", 12)}, "map[2:c]"},
		{[]Stop{row(1, 0), row(2, 0), row(3, 5)}, []StopStatus{stop("c", 13), stop("b", 1), stop("a", 0)}, "map[1:a 2:b 3:c]"},
	} {
		got := map[int64]string{}
		for id, s := range pairStops(tc.rows, tc.list) {
			got[id] = s.ID
		}
		if fmt.Sprint(got) != tc.want {
			t.Errorf("%v: %v, want %s", tc.list, got, tc.want)
		}
	}
}

// lateRigOf is a rig that holds 20 shares, with own of the owner's beside them, and gave up the stop under them; it is
// kept back.
func lateRigOf(t *testing.T, own float64) (*releaseRig, *stopRig) {
	t.Helper()
	s := newStopRig(t, true)
	s.cfg.Alerts = NewAlerts(nil, "")
	s.restart()
	r := &releaseRig{liveRig: s.liveRig, want: s.want, symbol: "A000001", price: 10_000, alerts: s.cfg.Alerts}
	s.bought()
	s.fake.Hold("A000001", own)
	s.fake.HoldStops(true)
	s.next("2026-12-21 10:01:00", 10_000)
	s.next("2026-12-21 10:12:00", 10_000)
	if s.stages() != "rejected" {
		t.Fatalf("given up: %s", s.stages())
	}
	s.fake.HoldStops(false)
	drain(r.alerts)
	return r, s
}

// nextDay passes the daily comparison.
func (r *releaseRig) nextDay() {
	r.at("2026-12-22 06:55:00")
	for range 13 {
		r.next(5 * time.Minute)
	}
}

// A stop that arrives late and sells and ends between two checks, with the server on or off, or with the broker
// stops turned off since, is booked at the next one.
func TestALateStopThatEndedUnseenIsBooked(t *testing.T) {
	for _, own := range []float64{0, 20} {
		for _, then := range []string{"on", "restarted", "stops off"} {
			t.Run(fmt.Sprintf("own %v, %s", own, then), func(t *testing.T) {
				r, s := lateRigOf(t, own)
				r.fake.ReleaseStops()
				r.after(20 * time.Second)
				id := r.fake.Trigger(r.fake.Standing()[0].ID)
				r.fake.Fill(id, 20, 9_490)
				r.price = 9_400
				if then == "stops off" {
					r.cfg.Stop = BrokerStop{}
				}
				if then != "on" {
					r.restart()
				}
				r.next(40 * time.Second)
				if in := r.last(); in.BrokerOrderID != id || in.State != StateFilled || r.heldAll() != 0 || r.state().Halt != HaltActive ||
					s.stages() != "rejected,triggered" {
					t.Fatalf("the next check: %+v, held %v, stops %s, %+v", in, r.heldAll(), s.stages(), r.state())
				}
				if told := strings.Join(drain(r.alerts), "\n"); strings.Contains(told, toldStopSpill) {
					t.Fatalf("the stop sold only its own sleeve: %s", told)
				}
				r.nextDay()
				if len(r.intents()) != 2 || r.state().Halt != HaltActive || len(r.hands().Symbols) != 0 {
					t.Fatalf("a day later: %+v, %+v", r.intents(), r.state())
				}
			})
		}
	}
}

// A stop that arrives late sells beside the sale made in its place, a new stop's or the bot's own. In an account of
// the bot's alone the broker has nothing left for the second, whichever it is: it refuses it, and the ledger is
// right. With shares of the owner's there the bot's part is counted as sold, and the engine halts and tells what
// was sold beyond it, once; the owner resumes.
func TestALateStopBesideTheSaleInItsPlace(t *testing.T) {
	for _, own := range []float64{0, 5, 20} {
		for _, place := range []string{"stop", "sale"} {
			for _, lateFirst := range []bool{true, false} {
				for _, part := range []bool{true, false} {
					if part && own != 5 {
						continue // nothing or all is left for the second
					}
					for _, down := range []bool{false, true} {
						t.Run(fmt.Sprintf("own %v, a %s, late first %v, a part sold %v, server down %v", own, place, lateFirst, part, down), func(t *testing.T) {
							r, s := lateRigOf(t, own)
							if place == "sale" {
								s.want.targets[0].Value = 0
							}
							s.next("2026-12-21 10:45:00", 10_000)
							var other string
							if place == "sale" {
								if other = r.last().BrokerOrderID; r.last().Side != SideSell || other == "" {
									t.Fatalf("the bot's sale = %+v", r.last())
								}
							} else if x := r.fake.Standing(); len(x) != 1 {
								t.Fatalf("the new stop = %+v", x)
							}
							r.fake.ReleaseStops()
							r.after(20 * time.Second)
							orders := []string{other}
							for i, x := range r.fake.Standing() {
								if place == "stop" && i == 0 {
									orders[0] = r.fake.Trigger(x.ID)
								} else {
									orders = append(orders, r.fake.Trigger(x.ID))
								}
							}
							if lateFirst {
								slices.Reverse(orders)
							}
							have := 20 + own
							for _, id := range orders {
								if have >= 20 || part {
									q := min(have, 20)
									r.fake.Fill(id, q, 9_490+100) // above the limit of the bot's own sale
									have -= q
								}
								if have < 20 && slices.ContainsFunc(r.fake.Orders(), func(o tosstest.Order) bool { return o.ID == id && o.Open }) {
									r.fake.Expire(id)
								}
							}
							if len(orders) != 2 {
								t.Fatalf("orders %v", orders)
							}
							r.price = 9_400
							if down {
								r.after(30 * time.Minute)
								r.restart()
							}
							for range 3 {
								r.next(40 * time.Second)
							}
							over := own - have
							told := strings.Join(drain(r.alerts), "\n")
							if h := r.heldAll(); h != 0 || strings.Contains(told, toldOversold) != (over > 0) || strings.Contains(told, toldStopSpill) {
								t.Fatalf("held %v, %v sold beyond, told %q", h, over, told)
							}
							if over == 0 {
								if r.state().Halt != HaltActive {
									t.Fatalf("state %+v", r.state())
								}
							} else {
								if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerOversold) || strings.Count(told, toldOversold) != 1 ||
									!strings.Contains(told, "** "+sharesText(over)) {
									t.Fatalf("state %+v, told %q", st, told)
								}
								if err := r.resumes(); err != nil {
									t.Fatalf("resume: %v", err)
								}
								r.next(time.Minute)
								r.restart()
							}
							r.nextDay()
							if told := strings.Join(drain(r.alerts), "\n"); r.state().Halt != HaltActive || strings.Contains(told, toldOversold) || r.heldAll() != 0 {
								t.Fatalf("a day later: %+v, held %v, told %q", r.state(), r.heldAll(), told)
							}
						})
					}
				}
			}
		}
	}
}

const toldStopSpill = "증권사 손절로 다른 묶음 주식까지 매도"

// Two stops of core, its replacement and its delayed one, both fire. When sideSold
// is positive, side also sells that many shares and the owner holds as many.
func twinStopsFired(t *testing.T, sideSold float64) (*releaseRig, string) {
	t.Helper()
	r, s := newTwinRig(t)
	r.fake.HoldStops(true)
	r.next(time.Minute)
	r.next(11 * time.Minute)
	r.fake.HoldStops(false)
	r.next(21 * time.Minute)
	if s.stages() != "rejected,rejected,watching,watching" || r.fake.ReleaseStops() != 2 {
		t.Fatalf("stops before the fall: %+v", s.rows())
	}
	ids := map[string]string{}
	for _, stop := range r.fake.Standing() {
		ids[stop.Key] = stop.ID
	}
	var old, replacement, side string
	for _, row := range s.rows() {
		switch {
		case row.Sleeve == "side":
			side = row.BrokerID
		case row.Stage == StageRejected:
			old = ids[row.ClientOrderID]
		default:
			replacement = row.BrokerID
		}
	}
	drain(r.alerts)
	r.after(20 * time.Second)
	if sideSold > 0 {
		r.fake.Hold(r.symbol, sideSold)
		r.fake.Fill(r.fake.TriggerFor(side, fmt.Sprint(sideSold)), sideSold, 9_490)
	}
	r.fake.Fill(r.fake.Trigger(replacement), 20, 9_490)
	r.price = 9_400
	return r, r.fake.Trigger(old)
}

// Each new fill takes shares from side, without halting or telling the same sale again.
func TestStopSpillAlertsOnlyNewFills(t *testing.T) {
	r, id := twinStopsFired(t, 0)
	left := 20.0
	for _, qty := range []float64{7, 13} {
		left -= qty
		r.fake.Fill(id, qty, 9_490)
		r.next(time.Minute)
		told := strings.Join(drain(r.alerts), "\n")
		if strings.Count(told, toldStopSpill) != 1 || !strings.Contains(told, "묶음 core") ||
			!strings.Contains(told, "다른 묶음이 보유한 "+sharesText(qty)) || strings.Contains(told, toldOversold) {
			t.Fatalf("new spill of %g: %s", qty, told)
		}
		books, err := r.e.books(r.ctx)
		if err != nil || books["core"].held(r.symbol) != 0 || books["side"].held(r.symbol) != left || r.state().Halt != HaltActive {
			t.Fatalf("after %g: %+v, state %+v, err %v", qty, books, r.state(), err)
		}
		r.next(time.Minute)
		r.restart()
		r.next(time.Minute)
		if told := strings.Join(drain(r.alerts), "\n"); strings.Contains(told, toldStopSpill) || strings.Contains(told, toldOversold) {
			t.Fatalf("same fill repeated: %s", told)
		}
	}
}

// One fill took 15 shares from side and five from outside the bot. Only the
// account oversale is told, with the original halt and its five shares.
func TestStopSpillBeyondTheBotAlertsOnlyOversold(t *testing.T) {
	r, id := twinStopsFired(t, 5)
	r.fake.Fill(id, 20, 9_490)
	r.next(time.Minute)
	r.next(time.Minute)
	told := strings.Join(drain(r.alerts), "\n")
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerOversold) || r.heldAll() != 0 ||
		strings.Count(told, toldOversold) != 1 || !strings.Contains(told, "** 5주") || strings.Contains(told, toldStopSpill) {
		t.Fatalf("state %+v, told %s", st, told)
	}
}

// What a late stop sold beyond its sleeve's shares is another sleeve's first: the bot's own.
func TestALateStopSellsAnotherSleevesShares(t *testing.T) {
	at := time.UnixMilli(1)
	f := func(sleeve, side string, q float64, late bool) fill {
		return fill{sleeve: sleeve, symbol: "X", currency: "KRW", side: side, quantity: q, price: 100, fx: 1, at: at, late: late}
	}
	fills := []fill{f("a", SideBuy, 20, false), f("b", SideBuy, 15, false), f("a", SideSell, 20, false), f("a", SideSell, 20, true)}
	books := replay(fills, nil, nil)
	if a, b := books["a"], books["b"]; a.held("X") != 0 || b.held("X") != 0 || a.beyond["X"] != 5 || a.oversold["X"] || b.oversold["X"] {
		t.Fatalf("a %+v, b %+v", a, b)
	}
	// Any other sale of more than there is still contradicts the ledger.
	fills[3].late = false
	if books = replay(fills, nil, nil); !books["a"].oversold["X"] || books["b"].held("X") != 15 {
		t.Fatalf("a %+v, b %+v", books["a"], books["b"])
	}
}

// A broker that sells what the account has may place a stop's order for fewer shares than the stop: the ledger
// follows that order.
func TestAStopsOrderOfFewerShares(t *testing.T) {
	r, s, stop := newStopHandRig(t)
	r.after(20 * time.Second)
	id := r.fake.TriggerFor(stop.ID, "12")
	r.next(time.Minute)
	if in := r.last(); in.BrokerOrderID != id || in.Quantity != 12 || in.State != StateAccepted || r.state().Halt != HaltActive {
		t.Fatalf("its order = %+v, stops %s, %+v", in, s.stages(), r.state())
	}
	r.fake.Fill(id, 12, 9_490)
	r.next(time.Minute)
	if r.last().State != StateFilled || r.held() != 8 || r.state().Halt != HaltActive {
		t.Fatalf("%+v, held %v, %+v", r.last(), r.held(), r.state())
	}
}
