package trading

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

// Random days on a made-up Toss: the bot's orders, answers lost, broker stops that fill, the owner's trades
// and changes in the app, and hours without the server. Whatever happened, what the owner can do (cancel in
// the app, release a stuck order as it went, book the sales the page lists) must lead back to a resume, with
// every share at the broker counted once. FUZZ_HANDS runs that many seeds, from FUZZ_HANDS_FROM on.
func TestRandomDaysLeadBackToAResume(t *testing.T) {
	n, from := 40, 1
	if v, err := strconv.Atoi(os.Getenv("FUZZ_HANDS")); err == nil {
		n = v
	}
	if v, err := strconv.Atoi(os.Getenv("FUZZ_HANDS_FROM")); err == nil {
		from = v
	}
	did, bad := map[string]int{}, map[string]int{}
	for seed := from; seed < from+n; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			f := newFuzz(t, uint64(seed), did)
			f.live()
			if f.bad == "" {
				f.settle()
			}
			if f.bad != "" {
				bad[strings.SplitN(f.bad, ":", 2)[0]]++
				t.Errorf("seed %d: %s\n%s", seed, f.bad, strings.Join(f.story, "\n"))
			}
		})
	}
	t.Logf("%d seeds, wrong %v, did %v", n, bad, did)
}

const fuzzSymbol = "A000001"

// fuzz is one run. The broker is the truth: trades are its fills in time, own the shares of the owner's own,
// next the order each order changed in the app went on as.
type fuzz struct {
	*releaseRig
	rnd    *rand.Rand
	did    map[string]int
	wants  []*fixedTargets
	own    float64
	trades []fuzzTrade
	next   map[string]string
	down   bool // the server is off
	flaky  bool // some of the broker's answers fail
	keys   int  // orders the bot had sent when an order changed in the app was last seen standing, 0 for none
	story  []string
	bad    string
}

type fuzzTrade struct {
	order, side string
	q, price    float64
}

func newFuzz(t *testing.T, seed uint64, did map[string]int) *fuzz {
	f := &fuzz{rnd: rand.New(rand.NewPCG(seed, 11)), did: did, next: map[string]string{}}
	f.wants = []*fixedTargets{hold(fuzzSymbol, 20)}
	sleeves := []Sleeve{{ID: "core", Weight: 0.4, Strategy: f.wants[0]}}
	if f.rnd.IntN(3) == 0 {
		f.wants = append(f.wants, hold(fuzzSymbol, 10))
		sleeves = append(sleeves, Sleeve{ID: "side", Weight: 0.4, Strategy: f.wants[1]})
	}
	l := newLiveRig(t, sleeves...)
	l.cfg.Stop = BrokerStop{On: f.rnd.IntN(4) != 0, Width: 0.05, Reentry: 30 * time.Minute}
	l.cfg.Caps[LimitMarketOrders] = 1
	f.releaseRig = &releaseRig{liveRig: l, want: f.wants[0], symbol: fuzzSymbol, price: 10_000, alerts: NewAlerts(nil, "")}
	f.restart()
	f.at("2026-12-21 09:10:00")
	f.allow()
	f.next1(0)
	f.resume()
	if f.rnd.IntN(3) == 0 {
		f.own = 10
		f.fake.Hold(fuzzSymbol, f.own)
	}
	f.tell("own %g, sleeves %d, stops %v", f.own, len(sleeves), l.cfg.Stop.On)
	return f
}

func (f *fuzz) next1(d time.Duration) { f.releaseRig.next(d) }

func (f *fuzz) tell(format string, args ...any) {
	what := strings.TrimSpace(fmt.Sprintf(format, args...))
	if n := len(f.story); n > 1 && (strings.HasSuffix(f.story[n-1], what) || strings.HasSuffix(f.story[n-2], what)) {
		return
	}
	f.story = append(f.story, "  "+f.clock.In(shared.Seoul).Format("01-02 15:04:05")+" "+what)
}

func (f *fuzz) did1(what string) { f.did[what]++ }

// have is the shares at the broker.
func (f *fuzz) have() float64 {
	sum := f.own
	for _, x := range f.trades {
		if x.side == SideBuy {
			sum += x.q
		} else {
			sum -= x.q
		}
	}
	return sum
}

func (f *fuzz) open() []tosstest.Order {
	return slices.DeleteFunc(f.fake.Orders(), func(o tosstest.Order) bool { return !o.Open })
}

func left(o tosstest.Order) float64 {
	q, _ := strconv.ParseFloat(o.Quantity, 64)
	return q - o.Filled
}

func side(o tosstest.Order) string { return strings.ToLower(o.Side) }

// fill fills q shares of o at a price its limit allows.
func (f *fuzz) fill(o tosstest.Order, q float64) {
	if side(o) == SideSell {
		q = min(q, f.have())
	}
	if q <= 0 {
		return
	}
	price := f.price
	if limit, err := strconv.ParseFloat(o.Price, 64); err == nil {
		if side(o) == SideBuy {
			price = min(price, limit)
		} else {
			price = max(price, limit)
		}
	}
	f.fake.At(f.clock)
	f.fake.Fill(o.ID, q, price)
	f.trades = append(f.trades, fuzzTrade{o.ID, side(o), q, price})
	f.tell("%s %s fills %g of %s at %g", o.ID, side(o), q, o.Quantity, price)
	f.did1("fill")
}

// pass moves the clock on, over the night when the day is done: its orders end then.
func (f *fuzz) pass(d time.Duration) {
	f.clock = f.clock.Add(d)
	if k := f.clock.In(shared.Seoul); k.Hour() >= 15 {
		for _, o := range f.open() {
			f.fake.Expire(o.ID)
			f.tell("%s expires", o.ID)
		}
		for {
			k = time.Date(k.Year(), k.Month(), k.Day()+1, 9, 10, 0, 0, shared.Seoul)
			if _, ok := OrderSession("KR", k); ok {
				break
			}
		}
		f.clock = k
	}
	f.fake.At(f.clock)
}

// check is one check of the engine, if the server runs.
func (f *fuzz) check() {
	if f.down {
		return
	}
	f.quote(fuzzSymbol, f.price, time.Second)
	if err := f.e.step(f.ctx); err != nil && !f.flaky {
		f.tell("check: %v", err)
	}
	f.watch()
}

// watch checks that the bot sent nothing while an order changed in the app stands.
func (f *fuzz) watch() {
	sent, changed := 0, false
	went := slices.Collect(maps.Values(f.next))
	for _, o := range f.fake.Orders() {
		if o.Key != "" {
			sent++
		}
		changed = changed || o.Open && slices.Contains(went, o.ID)
	}
	if !changed {
		f.keys = 0
		return
	}
	if f.keys != 0 && sent > f.keys {
		f.bad = "sent: the bot sent an order while a changed one stands"
	}
	f.keys = sent
}

func (f *fuzz) stepped(d time.Duration) {
	f.pass(d)
	f.check()
}

// live is the days: forty events, each followed by some time and mostly a check.
func (f *fuzz) live() {
	for i := 0; i < 45 && f.bad == ""; i++ {
		f.price = math.Round(10_000*(0.99+0.02*f.rnd.Float64())/10) * 10
		f.event()
		if f.flaky && f.rnd.IntN(2) == 0 {
			f.fake.LoseAnswers(0)
			f.fake.LoseStopAnswers(0)
			f.fake.Answer(nil)
			f.flaky = false
		}
		if f.down && f.rnd.IntN(4) == 0 {
			f.up()
		}
		if f.rnd.IntN(5) == 0 {
			f.pass(20 * time.Second) // the next event comes before a check
			continue
		}
		f.stepped(time.Duration(1+f.rnd.IntN(30)) * time.Minute)
	}
}

func (f *fuzz) up() {
	f.down = false
	f.restart()
	f.tell("the server starts")
}

func (f *fuzz) event() {
	open := f.open()
	switch k := f.rnd.IntN(20); k {
	case 0, 1, 2:
		w := f.wants[f.rnd.IntN(len(f.wants))]
		w.targets[0].Value = float64(f.rnd.IntN(4) * 10)
		f.tell("target %g", w.targets[0].Value)
	case 3, 4:
		f.flaky = true
		w := f.wants[f.rnd.IntN(len(f.wants))]
		w.targets[0].Value = float64(f.rnd.IntN(4) * 10)
		switch f.rnd.IntN(4) {
		case 0:
			f.fail(http.MethodPost, "/api/v1/orders")
			f.tell("sending fails, target %g", w.targets[0].Value)
		case 1:
			f.fail(http.MethodGet, "conditional")
			f.tell("the stops do not read")
		case 2:
			f.fake.LoseStopAnswers(1)
			f.tell("a stop's answer will be lost")
		default:
			f.fake.LoseAnswers(1)
			f.tell("an answer will be lost, target %g", w.targets[0].Value)
		}
		f.did1("answers fail")
	case 5, 6, 7, 8:
		for _, o := range open {
			q := left(o)
			if f.rnd.IntN(3) == 0 {
				q = float64(1 + f.rnd.IntN(int(q)))
			}
			f.fill(o, q)
		}
	case 9, 10:
		free := f.have()
		for _, o := range open {
			if side(o) == SideSell {
				free -= left(o)
			}
		}
		if free < 1 {
			return
		}
		q := float64(1 + f.rnd.IntN(int(free)))
		if f.rnd.IntN(2) == 0 {
			q = free
		}
		f.did1("app sale")
		f.app(SideSell, q)
	case 11:
		if f.own > 0 {
			f.did1("app buy")
			f.app(SideBuy, float64(10*(1+f.rnd.IntN(2))))
		}
	case 12, 13, 14:
		if len(open) == 0 {
			return
		}
		o := open[f.rnd.IntN(len(open))]
		total, _ := strconv.ParseFloat(o.Quantity, 64)
		q := []float64{total, total, left(o), max(1, math.Floor(left(o)/2)), total + 5}[f.rnd.IntN(5)]
		if side(o) == SideBuy && f.own == 0 {
			q = min(q, left(o)) // more would be shares of the owner's own
		}
		price := f.price * []float64{0.95, 1, 1.05}[f.rnd.IntN(3)]
		f.next[o.ID] = f.fake.ChangeInTheApp(o.ID, num(q), num(price))
		f.tell("%s changed in the app: %s, %g at %g", o.ID, f.next[o.ID], q, price)
		f.did1("change in the app")
	case 15, 16:
		if s := f.fake.Standing(); len(s) > 0 {
			f.price = 9_490
			x := s[f.rnd.IntN(len(s))]
			if f.rnd.IntN(4) == 0 {
				f.fake.CancelStopInTheApp(x.ID)
				f.tell("stop %s canceled in the app", x.ID)
				f.did1("stop canceled in the app")
				return
			}
			id := f.fake.Trigger(x.ID)
			f.tell("stop %s sends %s", x.ID, id)
			f.did1("stop fires")
			if f.rnd.IntN(4) != 0 {
				all := f.fake.Orders()
				q, _ := strconv.ParseFloat(x.Quantity, 64)
				f.fill(all[len(all)-1], q)
			}
		}
	case 17:
		if !f.down {
			f.down = true
			f.tell("the server stops")
			f.did1("server down")
		}
	default:
		if !f.down && !f.flaky {
			f.owner()
			err := f.resumes()
			f.tell("resume: %v", err)
		}
	}
}

// app is a trade of the owner's in the app.
func (f *fuzz) app(side string, q float64) {
	price := math.Round(f.price * (0.99 + 0.02*f.rnd.Float64()))
	id := f.fake.PlaceInTheApp(fuzzSymbol, strings.ToUpper(side), num(q), num(price))
	f.fake.Fill(id, q, price)
	f.trades = append(f.trades, fuzzTrade{id, side, q, price})
	f.tell("%s: the owner's %s of %g at %g", id, side, q, price)
}

// chain is the order id and the ones it went on as.
func (f *fuzz) chain(id string) []tosstest.Order {
	var out []tosstest.Order
	for all := f.fake.Orders(); id != ""; id = f.next[id] {
		i := slices.IndexFunc(all, func(o tosstest.Order) bool { return o.ID == id })
		out = append(out, all[i])
	}
	return out
}

// owner is what the owner does on the page: he releases the stuck orders as the app shows them and books the
// sales listed.
func (f *fuzz) owner() {
	for _, in := range f.intents() {
		if in.State != StateStuck {
			continue
		}
		var list releaseOrders
		code, text := f.ask("GET", fmt.Sprintf("/api/trading/release?intentId=%d", in.ID), "")
		if code != http.StatusOK {
			f.tell("orders beside intent %d: %d %s", in.ID, code, text)
			continue
		}
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			f.t.Fatal(err)
		}
		var its []string
		sum, amount := 0.0, 0.0
		for _, o := range f.fake.Orders() {
			if o.Key == in.ClientOrderID || o.ID == in.BrokerOrderID {
				for _, c := range f.chain(o.ID) {
					its = append(its, c.ID)
					if q := min(c.Filled, in.Quantity-sum); q > 0 { // more would be the owner's own trade
						sum, amount = sum+q, amount+q*c.Amount/c.Filled
					}
				}
				break
			}
		}
		own := []string{}
		for _, o := range list.Orders {
			if o.Maybe && !slices.Contains(its, o.ID) {
				own = append(own, o.ID)
			}
		}
		body := map[string]any{"intentId": in.ID, "filledQuantity": sum, "ownOrders": own, "reason": "made-up", "confirm": true}
		if sum > 0 {
			body["avgPrice"] = amount / sum
		}
		b, _ := json.Marshal(body)
		code, text = f.send(string(b))
		if code != http.StatusOK {
			text = " " + text
		} else {
			f.did1("release")
			text = ""
		}
		f.tell("release %s: %d%s", b, code, text)
	}
	for range 20 {
		code, text := f.ask("GET", "/api/trading/hand-sales", "")
		var list handList
		if code != http.StatusOK {
			f.tell("sales: %d %s", code, text)
			return
		} else if err := json.Unmarshal([]byte(text), &list); err != nil {
			f.t.Fatal(err)
		}
		booked := false
		for _, s := range list.Symbols {
			f.tell("short %g of %g, unexplained %g %s", s.Short, s.Ledger, s.Unexplained, s.Blocked)
			for _, o := range s.Orders {
				if len(o.Sleeves) == 0 || booked {
					continue
				}
				code, text := f.bookHand(f.handBody(o.ID, o.Sleeves, 0))
				f.tell("book %s %v: %d %s", o.ID, o.Sleeves, code, text)
				if booked = code == http.StatusOK; booked {
					f.did1("sale booked")
				}
			}
		}
		if !booked {
			return
		}
	}
}

// settle is the end: the server runs, the broker answers, the strategies want nothing more, and the owner
// does what he can until he may resume. Then the ledger is checked against the broker.
func (f *fuzz) settle() {
	f.fake.LoseAnswers(0)
	f.fake.LoseStopAnswers(0)
	f.fake.Answer(nil)
	f.flaky = false
	if f.down {
		f.up()
	}
	for _, w := range f.wants {
		w.targets = nil
	}
	f.tell("-- the end")
	went := slices.Collect(maps.Values(f.next))
	for round := range 30 {
		f.stepped(time.Minute)
		if f.bad != "" {
			return
		}
		for _, o := range f.open() {
			if round > 15 || slices.Contains(went, o.ID) {
				f.fake.Expire(o.ID) // the owner cancels it in the app
			}
		}
		f.owner()
	}
	if err := f.resumes(); err != nil {
		f.bad = fmt.Sprintf("no resume: %v, broker %g (own %g)", err, f.have(), f.own)
		return
	}
	for d := range 2 {
		f.pass(time.Duration(d) * 24 * time.Hour)
		f.stepped(24 * time.Hour)
		if st := f.state(); st.Halt != HaltActive {
			f.bad = "halted again: " + st.Reason
			return
		}
	}
	f.verify()
}

// verify compares the ledger with the broker's fills.
func (f *fuzz) verify() {
	books, err := f.e.books(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	held, cost, realized := heldBy(books, fuzzSymbol), 0.0, 0.0
	byDay := map[string]float64{}
	for sleeve, p := range books {
		if p.oversold[fuzzSymbol] {
			f.bad = "oversold: " + sleeve
			return
		}
		if l := p.lots[fuzzSymbol]; l != nil {
			cost += l.cost
		}
		for day, v := range p.realized {
			realized += v
			byDay[day+sleeve] += v
		}
	}
	if held > f.have() || f.own == 0 && held != f.have() {
		f.bad = fmt.Sprintf("shares: ledger %g, broker %g", held, f.have())
		return
	}
	// Each order of the broker's is counted at most for what it filled, a changed one with those after it.
	booked := map[string]float64{}
	root := map[string]string{}
	for _, o := range f.fake.Orders() {
		if root[o.ID] == "" {
			for _, c := range f.chain(o.ID) {
				root[c.ID] = o.ID
			}
		}
		booked[root[o.ID]] -= o.Filled
	}
	fills, err := f.ledger.fills(f.ctx, BrokerToss)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, x := range fills {
		if booked[root[x.order]] += x.quantity; booked[root[x.order]] > 1e-9 || root[x.order] == "" {
			f.bad = "twice: " + x.order
			return
		}
	}
	rows, err := f.ledger.PnL(f.ctx, BrokerToss, "", allDays)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, r := range rows {
		if !near(r.Realized, byDay[r.Date+r.Sleeve]) {
			f.bad = fmt.Sprintf("day: %s %s realized %g, counted %g", r.Date, r.Sleeve, r.Realized, byDay[r.Date+r.Sleeve])
			return
		}
	}
	if f.own > 0 {
		return
	}
	// What came in less what went out is the profit less what the shares left cost, in whatever order.
	cash := 0.0
	var q, c, truth float64
	for _, x := range f.trades {
		if x.side == SideBuy {
			cash -= x.q * x.price
			q, c = q+x.q, c+x.q*x.price
			continue
		}
		cash += x.q * x.price
		truth += x.q * (x.price - c/q)
		c -= c / q * x.q
		q -= x.q
	}
	if math.Abs(cash-(realized-cost)) > 1 {
		f.bad = fmt.Sprintf("money: ledger %g, broker %g", realized-cost, cash)
		return
	}
	if len(f.wants) == 1 && math.Abs(truth-realized) > 1 {
		f.did1("profit apart by the order of fills")
		f.tell("profit %g, by the order of the fills %g", realized, truth)
		f.t.Logf("apart\n%s", strings.Join(f.story, "\n"))
	}
}
