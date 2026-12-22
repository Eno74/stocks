package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"stocks/internal/shared"
)

// Every symbol, price and distribution here is made up.

// compoundBooks is a pair whose book A holds 20 shares of A000001 and whose book B compounds a 70%
// sleeve of A000001 and a 30% one of A000002, bought whole on the first day in one order each. Its
// paper mode starts resumed.
func compoundBooks(t *testing.T, round int) *booksRig {
	t.Helper()
	a := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", 20)}}
	r := newRig(t, a...)
	p := &booksRig{rig: r, lb: NewBookLedger(r.db, BookB)}
	p.compoundRestart(round)
	return p
}

func compoundTrial(cfg Config, round int) Config {
	cfg.Sleeves = []Sleeve{{ID: "dca", Weight: 0.7, PositionWeight: 1, Strategy: Accumulate{Symbol: "A000001", Day: 1, Months: 1}},
		{ID: "momentum", Weight: 0.3, PositionWeight: 1, Strategy: Accumulate{Symbol: "A000002", Day: 1, Months: 1}}}
	cfg.Caps = map[string]float64{LimitOrderAmountKRW: 1e8, LimitCooldownMin: 0, LimitDrawdown: 0.35, LimitPositionWeight: 0.9}
	cfg.Compound, cfg.Round = true, round
	return cfg
}

func (p *booksRig) compoundRestart(round int) {
	p.t.Helper()
	p.pair(compoundTrial(p.cfg, round))
}

// pair builds the books anew with trial, as a server restart does.
func (p *booksRig) pair(trial Config) {
	p.t.Helper()
	e, err := NewPaperBooks(p.db, p.cfg, trial)
	if err != nil {
		p.t.Fatal(err)
	}
	e.wall = func() time.Time { return p.clock }
	e.newID = func() string { p.ids++; return fmt.Sprintf("a-%d", p.ids) }
	e.trial.newID = func() string { p.ids++; return fmt.Sprintf("b-%d", p.ids) }
	p.e, p.b = e, e.trial
}

// both is one check of both books at s with the two symbols last traded at one and two.
func (p *booksRig) both(s string, one, two float64) {
	p.t.Helper()
	p.at(s)
	p.quote("A000002", two, time.Second)
	p.step(s, one)
}

func (p *booksRig) resumeBoth() {
	p.t.Helper()
	if _, _, err := p.e.ApplyHalt(context.Background(), resume, p.clock); err != nil {
		p.t.Fatal(err)
	}
}

func (p *booksRig) wantHeld(when string, one, two float64) {
	p.t.Helper()
	if a, b := held(p.t, p.b, "A000001"), held(p.t, p.b, "A000002"); a != one || b != two {
		p.t.Fatalf("%s: book B holds %v and %v, want %v and %v", when, a, b, one, two)
	}
}

// Book B reinvests what it realizes and goes back to 70/30 on the first trading day of a year. When
// that day is down more than the daily loss limit it still sells, refuses the buys without a halt, and
// buys what is left the next trading day by itself. The records of it replay as they were decided.
func TestCompoundResetsYearlyAndBuysOnAfterALossDay(t *testing.T) {
	ctx := context.Background()
	p := compoundBooks(t, 0)
	p.both("2026-12-21 10:00:00", 10_000, 10_000)
	p.resumeBoth()
	p.both("2026-12-21 10:01:00", 10_000, 10_000)
	p.both("2026-12-21 10:02:00", 9_990, 9_990)
	p.wantHeld("the first day", 350, 150)

	// A distribution of the 70% sleeve is won it buys with.
	if _, err := p.lb.bookDividends(ctx, []BookedDividend{{Broker: BrokerPaper, Sleeve: "dca", Symbol: "A000001", Market: "KR",
		Currency: "KRW", ExDate: "2026-12-17", PayDate: "2026-12-22", Shares: 350, Amount: 100, Rate: DividendTaxKR, FX: 1, Net: 29_610,
		At: p.clock}}); err != nil {
		t.Fatal(err)
	}
	p.both("2026-12-22 10:00:00", 10_000, 10_000)
	p.both("2026-12-22 10:01:00", 9_990, 9_990)
	p.wantHeld("after the distribution", 352, 150)
	p.both("2026-12-31 08:00:00", 13_000, 21_000) // closes 2026-12-30

	// The equity at the open of 2027-01-04 is 352×12,000 + 150×20,000 + 9,610 = 7,233,610: 30% of it is
	// 2,170,083, so the second sleeve gives up 829,917 and sells ⌈829,917 / 20,000⌉ = 42 shares.
	p.both("2027-01-04 10:10:00", 12_000, 20_000)
	p.both("2027-01-04 10:11:00", 12_000, 20_010)
	p.wantHeld("the reset day's sale", 352, 108)
	p.both("2027-01-04 10:12:00", 12_000, 20_010)
	p.both("2027-01-04 10:13:00", 11_990, 20_000)
	p.wantHeld("the reset day's refused buy", 352, 108)
	intents := p.intentsOf(p.lb)
	last := intents[len(intents)-1]
	var v RiskVerdict
	if err := json.Unmarshal(last.Risk, &v); err != nil {
		t.Fatal(err)
	}
	if last.RiskPassed || last.Side != SideBuy || last.Symbol != "A000001" || failedChecks(v) == "" || v.Escalate != "" {
		t.Fatalf("the reset day's last intent = %+v, risk %s", last, last.Risk)
	}
	if h := p.haltOf(p.lb); h != HaltActive {
		t.Fatalf("a daily loss halts book B: %s", h)
	}
	// It has 9,610 + 829,917 of its own won and the first sleeve buys with it: ⌊839,527 / 11,990⌋ = 70.
	p.both("2027-01-05 10:00:00", 11_990, 20_000)
	p.both("2027-01-05 10:01:00", 11_980, 19_990)
	p.wantHeld("the next trading day", 422, 108)
	if moved, day, err := p.lb.transfers(ctx); err != nil || day != "2027-01-04" || len(moved) != 2 ||
		math.Abs(moved["dca"]-829_917) > 1e-6 || math.Abs(moved["dca"]+moved["momentum"]) > 1e-6 {
		t.Fatalf("transfers = %v of %s, %v", moved, day, err)
	}
	// Book A, on the same prices, is where it was and stopped for the owner by its own limits as ever.
	if n := len(p.intentsOf(p.ledger)); n != 1 || held(t, p.e, "A000001") != 20 {
		t.Fatalf("book A placed %d orders", n)
	}

	report, err := p.lb.Replay(ctx, ReplaySelect{From: "2026-12-21", To: "2027-01-05"}, ReplayOptions{})
	if err != nil || len(report.Results) == 0 {
		t.Fatalf("replay: %d results, %v", len(report.Results), err)
	}
	for _, r := range report.Results {
		if r.Error != "" || len(r.Differs) > 0 || len(r.Leaks) > 0 {
			t.Errorf("record %d of %s: %s %v %v", r.ID, r.At, r.Error, r.Differs, r.Leaks)
		}
	}
	// A restart keeps the money: nothing more is asked for.
	p.compoundRestart(0)
	n := len(p.intentsOf(p.lb))
	p.both("2027-01-05 10:30:00", 11_990, 20_000)
	if got := len(p.intentsOf(p.lb)); got != n {
		t.Fatalf("after a restart book B placed %d more orders", got-n)
	}
}

// A compounding book's limits are of its equity: the drawdown of the highest equity halts at the limit,
// the day's loss of the equity it began with refuses buys alone, and the position weight is of the
// equity. The same money without compounding is measured on the capital and halts on the daily loss.
func TestCompoundLimitsAreOfTheEquity(t *testing.T) {
	now := at(t, shared.Seoul, "2026-12-21 10:00:00")
	lim := ResolveLimits(map[string]float64{LimitDrawdown: 0.35, LimitPositionWeight: 0.9}, PaperDefaults, nil)
	order := Order{Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 1, LimitPrice: 10_000}
	book := Book{Now: now, Halt: HaltActive, LastPrice: 10_000, QuoteAt: now, FX: 1, Universe: map[string]bool{"A000001": true},
		Invested: 4_000_000, Holding: 7_000_000, Equity: 10_000_000}
	check := func(change func(*Book)) RiskResult {
		b := book
		change(&b)
		return CheckOrder(order, b, lim)
	}
	if r := check(func(*Book) {}); r.Outcome != RiskPass {
		t.Fatalf("70%% of the equity: %+v", r)
	}
	if r := check(func(b *Book) { b.Holding = 8_995_000 }); r.Outcome != RiskReject {
		t.Fatalf("over 90%% of the equity: %+v", r)
	}
	// 5,300,000 below a high of 15,300,000 is 34.6%; 5,400,000 below 15,400,000 is 35.1%.
	if r := check(func(b *Book) { b.Drawdown = 5_300_000 }); r.Outcome != RiskPass || r.Escalate != "" {
		t.Fatalf("34.6%% under the high: %+v", r)
	}
	if r := check(func(b *Book) { b.Drawdown = 5_400_000 }); r.Outcome != RiskReject || r.Escalate != HaltHalted || r.Trigger != TriggerDrawdown {
		t.Fatalf("35.1%% under the high: %+v", r)
	}
	// 200,000 of the 10,200,000 the day began with is 1.96%; 210,000 of 10,210,000 is 2.06%.
	if r := check(func(b *Book) { b.DayPnL = -200_000 }); r.Outcome != RiskPass {
		t.Fatalf("a day of -1.96%%: %+v", r)
	}
	if r := check(func(b *Book) { b.DayPnL = -210_000 }); r.Outcome != RiskReject || r.Escalate != "" {
		t.Fatalf("a day of -2.06%%: %+v", r)
	}
	if r := check(func(b *Book) { b.Equity, b.Holding, b.DayPnL = 0, 0, -200_000 }); r.Outcome != RiskReject || r.Escalate != HaltReducing {
		t.Fatalf("without compounding: %+v", r)
	}
	// A sale goes out on a loss day, also when what the sleeve realized does not cover its transfer.
	order.Side = SideSell
	if r := CheckOrder(order, Book{Now: now, Halt: HaltActive, LastPrice: 10_000, QuoteAt: now, FX: 1, Universe: book.Universe,
		Equity: 3_000_000, DayPnL: -300_000}, compoundLimits(lim, -500_000)); r.Outcome != RiskPass {
		t.Fatalf("a sale on a loss day: %+v", r)
	}
}

// A sleeve that gave up won waits for no one, and the others buy only with won the account has.
func TestSpendable(t *testing.T) {
	got := spendable([]sleeveMoney{{capital: 100, cost: 60, value: 80}, {capital: 50, cost: 80, value: 200}, {capital: 20, cost: 0}})
	if want := []float64{60 + 40*0.5, 50, 10}; !reflect.DeepEqual(got, want) {
		t.Fatalf("spendable = %v, want %v", got, want)
	}
}

// Only book B compounds or starts a round: no other engine takes either, a live one among them.
func TestOnlyBookBCompounds(t *testing.T) {
	cfg := Config{Compound: true, Round: 3, Calendar: func(context.Context, string, time.Time) (Session, bool, error) {
		return Session{}, false, nil
	}}
	r := newRig(t)
	paper, err := NewPaperEngine(r.db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	live, err := NewLiveEngine(r.db, cfg, func() (Adapter, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	pair, err := NewPaperBooks(r.db, cfg, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]*Engine{"paper": paper, "live": live, "book A": pair, "book B without them": pair.Trial()} {
		if e.cfg.Compound || e.cfg.Round != 0 || e.pending.Load() {
			t.Errorf("%s: compound %v, round %d, pending %v", name, e.cfg.Compound, e.cfg.Round, e.pending.Load())
		}
	}
}

// tables are the rows of every trading table of a book, for telling that an ended round stays as it was.
func (p *booksRig) tables(book BookID, before string) map[string][]string {
	p.t.Helper()
	out := map[string][]string{}
	for table, query := range map[string]string{
		"signals":   `SELECT id || '|' || sleeve || '|' || symbol || '|' || target FROM trade_signals WHERE book = ? AND id <= ?`,
		"intents":   `SELECT id || '|' || symbol || '|' || quantity || '|' || created_at FROM trade_intents WHERE book = ? AND id <= ?`,
		"fills":     `SELECT id || '|' || kind || '|' || coalesce(filled_quantity, 0) FROM trade_order_events WHERE book = ? AND id <= ?`,
		"audit":     `SELECT id || '|' || action || '|' || detail FROM trading_audit WHERE book = ? AND id <= ?`,
		"daily":     `SELECT date || '|' || sleeve || '|' || realized || '|' || unrealized || '|' || capital FROM trade_pnl_daily WHERE book = ? AND date <= ?`,
		"positions": `SELECT date || '|' || sleeve || '|' || symbol || '|' || quantity FROM trade_positions_daily WHERE book = ? AND date <= ?`,
	} {
		var bound any = before
		if table != "daily" && table != "positions" {
			bound = math.MaxInt64
		}
		rows, err := p.db.Query(query, book, bound)
		if err != nil {
			p.t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				p.t.Fatal(err)
			}
			out[table] = append(out[table], s)
		}
		if err := rows.Close(); err != nil {
			p.t.Fatal(err)
		}
	}
	return out
}

// A new round starts book B anew at the next KRX order window: the round before it closes its last day
// under the capitals it had, its open order is canceled and its rows stay, and the new one starts empty
// from the whole capital. The comparison starts over with it, book A measured from the same day.
func TestRoundStartsBookBAnew(t *testing.T) {
	ctx := context.Background()
	p := compoundBooks(t, 0)
	old := p.cfg
	old.Sleeves = []Sleeve{{ID: "drift", Weight: 0.4, PositionWeight: 1, Strategy: hold("A000001", 30)},
		{ID: "cash", Weight: 0.6, PositionWeight: 1, Strategy: hold("A000002", 10)}}
	p.pair(old)
	api := func() *API {
		a := NewAPI(p.db, p.e, nil, nil)
		a.now = func() time.Time { return p.clock }
		return a
	}
	p.both("2026-12-21 10:00:00", 10_000, 10_000)
	p.resumeBoth()
	p.both("2026-12-21 10:01:00", 10_000, 10_000)
	p.both("2026-12-21 10:02:00", 9_990, 10_000) // A000002's order stays open
	p.wantHeld("round 1", 30, 0)
	p.both("2026-12-22 08:00:00", 10_050, 10_000) // closes 2026-12-21
	p.both("2026-12-22 10:00:00", 10_050, 10_000) // orders A000002 again
	// Book B's own halt ends with its round.
	if _, _, err := p.lb.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorAuto}, To: HaltReducing, Reason: string(TriggerDailyLoss)}, p.clock); err != nil {
		t.Fatal(err)
	}

	p.compoundRestart(2)
	p.both("2026-12-22 15:10:00", 10_000, 10_000) // KRX's order window is closed
	p.both("2026-12-23 08:00:00", 10_100, 10_100)
	if round, _, err := p.lb.latestRound(ctx); err != nil || round != 1 || !p.b.pending.Load() {
		t.Fatalf("before the order window: round %d, pending %v, %v", round, p.b.pending.Load(), err)
	}
	rows, err := p.lb.PnL(ctx, BrokerPaper, "2026-12-22", "2026-12-22")
	if err != nil || len(rows) != 2 || rows[0].Sleeve != "cash" || rows[0].Capital != 3_000_000 || rows[1].Capital != 2_000_000 ||
		rows[1].Unrealized != 3_000 {
		t.Fatalf("the ended round's last day = %+v, %v", rows, err)
	}
	before := p.tables(BookB, "2026-12-22")

	// It waits while book A is halted: nothing would lift a halt the new round took from it.
	if _, _, err := p.ledger.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorAuto}, To: HaltHalted, Reason: string(TriggerFeedDown)}, p.clock); err != nil {
		t.Fatal(err)
	}
	p.both("2026-12-23 09:05:30", 10_100, 10_100)
	if round, _, err := p.lb.latestRound(ctx); err != nil || round != 1 {
		t.Fatalf("while book A is halted: round %d, %v", round, err)
	}
	p.resumeBoth()
	p.both("2026-12-23 09:06:00", 10_100, 10_100)
	if round, _, err := p.lb.latestRound(ctx); err != nil || round != 2 || p.b.pending.Load() {
		t.Fatalf("in the order window: round %d, pending %v, %v", round, p.b.pending.Load(), err)
	}
	if h := p.haltOf(p.lb); h != HaltActive {
		t.Fatalf("round 2 starts %s", h)
	}
	p.wantHeld("round 2's start", 0, 0)
	p.both("2026-12-23 09:07:00", 10_000, 10_000)
	p.both("2026-12-23 09:08:00", 9_990, 9_990)
	p.wantHeld("round 2's first day", 350, 150)
	p.both("2026-12-24 08:00:00", 10_200, 10_100)

	after := p.tables(BookB, "2026-12-22")
	for table, was := range before {
		if now := after[table]; len(now) < len(was) || !reflect.DeepEqual(now[:len(was)], was) {
			t.Errorf("round 1's %s changed:\nwas %v\nnow %v", table, was, now)
		}
	}
	for _, in := range p.intentsOf(p.lb) {
		if !in.State.Final() {
			t.Errorf("an order of an ended round or day is in flight: %+v", in)
		}
	}

	c, err := api().Compare(ctx, "")
	if err != nil || c == nil {
		t.Fatalf("comparison = %+v, %v", c, err)
	}
	// Book A is measured from its close of 2026-12-22 at 10,100; book B from its 5,000,000.
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	baseA := 2_500_000 + 20*100.0
	if c.From != "2026-12-23" || c.Days != 1 || !near(c.A.Return, 20*100/baseA) || !near(c.B.Return, (350*200+150*100)/5_000_000.0) ||
		c.B.Orders != 2 {
		t.Fatalf("comparison = %+v", c)
	}
	perf, err := api().performance(ctx)
	if err != nil || perf.Trial == nil || perf.Trial.Round != 2 || perf.Trial.Start == nil || *perf.Trial.Start != "2026-12-23" ||
		!perf.Trial.Compound || perf.Trial.Drawdown != 0.35 || len(perf.Trial.Sleeves) != 2 || *perf.Start != "2026-12-21" {
		t.Fatalf("performance's trial = %+v, start %v, %v", perf.Trial, perf.Start, err)
	}

	// The same round configured again starts nothing.
	p.compoundRestart(2)
	p.both("2026-12-24 10:00:00", 10_200, 10_100)
	if round, since, err := p.lb.latestRound(ctx); err != nil || round != 2 || since != at(t, shared.Seoul, "2026-12-23 09:06:00").UnixMilli() {
		t.Fatalf("after a restart: round %d since %d, %v", round, since, err)
	}
	p.wantHeld("after a restart", 350, 150)
}

// A round that starts while an order of the ended one is open cancels it, in the paper account and the
// ledger both, so the new round may order the symbol at once.
func TestRoundCancelsWhatIsOpen(t *testing.T) {
	p := compoundBooks(t, 0)
	p.both("2026-12-21 10:00:00", 10_000, 10_000)
	p.resumeBoth()
	p.both("2026-12-21 10:01:00", 10_000, 10_000)
	p.compoundRestart(2)
	p.both("2026-12-21 10:02:00", 10_000, 10_000)
	if open, err := p.b.broker.OpenOrders(context.Background()); err != nil || len(open) != 0 {
		t.Fatalf("open orders after the round's start = %+v, %v", open, err)
	}
	p.both("2026-12-21 10:03:00", 10_000, 10_000)
	p.both("2026-12-21 10:04:00", 9_990, 9_990)
	var states []IntentState
	for _, in := range p.intentsOf(p.lb) {
		states = append(states, in.State)
	}
	if want := []IntentState{StateCanceled, StateCanceled, StateFilled, StateFilled}; !reflect.DeepEqual(states, want) {
		t.Fatalf("intents = %v, want %v", states, want)
	}
	p.wantHeld("round 2", 350, 150)
}

// The held benchmark reinvests its distributions after their tax: the closes reinvest them whole.
func TestHeldGrowthReinvestsAfterTax(t *testing.T) {
	// 10,000 falls by the 100 it pays on 12-22; the total-return closes before it are lower by 1%.
	closes := []Close{{"2026-12-18", 9_900}, {"2026-12-21", 9_900}, {"2026-12-22", 9_900}, {"2026-12-23", 10_890}}
	ds := []Dividend{{Symbol: "A000001", Date: "2026-12-22", Amount: 100}}
	growth := heldGrowth(closes, ds, "2026-12-21")
	for date, want := range map[string]float64{"2026-12-21": 1, "2026-12-22": 1 - 0.154*100/9_900, "2026-12-23": 1.1 * (1 - 0.154*100/9_900)} {
		if got := growth(date); math.Abs(got-want) > 1e-12 {
			t.Errorf("%s: %v, want %v", date, got, want)
		}
	}
	if heldGrowth(closes, ds, "2026-12-18") != nil {
		t.Error("a benchmark without a close before the start")
	}
}

// A yearly run is the compounding book: it moves won between the sleeves on the year's first trading day
// alone, sells down the one that gave it and buys with it the same day; the benchmark buys more with its
// distribution.
func TestBacktestYearly(t *testing.T) {
	bars := func(before, after float64) PriceHistory {
		ph := PriceHistory{Market: "KR", Currency: "KRW"}
		for d := time.Date(2022, 12, 1, 0, 0, 0, 0, shared.Seoul); d.Before(time.Date(2023, 3, 1, 0, 0, 0, 0, shared.Seoul)); d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
			p := before
			if d.Year() == 2023 {
				p = after
			}
			ph.Bars = append(ph.Bars, Bar{Date: d.Format(shared.DateLayout), Open: p, Close: p})
		}
		return ph
	}
	data := BacktestData{Prices: map[string]PriceHistory{"9R0001": bars(1_000, 2_000), "9R0002": bars(1_000, 1_000)},
		Dividends: []Dividend{{Symbol: "9R0002", Date: "2022-12-15", Amount: 100}}}
	l := backtestLedger(t)
	res, err := Backtest(context.Background(), l, BacktestConfig{Capital: 1_000_000, From: "2022-12-01", To: "2023-02-28",
		Rebalance: Rebalance{Mode: RebalanceYearly}, Benchmark: "9R0002", Costs: Costs{DividendTax: 0.154},
		Sleeves: []Sleeve{{ID: "up", Weight: 0.5, PositionWeight: 1, Strategy: Accumulate{Symbol: "9R0001", Day: 1, Months: 1}},
			{ID: "flat", Weight: 0.5, PositionWeight: 1, Strategy: Accumulate{Symbol: "9R0002", Day: 1, Months: 1}}}}, data)
	if err != nil {
		t.Fatal(err)
	}
	fills, err := l.fills(context.Background(), BrokerPaper)
	if err != nil {
		t.Fatal(err)
	}
	type trade struct {
		date, symbol, side string
		shares             float64
	}
	var got []trade
	for _, f := range fills {
		got = append(got, trade{f.at.In(shared.Seoul).Format(shared.DateLayout), f.symbol, f.side, f.quantity})
	}
	// Each buys 499 shares at 1,001 and keeps 501 won. 499×100×0.846 = 42,215.4 buys the flat one 42 more. At
	// the year's first open the equity is 499×2,000 + 501 + 541×1,000 + 674.4 = 1,540,175.4, half of it
	// 770,087.7: up gives up 228,413.3, sells ⌈227,912.3 / 2,000⌉ = 114, and flat buys ⌊229,087.7 / 1,001⌋ = 228: one
	// with the won the account has, the rest with the sale's.
	want := []trade{{"2022-12-01", "9R0001", SideBuy, 499}, {"2022-12-01", "9R0002", SideBuy, 499}, {"2022-12-15", "9R0002", SideBuy, 42},
		{"2023-01-02", "9R0001", SideSell, 114}, {"2023-01-02", "9R0002", SideBuy, 1}, {"2023-01-02", "9R0002", SideBuy, 227}}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(res.Rebalances, []string{"2023-01-02"}) {
		t.Fatalf("trades = %+v, resets %v", got, res.Rebalances)
	}
	// The benchmark: 999 shares, then 999×100×0.846 + 1 of won buys 84 more.
	if want := 1083*1_000 + 1_000_000 - 999*1_001 + 999*100*0.846 - 84*1_001; math.Abs(res.Benchmark.Equity-want) > 1e-6 {
		t.Errorf("benchmark's equity = %v, want %v", res.Benchmark.Equity, want)
	}
}
