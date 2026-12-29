package trading

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

// These tests move the clock as the server lives it: checks before and after 07:00 in Seoul, through the
// market's session, at its collection (20:30 of the market) and the next 07:00, day after day.

// dayPrices are the prices a session opens at, has in its middle and closes at, as fractions of the price
// the shares were bought at.
type dayPrices struct{ open, mid, close float64 }

// daysCase is a run of sessions from the one the shares are bought in on.
type daysCase struct {
	name   string
	prices []dayPrices
	// split is the session a split of ratio starts in (0: none) and data the moment its data is there.
	split int
	ratio float64
	data  func(d *daysRun) time.Time
	// The symbol is held from the open of session jump (0: never) until until.
	jump  int
	until func(d *daysRun) time.Time
	// down is when the server is off.
	down func(d *daysRun) (from, to time.Time)
}

// daysRun is a case in one market.
type daysRun struct {
	*splitRig
	daysCase
	market, symbol string
	base, fx       float64
	sessions       []Session
	dates          []string
	source         *time.Location
}

func newDaysRun(t *testing.T, tc daysCase, market, start string) *daysRun {
	d := &daysRun{splitRig: newSplitRig(t), daysCase: tc, market: market, symbol: "A000001", base: 10_000, fx: 1, source: shared.MarketLocation(market)}
	if market == "US" {
		d.symbol, d.base, d.fx = "ZZZZ", 10, 1_400
	}
	for date := at(t, d.source, start+" 12:00:00"); len(d.sessions) < len(tc.prices); date = date.AddDate(0, 0, 1) {
		if s, ok := OrderSession(market, date); ok {
			d.sessions, d.dates = append(d.sessions, s), append(d.dates, date.Format(shared.DateLayout))
		}
	}
	return d
}

func (d *daysRun) middle(i int) time.Time { return d.sessions[i].Open.Add(3 * time.Hour) }

// collection is when the bar of session i is in the store: just after 20:30 of its market.
func (d *daysRun) collection(i int) time.Time {
	y, m, day := d.sessions[i].Open.In(d.source).Date()
	return time.Date(y, m, day, 20, 35, 0, 0, d.source)
}

// last is the last trade by now: its price, its session and when it was.
func (d *daysRun) last(now time.Time) (price float64, session int, when time.Time) {
	for i, s := range d.sessions {
		p := d.prices[i]
		switch {
		case now.Before(s.Open.Add(time.Second)):
			return price, session, when
		case now.Before(d.middle(i)):
			price, when = p.open, now
		case now.Before(s.Close.Add(-10 * time.Minute)):
			price, when = p.mid, now
		case now.Before(s.Close):
			price, when = p.close, now
		default:
			price, when = p.close, s.Close
		}
		price, session, when = price*d.base, i, when.Add(-time.Second)
	}
	return price, session, when
}

func (d *daysRun) shares(session int) float64 {
	if d.split > 0 && session >= d.split {
		return 20 * d.ratio
	}
	return 20
}

// gain is the won the holding has gained at price in session.
func (d *daysRun) gain(price float64, session int) float64 {
	return (d.shares(session)*price - 20*d.base) * d.fx
}

// collect stores the bars settled by now, those before a split adjusted for it once its own is there.
func (d *daysRun) collect(now time.Time) {
	d.store.toss = nil
	for i := range d.sessions {
		if now.Before(d.collection(i)) {
			break
		}
		if i == d.split && i > 0 {
			for k := range d.store.toss {
				d.store.toss[k].Close /= d.ratio
			}
		}
		d.store.toss = append(d.store.toss, Close{d.dates[i], d.prices[i].close * d.base})
	}
	d.store.yahoo = d.store.toss
	if d.data != nil && !now.Before(d.data(d)) {
		num, den := d.ratio, 1.0
		if d.ratio < 1 {
			num, den = 1, 1/d.ratio
		}
		d.store.splits = []Split{{d.symbol, d.dates[d.split], num, den}}
	}
}

// checks are the moments of the checks from the evening of the first session to two mornings after the last.
func (d *daysRun) checks() []time.Time {
	var out []time.Time
	end := d.sessions[len(d.sessions)-1].Close.AddDate(0, 0, 3)
	y, m, day := d.sessions[0].Open.In(shared.Seoul).Date()
	for now := time.Date(y, m, day, 0, 0, 0, 0, shared.Seoul); now.Before(end); now = now.Add(time.Minute) {
		if now.Before(d.sessions[0].Open.Add(time.Hour)) {
			continue
		}
		clock := now.Format("15:04")
		is := clock == "06:59" || clock == "07:00" || clock == "07:01" || clock == "08:45"
		for i, s := range d.sessions {
			for _, x := range []time.Time{s.Open.Add(-20 * time.Minute), s.Open.Add(time.Minute), s.Open.Add(11 * time.Minute), d.middle(i),
				d.middle(i).Add(10 * time.Minute), s.Close.Add(-5 * time.Minute), s.Close.Add(40 * time.Minute), d.collection(i)} {
				is = is || now.Equal(x)
			}
		}
		if is {
			out = append(out, now)
		}
	}
	return out
}

// run moves the clock through the checks. restarted starts the server anew before every check.
func (d *daysRun) run(restarted bool) {
	t := d.t
	t.Helper()
	keep := hold(d.symbol, 20)
	d.cfg.Guard.PriceJump = 1 // the checks are hours apart: a fall between two of them is no anomaly
	d.keep(keep)
	step := func(now time.Time, price float64, when time.Time) {
		t.Helper()
		d.clock = now
		q := Quote{Market: d.market, Currency: "KRW", Price: price, At: when}
		if d.market == "US" {
			q.Currency = "USD"
		}
		d.board.quotes[d.symbol] = q
		d.tick()
	}
	for i, price := range []float64{d.base, d.base, d.base * 0.999} {
		now := d.sessions[0].Open.Add(time.Duration(10+i) * time.Minute)
		step(now, price, now.Add(-time.Second))
		if i == 0 {
			d.resume()
		}
	}
	keep.targets = nil // from here on the holding is left as it is
	var from, to time.Time
	if d.down != nil {
		from, to = d.down(d)
	}
	off := false
	for _, now := range d.checks() {
		if !now.Before(from) && now.Before(to) {
			off = true
			continue
		}
		if restarted || off {
			d.again()
			off = false
		}
		price, session, when := d.last(now)
		d.collect(now)
		step(now, price, when)
		d.verify(now, price, session)
	}
	d.verifyDays()
}

// verify checks the state after the check at now: whether the symbol's orders wait, the gain, and what
// the day and the drawdown are measured from.
func (d *daysRun) verify(now time.Time, price float64, session int) {
	t := d.t
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("%s (session %d at %v): %s", now.In(shared.Seoul).Format("01-02 15:04"), session, price, fmt.Sprintf(format, args...))
	}
	want := d.jump > 0 && !now.Before(d.sessions[d.jump].Open) && now.Before(d.until(d))
	if got := d.e.stops(d.symbol, d.market, SideSell); got != want {
		fail("held %v, want %v (%q)", got, want, d.e.splits.holds[d.symbol])
	}
	if d.state().Halt != HaltActive || len(d.intents()) != 1 || !d.e.Reconciled() {
		fail("state %+v, %d intents", d.state(), len(d.intents()))
	}
	if d.split > 0 && d.jump == 0 && session >= d.split && now.Before(d.data(d)) {
		return // nothing tells a split this small before its data does
	}
	b := d.statusOf().Account
	gain := d.gain(price, session)
	if want {
		// The known price: the close before the jump.
		gain = d.gain(d.prices[d.jump-1].close*d.base, d.jump-1)
	}
	if got := b.Realized + *b.Unrealized; !near(got, gain) {
		fail("gain %v, want %v", got, gain)
	}
	if want {
		return
	}
	rows, err := d.ledger.PnL(context.Background(), BrokerPaper, "", tradingDay(now))
	if err != nil {
		t.Fatal(err)
	}
	before, peak := 0.0, 0.0
	for _, r := range rows {
		if r.Date < tradingDay(now) && r.Sleeve == "core" {
			before = d.closing(r.Date)
			peak = math.Max(peak, before)
		}
	}
	if !near(*b.DayPnL, gain-before) || !near(*b.Drawdown, math.Max(0, peak-gain)) {
		fail("day %v and drawdown %v, want %v and %v", *b.DayPnL, *b.Drawdown, gain-before, math.Max(0, peak-gain))
	}
}

// closing is the gain at the close of the last session by date.
func (d *daysRun) closing(date string) float64 {
	out := 0.0
	for i, x := range d.dates {
		if x <= date {
			out = d.gain(d.prices[i].close*d.base, i)
		}
	}
	return out
}

// verifyDays checks the stored days once all is told: each has the close that was read and the shares
// and gain of that day, so the days' profits add up to the whole and each is on its own day.
func (d *daysRun) verifyDays() {
	t := d.t
	t.Helper()
	ctx := context.Background()
	rows, err := d.ledger.PnL(ctx, BrokerPaper, "", allDays)
	if err != nil {
		t.Fatal(err)
	}
	realized, stored := 0.0, map[string]bool{}
	for _, r := range rows {
		if r.Sleeve != "core" {
			continue
		}
		realized += r.Realized
		if got := realized + r.Unrealized; !near(got, d.closing(r.Date)) {
			t.Errorf("%s: gain %v, want %v", r.Date, got, d.closing(r.Date))
		}
		stored[r.Date] = true
	}
	for i, date := range d.dates {
		if d.down == nil && !stored[date] {
			t.Errorf("%s has no snapshot", date)
		}
		if !stored[date] {
			continue
		}
		ps, err := d.ledger.Positions(ctx, date, BrokerPaper)
		if err != nil || len(ps) != 1 || !near(ps[0].Close, d.prices[i].close*d.base) || !near(ps[0].Quantity, d.shares(i)) {
			t.Errorf("%s: positions %+v (%v), want %v shares at %v", date, ps, err, d.shares(i), d.prices[i].close*d.base)
		}
	}
	if n := d.count(`trade_day_doubts WHERE settled_at IS NULL`); n != 0 {
		t.Errorf("%d days still in doubt", n)
	}
}

func TestSplitsAndFallsOverDays(t *testing.T) {
	collected := func(i int) func(*daysRun) time.Time { return func(d *daysRun) time.Time { return d.collection(i) } }
	middle := func(i int) func(*daysRun) time.Time { return func(d *daysRun) time.Time { return d.middle(i) } }
	flat := dayPrices{1, 1, 1}
	calm := dayPrices{1, 1.02, 1.01}
	for _, tc := range []daysCase{
		{name: "2:1, data the same day", prices: []dayPrices{flat, calm, {0.5, 0.52, 0.51}, {0.5, 0.49, 0.505}},
			split: 2, ratio: 2, data: middle(2), jump: 2, until: middle(2)},
		{name: "2:1, data days late", prices: []dayPrices{flat, calm, {0.5, 0.52, 0.51}, {0.5, 0.49, 0.505}, {0.5, 0.51, 0.52}, {0.52, 0.52, 0.53}},
			split: 2, ratio: 2, data: middle(4), jump: 2, until: middle(4)},
		{name: "3:2, up after the open, data late", prices: []dayPrices{flat, calm, {0.667, 0.71, 0.70}, {0.70, 0.69, 0.69}, {0.7, 0.7, 0.7}},
			split: 2, ratio: 1.5, data: middle(3), jump: 2, until: middle(3)},
		{name: "1:10, data late", prices: []dayPrices{flat, calm, {9, 8.5, 8.8}, {8.9, 9.1, 9}, {9, 9, 9}},
			split: 2, ratio: 0.1, data: middle(3), jump: 2, until: middle(3)},
		{name: "a small split, data late", prices: []dayPrices{flat, calm, {0.95, 0.96, 0.95}, {0.96, 0.95, 0.95}},
			split: 2, ratio: 1.1, data: collected(2)},
		{name: "a fall at the open", prices: []dayPrices{flat, calm, {0.5, 0.45, 0.4}, {0.42, 0.41, 0.4}, {0.4, 0.4, 0.41}}, jump: 2, until: collected(2)},
		{name: "a fall at the open off any ratio", prices: []dayPrices{flat, calm, {0.58, 0.55, 0.56}, {0.56, 0.57, 0.56}}, jump: 2, until: collected(2)},
		{name: "a rise at the open", prices: []dayPrices{flat, calm, {2, 2.1, 1.9}, {1.9, 1.8, 1.9}}, jump: 2, until: collected(2)},
		{name: "a fall within the session", prices: []dayPrices{flat, calm, {0.99, 0.5, 0.48}, {0.49, 0.5, 0.5}, {0.5, 0.5, 0.5}}},
		{name: "a fall over two sessions", prices: []dayPrices{flat, calm, {0.95, 0.8, 0.7}, {0.69, 0.6, 0.49}, {0.49, 0.5, 0.5}}},
		{name: "a fall that comes back", prices: []dayPrices{flat, calm, {0.5, 0.55, 0.9}, {0.92, 0.93, 0.95}},
			jump: 2, until: func(d *daysRun) time.Time { return d.sessions[2].Close.Add(-10 * time.Minute) }},
		{name: "a fall within the session, back the next", prices: []dayPrices{flat, calm, {0.99, 0.6, 0.62}, {0.85, 0.9, 0.95}, {0.95, 0.95, 0.95}}},
		{name: "a fall within the session, then 2:1", prices: []dayPrices{flat, calm, {0.99, 0.5, 0.5}, {0.25, 0.26, 0.25}, {0.25, 0.25, 0.26}},
			split: 3, ratio: 2, data: middle(4), jump: 3, until: middle(4)},
		{name: "off over a fall of two sessions", prices: []dayPrices{flat, calm, {0.9, 0.8, 0.7}, {0.65, 0.5, 0.49}, {0.49, 0.5, 0.5}, {0.5, 0.5, 0.5}},
			down: func(d *daysRun) (time.Time, time.Time) {
				return d.sessions[1].Close.Add(50 * time.Minute), d.collection(3)
			}},
		{name: "off over a fall at the open", prices: []dayPrices{flat, calm, {0.5, 0.45, 0.4}, {0.42, 0.41, 0.4}, {0.4, 0.4, 0.41}}, jump: 2, until: collected(2),
			down: func(d *daysRun) (time.Time, time.Time) {
				return d.sessions[1].Close.Add(50 * time.Minute), d.sessions[2].Close.Add(-5 * time.Minute)
			}},
		{name: "off within the session of a fall", prices: []dayPrices{flat, calm, {0.99, 0.5, 0.48}, {0.49, 0.5, 0.5}},
			down: func(d *daysRun) (time.Time, time.Time) {
				return d.sessions[2].Open.Add(5 * time.Minute), d.sessions[2].Close.Add(-5 * time.Minute)
			}},
	} {
		for _, m := range []struct{ name, market, start string }{
			{"KR", "KR", "2026-12-14"}, {"US winter", "US", "2026-12-14"}, {"US summer", "US", "2026-06-08"}, {"US into winter time", "US", "2026-10-28"}} {
			for _, restarted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restarted %v", tc.name, m.name, restarted), func(t *testing.T) {
					newDaysRun(t, tc, m.market, m.start).run(restarted)
				})
			}
		}
	}
}

// A US split without data, seen at the open after a check in the morning in Seoul: the symbol is held,
// nothing is bought to restore its weight, no loss limit moves the halt state, and the data ends it.
func TestUSSplitWithoutDataIsNoLoss(t *testing.T) {
	r := newSplitRig(t)
	r.keep(weigh("ZZZZ", 0.084)) // 15 shares at $10
	step := func(s string, price float64) {
		t.Helper()
		r.at(s)
		r.quote("ZZZZ", price, time.Second)
		r.tick()
	}
	step("2026-12-21 23:40:00", 10)
	r.resume()
	step("2026-12-21 23:41:00", 10)
	step("2026-12-21 23:42:00", 9.99)
	step("2026-12-22 05:50:00", 10)
	bought := held(t, r.e, "ZZZZ")
	for _, s := range []string{"2026-12-22 07:00:00", "2026-12-22 10:00:00", "2026-12-22 16:00:00"} {
		r.at(s)
		r.tick()
	}
	for _, s := range []string{"2026-12-22 23:31:00", "2026-12-22 23:45:00", "2026-12-23 05:50:00"} {
		step(s, 5)
		r.money(s, 0, 0, 0)
		if !r.e.stops("ZZZZ", "US", SideBuy) || len(r.intents()) != 1 || r.state().Halt != HaltActive {
			t.Fatalf("%s: held %v, %d intents, state %+v", s, r.e.stops("ZZZZ", "US", SideBuy), len(r.intents()), r.state())
		}
	}
	r.store.splits = []Split{{"ZZZZ", "2026-12-22", 2, 1}}
	step("2026-12-23 05:51:00", 5)
	r.money("with the data", 0, 0, 0)
	if got := held(t, r.e, "ZZZZ"); got != 2*bought || r.e.stops("ZZZZ", "US", SideBuy) || len(r.intents()) != 1 || r.state().Halt != HaltActive {
		t.Fatalf("held %v of %v, %d intents, state %+v", got, bought, len(r.intents()), r.state())
	}
}

// The days before a split whose data ends the doubt of an earlier day: a fall is a loss of its own day on the
// shares it had, and no loss of the split's day halts; a split the data dates a day late counts from the day of
// its price.
func TestDaysBeforeASplitThatEndsADoubt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, last float64 // the price on 12-22 and 12-23
		want        []string
	}{
		{"a fall whose bar is late", 6, 3, []string{"15 at 6: -84000", "30 at 3: -84000"}},
		{"a split dated a day late", 5, 5.1, []string{"30 at 5: 0", "30 at 5.1: 4200"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSplitRig(t)
			r.keep(weigh("ZZZZ", 0.084)) // 15 shares at $10
			step := func(s string, price float64) {
				t.Helper()
				r.at(s)
				r.quote("ZZZZ", price, time.Second)
				r.tick()
			}
			step("2026-12-21 23:40:00", 10)
			r.resume()
			step("2026-12-21 23:41:00", 10)
			step("2026-12-21 23:42:00", 9.99)
			step("2026-12-22 05:50:00", 10)
			step("2026-12-22 23:36:00", tc.first)
			step("2026-12-23 05:55:00", tc.first)
			step("2026-12-23 07:00:00", tc.first)
			step("2026-12-23 23:36:00", tc.last)
			r.store.splits = []Split{{"ZZZZ", "2026-12-23", 2, 1}}
			r.store.toss = []Close{{"2026-12-21", 5}, {"2026-12-22", tc.first / 2}}
			if tc.first == 5 {
				r.store.toss[1].Close = 5
			}
			r.store.yahoo = r.store.toss
			step("2026-12-23 23:46:00", tc.last)
			step("2026-12-24 05:55:00", tc.last)
			step("2026-12-24 07:00:00", tc.last)
			for i, date := range []string{"2026-12-22", "2026-12-23"} {
				ps, err := r.ledger.Positions(context.Background(), date, BrokerPaper)
				rows, err2 := r.ledger.PnL(context.Background(), BrokerPaper, date, date)
				if err != nil || err2 != nil || len(ps) != 1 || len(rows) != 1 {
					t.Fatalf("%s: %+v, %+v (%v, %v)", date, ps, rows, err, err2)
				}
				if got := fmt.Sprintf("%g at %g: %.0f", ps[0].Quantity, ps[0].Close, rows[0].Unrealized); got != tc.want[i] {
					t.Errorf("%s = %s, want %s", date, got, tc.want[i])
				}
			}
			if st := r.state(); st.Halt != HaltActive {
				t.Errorf("state = %+v", st)
			}
		})
	}
}

// Both books keep the days of a split whose data comes late, each for its own shares.
func TestBooksMeasureTheDaysOfALateSplit(t *testing.T) {
	core := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: weigh("A000001", 0.08)}}
	half := &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}}
	p := newBooksRig(t, core, core, half)
	store := &splitStore{now: func() time.Time { return p.clock }}
	store.wire(&p.cfg)
	p.restartBooks(core, half)
	p.step("2026-12-21 10:00:00", 10_000)
	if _, _, err := p.e.ApplyHalt(context.Background(), resume, p.clock); err != nil {
		t.Fatal(err)
	}
	p.step("2026-12-21 10:01:00", 10_000)
	p.step("2026-12-21 10:02:00", 9_990)
	morning := func(date string) {
		t.Helper()
		p.at(date + " 07:00:00")
		if err := p.e.step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	p.step("2026-12-21 15:10:00", 10_000)
	morning("2026-12-22")
	p.step("2026-12-22 09:06:00", 5_000)
	p.step("2026-12-22 15:10:00", 5_100)
	morning("2026-12-23")
	p.step("2026-12-23 15:10:00", 4_900)
	morning("2026-12-24")
	want := func(when string, a, b [2]string) {
		t.Helper()
		for _, x := range []struct {
			l    *Ledger
			days [2]string
		}{{p.ledger, a}, {p.lb, b}} {
			for i, date := range []string{"2026-12-22", "2026-12-23"} {
				ps, err := x.l.Positions(context.Background(), date, BrokerPaper)
				rows, err2 := x.l.PnL(context.Background(), BrokerPaper, date, date)
				if err != nil || err2 != nil || len(ps) != 1 || len(rows) != 1 {
					t.Fatalf("%s: book %s %s: %+v, %+v (%v, %v)", when, x.l.Book(), date, ps, rows, err, err2)
				}
				if got := fmt.Sprintf("%g at %g: %g", ps[0].Quantity, ps[0].Close, rows[0].Unrealized); got != x.days[i] {
					t.Errorf("%s: book %s %s = %s, want %s", when, x.l.Book(), date, got, x.days[i])
				}
			}
		}
	}
	want("in doubt", [2]string{"20 at 5100: 0", "20 at 4900: 0"}, [2]string{"10 at 5100: 0", "10 at 4900: 0"})
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	p.step("2026-12-24 10:00:00", 4_900)
	want("told", [2]string{"40 at 5100: 4000", "40 at 4900: -4000"}, [2]string{"20 at 5100: 2000", "20 at 4900: -2000"})
	p.restartBooks(core, half)
	p.step("2026-12-24 10:01:00", 4_900)
	want("after a restart", [2]string{"40 at 5100: 4000", "40 at 4900: -4000"}, [2]string{"20 at 5100: 2000", "20 at 4900: -2000"})
}

// stopDays is a stop rig that keeps 200,000 won of A000001 with a stop standing, and its made-up store.
func stopDays(t *testing.T) (*stopRig, *splitStore, tosstest.Stop) {
	t.Helper()
	s := newStopRig(t, true)
	s.cfg.Stop.Reentry = 30 * 24 * time.Hour
	store := &splitStore{now: func() time.Time { return s.clock }}
	store.wire(&s.cfg)
	s.want.targets = weigh("A000001", 0.08).targets
	s.restart()
	stop := s.held()
	s.next("2026-12-21 15:10:00", 10_000)
	s.morning("2026-12-22")
	return s, store, stop
}

func (s *stopRig) morning(date string) {
	s.t.Helper()
	for _, clock := range []string{" 07:00:00", " 07:01:00"} {
		s.at(date + clock)
		s.fake.At(s.clock)
		s.step()
	}
}

// day is date's row: the shares held at its end, its realized and its unrealized profit.
func (s *stopRig) day(date string) string {
	s.t.Helper()
	ps, err := s.ledger.Positions(context.Background(), date, BrokerToss)
	rows, err2 := s.ledger.PnL(context.Background(), BrokerToss, date, date)
	if err != nil || err2 != nil || len(rows) != 1 {
		s.t.Fatalf("%s: %+v, %+v (%v, %v)", date, ps, rows, err, err2)
	}
	n := 0.0
	for _, p := range ps {
		n += p.Quantity
	}
	return fmt.Sprintf("%g, %g, %g", n, rows[0].Realized, rows[0].Unrealized)
}

// The broker's stop of the old shares fires at the open of a split without data, before anything could
// take it down: it sells 20 of what are 40 shares. The sale counts as a loss and the symbol stays held,
// over a restart too, until the data tells that 20 shares are left and nothing was lost; the days are
// measured anew and a stop of the shares left is placed.
func TestStopFiresAtASplitWithoutData(t *testing.T) {
	s, store, stop := stopDays(t)
	s.at("2026-12-22 09:00:30")
	s.fake.At(s.clock)
	s.fake.Hold("A000001", 20)
	s.fake.Fill(s.fake.Trigger(stop.ID), 20, 5_000)
	s.next("2026-12-22 09:06:00", 5_000)
	s.next("2026-12-22 09:07:00", 5_000)
	held := func(when string, want bool) {
		t.Helper()
		if got := s.e.waitsOnSplit("A000001"); got != want || len(s.intents()) != 2 || !s.e.Reconciled() {
			t.Fatalf("%s: held %v, %d intents, reconciled %v", when, got, len(s.intents()), s.e.Reconciled())
		}
	}
	held("sold", true)
	s.restart()
	s.next("2026-12-22 15:10:00", 5_100)
	held("after a restart", true)
	s.morning("2026-12-23")
	if got := s.day("2026-12-22"); got != "0, -100000, 0" {
		t.Fatalf("the day in doubt = %s", got)
	}
	held("the next morning", true)
	store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
	s.next("2026-12-23 10:00:00", 5_200)
	s.next("2026-12-23 10:01:00", 5_200)
	held("told", false)
	if got := s.day("2026-12-22"); got != "20, 0, 2000" {
		t.Fatalf("the day told = %s", got)
	}
	if got := s.fake.Standing(); len(got) != 1 || got[0].Quantity != "20" || got[0].Trigger != "4750" {
		t.Fatalf("stops = %+v, ledger %s", got, s.stages())
	}
}

// The stop fires on a real fall at the open: the sale is a loss of that day, the symbol is held until the
// sources have the day, and nothing changes after.
func TestStopFiresAtAFall(t *testing.T) {
	s, store, stop := stopDays(t)
	s.at("2026-12-22 09:00:30")
	s.fake.At(s.clock)
	s.fake.Fill(s.fake.Trigger(stop.ID), 20, 5_000)
	s.next("2026-12-22 09:06:00", 5_000)
	s.next("2026-12-22 15:10:00", 4_500)
	if !s.e.waitsOnSplit("A000001") {
		t.Fatal("not held")
	}
	store.toss = []Close{{"2026-12-21", 10_000}, {"2026-12-22", 4_500}}
	store.yahoo = store.toss
	s.next("2026-12-22 20:40:00", 4_500)
	if s.e.waitsOnSplit("A000001") || !s.e.stops("A000001", "KR", SideBuy) {
		t.Fatal("held as a split, or free to buy within the re-entry time")
	}
	s.morning("2026-12-23")
	s.next("2026-12-23 10:00:00", 4_600)
	if got := s.day("2026-12-22"); got != "0, -100000, 0" || !s.e.Reconciled() {
		t.Fatalf("the day = %s", got)
	}
}

// A stop outlives a reverse split without data: its trigger lies far below the new price. The data takes it
// down for one of the shares left, of the new average price.
func TestStopOverAReverseSplitWithoutData(t *testing.T) {
	s, store, stop := stopDays(t)
	s.fake.Hold("A000001", -18)
	s.next("2026-12-22 09:06:00", 100_000)
	s.morning("2026-12-23")
	if got := s.fake.Standing(); len(got) != 1 || got[0].ID != stop.ID {
		t.Fatalf("stops = %+v, state %+v", got, s.state())
	}
	store.splits = []Split{{"A000001", "2026-12-22", 1, 10}}
	s.next("2026-12-23 10:00:00", 100_000)
	s.next("2026-12-23 10:01:00", 100_000)
	if got := s.fake.Standing(); len(got) != 1 || got[0].ID == stop.ID || got[0].Quantity != "2" || got[0].Trigger != "95000" {
		t.Fatalf("stops = %+v, ledger %s, state %+v", got, s.stages(), s.state())
	}
	if got := s.day("2026-12-22"); got != "2, 0, 0" {
		t.Fatalf("the day = %s", got)
	}
}
