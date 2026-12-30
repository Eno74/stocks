package trading

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// lateSale is a sale of the day before a split that the engine reads on the day of the split or after.
type lateSale struct {
	market   string
	num, den float64
	sold     float64 // of the 20 shares held
	owner    bool    // the owner sold them in the app and the broker's stop is gone the next day; else the stop did
	early    bool    // the split's data is there before the first check of its day
	restarts bool    // the server starts anew before each check after
}

func (c lateSale) String() string {
	word := func(is bool, yes, no string) string {
		if is {
			return yes
		}
		return no
	}
	return fmt.Sprintf("%s %g for %g, %s sold %g, data %s%s", c.market, c.num, c.den, word(c.owner, "the owner", "the stop"), c.sold,
		word(c.early, "early", "late"), word(c.restarts, ", restarts", ""))
}

// lateRig is a release rig that holds 20 shares of the case's symbol with a stop standing.
type lateRig struct {
	*releaseRig
	c     lateSale
	loc   *time.Location
	unit  float64 // the price that is 10,000 won or 10 dollars
	fx    float64
	store *splitStore
}

func newLateRig(t *testing.T, c lateSale) *lateRig {
	t.Helper()
	r := orderedLateRig(t, c)
	r.fake.Fill(r.last().BrokerOrderID, 20, r.price)
	r.check("2026-12-21 10:02:00", 10_000)
	if len(r.fake.Standing()) != 1 {
		t.Fatalf("stops = %+v", r.fake.Stops())
	}
	return r
}

// orderedLateRig is one whose buy of the 20 shares stands.
func orderedLateRig(t *testing.T, c lateSale) *lateRig {
	t.Helper()
	r := &lateRig{c: c, loc: shared.Seoul, unit: 1, fx: 1}
	symbol := "A000001"
	if c.market == "US" {
		symbol, r.loc, r.unit, r.fx = "ZZZZ", shared.NewYork, 0.001, 1_400
	}
	want := hold(symbol, 20)
	l := newLiveRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: want})
	l.cfg.Stop = BrokerStop{On: true, Width: 0.05, Reentry: 2 * time.Hour}
	l.cfg.Caps[LimitMarketOrders] = 1
	r.store = &splitStore{now: func() time.Time { return l.clock }}
	r.store.wire(&l.cfg)
	l.restart()
	r.releaseRig = &releaseRig{liveRig: l, want: want, symbol: symbol, price: 10_000 * r.unit, alerts: NewAlerts(nil, "")}
	r.check("2026-12-21 10:00:00", 10_000)
	r.allow()
	r.check("2026-12-21 10:00:10", 10_000)
	r.resume()
	r.check("2026-12-21 10:01:00", 10_000)
	return r
}

// check is one check at the market's local time clock, on a trade a second before it at price won (or as many
// thousandths of a dollar).
func (r *lateRig) check(clock string, price float64) {
	r.t.Helper()
	r.clock = at(r.t, r.loc, clock)
	r.price = price * r.unit
	r.next(0)
}

// splitDay is the case up to the first two checks of the split's day; base is the price after the split.
func (r *lateRig) splitDay(base float64) {
	r.t.Helper()
	r.clock = at(r.t, r.loc, "2026-12-21 14:55:00")
	r.fake.At(r.clock)
	stop := r.fake.Standing()[0].ID
	if r.c.owner {
		r.ownTrade(SideSell, r.c.sold, 9_490*r.unit)
		r.check("2026-12-21 15:10:00", 9_600)
		r.clock = at(r.t, shared.Seoul, "2026-12-22 07:01:00") // the trading day of either market ends
		r.fake.At(r.clock)
		r.step()
		r.fake.CancelStopInTheApp(stop)
	} else {
		id := r.fake.Trigger(stop)
		r.fake.Fill(id, r.c.sold, 9_490*r.unit)
		if r.c.sold < 20 {
			r.fake.Expire(id)
		}
	}
	left := 20 - r.c.sold
	r.fake.Hold(r.symbol, math.Floor(left*r.c.num/r.c.den)-left)
	r.want.targets[0].Value = math.Floor(left * r.c.num / r.c.den) // nothing to do once it is told
	if r.c.early {
		r.tell()
	}
	if !r.c.owner {
		r.restart() // it was down since the noon before
	}
	r.check("2026-12-22 09:40:00", base)
	r.again()
	r.check("2026-12-22 09:41:00", base)
}

func (r *lateRig) again() {
	if r.c.restarts {
		r.restart()
	}
}

func (r *lateRig) tell() {
	r.store.splits = []Split{{r.symbol, "2026-12-22", r.c.num, r.c.den}}
}

// The shares sold the day before a split were ones of before it, however late the sale and the data are read:
// none appears that nobody holds, the profit is the sale's, and the symbol trades again once the split is told.
func TestSaleBeforeASplitReadAfterIt(t *testing.T) {
	var cases []lateSale
	for _, market := range []string{"KR", "US"} {
		for _, ratio := range [][2]float64{{2, 1}, {1, 2}, {1, 5}} {
			for _, sold := range []float64{20, 12} {
				for i := range 8 {
					cases = append(cases, lateSale{market, ratio[0], ratio[1], sold, i&1 != 0, i&2 != 0, i&4 != 0})
				}
			}
		}
	}
	for _, c := range cases {
		t.Run(c.String(), func(t *testing.T) {
			r := newLateRig(t, c)
			base := 9_600 * c.den / c.num
			r.splitDay(base)
			if !c.early {
				if !r.e.waitsOnSplit(r.symbol) || r.e.splits.holds[r.symbol] != splitMissing {
					t.Fatalf("not in doubt: %v", r.e.splits.holds)
				}
				r.tell()
			}
			for _, clock := range []string{"2026-12-22 11:00:00", "2026-12-22 11:11:00"} {
				r.again()
				r.check(clock, base)
			}
			// After a restart nobody saw the stop still wait beside his sale of as many shares: it counts as the stop's.
			if c.owner && (c.sold < 20 || !c.restarts) {
				r.bookShown(r.lost(), r.fxOf())
				r.check("2026-12-22 11:12:00", base)
			}
			if r.state().Halt != HaltActive {
				if err := r.resumes(); err != nil { // the owner's sale halted it
					t.Fatal(err)
				}
			}
			left := (20 - c.sold) * c.num / c.den
			whole := math.Floor(left)
			// A part of a share is paid at the price the split was booked at.
			cost := 200_000 - c.sold*10_000
			profit := c.sold * (9_490 - 10_000)
			if left > whole {
				part := (left - whole) / left
				profit += (left-whole)*base - cost*part
				cost -= cost * part
			}
			want := func(when string, shares, cost float64) {
				t.Helper()
				b, err := r.e.books(r.ctx)
				if err != nil {
					t.Fatal(err)
				}
				realized, lot := 0.0, lot{}
				for _, v := range b["core"].realized {
					realized += v
				}
				if l := b["core"].lots[r.symbol]; l != nil {
					lot = *l
				}
				h, err := r.e.heldNow(r.ctx, r.symbol)
				if err != nil {
					t.Fatal(err)
				}
				k := r.fx * r.unit
				if lot.qty != shares || h.Quantity != shares || math.Abs(lot.cost-cost*k) > 1 || math.Abs(realized-profit*k) > 1 {
					t.Fatalf("%s: %g shares (the broker %g) of %.0f won, realized %.0f; want %g of %.0f, %.0f", when, lot.qty, h.Quantity, lot.cost,
						realized, shares, cost*k, profit*k)
				}
				if r.e.waitsOnSplit(r.symbol) || r.state().Halt != HaltActive || !r.e.Reconciled() ||
					r.count(`trade_split_doubts WHERE closed_at IS NULL`) != 0 || r.count(`trade_day_doubts WHERE settled_at IS NULL`) != 0 {
					t.Fatalf("%s: holds %v, state %+v, reconciled %v", when, r.e.splits.holds, r.state(), r.e.Reconciled())
				}
			}
			want("told", whole, cost)
			r.want.targets[0].Value = whole + 5
			r.again()
			for _, clock := range []string{"2026-12-23 10:00:00", "2026-12-23 10:01:00"} {
				r.check(clock, base)
			}
			in := r.last()
			if in.Side != SideBuy || in.Quantity != 5 || in.State != StateAccepted {
				t.Fatalf("no buy after the split: %+v", in)
			}
			r.fake.Fill(in.BrokerOrderID, 5, base*r.unit)
			r.check("2026-12-23 10:02:00", base)
			want("bought again", whole+5, cost+5*base)
			r.check("2026-12-23 15:10:00", base)
			r.again()
			r.check("2026-12-24 10:00:00", base)
			want("the next day", whole+5, cost+5*base)

			// The rows of the days say the same.
			rows, err := r.ledger.PnL(r.ctx, BrokerToss, "", allDays)
			if err != nil || len(rows) == 0 {
				t.Fatal(rows, err)
			}
			sum := 0.0
			for _, x := range rows {
				sum += x.Realized
			}
			last := rows[len(rows)-1]
			k := r.fx * r.unit
			if open := (whole+5)*base - cost - 5*base; math.Abs(sum-profit*k) > 1 || last.Date != "2026-12-23" || math.Abs(last.Unrealized-open*k) > 1 {
				t.Fatalf("rows %+v, want realized %.0f, unrealized %.0f", rows, profit*k, open*k)
			}
		})
	}
}

// A buy that filled the day before a split while the server was down is one of the shares before it, at a price
// of theirs: the day's close is not the price first read after the split, and the split is booked.
func TestBuyBeforeASplitReadAfterIt(t *testing.T) {
	for _, market := range []string{"KR", "US"} {
		for _, ratio := range [][2]float64{{2, 1}, {1, 2}} {
			for _, early := range []bool{true, false} {
				c := lateSale{market: market, num: ratio[0], den: ratio[1], early: early}
				r := orderedLateRig(t, c)
				r.clock = at(t, r.loc, "2026-12-21 14:55:00")
				r.fake.At(r.clock)
				r.fake.Fill(r.last().BrokerOrderID, 20, r.price)
				want := 20 * c.num / c.den
				r.fake.Hold(r.symbol, want-20)
				r.want.targets[0].Value = want
				if early {
					r.tell()
				}
				r.restart()
				base := 10_000 * c.den / c.num
				r.check("2026-12-22 09:40:00", base)
				r.check("2026-12-22 09:41:00", base)
				r.tell()
				r.check("2026-12-22 11:00:00", base)
				r.check("2026-12-22 11:11:00", base)
				var closing float64
				if err := r.db.QueryRow(`SELECT close FROM trade_positions_daily WHERE date = '2026-12-21'`).Scan(&closing); err != nil {
					t.Fatal(err)
				}
				if r.held() != want || r.e.waitsOnSplit(r.symbol) || r.state().Halt != HaltActive || !near(closing, 10_000*r.unit) {
					t.Errorf("%v: held %g, holds %v, state %+v, close of the day before %g", c, r.held(), r.e.splits.holds, r.state(), closing)
				}
			}
		}
	}
}

// fxOf is the rate the owner types for a sale: none for won.
func (r *lateRig) fxOf() float64 {
	if r.c.market == "US" {
		return r.fx
	}
	return 0
}

// The server is off from the noon of a split's day, in doubt since its open, over the day's end: the row written
// the next day closes at the price the doubt began with, not at the known one that stands in for it. So the
// split counts from its own day, and what the owner sold in the app that day are new shares.
func TestDayInDoubtWrittenLateKeepsThePriceRead(t *testing.T) {
	for _, market := range []string{"KR", "US"} {
		t.Run(market, func(t *testing.T) {
			r := newLateRig(t, lateSale{market: market, num: 2, den: 1})
			r.check("2026-12-21 15:10:00", 10_000)
			r.fake.Hold(r.symbol, 20) // the new shares
			r.fake.CancelStopInTheApp(r.fake.Standing()[0].ID)
			r.want.targets[0].Value = 30
			r.check("2026-12-22 09:40:00", 4_900)
			r.check("2026-12-22 09:41:00", 4_900)
			sale := r.ownTrade(SideSell, 10, 5_100*r.unit)
			r.restart()
			r.check("2026-12-23 09:40:00", 5_000)
			row := func() Position {
				t.Helper()
				ps, err := r.ledger.Positions(r.ctx, "2026-12-22", BrokerToss)
				if err != nil || len(ps) != 1 {
					t.Fatalf("the day in doubt = %+v, %v", ps, err)
				}
				return ps[0]
			}
			if p := row(); p.Quantity != 20 || !near(p.Close, 4_900*r.unit) ||
				r.count(`trade_day_doubts WHERE date = '2026-12-22' AND settled_at IS NULL`) != 1 {
				t.Fatalf("the day in doubt = %+v", p)
			}
			r.tell()
			r.check("2026-12-23 09:51:00", 5_000)
			r.check("2026-12-23 09:52:00", 5_000)
			r.bookShown(sale, r.fxOf())
			r.check("2026-12-23 09:53:00", 5_000)
			books, err := r.e.books(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			won := r.unit * r.fx
			if p := row(); r.count(`trade_splits WHERE effective = '2026-12-22'`) != 1 || r.held() != 30 || p.Quantity != 30 ||
				!near(p.Close, 4_900*r.unit) || !near(books["core"].realized["2026-12-22"], 10*100*won) {
				t.Fatalf("held %g, the day %+v, realized %v, want %g", r.held(), p, books["core"].realized, 10*100*won)
			}
		})
	}
}

// The end of a doubt by the split of shares sold before it is told once, as an end: no share is counted anew.
func TestDoubtOfAHoldingSoldBeforeTheSplitEndsAlerted(t *testing.T) {
	r := newLateRig(t, lateSale{market: "KR", num: 2, den: 1, sold: 20})
	r.cfg.Alerts = NewAlerts(nil, "")
	r.splitDay(4_800)
	texts := func() string { return strings.Join(drain(r.cfg.Alerts), "\n") }
	if got := texts(); strings.Count(got, "종목 주문 금지(액면분할·병합 의심)") != 1 {
		t.Fatalf("alerts of the doubt = %s", got)
	}
	// Over a week nothing is held, and its data is still asked for.
	r.store.asked = nil
	r.check("2026-12-31 10:00:00", 4_800)
	if len(r.store.asked) == 0 || !r.e.waitsOnSplit(r.symbol) {
		t.Fatalf("asked %v, holds %v", r.store.asked, r.e.splits.holds)
	}
	r.tell()
	r.check("2026-12-31 10:11:00", 4_800)
	r.check("2026-12-31 10:12:00", 4_800)
	got := texts()
	if strings.Count(got, "종목 주문 금지 해제") != 1 || strings.Contains(got, "액면분할 반영") || r.e.waitsOnSplit(r.symbol) {
		t.Fatalf("alerts of its end = %s, holds %v", got, r.e.splits.holds)
	}
	if r.count(`trade_split_doubts WHERE outcome = 'split'`) != 1 {
		t.Fatal("the doubt did not end by the split")
	}
}

// A split before the known price explains no jump from it: the doubt stays.
func TestAnOlderSplitTellsNoDoubt(t *testing.T) {
	r := newLateRig(t, lateSale{market: "KR", num: 2, den: 1, sold: 20})
	r.splitDay(4_800)
	r.store.splits = []Split{{r.symbol, "2026-12-21", 2, 1}}
	r.check("2026-12-22 11:00:00", 4_800)
	if r.e.splits.holds[r.symbol] != splitMissing || r.count(`trade_splits`) != 0 {
		t.Fatalf("holds %v, %d splits booked", r.e.splits.holds, r.count(`trade_splits`))
	}
}

// Book B still holds what book A sold the day before the split, in one order or the other of the books: the
// split is booked once and doubles B's shares alone.
func TestSplitOfAHoldingOneBookSoldBeforeIt(t *testing.T) {
	for _, seller := range []BookID{BookA, BookB} {
		core, half := hold("A000001", 20), hold("A000001", 10)
		a, b := []Sleeve{{ID: "core", Weight: 0.5, Strategy: core}}, []Sleeve{{ID: "core", Weight: 0.5, Strategy: half}}
		p := newBooksRig(t, a, b, nil)
		store := &splitStore{now: func() time.Time { return p.clock }}
		store.wire(&p.cfg)
		p.restartBooks(b, nil)
		p.step("2026-12-21 10:00:00", 10_000)
		if _, _, err := p.e.ApplyHalt(context.Background(), resume, p.clock); err != nil {
			t.Fatal(err)
		}
		p.step("2026-12-21 10:01:00", 10_000)
		p.step("2026-12-21 10:02:00", 9_990)
		sold, kept, keptShares := core, NewBookLedger(p.db, BookB), 20.0
		of := NewBookLedger(p.db, BookA)
		if seller == BookB {
			sold, kept, of, keptShares = half, of, kept, 40
		}
		// The order fills after the last check of the day: the ledger reads it on the split's.
		sold.targets[0].Value = 0
		p.step("2026-12-21 15:00:00", 10_000)
		if _, err := p.db.Exec(`UPDATE paper_orders SET state = 'filled', avg_price = 10000, filled_at = ? WHERE side = 'sell' AND state = 'open'`,
			p.clock.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		p.step("2026-12-22 09:06:00", 5_000)
		p.step("2026-12-22 09:07:00", 5_000)
		store.splits = []Split{{"A000001", "2026-12-22", 2, 1}}
		p.step("2026-12-22 11:00:00", 5_000)
		p.step("2026-12-22 11:01:00", 5_000)
		for _, x := range []struct {
			l    *Ledger
			want float64
		}{{of, 0}, {kept, keptShares}} {
			fills, err := x.l.fills(context.Background(), BrokerPaper)
			if err != nil {
				t.Fatal(err)
			}
			booked, err := readSplits(context.Background(), p.db)
			if err != nil || len(booked) != 1 {
				t.Fatal(booked, err)
			}
			if got := heldBy(replay(fills, nil, splitsBySymbol(booked, allDays)), "A000001"); got != x.want {
				t.Errorf("book %s sold: book %s holds %g, want %g", seller, x.l.Book(), got, x.want)
			}
		}
		for _, e := range p.e.engines() {
			if e.waitsOnSplit("A000001") {
				t.Errorf("book %s sold: book %s holds %v", seller, e.Book(), e.splits.holds)
			}
		}
	}
}

// What the owner sold in the app before a split is as many shares after it as they would be: a sale of the bot's
// since, of what it counted, still takes the rest out of the other sleeve.
func TestSpillOverASplit(t *testing.T) {
	d1, d2 := at(t, shared.Seoul, "2026-12-21 12:00:00"), at(t, shared.Seoul, "2026-12-22 12:00:00")
	f := func(id int64, sleeve, side string, q float64, when time.Time, hand bool) fill {
		return fill{sleeve: sleeve, symbol: "X", currency: "KRW", side: side, quantity: q, price: 100, fx: 1, at: when, placed: when,
			ordered: when, day: tradingDay(when), hand: hand, intentID: id}
	}
	for _, c := range []struct{ num, den, hand, over, b float64 }{{1, 1, 12, 12, 28}, {2, 1, 12, 24, 16}, {1, 2, 12, 6, 34}, {1, 2, 13, 7, 33}} {
		splits := map[string][]BookedSplit{"X": {{Split: Split{"X", "2026-12-22", c.num, c.den}, Effective: "2026-12-22", Price: 100, FX: 1}}}
		all := math.Floor(30 * c.num / c.den)
		books := replay([]fill{f(1, "a", SideBuy, 30, d1, false), f(2, "a", SideSell, c.hand, d1.Add(time.Hour), true),
			f(3, "b", SideBuy, 40, d2, false), f(4, "a", SideSell, all, d2.Add(time.Hour), false)}, nil, splits)
		if books["a"].oversold["X"] || books["a"].held("X") != 0 || books["b"].held("X") != c.b || books["a"].spilled != c.over {
			t.Errorf("%+v: a holds %g (oversold %v), b %g, spilled %g", c, books["a"].held("X"), books["a"].oversold["X"], books["b"].held("X"), books["a"].spilled)
		}
	}
}

// A stop's sale read a day late leaves the row of its day as it was: the shares were counted then, and the sale's
// profit is of the day it was read on.
func TestSaleReadLateLeavesTheDayBefore(t *testing.T) {
	r := newLateRig(t, lateSale{market: "KR", num: 2, den: 1, sold: 20, owner: true})
	r.splitDay(4_800)
	row := func() string {
		rows, err := r.ledger.PnL(r.ctx, BrokerToss, "2026-12-21", "2026-12-21")
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return fmt.Sprintf("%g, %g", rows[0].Realized, rows[0].Unrealized)
	}
	before := row()
	if before != "0, -8000" {
		t.Fatalf("the row = %s", before)
	}
	if err := r.e.measureDays(r.ctx, r.symbol, "2026-12-21", allDays); err != nil {
		t.Fatal(err)
	}
	if got := row(); got != before {
		t.Fatalf("measured anew = %s, was %s", got, before)
	}
	if ps, err := r.ledger.Positions(r.ctx, "2026-12-21", BrokerToss); err != nil || !slices.ContainsFunc(ps, func(p Position) bool { return p.Quantity == 20 }) {
		t.Fatalf("positions = %+v, %v", ps, err)
	}
}
