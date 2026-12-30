package trading

import (
	"context"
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
func TestRandomDaysLeadBackToAResume(t *testing.T) { fuzzDays(t, "FUZZ_HANDS", 40, nil) }

// The same days with a split or a reverse split of the symbol among them, a won or a dollar one, whose data
// comes before the open, during the day or a day late, and with checks at night: FUZZ_SPLITS runs that many
// seeds, from FUZZ_SPLITS_FROM on.
func TestRandomDaysWithASplit(t *testing.T) {
	fuzzDays(t, "FUZZ_SPLITS", 60, map[int]string{
		595:      "a doubt of what was sold before the split",
		51075:    "a split booked without a quote",
		50692:    "a release after the split",
		50807:    "a release of shares no day had",
		50879:    "a release after a day in doubt",
		51372:    "a release after the split's day",
		100194:   "a buy of the day before read on the split's",
		910002:   "a day's rate of a sleeve that held none at its end",
		910207:   "a day's rate of dollar shares booked later",
		910747:   "a day's rate after a split",
		3001484:  "a day in doubt written late",
		3001223:  "a release refused by chance",
		20000312: "a day whose close was read after the split",
		7001050:  "a stop that fired before its placing was settled",
		7000468:  "a sleeve whose shares another's stop sold",
	})
}

// The same days with stops whose placing reaches the broker only after the engine gave it up, and with stops of
// the owner's own that look like the bot's: FUZZ_STOPS runs that many seeds, from FUZZ_STOPS_FROM on.
func TestRandomDaysWithLateStops(t *testing.T) {
	fuzzDays(t, "FUZZ_STOPS", 40, map[int]string{
		20000208: "an order of the owner's stop beside the bot's",
		30000381: "a sale of the owner's beside a stop taken down before a restart",
	})
}

// Days of an account only the bot trades in: stops whose placing fails, arrives late or goes unanswered, falls in
// which every stop fires, and hours without the server, often with two sleeves that hold the same at the same
// price, and a split among some. The ledger must be right without a word of the owner's but the releases of stuck
// orders: no stop of the broker's is two rows', each holding has its stop or was told to have none. In every fifth
// run the account has shares of the owner's too, which he leaves alone: when the bot sold of them it halted and
// said so. FUZZ_BOTS runs that many seeds, from FUZZ_BOTS_FROM on.
func TestRandomDaysOfTheBotAlone(t *testing.T) {
	fuzzDays(t, "FUZZ_BOTS", 60, map[int]string{
		70000112: "late stops that sold before a split was known",
		70000601: "a late stop that sold beside an order without an answer",
		80000033: "three late stops of two sleeves",
		80000814: "late stops of two sleeves placed minutes apart",
	})
}

// fuzzDays runs n seeds, and the ones found wrong once by what was (nil: days without a split).
func fuzzDays(t *testing.T, env string, n int, once map[int]string) {
	from := 1
	if v, err := strconv.Atoi(os.Getenv(env)); err == nil {
		n, once = v, map[int]string{}
	}
	if v, err := strconv.Atoi(os.Getenv(env + "_FROM")); err == nil {
		from = v
	}
	did, bad := map[string]int{}, map[string]int{}
	ended := 0 // the runs that got to the last comparison or were found wrong: one that broke off is neither
	seeds := slices.Sorted(maps.Keys(once))
	for seed := from; seed < from+n; seed++ {
		seeds = append(seeds, seed)
	}
	for _, seed := range seeds {
		t.Run(strings.TrimSpace(strconv.Itoa(seed)+" "+once[seed]), func(t *testing.T) {
			alone := strings.Contains(env, "BOTS")
			f := newFuzz(t, uint64(seed), did, strings.Contains(env, "SPLITS") || alone && seed%4 == 0, alone)
			if alone && seed%5 == 0 {
				f.own = []float64{5, 20, 40}[f.rnd.IntN(3)]
				f.fake.Hold(f.symbol, f.own)
				f.tell("own %g", f.own)
			}
			f.late = strings.Contains(env, "STOPS")
			f.live()
			if f.bad == "" {
				f.settle()
			}
			ended++
			if f.bad != "" {
				bad[strings.SplitN(f.bad, ":", 2)[0]]++
				t.Errorf("seed %d: %s\n%s", seed, f.bad, strings.Join(f.story, "\n"))
			}
		})
	}
	t.Logf("%d seeds, %d ran to the end, wrong %v, did %v", len(seeds), ended, bad, did)
}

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
	market string
	loc    *time.Location
	unit   float64    // the symbol's price is about 10,000 of it, over the split's ratio after one
	split  *fuzzSplit // nil without one
	prices []fuzzPrice
	alike  bool   // a release was refused as the broker's shares may be the ones of the split
	late   bool   // stops arrive late, and the owner places his own
	mine   string // the owner's own stop, "" for none
	alone  bool   // nobody but the bot trades
	twins  bool   // its two sleeves want the same, at one price
	told   []string
}

// fuzzSplit is the split of a run: num shares for den on the local date on, in the data from known on. done is
// set once the account has the new shares, and part is what was left over of a share.
type fuzzSplit struct {
	on       string
	num, den float64
	known    time.Time
	done     bool
	part     float64
}

func (s *fuzzSplit) ratio() float64 { return s.num / s.den }

// den is how many shares before the split one after it is, 1 without a reverse one.
func (f *fuzz) den() float64 {
	if f.split == nil {
		return 1
	}
	return f.split.den
}

// base is about the symbol's price now.
func (f *fuzz) base() float64 {
	if f.split != nil && f.split.done {
		return 10_000 * f.unit / f.split.ratio()
	}
	return 10_000 * f.unit
}

// ticks is price on whole ticks.
func (f *fuzz) ticks(price float64) float64 {
	if f.market == "US" {
		return math.Round(price*100) / 100
	}
	return math.Round(price)
}

// fuzzPrice is a price there was for the engine to read, of the trading day it was traded on.
type fuzzPrice struct {
	day   string
	price float64
}

type fuzzTrade struct {
	order, side string
	q, price    float64
	day         string
}

func newFuzz(t *testing.T, seed uint64, did map[string]int, split, alone bool) *fuzz {
	f := &fuzz{alone: alone, rnd: rand.New(rand.NewPCG(seed, 11)), did: did, next: map[string]string{}, market: "KR", loc: shared.Seoul, unit: 1}
	symbol := "A000001"
	if split && f.rnd.IntN(2) == 0 {
		symbol, f.market, f.loc, f.unit = "ZZZZ", "US", shared.NewYork, 0.001
	}
	f.wants = []*fixedTargets{hold(symbol, 20)}
	sleeves := []Sleeve{{ID: "core", Weight: 0.4, Strategy: f.wants[0]}}
	if f.rnd.IntN(3) == 0 {
		f.wants = append(f.wants, hold(symbol, 10))
		sleeves = append(sleeves, Sleeve{ID: "side", Weight: 0.4, Strategy: f.wants[1]})
	}
	if alone && len(sleeves) == 2 {
		f.wants, sleeves = f.wants[:1], sleeves[:1]
	}
	if alone && f.rnd.IntN(4) != 0 {
		f.twins = f.rnd.IntN(4) != 0
		f.wants = append(f.wants, hold(symbol, 20))
		sleeves = append(sleeves, Sleeve{ID: "side", Weight: 0.4, Strategy: f.wants[1]})
	}
	l := newLiveRig(t, sleeves...)
	l.cfg.Alerts = NewAlerts(nil, "")
	l.cfg.Stop = BrokerStop{On: alone || f.rnd.IntN(4) != 0, Width: 0.05, Reentry: 30 * time.Minute}
	l.cfg.Caps[LimitMarketOrders] = 1
	f.releaseRig = &releaseRig{liveRig: l, want: f.wants[0], symbol: symbol, price: 10_000 * f.unit, alerts: NewAlerts(nil, "")}
	if split {
		f.willSplit()
	}
	f.restart()
	f.clock = f.opens("2026-12-21")
	f.allow()
	f.next1(0)
	f.resume()
	if !alone && f.rnd.IntN(3) == 0 {
		f.own = 10
		f.fake.Hold(symbol, f.own)
	}
	f.did1(f.market)
	f.tell("%s, own %g, sleeves %d, stops %v", f.market, f.own, len(sleeves), l.cfg.Stop.On)
	return f
}

// opens is the first check of the local date's session.
func (f *fuzz) opens(date string) time.Time {
	if f.market == "US" {
		return at(f.t, f.loc, date+" 09:40:00")
	}
	return at(f.t, f.loc, date+" 09:10:00")
}

// willSplit draws the split and wires its data and the closes collected: Toss's of the days before it are
// adjusted once its first day has ended, Yahoo's once it has the split.
func (f *fuzz) willSplit() {
	r := [][2]float64{{2, 1}, {3, 1}, {5, 1}, {1, 2}, {1, 5}}[f.rnd.IntN(5)]
	s := &fuzzSplit{on: []string{"2026-12-22", "2026-12-23", "2026-12-24"}[f.rnd.IntN(3)], num: r[0], den: r[1]}
	day := at(f.t, f.loc, s.on+" 00:00:00")
	s.known = day.Add([]time.Duration{8 * time.Hour, 11 * time.Hour, 36 * time.Hour}[f.rnd.IntN(3)])
	f.split = s
	f.cfg.Guard.PriceJump = 1 // a check may come hours after the last one
	f.cfg.Splits = func(_ context.Context, symbols []string, from string) ([]Split, error) {
		if f.clock.Before(s.known) || s.on < from || !slices.Contains(symbols, f.symbol) {
			return nil, nil
		}
		return []Split{{f.symbol, s.on, s.num, s.den}}, nil
	}
	f.cfg.Adjusted = func(_ context.Context, _, from string) (toss, yahoo []Close, _ error) {
		for d := at(f.t, f.loc, "2026-12-14 16:00:00"); d.Before(f.clock); d = d.AddDate(0, 0, 1) {
			date := d.Format(shared.DateLayout)
			if _, ok := OrderSession(f.market, d); !ok || date < from {
				continue
			}
			after := 10_000 * f.unit / s.ratio()
			a, b := Close{date, after}, Close{date, after}
			if date < s.on && f.clock.Before(day.Add(16*time.Hour)) {
				a.Close = 10_000 * f.unit
			}
			if date < s.on && f.clock.Before(s.known) {
				b.Close = 10_000 * f.unit
			}
			toss, yahoo = append(toss, a), append(yahoo, b)
		}
		return toss, yahoo, nil
	}
}

// splits makes the account's shares the ones after the split once its day has come. The broker may take the
// stops standing down with it.
func (f *fuzz) splits() {
	s := f.split
	if s == nil || s.done || f.clock.In(f.loc).Format(shared.DateLayout) < s.on {
		return
	}
	before := f.have()
	after := math.Floor(before*s.ratio() + 1e-9)
	s.done, s.part = true, before*s.ratio()-after
	f.fake.Hold(f.symbol, after-before)
	f.trades = append(f.trades, fuzzTrade{side: "split", day: s.on})
	f.price = f.base()
	f.tell("SPLIT %g for %g: %g shares are %g, in the data from %s", s.num, s.den, before, after, s.known.In(f.loc).Format("01-02 15:04"))
	if f.rnd.IntN(2) == 0 {
		for _, x := range f.fake.Standing() {
			f.fake.CancelStopInTheApp(x.ID)
			f.tell("the broker takes the stop %s down", x.ID)
		}
	}
	f.did1("split")
}

func (f *fuzz) next1(d time.Duration) { f.releaseRig.next(d) }

func (f *fuzz) tell(format string, args ...any) {
	what := strings.TrimSpace(fmt.Sprintf(format, args...))
	if n := len(f.story); n > 1 && (strings.HasSuffix(f.story[n-1], what) || strings.HasSuffix(f.story[n-2], what)) {
		return
	}
	f.story = append(f.story, "  "+f.clock.In(f.loc).Format("01-02 15:04:05")+" "+what)
}

func (f *fuzz) did1(what string) { f.did[what]++ }

// have is the shares at the broker.
func (f *fuzz) have() float64 {
	sum := f.own
	for _, x := range f.trades {
		switch x.side {
		case SideBuy:
			sum += x.q
		case SideSell:
			sum -= x.q
		default:
			sum = math.Floor(sum*f.split.ratio() + 1e-9)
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
	f.trades = append(f.trades, fuzzTrade{o.ID, side(o), q, price, tradingDay(f.clock)})
	f.tell("%s %s fills %g of %s at %g", o.ID, side(o), q, o.Quantity, price)
	f.did1("fill")
}

// pass moves the clock on, over the night when the day is done: its orders end then.
func (f *fuzz) pass(d time.Duration) {
	f.clock = f.clock.Add(d)
	if k := f.clock.In(f.loc); k.Hour() >= 15 {
		for _, o := range f.open() {
			f.fake.Expire(o.ID)
			f.tell("%s expires", o.ID)
		}
		last := f.clock
		if f.split != nil {
			f.quiet(last, time.Date(k.Year(), k.Month(), k.Day(), 16, 5, 0, 0, f.loc))
		}
		early := f.split != nil && f.rnd.IntN(2) == 0 // the account has the new shares before the open
		for {
			date := time.Date(k.Year(), k.Month(), k.Day()+1, 12, 0, 0, 0, f.loc)
			k = f.opens(date.Format(shared.DateLayout))
			_, ok := OrderSession(f.market, k)
			if f.split != nil {
				// The trading day before ends at 07:00 in Seoul.
				seven := time.Date(k.Year(), k.Month(), k.Day(), 7, 1, 0, 0, shared.Seoul)
				f.quiet(last, seven)
				f.clock = time.Date(k.Year(), k.Month(), k.Day(), 8, 0, 0, 0, f.loc)
				before := f.price
				if ok && early {
					f.splits()
				}
				after := f.price
				f.price = before
				f.quiet(last, f.clock)
				f.price = after
			}
			if ok {
				break
			}
		}
		f.clock = k
	}
	f.splits()
	f.fake.At(f.clock)
}

// quiet is a check at now, without a trade since last.
func (f *fuzz) quiet(last, now time.Time) {
	f.clock = now
	f.fake.At(now)
	f.checkAt(now.Sub(last))
}

// check is one check of the engine, if the server runs.
func (f *fuzz) check() { f.checkAt(time.Second) }

// checkAt is check with the latest trade ago before it.
func (f *fuzz) checkAt(ago time.Duration) {
	if f.down {
		return
	}
	f.quote(f.symbol, f.price, ago)
	f.prices = append(f.prices, fuzzPrice{tradingDay(f.clock.Add(-ago)), f.price})
	if err := f.e.step(f.ctx); err != nil && !f.flaky {
		f.tell("check: %v", err)
	}
	f.watch()
	for _, x := range drain(f.cfg.Alerts) {
		if title, _, _ := strings.Cut(x, ":"); strings.Contains(title, "손절") || title == toldOversold {
			f.told = append(f.told, title)
			f.tell("told: %s", title)
		}
	}
	if f.split != nil || f.alone {
		f.tell("[ledger %g, broker %g, %s, waits %v]", f.ledgerHeld(), f.have(), f.state().Halt, f.e.splits.holds)
	}
}

// watch checks that the bot sent nothing while an order changed in the app stands.
func (f *fuzz) watch() {
	var shared int
	if err := f.db.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM trade_stops WHERE broker_stop_id IS NOT NULL
		GROUP BY broker_stop_id HAVING count(*) > 1)`).Scan(&shared); err != nil {
		f.t.Fatal(err)
	}
	if shared > 0 {
		f.bad = fmt.Sprintf("shared: %d stops of the broker's are two rows' each", shared)
		return
	}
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
	events := 45
	if f.split != nil {
		events = 60 // past its day
	}
	for i := 0; i < events && f.bad == ""; i++ {
		f.price = f.ticks(math.Round(f.base()/f.unit*(0.99+0.02*f.rnd.Float64())/10) * 10 * f.unit)
		if f.twins {
			f.price = f.ticks(f.base())
		}
		if f.alone {
			f.botsEvent()
		} else {
			f.event()
		}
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

// botsEvent is an event of an account only the bot trades in.
func (f *fuzz) botsEvent() {
	switch k := f.rnd.IntN(20); k {
	case 0, 1:
		q := float64(f.rnd.IntN(4) * 10)
		if f.rnd.IntN(2) == 0 {
			q = 20
		}
		if f.twins {
			for _, w := range f.wants {
				w.targets[0].Value = q
			}
		} else {
			f.wants[f.rnd.IntN(len(f.wants))].targets[0].Value = q
		}
		f.tell("target %g", q)
	case 2, 3, 4:
		f.flaky = true
		f.did1("answers fail")
		switch f.rnd.IntN(5) {
		case 0:
			f.fail(http.MethodPost, "/api/v1/orders")
			f.tell("sending fails")
		case 1:
			f.fail(http.MethodGet, "conditional")
			f.tell("the stops do not read")
		case 2:
			f.fake.LoseAnswers(1)
			f.tell("an answer will be lost")
		default:
			// Some placings do not arrive, and the answers of the next ones that do are lost.
			f.fake.LoseStopAnswers(1 + f.rnd.IntN(2))
			f.fake.Answer(func(q tosstest.Request) (int, string) {
				if q.Method == http.MethodPost && strings.HasPrefix(q.Path, stopsPath) && f.rnd.IntN(2) == 0 {
					return http.StatusInternalServerError, "internal-error"
				}
				return 0, ""
			})
			f.tell("stops fail and lose their answers")
		}
	case 5, 6, 7, 8, 9:
		for _, o := range f.open() {
			q := left(o)
			if f.rnd.IntN(4) == 0 {
				q = float64(1 + f.rnd.IntN(int(q)))
			}
			f.fill(o, q)
		}
	case 10, 11:
		f.fake.HoldStops(true)
		f.tell("stops do not arrive")
	case 12, 13:
		f.arrive()
	case 14, 15, 16:
		if f.rnd.IntN(2) == 0 {
			f.arrive()
		}
		f.price = f.ticks(f.base() * 0.949)
		f.fall()
	case 17:
		if !f.down {
			f.down = true
			f.tell("the server stops")
			f.did1("server down")
		}
	default:
		if !f.down && !f.flaky {
			f.owner()
			f.tell("resume: %v", f.resumes())
		}
	}
}

// fall is a fall to f.price: every stop whose trigger it is under fires, in any order, and the bot's own sales
// fill among them. The broker sells no more than the account has: it refuses the rest, or the whole order.
func (f *fuzz) fall() {
	var sales []func()
	for _, o := range f.open() {
		if side(o) == SideSell && f.rnd.IntN(2) == 0 {
			sales = append(sales, func() { f.fill(o, left(o)) })
		}
	}
	fired := 0
	for _, x := range f.fake.Standing() {
		trigger, _ := strconv.ParseFloat(x.Trigger, 64)
		if trigger < f.price || f.den() > 1 && trigger > f.price*1.5 {
			continue
		}
		fired++
		sales = append(sales, func() {
			id := f.fake.Trigger(x.ID)
			f.tell("stop %s sends %s for %s of %g", x.ID, id, x.Quantity, f.have())
			f.did1("stop fires")
			if f.rnd.IntN(8) == 0 {
				return // its order stands
			}
			all := f.fake.Orders()
			q, _ := strconv.ParseFloat(x.Quantity, 64)
			if have := f.have(); have < q {
				if f.did1("a stop sells more than there is"); f.rnd.IntN(2) == 0 {
					f.fill(all[len(all)-1], have)
				}
				f.fake.Expire(id)
				f.tell("the rest of %s is refused", id)
				return
			}
			f.fill(all[len(all)-1], q)
		})
	}
	if fired > 1 {
		f.did1("stops fire together")
	}
	f.rnd.Shuffle(len(sales), func(i, j int) { sales[i], sales[j] = sales[j], sales[i] })
	for _, sell := range sales {
		sell()
	}
}

// lateStops is an event about stops that arrive late or are the owner's.
func (f *fuzz) lateStops() {
	switch f.rnd.IntN(4) {
	case 0:
		f.fake.HoldStops(true)
		f.tell("stops do not arrive")
	case 1:
		f.arrive()
	case 2:
		if s := f.fake.Standing(); f.mine == "" && len(s) > 0 {
			f.mine = f.fake.PlaceStopLikeInTheApp(s[0], "2027-03-31")
			f.tell("the owner's stop %s like %s", f.mine, s[0].ID)
			f.did1("stop of the owner's own")
		}
	case 3:
		f.cancelMine()
	}
}

// arrive places the stops held back.
func (f *fuzz) arrive() {
	f.fake.HoldStops(false)
	if n := f.fake.ReleaseStops(); n > 0 {
		f.tell("%d stops arrive late", n)
		f.did1("stop arrives late")
	}
}

// cancelMine takes the owner's own stop down in the app.
func (f *fuzz) cancelMine() {
	if slices.ContainsFunc(f.fake.Stops(), func(s tosstest.Stop) bool { return s.ID == f.mine && !s.Gone && s.Status != "COMPLETED" }) {
		f.fake.CancelStopInTheApp(f.mine)
		f.tell("the owner cancels his stop %s", f.mine)
	}
	f.mine = ""
}

func (f *fuzz) event() {
	if f.late && f.rnd.IntN(5) == 0 {
		f.lateStops()
		return
	}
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
			f.price = f.ticks(f.base() * 0.949)
			x := s[f.rnd.IntN(len(s))]
			if trigger, _ := strconv.ParseFloat(x.Trigger, 64); f.den() > 1 && trigger < f.price/1.5 {
				return // one of the shares before the reverse split is far from its price
			}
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
	price := f.ticks(f.price * (0.99 + 0.02*f.rnd.Float64()))
	id := f.fake.PlaceInTheApp(f.symbol, strings.ToUpper(side), num(q), num(price))
	f.fake.Fill(id, q, price)
	f.trades = append(f.trades, fuzzTrade{id, side, q, price, tradingDay(f.clock)})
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
	f.alike = false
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
			body["avgPrice"], body["fx"] = amount/sum, f.fx()
		}
		b, _ := json.Marshal(body)
		code, text = f.send(string(b))
		if code != http.StatusOK {
			f.alike = f.alike || strings.Contains(text, "액면분할·병합만큼 다릅니다")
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
				code, text := f.bookHand(f.handBody(o.ID, o.Sleeves, f.fx()))
				f.tell("book %s %v: %d %s", o.ID, o.Sleeves, code, text)
				if booked = code == http.StatusOK; booked {
					if f.did1("sale booked"); f.alone {
						f.bad = "by hand: a sale of the bot's was booked as the owner's"
						return
					}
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
	f.arrive()
	f.cancelMine()
	if f.down {
		f.up()
	}
	for _, w := range f.wants {
		w.targets = nil
	}
	if f.split != nil {
		f.split.known = time.Time{}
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
	// The known way out of a release refused by chance (docs/trading.md 8): the owner trades a share in the app.
	for n := 0; f.alike && n < int(max(f.split.num, f.split.den)); n++ {
		f.did1("share traded to release an order of before the split")
		if f.own > 0 {
			f.app(SideBuy, 1)
		} else {
			f.app(SideSell, 1)
		}
		for range 3 {
			f.stepped(time.Minute)
			f.owner()
		}
	}
	if err := f.resumes(); err != nil {
		f.bad = fmt.Sprintf("no resume: %v, broker %g (own %g)", err, f.have(), f.own)
		return
	}
	for d := range 2 {
		f.pass(time.Duration(d) * 24 * time.Hour)
		f.stepped(24 * time.Hour)
		if f.split != nil {
			f.splitEnds()
		}
		if st := f.state(); f.bad == "" && st.Halt != HaltActive {
			f.bad = "halted again: " + st.Reason
		}
		if f.bad != "" {
			return
		}
	}
	if f.alone {
		// The stops of what is held are placed in the next session.
		for day := f.clock; ; {
			day = day.AddDate(0, 0, 1)
			if f.clock = f.opens(day.In(f.loc).Format(shared.DateLayout)); f.isOpen() {
				break
			}
		}
		f.price = f.ticks(f.base())
		for range 3 {
			f.stepped(time.Minute)
		}
	}
	f.verify()
}

// isOpen reports whether the symbol's market is open at the clock.
func (f *fuzz) isOpen() bool {
	s, ok := OrderSession(f.market, f.clock)
	return ok && s.Contains(f.clock)
}

// splitEnds is the time the shares of a split are compared again, after which nothing may wait for it. One
// known wait is none of the ledger's: with shares of the owner's own the account may count as many as before
// the split by chance (docs/trading.md 8), until he trades one.
func (f *fuzz) splitEnds() {
	for again := 3; again > 0; again-- {
		for range 12 {
			f.stepped(time.Minute)
			for _, o := range f.open() {
				f.fake.Expire(o.ID)
			}
			f.owner()
		}
		switch hold := f.e.splits.holds[f.symbol]; {
		case hold == splitBroker && f.own > 0:
			f.did1("own shares taken for the ones before the split")
			f.app(SideBuy, 1)
		case hold == splitWaits && f.ledgerHeld() == 0:
			// Nobody reads the price of a symbol neither held nor wanted: the split waits until one does.
			f.did1("split told once the symbol is wanted")
			f.wants[0].targets = []Target{{Symbol: f.symbol, Kind: TargetQuantity}}
			f.stepped(time.Minute)
			f.wants[0].targets = nil
		default:
			again = 0
		}
	}
	if h := f.e.splits.holds; len(h) > 0 {
		f.bad = fmt.Sprintf("waits: %v, ledger %g, broker %g", h, f.ledgerHeld(), f.have())
	} else if err := f.resumes(); err != nil && f.state().Halt != HaltActive {
		f.bad = fmt.Sprintf("no resume later: %v", err)
	}
}

// ledgerHeld is the shares the ledger counts.
func (f *fuzz) ledgerHeld() float64 {
	books, err := f.e.books(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return heldBy(books, f.symbol)
}

// fx is the won per unit of the symbol's currency the owner types, 0 for a won one.
func (f *fuzz) fx() float64 {
	if f.market == "US" {
		return f.board.usdkrw
	}
	return 0
}

// wrongDay compares each day's rows with the broker's trades up to its end: what came in less what went out and
// the shares then at the day's close are the ledger's profit to date and the unrealized one of the rows. The close
// is a price of the day, or the first after it, in the day's shares, when the server was off at its end.
// A day whose rows have other shares, or a sale booked later (read is the day by order), ended before a trade of
// it was read, which counts from when it is.
func (f *fuzz) wrongDay(rows []DailyPnL, positions map[string][]Position, realized map[string]float64, read map[string]string) string {
	unrealized := map[string]float64{}
	for _, r := range rows {
		unrealized[r.Date] += r.Unrealized
	}
	var paid float64 // the price a split was counted at, which a day without one read has too
	if err := f.db.QueryRow(`SELECT coalesce(max(price), 0) FROM trade_splits`).Scan(&paid); err != nil {
		f.t.Fatal(err)
	}
	for _, day := range slices.Sorted(maps.Keys(unrealized)) {
		cash, have, shares, last, late := 0.0, 0.0, 0.0, 0.0, false
		for _, x := range f.trades {
			switch {
			case x.day > day:
			case x.side == SideBuy:
				cash, have = cash-x.q*x.price, have+x.q
			case x.side == SideSell:
				cash, have = cash+x.q*x.price, have-x.q
				late = late || read[x.order] > day
			default:
				cash, have = cash+f.split.part*paid, have*f.split.ratio()-f.split.part
			}
		}
		for _, p := range positions[day] {
			shares, last = shares+p.Quantity, p.Close
		}
		if late || !near(shares, have) {
			f.did1("day ended before its trades were read")
			continue
		}
		after := slices.IndexFunc(f.prices, func(x fuzzPrice) bool { return x.day > day })
		if last > 0 && !near(last, paid) && !slices.ContainsFunc(f.prices, func(x fuzzPrice) bool { return x.day == day && near(x.price, last) }) &&
			(after < 0 || !near(f.prices[after].price, last) &&
				(f.split == nil || day >= f.split.on || f.prices[after].day < f.split.on || !near(f.prices[after].price*f.split.ratio(), last))) {
			return fmt.Sprintf("rows: %s closes at %g, no price of it", day, last)
		}
		got := unrealized[day]
		for key, v := range realized {
			if key[:len(day)] <= day {
				got += v
			}
		}
		f.did1("day's rows compared")
		if want := (cash + have*last) * max(1, f.fx()); math.Abs(got-want) > 1 {
			return fmt.Sprintf("rows: %s say %.0f to date, the broker %.0f (%g shares at %g)", day, got, want, have, last)
		}
	}
	return ""
}

// verify compares the ledger with the broker's fills.
func (f *fuzz) verify() {
	books, err := f.e.books(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	held, cost, realized := heldBy(books, f.symbol), 0.0, 0.0
	byDay := map[string]float64{}
	for sleeve, p := range books {
		if p.oversold[f.symbol] {
			f.bad = "oversold: " + sleeve
			return
		}
		if l := p.lots[f.symbol]; l != nil {
			cost += l.cost
		}
		for day, v := range p.realized {
			realized += v
			byDay[day+sleeve] += v
		}
	}
	least := f.have()
	if f.den() > 1 {
		least -= float64(len(f.wants)) // each sleeve is paid its own part of a share
	}
	if held > f.have() || f.own == 0 && held < least {
		f.bad = fmt.Sprintf("shares: ledger %g, broker %g", held, f.have())
		return
	}
	guarded := 0.0
	for _, s := range f.fake.Standing() {
		q, _ := strconv.ParseFloat(s.Quantity, 64)
		guarded += q
	}
	if guarded > held {
		f.bad = fmt.Sprintf("stops: they sell %g of the %g shares", guarded, held)
		return
	}
	if f.alone {
		if f.unguarded(books); f.bad == "" {
			f.sold(books)
		}
		if f.bad != "" {
			return
		}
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
	missed := 0.0 // shares sold that the ledger does not count
	for _, q := range booked {
		missed -= q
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
	positions := map[string][]Position{}
	for _, r := range rows {
		if positions[r.Date] == nil {
			if positions[r.Date], err = f.ledger.Positions(f.ctx, r.Date, BrokerToss); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	for day, ps := range positions {
		for _, p := range ps {
			if !near(p.FX, max(1, f.fx())) {
				f.bad = fmt.Sprintf("rate: %s %s counted at %g won", day, p.Sleeve, p.FX)
				return
			}
		}
	}
	if f.own > 0 || f.den() > 1 && len(f.wants) > 1 {
		return
	}
	// What came in less what went out is the profit less what the shares left cost, in whatever order.
	cash := 0.0
	var q, c, truth float64
	for _, x := range f.trades {
		if x.side == "split" {
			if q *= f.split.ratio(); f.split.part > 0 {
				var paid float64 // for the part of a share
				if err := f.db.QueryRow(`SELECT coalesce(max(price), 0) FROM trade_splits`).Scan(&paid); err != nil {
					f.t.Fatal(err)
				}
				cash += f.split.part * paid
				truth += f.split.part * (paid - c/q)
				c -= c / q * f.split.part
				q -= f.split.part
			}
			continue
		}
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
	if missed > 0 && missed < f.den() {
		// The owner sold less than one share after the reverse split: the ledger was paid for them as a part of one.
		f.did1("sold less than a share of a reverse split")
		return
	}
	read := map[string]string{}
	for _, x := range f.trades {
		for _, y := range fills {
			if y.side == SideSell && root[y.order] == root[x.order] {
				read[x.order] = max(read[x.order], tradingDay(y.at))
			}
		}
	}
	if f.bad = f.wrongDay(rows, positions, byDay, read); f.bad != "" {
		return
	}
	won := max(1, f.fx())
	cash, truth = cash*won, truth*won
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

// toldOversold is the title of the alert of a sale of more than the bot held.
const toldOversold = "봇이 가진 것보다 많이 팔림"

// unguarded looks for a sleeve whose holding has no stop of its own, or not of its shares, without a word on why.
func (f *fuzz) unguarded(books map[string]*positions) {
	rows, err := f.ledger.openStops(f.ctx, BrokerToss)
	if err != nil {
		f.t.Fatal(err)
	}
	for sleeve, p := range books {
		if p.held(f.symbol) < 1 || f.e.stopNotes[sleeveSymbol{sleeve, f.symbol}] != "" {
			continue
		}
		i := slices.IndexFunc(rows, func(r Stop) bool {
			return r.Sleeve == sleeve && r.Stage == StageWatching && r.Quantity == p.held(f.symbol)
		})
		if i < 0 || !slices.ContainsFunc(f.fake.Standing(), func(s tosstest.Stop) bool { return s.ID == rows[i].BrokerID }) {
			f.bad = fmt.Sprintf("unguarded: %s holds %g, stops %+v", sleeve, p.held(f.symbol), rows)
			return
		}
		f.did1("holding with its stop")
	}
}

// sold compares the shares the bot bought and sold at the broker with the ledger's: what it sold beyond its own was
// told, and nothing else is missing.
func (f *fuzz) sold(books map[string]*positions) {
	over := 0.0
	for _, p := range books {
		over += p.beyond[f.symbol]
	}
	told := slices.Contains(f.told, toldOversold)
	if over > 0 {
		f.did1("the owner's shares sold")
	}
	if told != (over > 0) || over > 0 && f.own == 0 {
		f.bad = fmt.Sprintf("oversold: %g, told %v", over, told)
	}
	if f.split != nil {
		return
	}
	if held := heldBy(books, f.symbol); held-over != f.have()-f.own {
		f.bad = fmt.Sprintf("unseen: the ledger holds %g with %g sold beyond, the bot's trades leave %g", held, over, f.have()-f.own)
	}
}
