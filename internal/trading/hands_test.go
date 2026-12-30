package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/shared"
)

// ownTrade fills an order for n shares the owner placed in the app at price and returns its id.
func (r *releaseRig) ownTrade(side string, n, price float64) string {
	id := r.fake.PlaceInTheApp(r.symbol, map[string]string{SideBuy: "BUY", SideSell: "SELL"}[side], num(n), "10000")
	r.fake.Fill(id, n, price)
	return id
}

func num(v float64) string { return fmt.Sprintf("%v", v) }

type releaseOrders struct {
	Orders []struct {
		ID             string
		At             *string
		FilledQuantity float64
		AvgPrice       float64
		Maybe          bool
		Why            string
	}
}

type handList struct {
	Symbols []struct {
		Symbol                             string
		Ledger, Broker, Short, Unexplained float64
		Sleeves                            []HandPart
		Orders                             []struct {
			ID             string
			At             *string
			FilledQuantity float64
			AvgPrice       float64
			Sleeves        []HandPart
		}
		Blocked string
	}
}

func (r *releaseRig) read(target string, out any) {
	r.t.Helper()
	code, text := r.ask("GET", target, "")
	if code != http.StatusOK {
		r.t.Fatalf("GET %s = %d %s", target, code, text)
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		r.t.Fatal(err)
	}
}

func (r *releaseRig) hands() handList {
	r.t.Helper()
	var out handList
	r.read("/api/trading/hand-sales", &out)
	return out
}

// handBody is the owner's confirmed booking of the sale id with these parts.
func (r *releaseRig) handBody(id string, parts []HandPart, fx float64) string {
	r.t.Helper()
	b, err := json.Marshal(map[string]any{"symbol": r.symbol, "orderId": id, "sleeves": parts, "fx": fx, "reason": "made-up sale", "confirm": true})
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *releaseRig) bookHand(body string) (int, string) {
	return r.ask("POST", "/api/trading/hand-sales", body)
}

// bookShown books the sale id as the list shows it.
func (r *releaseRig) bookShown(id string, fx float64) {
	r.t.Helper()
	for _, s := range r.hands().Symbols {
		for _, o := range s.Orders {
			if o.ID == id {
				if code, text := r.bookHand(r.handBody(id, o.Sleeves, fx)); code != http.StatusOK {
					r.t.Fatalf("booking the sale %s = %d %s", id, code, text)
				}
				return
			}
		}
	}
	r.t.Fatalf("the sale %s is not in %+v", id, r.hands())
}

// handRefused checks that a booking is refused with status and words, and changes nothing.
func (r *releaseRig) handRefused(body string, status int, words string) {
	r.t.Helper()
	held, intents, audit := r.held(), len(r.intents()), len(r.releases())
	if code, text := r.bookHand(body); code != status || !strings.Contains(text, words) {
		r.t.Errorf("booking %s = %d %q, want %d %q", body, code, text, status, words)
	}
	if r.held() != held || len(r.intents()) != intents || len(r.releases()) != audit {
		r.t.Fatalf("after the refusal of %s: held %v, %d intents, %d audit rows", body, r.held(), len(r.intents()), len(r.releases()))
	}
}

func (r *releaseRig) resumes() error {
	_, _, err := r.e.ApplyHalt(r.ctx, resume, r.clock)
	return err
}

// newHandRig is a live rig that holds 20 shares of symbol since 10:01 on Monday 2026-12-21, running.
func newHandRig(t *testing.T, symbol string) *releaseRig {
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
	r.next(time.Minute)
	r.fake.Fill(r.last().BrokerOrderID, 20, r.price)
	r.next(time.Minute)
	if r.held() != 20 || r.state().Halt != HaltActive {
		t.Fatalf("held %v, state %+v", r.held(), r.state())
	}
	drain(r.alerts)
	return r
}

// An order that never reached the broker is released as that though the owner traded the same shares in the
// app: at a price its limit rules out by itself, at another once the owner names the order as his own. What
// he sold is then booked as his sale, and the engine reconciles and resumes.
func TestReleaseBesideTheOwnersOwnTrade(t *testing.T) {
	for _, symbol := range []string{"A000001", "ZZZZ"} {
		for _, tc := range []struct {
			side  string
			ratio float64 // of the own trade's price to the limit
			maybe bool
		}{{SideBuy, 0.99, true}, {SideBuy, 1.05, false}, {SideSell, 1.01, true}, {SideSell, 0.9, false}} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s at %v, restart %v", symbol, tc.side, tc.ratio, restart), func(t *testing.T) {
					r := newReleaseRig(t, symbol, tc.side, false)
					price, fx := r.price*tc.ratio, 0.0
					if symbol == "ZZZZ" {
						fx = 1_400
					}
					id := r.ownTrade(tc.side, 20, price)
					sold := r.clock
					if restart {
						r.restart()
						r.next(24 * time.Hour)
						r.next(time.Minute)
						drain(r.alerts)
					}
					var list releaseOrders
					r.read(fmt.Sprintf("/api/trading/release?intentId=%d", r.stuck.ID), &list)
					if len(list.Orders) != 1 || list.Orders[0].ID != id || list.Orders[0].Maybe != tc.maybe || list.Orders[0].AvgPrice != price ||
						list.Orders[0].At == nil || tc.maybe != (list.Orders[0].Why == "") {
						t.Fatalf("the broker's orders = %+v", list)
					}
					none := r.outcome(0, 0, 0)
					if tc.maybe {
						r.refused(none, http.StatusConflict, "직접 낸 다른 주문이면 목록에서 고르고")
						none = strings.Replace(none, `"reason"`, `"ownOrders":["`+id+`"],"reason"`, 1)
					}
					code, text := r.send(none)
					if code != http.StatusOK || strings.Contains(text, `"short":true`) != (tc.side == SideSell) {
						t.Fatalf("release = %d %s", code, text)
					}
					var detail releaseDetail
					if err := json.Unmarshal(r.releases()[0].Detail, &detail); err != nil || detail.BrokerOrderID != "" ||
						tc.maybe != (len(detail.Own) == 1 && detail.Own[0] == OwnOrder{ID: id, At: detail.Own[0].At, Quantity: 20, Filled: 20, AvgPrice: price}) {
						t.Fatalf("audit = %+v, %v", detail, err)
					}
					r.next(time.Minute)
					if tc.side == SideSell {
						if r.e.Reconciled() || r.resumes() == nil || r.held() != 20 {
							t.Fatalf("with the sale not booked: reconciled %v, held %v", r.e.Reconciled(), r.held())
						}
						if s := r.hands().Symbols; len(s) != 1 || s[0].Short != 20 || s[0].Unexplained != 0 || len(s[0].Orders) != 1 {
							t.Fatalf("the sales = %+v", s)
						}
						r.bookShown(id, fx)
						if restart {
							r.restart()
						}
						r.next(time.Minute)
					}
					if r.held() != 0 || !r.e.Reconciled() || r.state().Halt != HaltHalted {
						t.Fatalf("held %v, reconciled %v, state %+v", r.held(), r.e.Reconciled(), r.state())
					}
					if tc.side == SideSell {
						books, _ := r.e.books(r.ctx)
						won := 1.0
						if fx > 0 {
							won = fx
						}
						if got := books["core"].realized[tradingDay(sold)]; !near(got, 20*(price-r.price)*won) {
							t.Fatalf("realized %v on the day of the sale, all %v", got, books["core"].realized)
						}
					}
					if err := r.resumes(); err != nil || r.fake.Count("POST", "/api/v1/orders") != len(r.fake.OrderIDs()) {
						// Every order at the broker but the owner's was sent once, and the lost one once.
						t.Fatalf("resume: %v, %d sent, %d orders", err, r.fake.Count("POST", "/api/v1/orders"), len(r.fake.OrderIDs()))
					}
				})
			}
		}
	}
}

// The owner names his own among several orders alike; one of the ledger's, or one the broker does not have, is
// no choice.
func TestReleaseTakesOutOnlyTheOwnersOrders(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideSell, true)
	bot, bought := r.lost(), r.intents()[0].BrokerOrderID
	r.fake.Fill(bot, 20, 10_000)
	r.fake.Hold("A000001", 45)
	first, second, other := r.ownTrade(SideSell, 20, 10_050), r.ownTrade(SideSell, 20, 10_100), r.ownTrade(SideSell, 5, 10_000)
	own := func(filled, price float64, ids ...string) string {
		b, _ := json.Marshal(ids)
		return strings.Replace(r.outcome(filled, price, 0), `"reason"`, `"ownOrders":`+string(b)+`,"reason"`, 1)
	}
	r.refused(own(0, 0, first), http.StatusConflict, "직접 낸 다른 주문")
	r.refused(own(20, 10_050, first), http.StatusConflict, "20주 체결, 평균 10,000원")
	r.refused(own(20, 10_000, bought), http.StatusConflict, "이미 원장의 다른 주문")
	r.refused(own(20, 10_000, "made-up"), http.StatusConflict, "주문 내역에 없습니다")
	r.refused(own(20, 10_000, bot), http.StatusConflict, "다릅니다")
	if code, text := r.send(own(20, 10_000, first, second, other, first)); code != http.StatusOK || strings.Contains(text, `"short":true`) {
		t.Fatalf("release = %d %s", code, text)
	}
	if in := r.intent(r.stuck.ID); in.State != StateFilled || in.BrokerOrderID != bot || r.held() != 0 {
		t.Fatalf("released = %+v, held %v", in, r.held())
	}
	var detail releaseDetail
	if err := json.Unmarshal(r.releases()[0].Detail, &detail); err != nil || len(detail.Own) != 3 || detail.Own[2].Filled != 5 {
		t.Fatalf("audit = %+v, %v", detail, err)
	}
}

// The stuck order did reach the broker and the owner changed it in the app: it went on as another order,
// which may fill at a worse price or for more shares. It is still the bot's.
func TestReleaseOfAnOrderChangedInTheApp(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideSell, true)
	r.fake.Fill(r.lost(), 3, 10_000)
	changed := r.lost()
	r.fake.SetStatus(changed, "REPLACED", false)
	next := r.ownTrade(SideSell, 17, 9_000)
	r.refused(r.outcome(0, 0, 0), http.StatusConflict, "20주 체결, 평균 9,150원")
	if code, text := r.send(r.outcome(20, 9_150, 0)); code != http.StatusOK || r.held() != 0 || r.intent(r.stuck.ID).BrokerOrderID != changed {
		t.Fatalf("release = %d %s, held %v", code, text, r.held())
	}
	if known, err := r.ledger.ordersKnown(r.ctx, BrokerToss, []string{next, "made-up"}); err != nil || len(known) != 1 || !known[next] {
		t.Fatalf("known = %v, %v", known, err)
	}

	// Made larger: the shares beyond the bot's order are the owner's own sale.
	m := newReleaseRig(t, "A000001", SideSell, true)
	m.fake.SetStatus(m.lost(), "REPLACED", false)
	m.fake.Hold("A000001", 10)
	larger := m.ownTrade(SideSell, 30, 9_000)
	if code, text := m.send(m.outcome(20, 9_000, 0)); code != http.StatusOK || strings.Contains(text, `"short":true`) || m.held() != 0 {
		t.Fatalf("release of a larger one = %d %s, held %v", code, text, m.held())
	}
	if known, err := m.ledger.ordersKnown(m.ctx, BrokerToss, []string{larger}); err != nil || known[larger] {
		t.Fatalf("known = %v, %v", known, err)
	}
}

// Shares the owner sold in the app without any stuck order halt the engine at the day's comparison or a
// start; booked, in however many sales, they let it resume. The day of the sale is measured anew.
func TestHandSalesAreBookedOnTheirDay(t *testing.T) {
	for _, symbol := range []string{"A000001", "ZZZZ"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %v", symbol, restart), func(t *testing.T) {
				r := newHandRig(t, symbol)
				fx := 0.0
				won := 1.0
				if symbol == "ZZZZ" {
					fx, won = 1_400, 1_400
				}
				r.clock = r.clock.Add(time.Hour)
				r.fake.At(r.clock)
				day := tradingDay(r.clock)
				first, second := r.ownTrade(SideSell, 5, r.price*1.1), r.ownTrade(SideSell, 7, r.price*0.9)
				if restart {
					r.restart()
				}
				// The day ends, its rows written with the shares still counted; the comparison finds them gone.
				r.at("2026-12-22 07:10:00")
				r.next(0)
				r.next(time.Minute)
				if r.e.Reconciled() || r.state().Halt != HaltHalted || r.state().Reason != string(TriggerMismatch) || r.resumes() == nil {
					t.Fatalf("after the comparison: reconciled %v, state %+v", r.e.Reconciled(), r.state())
				}
				rowOf := func() (DailyPnL, float64) {
					t.Helper()
					rows, err := r.ledger.PnL(r.ctx, BrokerToss, day, day)
					if err != nil || len(rows) != 1 {
						t.Fatalf("rows of %s = %+v, %v", day, rows, err)
					}
					ps, err := r.ledger.Positions(r.ctx, day, BrokerToss)
					if err != nil || len(ps) != 1 {
						t.Fatalf("positions of %s = %+v, %v", day, ps, err)
					}
					return rows[0], ps[0].Quantity
				}
				if !restart {
					if row, q := rowOf(); row.Realized != 0 || q != 20 {
						t.Fatalf("before the booking: %+v, %v shares", row, q)
					}
				}
				list := r.hands().Symbols
				if len(list) != 1 || list[0].Ledger != 20 || list[0].Broker != 8 || list[0].Short != 12 || list[0].Unexplained != 0 ||
					len(list[0].Orders) != 2 || list[0].Orders[0].ID != first || !slices.Equal(list[0].Orders[0].Sleeves, []HandPart{{"core", 5}}) {
					t.Fatalf("the sales = %+v", list)
				}
				drain(r.alerts)
				before, sent := len(r.intents()), r.fake.Count("POST", "/api/v1/orders")
				r.bookShown(first, fx)
				r.next(time.Minute)
				if r.e.Reconciled() || r.resumes() == nil {
					t.Fatal("resumed with a sale missing")
				}
				r.bookShown(second, fx)
				if code, _ := r.bookHand(r.handBody(second, []HandPart{{"core", 7}}, fx)); code != http.StatusConflict {
					t.Fatalf("the second press = %d", code)
				}
				r.next(time.Minute)
				if r.held() != 8 || !r.e.Reconciled() || r.state().Halt != HaltHalted || len(r.hands().Symbols) != 0 {
					t.Fatalf("held %v, reconciled %v, state %+v", r.held(), r.e.Reconciled(), r.state())
				}
				profit := (5*0.1 - 7*0.1) * r.price * won
				row, q := rowOf()
				if !near(row.Realized, profit) || !near(row.Unrealized, 0) || q != 8 {
					t.Fatalf("the day of the sales = %+v, %v shares, want %v realized", row, q, profit)
				}

				// The sales are told from the bot's orders and count as none of its own.
				all := r.intents()
				var v RiskVerdict
				hand := all[slices.IndexFunc(all, func(in Intent) bool { return in.BrokerOrderID == second })]
				if err := json.Unmarshal(hand.Risk, &v); err != nil || v.Hand == nil || v.Hand.OrderID != second || v.Hand.Filled != 7 ||
					hand.State != StateFilled || hand.SignalID != 0 || len(all) != before+2 || r.kinds(hand.ID) != "filled" {
					t.Fatalf("the sale = %+v (%v), events %s, %d intents", hand, err, r.kinds(hand.ID), len(all))
				}
				if n, err := r.ledger.passedSince(r.ctx, BrokerToss, r.clock.Add(-48*time.Hour)); err != nil || n["core"] != 1 {
					t.Fatalf("the bot's orders = %v, %v", n, err)
				}
				var w Week
				api := NewAPI(r.db, r.e, r.alerts, nil)
				if err := api.weekCounts(r.ctx, &w, all, BrokerToss); err != nil || len(w.Orders) != 1 || w.Orders[0].Count != 1 {
					t.Fatalf("the week's orders = %+v, %v", w.Orders, err)
				}
				api.now = func() time.Time { return at(t, shared.Seoul, "2026-12-21 12:00:00") }
				if text, err := api.Chat("").today(r.ctx); err != nil || !strings.Contains(text, "주문 의도: 1건") || !strings.Contains(text, "**앱에서 직접 판매** 2건") {
					t.Fatalf("the chat's day = %s, %v", text, err)
				}
				if a := r.releases(); len(a) != 2 || a[0].Actor.UserID != 7 || len(a[0].Actor.Session) == 0 || !strings.Contains(string(a[0].Detail), second) {
					t.Fatalf("audit = %+v", a)
				}
				if got := drain(r.alerts); len(got) != 2 || !strings.HasPrefix(got[0], "앱에서 판 주식 반영") {
					t.Fatalf("alerts = %v", got)
				}

				// A server that ended before it measured the day does after its next start.
				if err := r.ledger.RecordPnL(r.ctx, DailyPnL{Date: day, Broker: BrokerToss, Sleeve: "core", Capital: row.Capital}); err != nil {
					t.Fatal(err)
				}
				r.restart()
				r.next(time.Minute)
				if again, _ := rowOf(); again != row {
					t.Fatalf("measured again = %+v, want %+v", again, row)
				}

				if err := r.resumes(); err != nil {
					t.Fatal(err)
				}
				if n := r.fake.Count("POST", "/api/v1/orders"); n != sent {
					t.Fatalf("%d orders sent, %d before", n, sent)
				}
			})
		}
	}
}

// A booking takes no more than the broker is short of, and nothing the broker's list does not have as an
// ended sale of the symbol.
func TestHandSaleBooksOnlyWhatIsMissing(t *testing.T) {
	r := newHandRig(t, "A000001")
	bot := r.intents()[0].BrokerOrderID
	r.handRefused(r.handBody("made-up", []HandPart{{"core", 5}}, 0), http.StatusConflict, "적을 것이 없습니다")
	// Ten more shares are the owner's own: of the 25 he sold 15 were the bot's.
	r.fake.Hold("A000001", 10)
	sale := r.ownTrade(SideSell, 25, 10_100)
	bought := r.ownTrade(SideBuy, 0, 10_000)
	r.next(time.Minute)
	parts := []HandPart{{"core", 15}}
	if s := r.hands().Symbols; len(s) != 1 || s[0].Short != 15 || len(s[0].Orders) != 1 || !slices.Equal(s[0].Orders[0].Sleeves, parts) {
		t.Fatalf("the sales = %+v", s)
	}
	for _, body := range []string{``, `{}`, `{"symbol":"A000001","orderId":"x","reason":"x","confirm":true}`,
		strings.Replace(r.handBody(sale, parts, 0), `"confirm"`, `"extra":1,"confirm"`, 1),
		strings.Replace(r.handBody(sale, parts, 0), "made-up sale", strings.Repeat("가", maxReason+1), 1)} {
		r.handRefused(body, http.StatusBadRequest, "bad hand sale request")
	}
	r.handRefused(strings.Replace(r.handBody(sale, parts, 0), `"confirm":true`, `"confirm":false`, 1), http.StatusBadRequest, "confirmation")
	r.handRefused(strings.Replace(r.handBody(sale, parts, 0), "made-up sale", "  ", 1), http.StatusBadRequest, "confirmation")
	r.handRefused(r.handBody("made-up", parts, 0), http.StatusNotFound, "끝난 매도로 나오지 않는")
	r.handRefused(r.handBody(bought, parts, 0), http.StatusNotFound, "끝난 매도로 나오지 않는")
	r.handRefused(r.handBody(bot, parts, 0), http.StatusConflict, "이미 원장에 있는")
	r.handRefused(r.handBody(sale, []HandPart{{"core", 25}}, 0), http.StatusConflict, "달라졌습니다")
	r.handRefused(r.handBody(sale, []HandPart{{"other", 15}}, 0), http.StatusConflict, "달라졌습니다")
	r.handRefused(r.handBody(sale, parts, 1_400), http.StatusBadRequest, "환율을 적지 않습니다")
	for _, part := range []string{"/api/v1/holdings", "/api/v1/orders?status=OPEN", "status=CLOSED"} {
		r.fail(http.MethodGet, part)
		r.handRefused(r.handBody(sale, parts, 0), http.StatusBadGateway, "읽지 못해")
		if code, _ := r.ask("GET", "/api/trading/hand-sales", ""); code != http.StatusBadGateway {
			t.Fatalf("the list without %s = %d", part, code)
		}
	}
	r.fake.Answer(nil)
	standing := r.fake.PlaceInTheApp("A000001", "SELL", "1", "11000")
	r.handRefused(r.handBody(sale, parts, 0), http.StatusConflict, "아직 서 있습니다")
	r.fake.Expire(standing)
	for _, req := range []HandSaleRequest{{Actor: webActor}, {Actor: Actor{Kind: ActorAuto}, Confirmed: true}, {Actor: Actor{Kind: ActorDiscord}, Confirmed: true}} {
		req.Symbol, req.OrderID, req.Parts = "A000001", sale, parts
		if err := r.e.BookHandSale(r.ctx, req, r.clock); err == nil {
			t.Fatalf("booked by %+v", req.Actor)
		}
	}
	// Nothing is kept without the audit row.
	if _, err := r.db.Exec(`CREATE TRIGGER made_up BEFORE INSERT ON trading_audit WHEN NEW.action = 'release'
		BEGIN SELECT RAISE(ABORT, 'made-up'); END`); err != nil {
		t.Fatal(err)
	}
	r.handRefused(r.handBody(sale, parts, 0), http.StatusInternalServerError, "")
	if _, err := r.db.Exec(`DROP TRIGGER made_up`); err != nil {
		t.Fatal(err)
	}

	// Requests at once, beside a check, book it once.
	var wg sync.WaitGroup
	codes := make([]int, 8)
	body := r.handBody(sale, parts, 0)
	for i := range codes {
		wg.Go(func() { codes[i], _ = r.bookHand(body) })
	}
	wg.Go(func() {
		if err := r.e.step(r.ctx); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	slices.Sort(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusConflict || codes[7] != http.StatusConflict || r.held() != 5 || len(r.releases()) != 1 {
		t.Fatalf("at once: %v, held %v, audit %+v", codes, r.held(), r.releases())
	}

	d := newHandRig(t, "ZZZZ")
	id := d.ownTrade(SideSell, 20, 11)
	d.next(time.Minute)
	all := []HandPart{{"core", 20}}
	d.handRefused(d.handBody(id, all, 0), http.StatusBadRequest, "환율을 0보다")
	d.handRefused(d.handBody(id, all, 140), http.StatusBadRequest, "10% 넘게")
	if code, text := d.bookHand(d.handBody(id, all, 1_390)); code != http.StatusOK || d.held() != 0 {
		t.Fatalf("booking = %d %s, held %v", code, text, d.held())
	}
}

// While an order of the bot's is in flight its fills may be what is missing: nothing is booked.
func TestHandSaleWaitsForTheBotsOrders(t *testing.T) {
	r := newReleaseRig(t, "A000001", SideSell, false)
	id := r.ownTrade(SideSell, 20, 9_000)
	if s := r.hands().Symbols; len(s) != 1 || !strings.Contains(s[0].Blocked, "결과 모르는 주문") {
		t.Fatalf("beside a stuck order: %+v", s)
	}
	r.handRefused(r.handBody(id, []HandPart{{"core", 20}}, 0), http.StatusConflict, "먼저 푸세요")

	h := newHandRig(t, "A000001")
	h.want.targets[0].Value = 25
	h.next(40 * time.Minute)
	if h.last().State != StateAccepted {
		t.Fatalf("the bot's order = %+v", h.last())
	}
	own := h.ownTrade(SideSell, 5, 10_000)
	h.handRefused(h.handBody(own, []HandPart{{"core", 5}}, 0), http.StatusConflict, "진행 중인 봇의 주문")
}

// The sleeve that holds the most gives first, as far as it held the shares at the time and after.
func TestHandSaleComesOffTheLargestHolding(t *testing.T) {
	r := newReleaseRigWith(t, Sleeve{ID: "core", Weight: 0.4, Strategy: hold("A000001", 20)}, Sleeve{ID: "side", Weight: 0.4, Strategy: hold("A000001", 10)})
	for len(r.intents()) < 2 || r.last().State != StateFilled {
		r.next(time.Minute)
		if in := r.last(); in.State == StateAccepted {
			r.fake.Fill(in.BrokerOrderID, in.Quantity, 10_000)
		}
		if r.clock.Hour() > 10 {
			t.Fatalf("the sleeves' orders = %+v", r.intents())
		}
	}
	id := r.ownTrade(SideSell, 25, 10_200)
	want := []HandPart{{"core", 20}, {"side", 5}}
	if s := r.hands().Symbols; len(s) != 1 || !slices.Equal(s[0].Sleeves, []HandPart{{"core", 20}, {"side", 10}}) || !slices.Equal(s[0].Orders[0].Sleeves, want) {
		t.Fatalf("the sales = %+v", s)
	}
	r.bookShown(id, 0)
	books, err := r.e.books(r.ctx)
	if err != nil || books["core"].held("A000001") != 0 || books["side"].held("A000001") != 5 ||
		books["core"].realized["2026-12-21"] != 4_000 || books["side"].realized["2026-12-21"] != 1_000 {
		t.Fatalf("books = %+v %+v, %v", books["core"], books["side"], err)
	}

	at := func(h int) time.Time { return time.Date(2026, 12, 21, h, 0, 0, 0, time.UTC) }
	trade := func(sleeve, side string, q float64, h int) fill {
		return fill{sleeve: sleeve, symbol: "A", currency: "KRW", side: side, quantity: q, price: 100, fx: 1, at: at(h), placed: at(h), ordered: at(h),
			day: "2026-12-21"}
	}
	b := shareBook{symbol: "A", currency: "KRW", fills: []fill{trade("a", SideBuy, 20, 1), trade("b", SideBuy, 12, 2), trade("a", SideSell, 18, 4),
		trade("a", SideBuy, 30, 5)}}
	for _, tc := range []struct {
		filled, held float64
		want         []HandPart
	}{
		{10, 34, []HandPart{{"a", 2}, {"b", 8}}}, // a sold 18 of its 20 after: 2 at most were the owner's to sell
		{10, 40, []HandPart{{"a", 2}, {"b", 2}}},
		{1, 34, []HandPart{{"a", 1}}},
		{0.5, 43.5, []HandPart{{"a", 0.5}}},
		{3, 43.5, []HandPart{{"a", 0.5}}},
		{10, 44, nil},
		{40, 0, []HandPart{{"a", 2}, {"b", 12}}},
	} {
		o := OrderStatus{ID: "x", FilledQuantity: tc.filled, AvgPrice: 90, FilledAt: at(3)}
		if got, _ := b.take(o, tc.held); !slices.Equal(got, tc.want) {
			t.Errorf("%v sold, %v held: %v, want %v", tc.filled, tc.held, got, tc.want)
		}
	}
}

// newReleaseRigWith is a live rig of sleeves, reconciled and resumed at 10:00 on Monday 2026-12-21.
func newReleaseRigWith(t *testing.T, sleeves ...Sleeve) *releaseRig {
	t.Helper()
	r := &releaseRig{liveRig: newLiveRig(t, sleeves...), symbol: "A000001", price: 10_000,
		alerts: NewAlerts(func(context.Context, []byte) error { return nil }, "")}
	r.cfg.Alerts = r.alerts
	r.restart()
	r.at("2026-12-21 10:00:00")
	r.allow()
	r.next(0)
	r.resume()
	return r
}

// A sale before a split is booked in the shares of its day; one while a split is in doubt is not.
func TestHandSaleAcrossASplit(t *testing.T) {
	r := newHandRig(t, "A000001")
	store := &splitStore{now: func() time.Time { return r.clock }}
	store.wire(&r.cfg)
	r.restart()
	r.next(time.Minute)
	id := r.ownTrade(SideSell, 10, 11_000)
	r.price = 5_000
	r.next(24 * time.Hour)
	if s := r.hands().Symbols; len(s) != 1 || !strings.Contains(s[0].Blocked, "액면분할·병합이 있었는지") {
		t.Fatalf("in doubt: %+v", s)
	}
	r.handRefused(r.handBody(id, []HandPart{{"core", 10}}, 0), http.StatusConflict, "액면분할·병합이 있었는지")
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	r.fake.Hold("A000001", 10) // the ten left are twenty
	r.next(time.Minute)
	r.next(11 * time.Minute)
	s := r.hands().Symbols
	if len(s) != 1 || s[0].Ledger != 40 || s[0].Broker != 20 || s[0].Unexplained != 0 || !slices.Equal(s[0].Orders[0].Sleeves, []HandPart{{"core", 10}}) {
		t.Fatalf("after the split: %+v", s)
	}
	r.bookShown(id, 0)
	r.next(time.Minute)
	books, err := r.e.books(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := books["core"]; p.held("A000001") != 20 || !near(p.lots["A000001"].avg(), 5_000) || !near(p.realized["2026-12-21"], 10_000) ||
		!near(p.realized["2026-12-22"], 0) {
		t.Fatalf("the ledger = %+v, realized %v", p.lots["A000001"], p.realized)
	}
	rows, err := r.ledger.PnL(r.ctx, BrokerToss, "2026-12-21", "2026-12-21")
	ps, err2 := r.ledger.Positions(r.ctx, "2026-12-21", BrokerToss)
	if err != nil || err2 != nil || len(rows) != 1 || !near(rows[0].Realized, 10_000) || len(ps) != 1 || ps[0].Quantity != 10 {
		t.Fatalf("the day of the sale = %+v, %+v, %v, %v", rows, ps, err, err2)
	}
	if !r.e.Reconciled() || r.e.waitsOnSplit("A000001") {
		t.Fatalf("reconciled %v, splits %+v", r.e.Reconciled(), r.e.splits.holds)
	}
}

// A sale takes its place in time: a buy of the bot's after it does not change its profit, and a stuck order
// that filled before it and is released after it comes first.
func TestHandSaleTakesItsPlaceInTime(t *testing.T) {
	r := newHandRig(t, "A000001")
	id := r.ownTrade(SideSell, 20, 10_100)
	r.want.targets[0].Value = 30
	r.price = 10_500
	r.next(40 * time.Minute)
	r.fake.Fill(r.last().BrokerOrderID, 10, 10_500)
	r.next(time.Minute)
	r.bookShown(id, 0)
	books, err := r.e.books(r.ctx)
	if err != nil || books["core"].realized["2026-12-21"] != 2_000 || books["core"].lots["A000001"].avg() != 10_500 || len(books["core"].oversold) != 0 {
		t.Fatalf("books = %+v %+v, %v", books["core"], books["core"].lots["A000001"], err)
	}

	s := newReleaseRig(t, "A000001", SideBuy, true)
	s.fake.Fill(s.lost(), 20, 10_000)
	s.clock = s.clock.Add(time.Minute)
	s.fake.At(s.clock)
	own := s.ownTrade(SideSell, 20, 9_900)
	s.next(time.Minute)
	if code, text := s.send(s.outcome(20, 10_000, 0)); code != http.StatusOK || !strings.Contains(text, `"short":true`) {
		t.Fatalf("release = %d %s", code, text)
	}
	s.bookShown(own, 0)
	s.next(time.Minute)
	if books, err = s.e.books(s.ctx); err != nil || books["core"].held("A000001") != 0 || !near(books["core"].realized["2026-12-21"], -2_000) || !s.e.Reconciled() {
		t.Fatalf("books = %+v, %v, reconciled %v", books["core"], err, s.e.Reconciled())
	}
}

// A dollar buy without an answer on a day that ended without the symbol, some of it sold in the app the same
// day: released and booked the next day, the day has the shares at its rate, and a fall after it is a loss the
// day's limit counts. The rate is the one of another dollar holding's row that day, else the one they were
// bought at; an old split's is neither.
func TestSaleBookedLateCountsTheDayAtItsRate(t *testing.T) {
	for _, c := range []struct {
		name  string
		other bool // a dollar holding of the other book the day ended with
		split bool // of the symbol, long before the buy
		rate  float64
	}{{"bought at", false, false, 1_400}, {"another holding's", true, false, 1_450}, {"an old split", false, true, 1_400}} {
		t.Run(c.name, func(t *testing.T) {
			want := hold("ZZZZ", 20)
			r := &releaseRig{liveRig: newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want}), want: want, symbol: "ZZZZ", price: 10,
				alerts: NewAlerts(nil, "")}
			r.cfg.Alerts = r.alerts
			r.cfg.Caps[LimitDailyLoss] = 0.004 // of 5,000,000 won
			r.restart()
			if c.split {
				if err := r.ledger.bookSplits(r.ctx, []BookedSplit{{Split: Split{"ZZZZ", "2026-06-01", 2, 1}, Effective: "2026-06-01",
					Price: 30, FX: 1_200, PricedAt: r.clock}}, false, at(t, shared.NewYork, "2026-06-01 10:00:00")); err != nil {
					t.Fatal(err)
				}
			}
			r.atNY("2026-12-21 10:00:00")
			r.allow()
			r.next(0)
			r.resume()
			fill := func() {
				r.next(time.Minute)
				r.fake.Fill(r.last().BrokerOrderID, 20, 10)
				r.next(time.Minute)
			}
			fill()
			want.targets[0].Value = 0
			r.next(39 * time.Minute)
			fill()
			want.targets[0].Value = 20
			r.fake.LoseAnswers(1)
			r.next(40 * time.Minute)
			r.fake.Answer(nil)
			if _, _, err := r.e.ApplyHalt(r.ctx, ownersHalt, r.clock); err != nil {
				t.Fatal(err)
			}
			r.next(time.Minute)
			r.stuck = r.last()
			if r.stuck.State != StateStuck || r.held() != 0 {
				t.Fatalf("held %v, the order without an answer = %+v", r.held(), r.stuck)
			}
			r.fake.Fill(r.lost(), 20, 10)
			id := r.ownTrade(SideSell, 5, 10)

			const day = "2026-12-21"
			r.at("2026-12-22 07:05:00")
			r.next(0)
			if c.other {
				if err := NewBookLedger(r.db, BookB).RecordPositions(r.ctx, day, BrokerPaper, "core", []Position{{Date: day, Broker: BrokerPaper,
					Sleeve: "core", Symbol: "YYYY", Currency: "USD", Quantity: 1, AvgPrice: 50, Cost: 70_000, Close: 50, FX: c.rate}}); err != nil {
					t.Fatal(err)
				}
			}
			r.board.usdkrw = c.rate
			r.atNY("2026-12-22 09:40:00")
			r.next(0)
			if code, text := r.send(r.outcome(20, 10, 1_400)); code != http.StatusOK {
				t.Fatalf("release = %d %s", code, text)
			}
			r.bookShown(id, 1_400)
			r.next(time.Minute)
			rows, err := r.ledger.PnL(r.ctx, BrokerToss, day, day)
			ps, err2 := r.ledger.Positions(r.ctx, day, BrokerToss)
			if err != nil || err2 != nil || len(rows) != 1 || !near(rows[0].Unrealized, 150*(c.rate-1_400)) || len(ps) != 1 || ps[0].Quantity != 15 ||
				ps[0].Close != 10 || !near(ps[0].FX, c.rate) {
				t.Fatalf("the day = %+v, %+v, %v, %v", rows, ps, err, err2)
			}

			if err := r.resumes(); err != nil {
				t.Fatal(err)
			}
			r.price = 9 // the strategy wants 5 more
			r.next(time.Minute)
			if st := r.state(); st.Halt != HaltReducing || st.Reason != string(TriggerDailyLoss) {
				t.Fatalf("after a loss of %g won on the day: %+v", 15*c.rate, st)
			}
		})
	}
}

// The part of a share a sale in the app leaves is not ordered: the bot sells the whole ones.
func TestABotOrderIsWholeSharesAfterAPartSale(t *testing.T) {
	r := newHandRig(t, "ZZZZ")
	id := r.ownTrade(SideSell, 0.5, 10)
	r.next(time.Minute)
	r.bookShown(id, 1_400)
	r.want.targets[0].Value = 0
	r.next(40 * time.Minute)
	if in := r.last(); r.held() != 19.5 || in.Side != SideSell || in.Quantity != 19 || in.State != StateAccepted {
		t.Fatalf("held %v, the sale = %+v", r.held(), in)
	}
}
