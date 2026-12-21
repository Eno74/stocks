package trading

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"stocks/internal/shared"
)

// decisionRig is a paper engine with the first mix's accumulation and cash sleeves on made-up symbols,
// their daily closes, and a quote book read before each order.
func decisionRig(t *testing.T) *rig {
	t.Helper()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, shared.Seoul)
	r := newRig(t,
		Sleeve{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: Accumulate{Symbol: "A000001", Day: 1, Months: 12, Start: start}},
		Sleeve{ID: "cash", Weight: 0.25, PositionWeight: 1, Sweep: true, Strategy: Park{Symbol: "A000002"}})
	r.cfg.Daily = func(_ context.Context, symbols []string, _ string) (map[string][]Close, error) {
		out := map[string][]Close{}
		for i, s := range symbols {
			out[s] = []Close{{Date: "2026-12-17", Close: 9_900 + float64(i)}, {Date: "2026-12-18", Close: 9_950 + float64(i)}}
		}
		return out, nil
	}
	r.cfg.Orderbook = func(context.Context, string) (Orderbook, error) {
		return Orderbook{At: r.clock, Bid: 9_995, Ask: 10_000, BidVolume: 5_000, AskVolume: 5_000}, nil
	}
	r.restart()
	return r
}

func (r *rig) decisions() []DecisionRecord {
	r.t.Helper()
	got, err := r.ledger.Decisions(context.Background(), time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), "")
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) replay(opt ReplayOptions) ReplayReport {
	r.t.Helper()
	report, err := r.ledger.Replay(context.Background(), ReplaySelect{From: "2026-12-01", To: "2027-01-31"}, opt)
	if err != nil {
		r.t.Fatal(err)
	}
	return report
}

// Each check with the order window open leaves one record per sleeve: what it read, what it decided
// and how each order was checked, all stored by the decision. The same code replays every record as
// recorded, and replaying writes nothing.
func TestDecisionRecordsReplayAsRecorded(t *testing.T) {
	r := decisionRig(t)
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.tick()
	r.resume()
	for _, step := range []struct {
		at    string
		price float64
	}{{"10:01:00", 10_000}, {"10:02:00", 9_990}, {"16:00:00", 9_990}} {
		r.at("2026-12-21 " + step.at)
		r.quote("A000001", step.price, time.Second)
		r.quote("A000002", step.price, time.Second)
		r.tick()
	}

	recs := r.decisions()
	if len(recs) != 4 {
		t.Fatalf("%d records; want the dca and cash sleeves of 10:01 and 10:02 (none while halted or after the window)", len(recs))
	}
	dca, cash := recs[0], recs[1]
	if dca.Sleeve != "dca" || cash.Sleeve != "cash" || dca.Strategy != "accumulate" || cash.Strategy != "park" ||
		dca.Config == "" || dca.Config != cash.Config || dca.Inputs == cash.Inputs {
		t.Fatalf("records = %+v / %+v", dca, cash)
	}
	// The accumulation's first installment (2,750,000 / 12) buys 22 shares; the rest is the cash
	// sleeve's, whose buy is cut to the order amount limit.
	want := TargetRecord{Symbol: "A000001", Want: 22, Shares: 22, Order: &Order{Symbol: "A000001", Market: "KR", Currency: "KRW",
		Side: SideBuy, OrderType: OrderLimit, Quantity: 22, LimitPrice: 10_000}}
	got := dca.Output.Targets[0]
	if got.Verdict == nil || got.Verdict.Outcome != RiskPass || got.Intent == 0 || got.Check == nil || !got.Check.Book ||
		got.Check.Orderbook == nil || !reflect.DeepEqual(targetView(got), targetView(withVerdict(want, got.Verdict))) {
		t.Fatalf("dca target = %+v", got)
	}
	leftover := 2_750_000.0/12 - 22*10_000
	if math.Abs(cash.Snapshot.Leftovers["dca"]-leftover) > 1e-6 || math.Abs(cash.Snapshot.Capital-1_250_000-leftover) > 1e-6 ||
		cash.Output.Targets[0].Order.Quantity != 50 || cash.Output.Targets[0].Want != 125 {
		t.Fatalf("cash = %+v %+v", cash.Snapshot, cash.Output.Targets[0])
	}
	if s := dca.Snapshot; len(s.Quotes) != 1 || s.Halt != HaltActive || s.QuotesAt.IsZero() || s.InputsAt.IsZero() ||
		dca.At.Before(s.Now) {
		t.Fatalf("dca snapshot = %+v", s)
	}
	// At 10:02 the buys filled: the accumulation has nothing to buy, the cash sleeve waits out the
	// cooldown (a wait no intent records).
	if got := recs[2]; len(got.Output.Targets) != 0 || got.Snapshot.Holdings["A000001"] != 22 || got.Output.Decision.Leftover == 0 {
		t.Fatalf("dca at 10:02 = %+v", got)
	}
	if got := recs[3].Output.Targets[0]; got.Verdict == nil || got.Verdict.Outcome != RiskWait || got.Intent != 0 ||
		recs[3].Snapshot.FillsAt.IsZero() {
		t.Fatalf("cash at 10:02 = %+v", got)
	}
	if n := r.count("trade_decision_inputs"); n != 2 {
		t.Fatalf("%d stored inputs; want one per sleeve, kept once", n)
	}

	counts := func() [4]int {
		return [4]int{r.count("trade_signals"), r.count("trade_intents"), r.count("trade_order_events"), r.count("trade_decisions")}
	}
	before := counts()
	for range 2 {
		report := r.replay(ReplayOptions{})
		if report.Checks != 2 || len(report.Results) != 4 || len(report.Configs) != 1 || report.Configs[0].Code != DecisionCode {
			t.Fatalf("report = %+v", report)
		}
		for _, res := range report.Results {
			if res.Error != "" || len(res.Differs) > 0 || len(res.Leaks) > 0 || len(res.Orders) > 0 {
				t.Errorf("record %d replays as %+v", res.ID, res)
			}
		}
	}
	if after := counts(); after != before {
		t.Fatalf("replaying wrote rows: %v → %v", before, after)
	}

	// A record whose output is not what its inputs give is caught.
	if _, err := r.db.Exec(`DROP TRIGGER trade_decisions_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE trade_decisions SET output = json_set(output, '$.targets[0].order.quantity', 30) WHERE id = ?`,
		dca.ID); err != nil {
		t.Fatal(err)
	}
	report, err := r.ledger.Replay(context.Background(), ReplaySelect{ID: dca.ID}, ReplayOptions{})
	if err != nil || len(report.Results) != 1 || !reflect.DeepEqual(report.Results[0].Differs, []string{"target A000001"}) ||
		len(report.Results[0].Orders) != 1 || report.Results[0].Orders[0].Recorded.Quantity != 30 ||
		report.Results[0].Orders[0].Replayed.Quantity != 22 {
		t.Fatalf("tampered record: %+v, %v", report, err)
	}
}

func withVerdict(t TargetRecord, v *RiskVerdict) TargetRecord {
	t.Verdict = v
	return t
}

// A what-if replay runs the recorded inputs through another configuration: the accumulation's six
// installments buy more and leave the cash sleeve another leftover; the recorded books check the new
// order.
func TestWhatIfReplay(t *testing.T) {
	r := decisionRig(t)
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.tick()

	same := r.cfg
	if report := r.replay(ReplayOptions{WhatIf: &same}); len(report.Results) != 2 || len(report.Results[0].Differs) > 0 ||
		len(report.Results[1].Differs) > 0 {
		t.Fatalf("what-if with the same configuration = %+v", report.Results)
	}
	other := r.cfg
	other.Sleeves = []Sleeve{
		{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: Accumulate{Symbol: "A000001", Day: 1, Months: 6,
			Start: time.Date(2026, 12, 1, 0, 0, 0, 0, shared.Seoul)}},
		r.cfg.Sleeves[1],
	}
	report := r.replay(ReplayOptions{WhatIf: &other})
	if report.WhatIf == nil || report.WhatIf.Hash == report.Configs[0].Hash {
		t.Fatalf("what-if configuration = %+v", report.WhatIf)
	}
	dca, cash := report.Results[0], report.Results[1]
	want := []ReplayOrder{{Symbol: "A000001", Recorded: OrderPlan{Side: SideBuy, Quantity: 22, Outcome: RiskPass},
		Replayed: OrderPlan{Side: SideBuy, Quantity: 45, Outcome: RiskPass}}}
	if !reflect.DeepEqual(dca.Orders, want) || !reflect.DeepEqual(dca.Differs, []string{"decision", "target A000001"}) {
		t.Fatalf("dca = %+v", dca)
	}
	// The cash sleeve's capital takes the what-if leftover: the same shares, checked against it.
	if !reflect.DeepEqual(cash.Differs, []string{"capital", "decision", "target A000002"}) || len(cash.Orders) != 0 {
		t.Fatalf("cash = %+v", cash)
	}
}

// moveAdjust is an adjuster whose answer the test sets.
type moveAdjust struct{ a Adjustment }

func (m *moveAdjust) Adjust(string, Snapshot) Adjustment { return m.a }

// The adjustment cuts only the shares a buy adds over the holding pinned for its key: fills and a
// restart do not creep back to the strategy's target, a new key pins anew, and an answer out of range
// falls back to the rule. The records keep the multiplier and its source, and replay as recorded.
func TestAdjustmentCutsNewBuys(t *testing.T) {
	adj := &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}}
	r := newRig(t, Sleeve{ID: "core", Weight: 0.04, PositionWeight: 1, Strategy: Park{Symbol: "A000001"}})
	r.cfg.Adjuster = adj
	r.restart()
	step := func(at string, price float64) {
		r.at("2026-12-21 " + at)
		r.quote("A000001", price, time.Second)
		r.tick()
	}
	step("10:00:00", 10_000)
	r.resume()
	step("10:01:00", 10_000) // the rule wants 20 (200,000 won): half of the 20 new shares
	step("10:02:00", 9_990)  // filled: 10 held, the target stays 10
	if got := r.intents(); len(got) != 1 || got[0].Quantity != 10 {
		t.Fatalf("intents = %+v", got)
	}
	recs := r.decisions()
	if got := recs[1].Output.Targets[0]; got.Want != 20 || got.Shares != 10 || got.Skip != skipAtTarget {
		t.Fatalf("after the fill = %+v", got)
	}
	if a := recs[0].Output.Adjust; a == nil || a.Multiplier != 0.5 || a.Source != "test-v1" || a.Key != "k1" ||
		!reflect.DeepEqual(a.Pins, map[string]float64{"A000001": 0}) {
		t.Fatalf("adjustment = %+v", a)
	}
	var multiplier float64
	var source string
	if err := r.db.QueryRow(`SELECT multiplier, adjust_source FROM trade_decisions WHERE id = ?`, recs[0].ID).
		Scan(&multiplier, &source); err != nil || multiplier != 0.5 || source != "test-v1" {
		t.Fatalf("columns = %v %q, %v", multiplier, source, err)
	}

	// A restart reads the pin back: the base stays 0, not the 10 held now.
	r.restart()
	step("10:41:00", 9_990)
	if got := r.intents(); len(got) != 1 {
		t.Fatalf("intents after the restart = %+v", got)
	}
	// A new key pins the holding then: half of the 10 shares the rule adds over it.
	adj.a.Key = "k2"
	step("10:42:00", 9_990)
	step("10:43:00", 9_980)
	if got := r.intents(); len(got) != 2 || got[1].Quantity != 5 || got[1].State != StateFilled {
		t.Fatalf("intents with a new key = %+v", got)
	}
	// Out of range: the rule's own target, recorded as a fallback.
	adj.a.Multiplier = 0.3
	step("11:20:00", 9_980)
	got := r.intents()
	if len(got) != 3 || got[2].Quantity != 5 {
		t.Fatalf("intents after the fallback = %+v", got)
	}
	recs = r.decisions()
	last := recs[len(recs)-1]
	if a := last.Output.Adjust; a == nil || a.Multiplier != 1 || a.Fallback != "out_of_range" || a.Asked != 0.3 || a.Pins != nil {
		t.Fatalf("fallback = %+v", a)
	}

	for _, res := range r.replay(ReplayOptions{}).Results {
		if res.Error != "" || len(res.Differs) > 0 || len(res.Leaks) > 0 {
			t.Errorf("record %d replays as %+v", res.ID, res)
		}
	}
	// Without the adjustment the first buy would have been the rule's 20 shares.
	raw := r.replay(ReplayOptions{Raw: true}).Results[0]
	if len(raw.Orders) != 1 || raw.Orders[0].Recorded.Quantity != 10 || raw.Orders[0].Replayed.Quantity != 20 ||
		raw.Orders[0].Replayed.Outcome != RiskPass {
		t.Fatalf("raw replay = %+v", raw)
	}
}

func TestAdjustShares(t *testing.T) {
	for _, tc := range []struct {
		want, held, m, base, out float64
	}{
		{20, 0, 0.5, 0, 10},
		{20, 10, 0.5, 0, 10},  // filled: no more
		{20, 12, 0.5, 0, 12},  // above the adjusted target: nothing is sold
		{0, 10, 0.5, 0, 0},    // a sale is the rule's
		{8, 10, 0.5, 0, 8},    // so is a trim
		{21, 10, 0.5, 10, 15}, // a new key's base
		{20, 0, 1, 0, 20},
		{3, 0, 0.5, 0, 1},
	} {
		if got := adjustShares(tc.want, tc.held, tc.m, tc.base); got != tc.out {
			t.Errorf("adjustShares(%v, %v, %v, %v) = %v, want %v", tc.want, tc.held, tc.m, tc.base, got, tc.out)
		}
	}
	for _, tc := range []struct {
		a        Adjustment
		applied  float64
		fallback string
	}{
		{Adjustment{0.5, "s", "k"}, 0.5, ""},
		{Adjustment{1, "s", "k"}, 1, ""},
		{Adjustment{0.49, "s", "k"}, 1, "out_of_range"},
		{Adjustment{1.2, "s", "k"}, 1, "out_of_range"},
		{Adjustment{math.NaN(), "s", "k"}, 1, "not_a_number"},
		{Adjustment{0.5, "", "k"}, 1, "no_source"},
		{Adjustment{0.5, "s", ""}, 1, "no_key"},
	} {
		if got := checkAdjustment(tc.a); got.Multiplier != tc.applied || got.Fallback != tc.fallback {
			t.Errorf("checkAdjustment(%+v) = %+v", tc.a, got)
		}
	}
}

// Leaks names every input stored after the decision; a record the engine writes has none (above).
func TestDecisionLeaks(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, shared.Seoul)
	later := at.Add(time.Minute)
	rec := DecisionRecord{At: at, Snapshot: DecisionSnapshot{Now: at, QuotesAt: at, InputsAt: at, FillsAt: at.Add(-time.Hour)}}
	in := DecisionInputs{
		Daily:     map[string][]Close{"A": {{Date: "2026-12-18"}, {Date: "2026-12-21"}}},
		Grades:    map[string][]Grade{"A": {{Date: "2026-12-18"}}},
		Notices:   []Notice{{Symbol: "A", Date: "2027-01-05", Kind: NoticeEarningsDue}},
		Filings:   map[string]FilingCover{"A": {ReadAt: at}},
		HighYield: []Observation{{Date: "2026-12-18"}},
		Earnings:  []Earnings{{Symbol: "C", Date: "2026-12-18", Estimate: 1, EstimateAt: at.Add(-72 * time.Hour), EPS: 1.1}},
	}
	if got := rec.Leaks(in); len(got) != 0 {
		t.Fatalf("leaks = %v", got)
	}
	rec.Snapshot.InputsAt, rec.Snapshot.FillsAt = later, later
	in.Daily["B"] = []Close{{Date: "2026-12-22"}}
	in.Grades["A"] = append(in.Grades["A"], Grade{Date: "2026-12-22"})
	// An estimate fetched after the decision is a leak even for a report out before it.
	in.Earnings = []Earnings{{Symbol: "A", Date: "2026-12-22"}, {Symbol: "C", Date: "2026-12-18", Estimate: 1, EstimateAt: later, EPS: 1.1}}
	in.Notices = append(in.Notices, Notice{Symbol: "A", Date: "2026-12-22", Kind: NoticeOffering})
	in.Filings["A"] = FilingCover{ReadAt: later}
	in.HighYield = append(in.HighYield, Observation{Date: "2026-12-22"})
	rec.Output.Targets = []TargetRecord{{Symbol: "A", Check: &CheckRecord{Sleeve: Book{Now: at}, Account: Book{Now: at}, BookAt: later}}}
	want := []string{"daily B", "earnings A", "earnings estimate C", "filings A", "fills", "grades A", "high-yield spread", "inputs",
		"notice A", "orderbook A"}
	if got := rec.Leaks(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("leaks = %v, want %v", got, want)
	}
}

// The retention prunes records by age and by size, the stored inputs no record names with them, and
// keeps nothing while the ledger is off.
func TestDecisionRetention(t *testing.T) {
	ctx := context.Background()
	r := decisionRig(t)
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.tick()
	r.resume()
	for i := range 5 {
		r.clock = at(t, shared.Seoul, "2026-12-21 10:01:00").Add(time.Duration(i) * time.Minute)
		r.quote("A000001", 10_000, time.Second)
		r.quote("A000002", 10_000, time.Second)
		r.tick()
	}
	if n := r.count("trade_decisions"); n != 10 {
		t.Fatalf("%d records", n)
	}
	var total int64
	if err := r.db.QueryRow(`SELECT (SELECT sum(bytes) FROM trade_decisions) + (SELECT sum(bytes) FROM trade_decision_inputs)`).
		Scan(&total); err != nil {
		t.Fatal(err)
	}
	newest := r.decisions()[9].ID

	// Over the size: the oldest go down to nine tenths of it.
	r.e.cfg.Decisions = DecisionRetention{MaxBytes: total - 1}
	r.e.prunedAt = time.Time{}
	r.e.prune(ctx, r.clock)
	var left int64
	if err := r.db.QueryRow(`SELECT coalesce(sum(bytes), 0) FROM trade_decisions`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	recs := r.decisions()
	if len(recs) == 0 || len(recs) >= 10 || recs[len(recs)-1].ID != newest || left > (total-1)/10*9 {
		t.Fatalf("%d records of %d bytes left of %d", len(recs), left, total)
	}
	// Within the hour nothing is pruned, even what the retention no longer keeps.
	r.e.cfg.Decisions = DecisionRetention{Off: true}
	r.e.prune(ctx, r.clock.Add(30*time.Minute))
	if n := r.count("trade_decisions"); n != len(recs) {
		t.Fatalf("pruned within pruneEvery: %d records", n)
	}
	// Older than the days kept: all go, with their stored inputs; the configuration stays.
	r.e.cfg.Decisions = DecisionRetention{Days: 1}
	r.e.prune(ctx, r.clock.Add(48*time.Hour))
	if r.count("trade_decisions") != 0 || r.count("trade_decision_inputs") != 0 || r.count("trade_decision_configs") != 1 {
		t.Fatalf("after the days kept: %d records, %d inputs, %d configurations", r.count("trade_decisions"),
			r.count("trade_decision_inputs"), r.count("trade_decision_configs"))
	}

	// Off: nothing is written.
	r.e.cfg.Decisions = DecisionRetention{Off: true}
	r.clock = at(t, shared.Seoul, "2026-12-21 11:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 10_000, time.Second)
	r.tick()
	if n := r.count("trade_decisions"); n != 0 {
		t.Fatalf("%d records while off", n)
	}
}

// Every strategy of the sleeve mix comes back from its recorded parameters as it was configured.
func TestStrategyFromRecord(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, shared.Seoul)
	cfg := Config{EnvHash: "e", Universe: map[string]bool{"B": true, "A": true, "C": false}, Sleeves: []Sleeve{
		{ID: "dca", Weight: 0.5, PositionWeight: 1, Strategy: Accumulate{Symbol: "A", Day: 31, Months: 12, Start: start}},
		{ID: "cash", Weight: 0.2, Sweep: true, Strategy: Park{Symbol: "B"}},
		{ID: "momentum", Weight: 0.1, Strategy: DualMomentum{Candidates: []string{"A", "C"}, Cash: "B", Months: 12, Top: 1,
			Credit: CreditRule{Cut: 0.5, Level: 5, Rise: 1}}},
		{ID: "drift", Weight: 0.1, PositionWeight: 0.2, Strategy: EarningsDrift{Candidates: []string{"Z"}, Hold: 20, Entry: 2}},
		{ID: "judgment", Weight: 0.1, Strategy: Judgment{Candidates: []string{"A"}, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}},
		{ID: "idle", Weight: 0},
	}}
	data, err := json.Marshal(DecisionConfigOf(cfg, PaperDefaults))
	if err != nil {
		t.Fatal(err)
	}
	var dc DecisionConfig
	if err := json.Unmarshal(data, &dc); err != nil {
		t.Fatal(err)
	}
	if dc.Code != DecisionCode || dc.EnvHash != "e" || !reflect.DeepEqual(dc.Universe, []string{"A", "B"}) || dc.SpreadBp == 0 {
		t.Fatalf("config = %+v", dc)
	}
	for i, s := range cfg.Sleeves[:5] {
		got, err := StrategyFrom(dc.Sleeves[i])
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := got.(Accumulate); ok && a.Start.Equal(start) {
			a.Start = start
			got = a
		}
		if !reflect.DeepEqual(got, s.Strategy) || dc.Sleeves[i].Version != s.Strategy.Version() {
			t.Errorf("%s: %#v, want %#v", s.ID, got, s.Strategy)
		}
	}
	if _, err := StrategyFrom(dc.Sleeves[5]); err == nil {
		t.Error("a sleeve without a strategy built one")
	}
}
