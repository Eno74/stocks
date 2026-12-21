package trading

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// distributions is a made-up store of distributions: what it answers and the reads it got.
type distributions struct {
	list  []Dividend
	reads int
}

func (d *distributions) read(_ context.Context, symbols []string, from string) ([]Dividend, error) {
	d.reads++
	var out []Dividend
	for _, x := range d.list {
		if x.Date >= from && slices.Contains(symbols, x.Symbol) {
			out = append(out, x)
		}
	}
	return out, nil
}

// A000001's distributions around the rig's buy of 20 shares on Monday 2026-12-21: one on the day of the
// buy (not held before it) and one the next day, paid on 2026-12-28 (Christmas closes KRX on the 25th).
// A000002 is never held.
func storeAroundTheBuy() *distributions {
	return &distributions{list: []Dividend{
		{Symbol: "A000001", Date: "2026-12-21", Amount: 50},
		{Symbol: "A000001", Date: "2026-12-22", Amount: 100},
		{Symbol: "A000002", Date: "2026-12-22", Amount: 70},
	}}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestPayDate(t *testing.T) {
	for _, c := range []struct{ market, ex, want string }{
		// The record date is the next trading day and the pay date two business days after it, as KRX
		// ETFs of 2026-07-31 paid on 2026-08-04.
		{"KR", "2026-07-30", "2026-08-04"},
		{"KR", "2026-12-22", "2026-12-28"},
		// The year-end closure and New Year's Day.
		{"KR", "2026-12-29", "2027-01-05"},
		// NYSE closes early on Christmas Eve (a trading day) and all day on Christmas.
		{"US", "2026-12-23", "2026-12-29"},
		// A year the tables do not list counts its weekdays.
		{"KR", "2031-03-14", "2031-03-19"},
		{"KR", "12/22", ""},
		{"JP", "2026-12-22", ""},
	} {
		if got := payDate(c.market, c.ex); got != c.want {
			t.Errorf("payDate(%s, %s) = %q, want %q", c.market, c.ex, got, c.want)
		}
	}
}

// A distribution is booked once, on the estimated pay date, to the sleeve on the shares it held before
// the ex-date, net of the 15.4% withheld: its realized profit, cash, day's profit row, equity curve and
// log show it. A later check and a restart book nothing more.
func TestLedgerBooksADistributionOnce(t *testing.T) {
	ctx := context.Background()
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}, Sleeve{ID: "cash", Weight: 0.25})
	store := storeAroundTheBuy()
	a.cfg.Dividends = store.read
	a.restart()
	a.api.engine = a.e
	a.startAndFill()
	check := func(s string) {
		t.Helper()
		a.at(s)
		a.quote("A000001", 10_100, time.Second)
		a.tick()
	}
	check("2026-12-24 10:00:00")
	if n := a.count(`trade_dividends`); n != 0 {
		t.Fatalf("%d distributions booked before the pay date", n)
	}

	check("2026-12-28 10:00:00")
	ds, err := a.ledger.dividends(ctx, BrokerPaper, "")
	if err != nil || len(ds) != 1 {
		t.Fatalf("distributions = %+v (%v)", ds, err)
	}
	d := ds[0]
	if d.Sleeve != "core" || d.Symbol != "A000001" || d.Market != "KR" || d.Currency != "KRW" || d.ExDate != "2026-12-22" ||
		d.PayDate != "2026-12-28" || d.Shares != 20 || d.Amount != 100 || d.Rate != DividendTaxKR || d.FX != 1 || !near(d.Net, 1_692) ||
		!d.At.Equal(a.clock) {
		t.Fatalf("distribution = %+v", d)
	}
	st := a.statusOf()
	core := st.Sleeves[0]
	if !near(core.Realized, 1_692) || !near(core.Dividends, 1_692) || !near(*core.Cash, 2_500_000-200_000+1_692) ||
		!near(st.Account.Dividends, 1_692) {
		t.Fatalf("core = %+v, account %+v", core.bookJSON, st.Account)
	}

	// Again later, and after a restart (whose reconciliation checks the paper broker's shares then).
	check("2026-12-28 10:20:00")
	a.restart()
	a.api.engine = a.e
	check("2026-12-28 10:21:00")
	if n := a.count(`trade_dividends`); n != 1 || !a.e.Reconciled() {
		t.Fatalf("%d distributions after a restart, reconciled %v", n, a.e.Reconciled())
	}
	if _, err := a.db.Exec(`UPDATE trade_dividends SET net = 1`); err == nil {
		t.Error("a booked distribution changed")
	}

	// The day's profit row counts it as realized; the curve's latest point holds it.
	check("2026-12-29 07:01:00")
	rows, err := a.ledger.PnL(ctx, BrokerPaper, "2026-12-28", "2026-12-28")
	if err != nil || len(rows) != 2 || rows[1].Sleeve != "core" || !near(rows[1].Realized, 1_692) || rows[1].Taxes != 0 {
		t.Fatalf("rows = %+v (%v)", rows, err)
	}
	var perf performanceJSON
	a.call("GET", "/api/trading/performance", "", http.StatusOK, &perf)
	last := perf.Account.Points[len(perf.Account.Points)-1]
	if want := 5_000_000 + 1_692 + 20*100.0; last.Kind != pointNow || !near(last.Equity, want) {
		t.Fatalf("latest point = %+v, want %v", last, want)
	}
	var got struct {
		Dividends []dividendJSON `json:"dividends"`
	}
	a.call("GET", "/api/trading/log?from=2026-12-28&to=2026-12-28", "", http.StatusOK, &got)
	if len(got.Dividends) != 1 || got.Dividends[0].ExDate != "2026-12-22" || got.Dividends[0].Gross != 2_000 ||
		!near(got.Dividends[0].Tax, 308) || !near(got.Dividends[0].Net, 1_692) {
		t.Fatalf("log = %+v", got.Dividends)
	}
}

// A dollar distribution is booked in won at the check's rate, net of the 15% the US withholds.
func TestLedgerBooksADollarDistributionInWon(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("ZZZZ", 3)})
	store := &distributions{list: []Dividend{{Symbol: "ZZZZ", Date: "2026-12-23", Amount: 0.5}}}
	r.cfg.Dividends = store.read
	r.restart()
	r.atNY("2026-12-21 10:00:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	r.resume()
	r.atNY("2026-12-21 10:01:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	r.atNY("2026-12-21 10:02:00")
	r.quote("ZZZZ", 99.5, time.Second)
	r.tick()

	r.board.usdkrw = 1_450
	r.atNY("2026-12-29 10:00:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	ds, err := r.ledger.dividends(context.Background(), BrokerPaper, "")
	if err != nil || len(ds) != 1 || ds[0].Market != "US" || ds[0].PayDate != "2026-12-29" || ds[0].Shares != 3 ||
		ds[0].Rate != DividendTaxUS || ds[0].FX != 1_450 || !near(ds[0].Net, 3*0.5*0.85*1_450) {
		t.Fatalf("distributions = %+v (%v)", ds, err)
	}
}

// The paper broker must have held the shares the ledger books a distribution on: when its record has
// the fill only after the ex-date began, nothing is booked and the engine halts on the mismatch, a
// restart's reconciliation too, until the record is put right.
func TestDistributionNeedsTheBrokersShares(t *testing.T) {
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	r.cfg.Dividends = storeAroundTheBuy().read
	r.restart()
	r.startAndFill()
	var filled int64
	if err := r.db.QueryRow(`SELECT filled_at FROM paper_orders`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	late := at(t, r.clock.Location(), "2026-12-22 09:30:00")
	if _, err := r.db.Exec(`UPDATE paper_orders SET filled_at = ?`, late.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	check := func(s string) {
		t.Helper()
		r.at(s)
		r.quote("A000001", 10_100, time.Second)
		r.tick()
	}
	check("2026-12-28 10:00:00")
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(TriggerMismatch) || r.count(`trade_dividends`) != 0 {
		t.Fatalf("state = %+v, %d distributions", st, r.count(`trade_dividends`))
	}
	r.restart()
	check("2026-12-28 10:01:00")
	if r.e.Reconciled() || r.count(`trade_dividends`) != 0 {
		t.Fatalf("reconciled %v, %d distributions", r.e.Reconciled(), r.count(`trade_dividends`))
	}

	if _, err := r.db.Exec(`UPDATE paper_orders SET filled_at = ?`, filled); err != nil {
		t.Fatal(err)
	}
	check("2026-12-28 10:02:00")
	if !r.e.Reconciled() || r.count(`trade_dividends`) != 1 || r.state().Halt != HaltHalted {
		t.Fatalf("reconciled %v, %d distributions, state %+v", r.e.Reconciled(), r.count(`trade_dividends`), r.state())
	}
}

// Each paper book books its own sleeves' shares from one read of the stored distributions a check.
func TestBooksBookTheirOwnDistributions(t *testing.T) {
	ctx := context.Background()
	core := []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: hold("A000001", 20)}}
	half := &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}}
	p := newBooksRig(t, core, core, half)
	store := storeAroundTheBuy()
	p.cfg.Dividends = store.read
	p.restartBooks(core, half)
	p.step("2026-12-21 10:00:00", 10_000)
	if _, changed, err := p.e.ApplyHalt(ctx, resume, p.clock); err != nil || !changed {
		t.Fatalf("resume: changed %v, err %v", changed, err)
	}
	p.step("2026-12-21 10:01:00", 10_000)
	p.step("2026-12-21 10:02:00", 9_990)
	before := store.reads
	p.step("2026-12-28 10:00:00", 10_100)
	if store.reads-before != 1 {
		t.Errorf("stored distributions read %d times in one check", store.reads-before)
	}
	var shares []string
	for _, l := range []*Ledger{p.ledger, p.lb} {
		ds, err := l.dividends(ctx, BrokerPaper, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			shares = append(shares, fmt.Sprintf("%s %s %s %g", l.Book(), d.Sleeve, d.ExDate, d.Shares))
		}
	}
	if got := strings.Join(shares, ", "); got != "A core 2026-12-22 20, B core 2026-12-22 10" {
		t.Fatalf("distributions = %s", got)
	}
}
