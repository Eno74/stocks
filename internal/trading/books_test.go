package trading

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// booksRig runs a pair of paper books on a rig: r.e is book A's engine, b book B's.
type booksRig struct {
	*rig
	b  *Engine
	lb *Ledger
}

// newBooksRig is a pair whose book A runs sleeves and book B trial with adjuster, on r's made-up market.
func newBooksRig(t *testing.T, sleeves, trial []Sleeve, adjuster Adjuster) *booksRig {
	t.Helper()
	r := newRig(t, sleeves...)
	p := &booksRig{rig: r, lb: NewBookLedger(r.db, BookB)}
	r.cfg.Daily = func(_ context.Context, symbols []string, _ string) (map[string][]Close, error) {
		out := map[string][]Close{}
		for _, s := range symbols {
			out[s] = []Close{{Date: "2026-12-17", Close: 9_900}, {Date: "2026-12-18", Close: 9_950}}
		}
		return out, nil
	}
	p.restartBooks(trial, adjuster)
	return p
}

// restartBooks builds the pair anew on the same database, as a server restart does.
func (p *booksRig) restartBooks(trial []Sleeve, adjuster Adjuster) {
	p.t.Helper()
	cfg := p.cfg
	cfg.Sleeves, cfg.Adjuster = trial, adjuster
	e, err := NewPaperBooks(p.db, p.cfg, cfg)
	if err != nil {
		p.t.Fatal(err)
	}
	e.wall = func() time.Time { return p.clock }
	e.newID = func() string { p.ids++; return fmt.Sprintf("a-%d", p.ids) }
	e.trial.newID = func() string { p.ids++; return fmt.Sprintf("b-%d", p.ids) }
	p.e, p.b = e, e.trial
}

// step is one check of both books at s, with A000001 last traded at price a second before.
func (p *booksRig) step(s string, price float64) {
	p.t.Helper()
	p.at(s)
	p.quote("A000001", price, time.Second)
	if err := p.e.step(context.Background()); err != nil {
		p.t.Fatal(err)
	}
}

func (p *booksRig) intentsOf(l *Ledger) []Intent {
	p.t.Helper()
	got, err := l.Intents(context.Background(), time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func (p *booksRig) haltOf(l *Ledger) Halt {
	p.t.Helper()
	st, err := l.State(context.Background())
	if err != nil {
		p.t.Fatal(err)
	}
	return st.Halt
}

func held(t *testing.T, e *Engine, symbol string) float64 {
	t.Helper()
	hs, err := e.broker.Holdings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		if h.Symbol == symbol {
			return h.Quantity
		}
	}
	return 0
}

// Book B trades beside book A on one reading a check, and nothing of one is the other's: its paper
// orders and holdings, its intents and events, its daily rows, its decision records and its halt state.
// The owner's halt and resume reach both; a halt of a book's own is that book's alone. Book B alerts
// nothing but its daily summary.
func TestBooksTradeApartOnTheSameReadings(t *testing.T) {
	ctx := context.Background()
	core := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", 20)}}
	half := &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}}
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	p := newBooksRig(t, core, core, half)
	p.cfg.Alerts = alerts
	p.restartBooks(core, half)
	api := NewAPI(p.db, p.e, alerts, func(*http.Request) []byte { return nil })
	api.now = func() time.Time { return p.clock }

	p.step("2026-12-21 10:00:00", 10_000)
	if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltHalted || b != HaltHalted {
		t.Fatalf("first start: A %s, B %s", a, b)
	}
	if _, changed, err := p.e.ApplyHalt(ctx, resume, p.clock); err != nil || !changed {
		t.Fatalf("resume: changed %v, err %v", changed, err)
	}
	if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltActive || b != HaltActive {
		t.Fatalf("after the owner's resume: A %s, B %s", a, b)
	}
	p.step("2026-12-21 10:01:00", 10_000)
	p.step("2026-12-21 10:02:00", 9_990)
	// One upstream read a check, whatever the number of books.
	if p.board.reads != 3 {
		t.Errorf("quote reads = %d, want one a check", p.board.reads)
	}
	a, b := p.intentsOf(p.ledger), p.intentsOf(p.lb)
	if len(a) != 1 || a[0].Quantity != 20 || a[0].State != StateFilled || !strings.HasPrefix(a[0].ClientOrderID, "a-") {
		t.Fatalf("book A's intents = %+v", a)
	}
	if len(b) != 1 || b[0].Quantity != 10 || b[0].State != StateFilled || !strings.HasPrefix(b[0].ClientOrderID, "b-") {
		t.Fatalf("book B's intents = %+v", b)
	}
	if ha, hb := held(t, p.e, "A000001"), held(t, p.b, "A000001"); ha != 20 || hb != 10 {
		t.Fatalf("paper holdings: A %v, B %v", ha, hb)
	}
	if _, err := p.lb.Intent(ctx, a[0].ID); err == nil {
		t.Error("book B's ledger reads book A's intent")
	}
	if _, err := p.lb.AppendEvent(ctx, OrderEvent{IntentID: a[0].ID, At: p.clock, Kind: EventReconciled}); err == nil {
		t.Error("book B's ledger writes an event of book A's intent")
	}
	if st, err := p.b.broker.Order(ctx, a[0].BrokerOrderID); !errors.Is(err, ErrNoOrder) {
		t.Errorf("book B's broker answers book A's order: %+v, %v", st, err)
	}

	// The same check decided both on the same quotes, read at the same time, and the same stored inputs.
	ra, err := p.ledger.Decisions(ctx, time.UnixMilli(0), p.clock.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	rb, err := p.lb.Decisions(ctx, time.UnixMilli(0), p.clock.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ra) == 0 || len(ra) != len(rb) {
		t.Fatalf("decision records: A %d, B %d", len(ra), len(rb))
	}
	for i := range ra {
		x, y := ra[i], rb[i]
		if !x.Snapshot.Now.Equal(y.Snapshot.Now) || !x.Snapshot.QuotesAt.Equal(y.Snapshot.QuotesAt) || x.Inputs != y.Inputs ||
			!reflect.DeepEqual(x.Snapshot.Quotes, y.Snapshot.Quotes) || x.Snapshot.Capital != y.Snapshot.Capital {
			t.Errorf("record %d read apart:\nA %+v\nB %+v", i, x.Snapshot, y.Snapshot)
		}
	}
	if ra[0].Output.Adjust != nil || rb[0].Output.Adjust == nil || rb[0].Output.Adjust.Multiplier != 0.5 {
		t.Errorf("adjustments: A %+v, B %+v", ra[0].Output.Adjust, rb[0].Output.Adjust)
	}

	// A halt of book B's own leaves book A trading; the owner's halt stops both, the resume starts both.
	if _, _, err := p.lb.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorAuto}, To: HaltHalted, Reason: string(TriggerDrawdown)}, p.clock); err != nil {
		t.Fatal(err)
	}
	if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltActive || b != HaltHalted {
		t.Fatalf("after book B's own halt: A %s, B %s", a, b)
	}
	if _, _, err := p.e.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorDiscord}, To: HaltHalted, Reason: "test"}, p.clock); err != nil {
		t.Fatal(err)
	}
	if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltHalted || b != HaltHalted {
		t.Fatalf("after the owner's halt: A %s, B %s", a, b)
	}
	if _, _, err := p.e.ApplyHalt(ctx, resume, p.clock); err != nil {
		t.Fatal(err)
	}
	if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltActive || b != HaltActive {
		t.Fatalf("after the owner's resume: A %s, B %s", a, b)
	}
	drain(alerts)

	// The day's end: each book's own rows, and book B's one alert.
	p.step("2026-12-22 08:00:00", 10_100)
	for book, want := range map[BookID]float64{BookA: 20 * 100, BookB: 10 * 100} {
		rows, err := NewBookLedger(p.db, book).PnL(ctx, BrokerPaper, "2026-12-21", "2026-12-21")
		if err != nil || len(rows) != 1 || rows[0].Unrealized != want {
			t.Errorf("book %s's day = %+v, %v, want unrealized %v", book, rows, err, want)
		}
		ps, err := NewBookLedger(p.db, book).Positions(ctx, "2026-12-21", BrokerPaper)
		if err != nil || len(ps) != 1 || ps[0].Quantity != want/100 {
			t.Errorf("book %s's holdings of the day = %+v, %v", book, ps, err)
		}
	}
	got := drain(alerts)
	if len(got) != 1 || !strings.HasPrefix(got[0], "장부 B 일일 요약: 2026-12-21 ~ 2026-12-21 (1거래일)") ||
		!strings.Contains(got[0], "판정(연수익↑·샤프↑, 최대 낙폭 +5%p 이내, 최소 60거래일): 판단 이르다 · 샤프") ||
		!strings.Contains(got[0], "소르티노 ") || strings.Contains(got[0], "연수익 ") || strings.Contains(got[0], "칼마") || strings.Contains(got[0], "통과") ||
		!strings.Contains(got[0], "표본 부족: 1일 / 최소 60일") {
		t.Fatalf("alerts of the day's end = %q", got)
	}

	// The comparison: each book over its own equity before the first day both closed.
	c, err := api.Compare(ctx, "")
	if err != nil || c == nil {
		t.Fatalf("comparison = %+v, %v", c, err)
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	if c.From != "2026-12-21" || c.Days != 1 || c.Enough || c.MinDays != 60 || c.Decision != DecideEarly || c.Trial != "" ||
		!near(c.A.Return, 2_000.0/2_500_000) || !near(c.B.Return, 1_000.0/2_500_000) || c.A.Orders != 1 || c.B.Orders != 1 ||
		c.A.Book != BookA || c.B.Book != BookB || c.Verdict.Pass {
		t.Fatalf("comparison = %+v", c)
	}
	if len(c.Curve) != 1 || c.Curve[0].Date != "2026-12-21" || !near(c.Curve[0].A, 1+c.A.Return) || !near(c.Curve[0].B, 1+c.B.Return) {
		t.Fatalf("comparison's curve = %+v", c.Curve)
	}
	api.Bar = OwnerBar{MinDays: 1, DrawdownRise: 0.05}
	if c, err = api.Compare(ctx, "2026-12-21"); err != nil || c == nil || !c.Enough || c.Decision == DecideEarly {
		t.Fatalf("comparison with a day as the minimum = %+v, %v", c, err)
	}
	if text := c.summaryText(); strings.Count(text, ", 연수익 ") < 2 || strings.Count(text, "칼마 ") < 2 || !strings.Contains(text, "%p · 샤프") ||
		!strings.Contains(text, "→ 미통과") {
		t.Errorf("summary of enough days = %q", text)
	}
	if c, err = api.Compare(ctx, "2026-12-20"); err != nil || c != nil {
		t.Fatalf("comparison before either closed = %+v, %v", c, err)
	}

	// A restart: each book reconciles with its own broker and trades on under its own state.
	p.restartBooks(core, half)
	p.step("2026-12-22 10:00:00", 10_100)
	if !p.e.Reconciled() || !p.b.Reconciled() {
		t.Fatalf("reconciled after the restart: A %v, B %v", p.e.Reconciled(), p.b.Reconciled())
	}
	if a, b := p.intentsOf(p.ledger), p.intentsOf(p.lb); len(a) != 1 || len(b) != 1 {
		t.Fatalf("intents after the restart: A %+v, B %+v", a, b)
	}
}

// Each book's own daily_stale halt lifts by itself once the stored daily bars are back, and book A alone
// alerts it. The owner's halt on the halts reaches both books and keeps both.
func TestBooksLiftTheirDailyStaleHalts(t *testing.T) {
	ctx := context.Background()
	core := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", 20)}}
	start := func(t *testing.T) (*booksRig, *storedBars, *Alerts) {
		t.Helper()
		p := newBooksRig(t, core, core, nil)
		bars := &storedBars{bars: map[string]Collected{"A000001": barsBehind}}
		alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
		p.cfg.Collected, p.cfg.Alerts = bars.read, alerts
		p.restartBooks(core, nil)
		p.step("2026-12-21 10:00:00", 10_000)
		if _, changed, err := p.e.ApplyHalt(ctx, resume, p.clock); err != nil || !changed {
			t.Fatalf("resume: changed %v, err %v", changed, err)
		}
		p.step("2026-12-21 10:01:00", 10_000)
		for _, l := range []*Ledger{p.ledger, p.lb} {
			if st, err := l.State(ctx); err != nil || st.Halt != HaltHalted || st.Reason != string(TriggerDailyStale) || st.ChangedBy != ActorAuto {
				t.Fatalf("book %s after the bars fell behind = %+v, %v", l.Book(), st, err)
			}
		}
		drain(alerts)
		bars.bars["A000001"] = barsBack
		return p, bars, alerts
	}
	t.Run("both lift", func(t *testing.T) {
		p, _, alerts := start(t)
		p.step("2026-12-21 10:11:00", 10_000)
		if a, b := p.haltOf(p.ledger), p.haltOf(p.lb); a != HaltHalted || b != HaltHalted {
			t.Fatalf("after one check: A %s, B %s", a, b)
		}
		p.step("2026-12-21 10:21:00", 10_000)
		for _, l := range []*Ledger{p.ledger, p.lb} {
			st, err := l.State(ctx)
			audit, aerr := l.Audit(ctx, 1)
			if err != nil || aerr != nil || st.Halt != HaltActive || st.Reason != "daily_stale_cleared" || st.ChangedBy != ActorAuto ||
				len(audit) != 1 || audit[0].Actor.Kind != ActorAuto || audit[0].Action != AuditResume {
				t.Fatalf("book %s after the lift = %+v, audit %+v, %v, %v", l.Book(), st, audit, err, aerr)
			}
		}
		if got := drain(alerts); len(got) != 1 || !strings.HasPrefix(got[0], "자동 해제: 정상(ACTIVE)") {
			t.Fatalf("alerts of the lift = %q", got)
		}
		p.step("2026-12-21 10:22:00", 10_000)
		if a, b := p.intentsOf(p.ledger), p.intentsOf(p.lb); len(a) != 1 || len(b) != 1 {
			t.Fatalf("intents after the lift: A %+v, B %+v", a, b)
		}
	})
	t.Run("the owner's halt keeps both", func(t *testing.T) {
		p, _, _ := start(t)
		if _, changed, err := p.e.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorDiscord}, To: HaltHalted, Reason: "made-up reason"}, p.clock); err != nil || !changed {
			t.Fatalf("halt: changed %v, err %v", changed, err)
		}
		for _, clock := range []string{"10:11", "10:21", "10:31"} {
			p.step("2026-12-21 "+clock+":00", 10_000)
		}
		for _, l := range []*Ledger{p.ledger, p.lb} {
			if st, err := l.State(ctx); err != nil || st.Halt != HaltHalted || st.Reason != "made-up reason" || st.ChangedBy != ActorDiscord {
				t.Fatalf("book %s = %+v, %v", l.Book(), st, err)
			}
		}
	})
}

// With the same configuration and no adjustment, book B's orders, fills, daily rows and halt state are
// book A's, check by check.
func TestBooksAgreeWithoutADifference(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, shared.Seoul)
	sleeves := []Sleeve{
		{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: Accumulate{Symbol: "A000001", Day: 1, Months: 12, Start: start}},
		{ID: "cash", Weight: 0.25, PositionWeight: 1, Sweep: true, Strategy: Park{Symbol: "A000002"}}}
	p := newBooksRig(t, sleeves, sleeves, nil)
	both := func(s string, one, two float64) {
		t.Helper()
		p.at(s)
		p.quote("A000002", two, time.Second)
		p.step(s, one)
	}
	both("2026-12-21 10:00:00", 10_000, 50_000)
	if _, _, err := p.e.ApplyHalt(ctx, resume, p.clock); err != nil {
		t.Fatal(err)
	}
	for i, prices := range [][2]float64{{10_000, 50_000}, {9_990, 49_990}, {9_980, 49_980}, {10_050, 50_010}} {
		both(fmt.Sprintf("2026-12-21 1%d:01:00", i), prices[0], prices[1])
	}
	both("2026-12-22 08:00:00", 10_100, 50_020)

	type order struct {
		sleeve, symbol, side string
		quantity, limit      float64
		state                IntentState
		created              time.Time
		events               string
	}
	orders := func(l *Ledger) []order {
		var out []order
		for _, in := range p.intentsOf(l) {
			events, err := l.Events(ctx, in.ID)
			if err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, e := range events {
				kinds = append(kinds, fmt.Sprintf("%s %v@%v %s", e.Kind, e.FilledQuantity, e.AvgPrice, e.At.Format(time.RFC3339)))
			}
			out = append(out, order{in.Sleeve, in.Symbol, in.Side, in.Quantity, in.LimitPrice, in.State, in.CreatedAt,
				strings.Join(kinds, ", ")})
		}
		return out
	}
	a, b := orders(p.ledger), orders(p.lb)
	if len(a) < 2 || !reflect.DeepEqual(a, b) {
		t.Fatalf("orders differ:\nA %+v\nB %+v", a, b)
	}
	pa, err := p.ledger.PnL(ctx, BrokerPaper, "", "9999")
	if err != nil {
		t.Fatal(err)
	}
	pb, err := p.lb.PnL(ctx, BrokerPaper, "", "9999")
	if err != nil {
		t.Fatal(err)
	}
	if len(pa) == 0 || !reflect.DeepEqual(pa, pb) {
		t.Fatalf("daily rows differ:\nA %+v\nB %+v", pa, pb)
	}
	if x, y := p.haltOf(p.ledger), p.haltOf(p.lb); x != y {
		t.Fatalf("halt states differ: A %s, B %s", x, y)
	}
	// A failed read fails both the same way.
	p.board.fail = errors.New("down")
	both("2026-12-22 10:00:00", 10_100, 50_020)
	both("2026-12-22 10:05:00", 10_100, 50_020)
	if x, y := p.haltOf(p.ledger), p.haltOf(p.lb); x != y || x == HaltActive {
		t.Fatalf("after the feed went down: A %s, B %s", x, y)
	}
}

// Book B is off unless asked for; on, it reads book A's settings but for its own twins, and cuts by the
// EWMA rule unless told not to.
func TestTrialFromEnv(t *testing.T) {
	clearSleeveEnv(t)
	for _, v := range []string{"STOCKS_TRADING_BOOK_B", "STOCKS_TRADING_B_SLEEVES", "STOCKS_TRADING_B_ADJUST", "STOCKS_TRADING_B_MOMENTUM_TOP",
		"STOCKS_TRADING_B_MOMENTUM_SYMBOLS", "STOCKS_TRADING_B_MOMENTUM_CREDIT_CUT", "STOCKS_TRADING_B_EWMA_TARGET",
		"STOCKS_TRADING_B_EWMA_LAMBDA", "STOCKS_TRADING_B_EWMA_DAYS", "STOCKS_TRADING_SYMBOLS", "STOCKS_TRADING_AB_MIN_DAYS",
		"STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE"} {
		t.Setenv(v, "")
	}
	t.Setenv("STOCKS_TRADING_SYMBOLS", "360750,153130,069500,379800,133690")
	cfg, _ := ConfigFromEnv(nil)
	if _, on, problems := TrialFromEnv(cfg, nil); on || problems != nil {
		t.Fatalf("book B without the variable: on %v, %v", on, problems)
	}
	t.Setenv("STOCKS_TRADING_BOOK_B", "yes")
	if _, on, problems := TrialFromEnv(cfg, nil); on || len(problems) != 1 {
		t.Fatalf("book B with a value that does not read: on %v, %v", on, problems)
	}

	t.Setenv("STOCKS_TRADING_BOOK_B", "on")
	trial, on, problems := TrialFromEnv(cfg, nil)
	if !on || len(problems) != 0 || len(trial.Sleeves) != len(cfg.Sleeves) || trial.Alerts != nil {
		t.Fatalf("book B by default: on %v, %v, %+v", on, problems, trial.Sleeves)
	}
	for i, s := range trial.Sleeves {
		if !reflect.DeepEqual(s, cfg.Sleeves[i]) {
			t.Errorf("sleeve %s differs from book A's: %+v", s.ID, s)
		}
	}
	ewma, ok := trial.Adjuster.(*EWMAAdjuster)
	if !ok || ewma.Target != 0.15 || ewma.Lambda != 0.94 || ewma.Days != 60 || len(ewma.Sleeves) != 1 || cfg.Adjuster != nil {
		t.Fatalf("book B's adjuster = %+v, book A's %v", trial.Adjuster, cfg.Adjuster)
	}

	t.Setenv("STOCKS_TRADING_B_SLEEVES", "dca:0.5,cash:0.3,momentum:0.2")
	t.Setenv("STOCKS_TRADING_B_MOMENTUM_SYMBOLS", "069500,379800,133690")
	t.Setenv("STOCKS_TRADING_B_MOMENTUM_TOP", "2")
	t.Setenv("STOCKS_TRADING_B_MOMENTUM_CREDIT_CUT", "0.5")
	t.Setenv("STOCKS_TRADING_B_ADJUST", "off")
	trial, on, problems = TrialFromEnv(cfg, nil)
	if !on || len(problems) != 0 || len(trial.Sleeves) != 3 || trial.Adjuster != nil {
		t.Fatalf("book B with its own settings: on %v, %v, %+v, adjuster %v", on, problems, trial.Sleeves, trial.Adjuster)
	}
	m, ok := trial.Sleeves[2].Strategy.(DualMomentum)
	if !ok || trial.Sleeves[2].Weight != 0.2 || m.Top != 2 || len(m.Candidates) != 3 || m.Credit.Cut != 0.5 {
		t.Fatalf("book B's momentum sleeve = %+v", trial.Sleeves[2])
	}
	// Book A's are as they were.
	again, _ := ConfigFromEnv(nil)
	if am := again.Sleeves[2].Strategy.(DualMomentum); am.Top != 1 || len(am.Candidates) != 2 || am.Credit.Cut != 0 {
		t.Fatalf("book A's momentum sleeve = %+v", am)
	}

	t.Setenv("STOCKS_TRADING_B_ADJUST", "ewma")
	t.Setenv("STOCKS_TRADING_B_EWMA_TARGET", "0.2")
	t.Setenv("STOCKS_TRADING_B_EWMA_DAYS", "five")
	trial, _, problems = TrialFromEnv(cfg, nil)
	if ewma, ok := trial.Adjuster.(*EWMAAdjuster); !ok || ewma.Target != 0.2 || ewma.Days != 60 || len(problems) != 1 {
		t.Fatalf("book B's adjuster = %+v, %v", trial.Adjuster, problems)
	}

	if trial.Compound || trial.Round != 0 || !reflect.DeepEqual(trial.Caps, cfg.Caps) {
		t.Fatalf("book B by default compounds %v, round %d, caps %v", trial.Compound, trial.Round, trial.Caps)
	}
	t.Setenv("STOCKS_TRADING_B_EWMA_DAYS", "")
	t.Setenv("STOCKS_TRADING_B_REINVEST", "on")
	t.Setenv("STOCKS_TRADING_B_ROUND", "2")
	t.Setenv("STOCKS_TRADING_B_MAX_DRAWDOWN", "0.35")
	t.Setenv("STOCKS_TRADING_B_MAX_POSITION_WEIGHT", "0.9")
	t.Setenv("STOCKS_TRADING_B_MAX_DAILY_LOSS", "0.5") // not one of book B's own
	trial, _, problems = TrialFromEnv(cfg, nil)
	if want := map[string]float64{LimitDrawdown: 0.35, LimitPositionWeight: 0.9}; !trial.Compound || trial.Round != 2 ||
		!reflect.DeepEqual(trial.Caps, want) || len(problems) != 1 {
		t.Fatalf("book B's own limits: compounds %v, round %d, caps %v, %v", trial.Compound, trial.Round, trial.Caps, problems)
	}
	if again, _ := ConfigFromEnv(nil); len(cfg.Caps) != 0 || len(again.Caps) != 0 || again.Compound || again.Round != 0 {
		t.Fatalf("book A takes book B's: %+v, caps %v", again.Caps, cfg.Caps)
	}
	t.Setenv("STOCKS_TRADING_B_REINVEST", "yes")
	t.Setenv("STOCKS_TRADING_B_ROUND", "-1")
	t.Setenv("STOCKS_TRADING_B_MAX_DRAWDOWN", "35")
	t.Setenv("STOCKS_TRADING_B_MAX_DAILY_LOSS", "")
	trial, _, problems = TrialFromEnv(cfg, nil)
	if _, capped := trial.Caps[LimitDrawdown]; trial.Compound || trial.Round != 0 || capped || len(problems) != 3 {
		t.Fatalf("book B with values that do not read: %+v, %v", trial.Caps, problems)
	}

	if bar, problems := OwnerBarFromEnv(); bar != (OwnerBar{MinDays: 60, DrawdownRise: 0.05}) || problems != nil {
		t.Fatalf("bar = %+v, %v", bar, problems)
	}
	t.Setenv("STOCKS_TRADING_AB_MIN_DAYS", "126")
	t.Setenv("STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE", "3")
	if bar, problems := OwnerBarFromEnv(); bar.MinDays != 126 || math.Abs(bar.DrawdownRise-0.03) > 1e-12 || problems != nil {
		t.Fatalf("bar = %+v, %v", bar, problems)
	}
	t.Setenv("STOCKS_TRADING_AB_MIN_DAYS", "0")
	t.Setenv("STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE", "five")
	if bar, problems := OwnerBarFromEnv(); bar != DefaultOwnerBar || len(problems) != 2 {
		t.Fatalf("bar with values that do not read = %+v, %v", bar, problems)
	}
}

// The owner's bar seeks return: book B is adopted when its yearly return and its Sharpe ratio are both
// higher and its maximum drawdown is at most 5 points deeper, kept otherwise, and too early to tell
// before the minimum days whatever its figures.
func TestBarDecision(t *testing.T) {
	base := BarMetrics{CAGR: 0.10, Sharpe: 0.80, MaxDrawdown: 0.20}
	for _, c := range []struct {
		name     string
		trial    BarMetrics
		days     int
		pass     bool
		decision BookDecision
	}{
		{"more return, higher Sharpe", BarMetrics{CAGR: 0.12, Sharpe: 0.90, MaxDrawdown: 0.22}, 60, true, DecideAdopt},
		{"more return, lower Sharpe", BarMetrics{CAGR: 0.12, Sharpe: 0.70, MaxDrawdown: 0.18}, 60, false, DecideKeep},
		{"more return, drawdown 6 points deeper", BarMetrics{CAGR: 0.15, Sharpe: 0.95, MaxDrawdown: 0.26}, 60, false, DecideKeep},
		{"more return, drawdown exactly 5 points deeper", BarMetrics{CAGR: 0.15, Sharpe: 0.95, MaxDrawdown: 0.25}, 60, true, DecideAdopt},
		{"higher Sharpe, less return", BarMetrics{CAGR: 0.09, Sharpe: 1.10, MaxDrawdown: 0.10}, 60, false, DecideKeep},
		{"the same", base, 60, false, DecideKeep},
		{"passing, but too few days", BarMetrics{CAGR: 0.12, Sharpe: 0.90, MaxDrawdown: 0.20}, 59, true, DecideEarly},
		{"failing, and too few days", BarMetrics{CAGR: 0.08, Sharpe: 0.70, MaxDrawdown: 0.30}, 10, false, DecideEarly},
	} {
		v := DefaultOwnerBar.Judge(base, c.trial)
		if got := DefaultOwnerBar.Decide(c.days, v); v.Pass != c.pass || got != c.decision {
			t.Errorf("%s: %+v, decision %s; want pass %v, %s", c.name, v, got, c.pass, c.decision)
		}
	}
	// The limit is the bar's: at 10 points the 6 points deeper drawdown passes.
	wide := OwnerBar{MinDays: 60, DrawdownRise: 0.10}
	if v := wide.Judge(base, BarMetrics{CAGR: 0.15, Sharpe: 0.95, MaxDrawdown: 0.26}); !v.Pass || v.DrawdownLimit != 0.10 {
		t.Errorf("with a 10 point limit: %+v", v)
	}
}
