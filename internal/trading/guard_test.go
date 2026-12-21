package trading

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// Every symbol, index level and flag here is made up.

// references are made-up market references by market, and the error their read fails with.
type references struct {
	levels map[string][]IndexLevel
	err    error
}

func (f *references) read(_ context.Context, market string, _ time.Time) ([]IndexLevel, error) {
	return f.levels[market], f.err
}

// calm sets every reference of market to its previous close.
func (f *references) calm() {
	f.levels = map[string][]IndexLevel{
		"KR": {{Name: "KOSPI", Last: 100, PrevClose: 100}, {Name: "KOSDAQ", Last: 100, PrevClose: 100}},
		"US": {{Name: "SPY", Last: 100, PrevClose: 100}},
	}
}

// flagSource is a made-up FlagFunc: its flags by symbol, the error it fails with, and its calls.
type flagSource struct {
	flags map[string][]string
	err   error
	calls int
}

func (f *flagSource) read(_ context.Context, symbols []string) (map[string][]string, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := map[string][]string{}
	for _, s := range symbols {
		if v, ok := f.flags[s]; ok {
			out[s] = v
		}
	}
	return out, nil
}

// guardRig is a rig whose market checks read made-up references and KRX warnings, with its alerts kept.
func guardRig(t *testing.T, sleeves ...Sleeve) (*rig, *references, *flagSource, *Alerts) {
	t.Helper()
	r := newRig(t, sleeves...)
	refs, warnings := &references{}, &flagSource{}
	refs.calm()
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	r.cfg.Indices, r.cfg.Warnings, r.cfg.Alerts = refs.read, warnings.read, alerts
	r.restart()
	return r, refs, warnings, alerts
}

// begin starts the engine at 10:00 Seoul on Monday 2026-12-21 with A000001 just traded, and resumes it.
func (r *rig) begin() {
	r.t.Helper()
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.tick()
	r.resume()
}

func (r *rig) wantHalt(trigger HaltTrigger) {
	r.t.Helper()
	if st := r.state(); st.Halt != HaltHalted || st.Reason != string(trigger) || st.ChangedBy != ActorAuto {
		r.t.Fatalf("state = %+v, want halted by %s", st, trigger)
	}
}

func (r *rig) wantActive() {
	r.t.Helper()
	if st := r.state(); st.Halt != HaltActive {
		r.t.Fatalf("state = %+v, want active", st)
	}
}

func TestGuardFromEnv(t *testing.T) {
	for _, k := range guardKeys {
		t.Setenv(guardEnv(k.key), "")
	}
	t.Setenv("STOCKS_TRADING_GUARD_PRICE_JUMP", " 0.2 ")
	t.Setenv("STOCKS_TRADING_GUARD_QUOTE_STALL_MIN", "10")
	t.Setenv("STOCKS_TRADING_GUARD_KR_SIDECAR", "2")
	t.Setenv("STOCKS_TRADING_GUARD_FEED_DOWN_MIN", "-1")
	t.Setenv("STOCKS_TRADING_GUARD_FX_MISSING_MIN", "five")
	t.Setenv("STOCKS_TRADING_GUARD_DEPTH_RATIO", "1.5")
	g, problems := GuardFromEnv()
	want := Guard{FeedDownMin: 5, QuoteStallMin: 10, SymbolStallMin: 3, PriceJump: 0.2, FXMissingMin: 5, DailyLagSessions: 2,
		KRBreaker: 0.08, KRSidecar: 0.04, USBreaker: 0.07, SpreadBp: 20, DepthRatio: 1.5}
	if g != want {
		t.Fatalf("guard = %+v", g)
	}
	wantProblems := []string{
		"STOCKS_TRADING_GUARD_FEED_DOWN_MIN is not a number above 0 (at most 1 for a fraction): the default is kept",
		"STOCKS_TRADING_GUARD_FX_MISSING_MIN is not a number above 0 (at most 1 for a fraction): the default is kept",
		"STOCKS_TRADING_GUARD_KR_SIDECAR is not a number above 0 (at most 1 for a fraction): the default is kept",
	}
	if !slices.Equal(problems, wantProblems) {
		t.Fatalf("problems = %q", problems)
	}
	if (Guard{}).withDefaults() != (Guard{FeedDownMin: 5, QuoteStallMin: 5, SymbolStallMin: 3, PriceJump: 0.1, FXMissingMin: 5,
		DailyLagSessions: 2, KRBreaker: 0.08, KRSidecar: 0.04, USBreaker: 0.07, SpreadBp: 20, DepthRatio: 0.5}) {
		t.Fatalf("defaults = %+v", (Guard{}).withDefaults())
	}
}

func TestCheckQuotes(t *testing.T) {
	g := Guard{}.withDefaults()
	seoul := func(s string) time.Time { return at(t, shared.Seoul, s) }
	kr := func(price float64, at string) Quote {
		return Quote{Market: "KR", Currency: "KRW", Price: price, At: seoul(at)}
	}
	for _, tc := range []struct {
		name      string
		now       string
		prev, cur map[string]Quote
		trigger   HaltTrigger
		stalled   []string
	}{
		{name: "fresh", now: "2026-12-21 10:10:00",
			prev: map[string]Quote{"A": kr(10_000, "2026-12-21 10:09:00")}, cur: map[string]Quote{"A": kr(10_050, "2026-12-21 10:09:59")}},
		{name: "a jump within the session", now: "2026-12-21 10:10:00", trigger: TriggerPriceJump,
			prev: map[string]Quote{"A": kr(10_000, "2026-12-21 10:09:00")}, cur: map[string]Quote{"A": kr(11_100, "2026-12-21 10:09:59")}},
		{name: "a fall within the session", now: "2026-12-21 10:10:00", trigger: TriggerPriceJump,
			prev: map[string]Quote{"A": kr(10_000, "2026-12-21 10:09:00")}, cur: map[string]Quote{"A": kr(8_900, "2026-12-21 10:09:59")}},
		{name: "a move under the threshold", now: "2026-12-21 10:10:00",
			prev: map[string]Quote{"A": kr(10_000, "2026-12-21 10:09:00")}, cur: map[string]Quote{"A": kr(10_900, "2026-12-21 10:09:59")}},
		{name: "the opening gap", now: "2026-12-21 09:01:00",
			prev: map[string]Quote{"A": kr(10_000, "2026-12-18 15:19:00")}, cur: map[string]Quote{"A": kr(12_000, "2026-12-21 09:00:30")}},
		{name: "a zero price", now: "2026-12-21 10:10:00", trigger: TriggerBadPrice,
			cur: map[string]Quote{"A": kr(0, "2026-12-21 10:09:59"), "B": kr(100, "2026-12-21 10:09:59")}},
		{name: "a negative price out of session", now: "2026-12-21 18:00:00", trigger: TriggerBadPrice,
			cur: map[string]Quote{"A": kr(-5, "2026-12-21 15:19:00")}},
		{name: "every symbol stalled", now: "2026-12-21 10:10:00", trigger: TriggerQuoteStall, stalled: []string{"A", "B"},
			cur: map[string]Quote{"A": kr(100, "2026-12-21 10:04:59"), "B": kr(100, "2026-12-21 10:01:00")}},
		{name: "one symbol stalled", now: "2026-12-21 10:10:00", stalled: []string{"B"},
			cur: map[string]Quote{"A": kr(100, "2026-12-21 10:09:59"), "B": kr(100, "2026-12-21 10:01:00")}},
		{name: "one stalled, the other short of the market stall", now: "2026-12-21 10:10:00", stalled: []string{"A", "B"},
			cur: map[string]Quote{"A": kr(100, "2026-12-21 10:06:00"), "B": kr(100, "2026-12-21 10:01:00")}},
		{name: "a trade before the open counts from the open", now: "2026-12-21 09:04:00", stalled: []string{"A"},
			cur: map[string]Quote{"A": kr(100, "2026-12-18 15:19:00")}},
		{name: "no trade yet at the open", now: "2026-12-21 09:02:00",
			cur: map[string]Quote{"A": {Market: "KR", Currency: "KRW", Price: 100}}},
		{name: "a suspended symbol does not count", now: "2026-12-21 10:10:00",
			cur: map[string]Quote{"A": {Market: "KR", Currency: "KRW", Price: 100, At: seoul("2026-12-18 15:00:00"), Suspended: true}}},
		{name: "out of session", now: "2026-12-21 16:00:00",
			prev: map[string]Quote{"A": kr(10_000, "2026-12-21 15:10:00")}, cur: map[string]Quote{"A": kr(20_000, "2026-12-21 15:19:00")}},
		{name: "the other market's session", now: "2026-12-22 01:00:00", trigger: TriggerQuoteStall, stalled: []string{"Z"},
			cur: map[string]Quote{"A": kr(100, "2026-12-21 15:19:00"),
				"Z": {Market: "US", Currency: "USD", Price: 10, At: seoul("2026-12-22 00:50:00")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := g.checkQuotes(seoul(tc.now), tc.prev, tc.cur)
			if f.trigger != tc.trigger || !slices.Equal(f.stalled, tc.stalled) {
				t.Fatalf("trigger %q stalled %v, want %q %v", f.trigger, f.stalled, tc.trigger, tc.stalled)
			}
		})
	}
}

func TestAssessMarket(t *testing.T) {
	g := Guard{}.withDefaults()
	kr := func(kospi, kosdaq float64) []IndexLevel {
		return []IndexLevel{{Name: "KOSPI", Last: kospi, PrevClose: 100}, {Name: "KOSDAQ", Last: kosdaq, PrevClose: 100}}
	}
	spy := func(last float64) []IndexLevel { return []IndexLevel{{Name: "SPY", Last: last, PrevClose: 100}} }
	for _, tc := range []struct {
		name    string
		market  string
		levels  []IndexLevel
		breaker int
		sidecar bool
		ok      bool
		ref     string
	}{
		{"calm", "KR", kr(100.5, 99), 0, false, true, "KOSDAQ"},
		{"KOSDAQ level 1", "KR", kr(99, 91.9), 1, true, true, "KOSDAQ"},
		{"KOSPI level 2", "KR", kr(84.9, 95), 2, true, true, "KOSPI"},
		{"KOSPI level 3", "KR", kr(79.9, 95), 3, true, true, "KOSPI"},
		{"a sidecar down", "KR", kr(95.9, 99), 0, true, true, "KOSPI"},
		{"a sidecar up", "KR", kr(100, 104.1), 0, true, true, "KOSDAQ"},
		{"short of a sidecar", "KR", kr(96.1, 103), 0, false, true, "KOSPI"},
		{"US level 1", "US", spy(92.9), 1, false, true, "SPY"},
		{"US level 2", "US", spy(86.9), 2, false, true, "SPY"},
		{"US level 3", "US", spy(79.9), 3, false, true, "SPY"},
		{"no US sidecar", "US", spy(95), 0, false, true, "SPY"},
		{"no reference", "KR", nil, 0, false, false, ""},
		{"no previous close", "KR", []IndexLevel{{Name: "KOSPI", Last: 100}}, 0, false, false, ""},
		{"no level", "US", []IndexLevel{{Name: "SPY", PrevClose: 100}}, 0, false, false, ""},
	} {
		c, ok := g.assessMarket(tc.market, tc.levels)
		if ok != tc.ok || c.breaker != tc.breaker || c.sidecar != tc.sidecar || c.name != tc.ref {
			t.Errorf("%s: %+v %v", tc.name, c, ok)
		}
	}
}

func TestSessionsBehind(t *testing.T) {
	seoul := func(s string) time.Time { return at(t, shared.Seoul, s) }
	for _, tc := range []struct {
		market, last, now string
		want              int
	}{
		{"KR", "2026-12-18", "2026-12-21 10:00:00", 0},
		{"KR", "2026-12-18", "2026-12-21 16:00:00", 1},
		{"KR", "2026-12-17", "2026-12-21 16:00:00", 2},
		{"KR", "2026-12-21", "2026-12-21 16:00:00", 0},
		{"KR", "2026-11-02", "2026-12-21 16:00:00", 3},
		{"KR", "", "2026-12-21 16:00:00", 3},
		{"KR", "2026-12-24", "2026-12-28 16:00:00", 1}, // Christmas is no session
		{"US", "2026-12-18", "2026-12-22 05:00:00", 0}, // New York's Monday session is still on
		{"US", "2026-12-18", "2026-12-22 07:00:00", 1},
	} {
		if got := sessionsBehind(tc.market, tc.last, seoul(tc.now), 2); got != tc.want {
			t.Errorf("%s %q at %s: %d behind, want %d", tc.market, tc.last, tc.now, got, tc.want)
		}
	}
}

func TestKRXStatusFlags(t *testing.T) {
	for _, tc := range []struct {
		s    KRXStatus
		want []string
	}{
		{KRXStatus{Warning: "00"}, nil},
		{KRXStatus{Warning: "01"}, nil},
		{KRXStatus{Managed: true, Warning: "02"}, []string{FlagManaged, FlagInvestmentWarning}},
		{KRXStatus{Halted: true, Liquidation: true, Overheated: true, Warning: "03"},
			[]string{FlagTradingHalt, FlagLiquidation, FlagOverheated, FlagInvestmentRisk}},
		{KRXStatus{Warning: "09"}, []string{FlagUnknown}},
	} {
		if got := tc.s.Flags(); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: flags %v, want %v", tc.s, got, tc.want)
		}
	}
}

// Data the engine cannot trust halts it, and only the owner resumes it (but for stored daily bars that
// fell behind: TestDailyStaleHaltLiftsItself).
func TestDataAnomaliesHalt(t *testing.T) {
	core := Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}
	t.Run("a price jump", func(t *testing.T) {
		r, _, _, alerts := guardRig(t, core)
		r.begin()
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 11_500, time.Second)
		r.tick()
		r.wantHalt(TriggerPriceJump)
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents on a jump = %+v", got)
		}
		if got := drain(alerts); !slices.Contains(got, "정지 상태: 정지(HALTED): 주체: 자동 · 이유: 가격 급변") {
			t.Fatalf("alerts = %q", got)
		}
		// The price holds: the engine stays halted until the owner resumes it.
		r.at("2026-12-21 10:02:00")
		r.quote("A000001", 11_500, time.Second)
		r.tick()
		r.wantHalt(TriggerPriceJump)
		r.resume()
		r.at("2026-12-21 10:03:00")
		r.quote("A000001", 11_500, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 1 || got[0].LimitPrice != 11_500 {
			t.Fatalf("intents after the resume = %+v", got)
		}
	})
	t.Run("a price at zero", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		r.begin()
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 0, time.Second)
		r.tick()
		r.wantHalt(TriggerBadPrice)
	})
	t.Run("stalled quotes", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		r.begin()
		r.at("2026-12-21 10:05:00")
		r.quote("A000001", 10_000, 4*time.Minute)
		r.tick()
		r.wantActive()
		r.at("2026-12-21 10:10:00")
		r.quote("A000001", 10_000, 6*time.Minute)
		r.tick()
		r.wantHalt(TriggerQuoteStall)
	})
	t.Run("the feed down", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		r.begin()
		r.board.fail = errors.New("made-up outage")
		for _, at := range []string{"2026-12-21 10:01:00", "2026-12-21 10:05:00"} {
			r.at(at)
			r.tick()
		}
		r.wantActive()
		r.at("2026-12-21 10:06:00")
		r.tick()
		r.wantHalt(TriggerFeedDown)
	})
	t.Run("the feed down out of session", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		r.begin()
		r.board.fail = errors.New("made-up outage")
		for _, at := range []string{"2026-12-21 16:00:00", "2026-12-21 18:00:00", "2026-12-21 20:00:00"} {
			r.at(at)
			r.tick()
		}
		r.wantActive()
	})
	t.Run("the USD/KRW rate missing", func(t *testing.T) {
		r, _, _, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("ZZZZ", 3)})
		r.atNY("2026-12-21 10:00:00")
		r.quote("ZZZZ", 100, time.Second)
		r.tick()
		r.resume()
		r.board.rateErr = errors.New("made-up outage")
		for _, at := range []string{"2026-12-21 10:01:00", "2026-12-21 10:05:00"} {
			r.atNY(at)
			r.quote("ZZZZ", 100, time.Second)
			r.tick()
		}
		r.wantActive()
		r.atNY("2026-12-21 10:06:00")
		r.quote("ZZZZ", 100, time.Second)
		r.tick()
		r.wantHalt(TriggerNoFX)
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents without a rate = %+v", got)
		}
	})
	t.Run("stored daily bars behind", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		collected := map[string]Collected{"A000001": {Toss: "2026-12-16", Yahoo: "2026-12-18"}}
		r.cfg.Collected = func(context.Context, []string) (map[string]Collected, error) { return collected, nil }
		r.restart()
		r.begin()
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		r.wantActive()
		// Monday's session ends, and Toss is three sessions behind.
		r.at("2026-12-21 15:25:00")
		r.quote("A000001", 10_000, 6*time.Minute)
		r.tick()
		r.wantHalt(TriggerDailyStale)
	})
	t.Run("a suspended symbol has no bars to collect", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		collected := map[string]Collected{"A000001": {Toss: "2026-12-16", Yahoo: "2026-12-16"}}
		r.cfg.Collected = func(context.Context, []string) (map[string]Collected, error) { return collected, nil }
		r.restart()
		r.begin()
		r.at("2026-12-21 15:25:00")
		r.board.quotes["A000001"] = Quote{Market: "KR", Currency: "KRW", Price: 10_000, At: r.clock.Add(-96 * time.Hour), Suspended: true}
		r.tick()
		r.wantActive()
	})
}

// A sleeve symbol with no stored daily bar at Toss or Yahoo that no sleeve holds is new to the sleeves,
// not left behind by the collections: the account trades on, the symbol's buys wait for its bars while
// the collections are asked to fetch them, and go once a check finds them. One a sleeve holds halts.
func TestNewSleeveSymbolWaitsForItsBars(t *testing.T) {
	two := Sleeve{ID: "core", Weight: 0.5, Strategy: &fixedTargets{targets: []Target{
		{Symbol: "A000001", Kind: TargetQuantity, Value: 20}, {Symbol: "A000002", Kind: TargetQuantity, Value: 20}}}}
	setup := func(t *testing.T, newBars Collected) (*rig, *storedBars, *[][]string) {
		t.Helper()
		r, _, _, _ := guardRig(t, two)
		bars := &storedBars{bars: map[string]Collected{"A000001": barsBack, "A000002": newBars}}
		asked := &[][]string{}
		r.cfg.Collected, r.cfg.Backfill = bars.read, func(s []string) { *asked = append(*asked, s) }
		r.restart()
		r.quote("A000002", 5_000, time.Second)
		r.begin()
		return r, bars, asked
	}
	bought := func(r *rig) []string {
		var out []string
		for _, in := range r.intents() {
			if in.Side == SideBuy {
				out = append(out, in.Symbol)
			}
		}
		return out
	}
	for name, newBars := range map[string]Collected{"none at all": {}, "none at Yahoo": {Toss: "2026-12-18"},
		"none at Toss": {Yahoo: "2026-12-18"}} {
		t.Run(name, func(t *testing.T) {
			r, bars, asked := setup(t, newBars)
			r.check("10:01")
			r.wantActive()
			if got := bought(r); !slices.Equal(got, []string{"A000001"}) {
				t.Fatalf("bought %v, want A000001 alone", got)
			}
			if !reflect.DeepEqual(*asked, [][]string{{"A000002"}}) {
				t.Fatalf("backfills asked = %v", *asked)
			}
			r.e.publishWatch()
			if w := r.e.watched(); !slices.Equal(w.flagged["A000002"], []string{FlagNoDaily}) {
				t.Fatalf("watch = %+v", w)
			}
			// Before the next check of the bars, nothing changes; at it, the bars are there.
			bars.bars["A000002"] = barsBack
			r.check("10:05")
			if got := bought(r); !slices.Equal(got, []string{"A000001"}) {
				t.Fatalf("bought %v before the next check", got)
			}
			r.check("10:11")
			r.wantActive()
			if got := bought(r); !slices.Equal(got, []string{"A000001", "A000002"}) {
				t.Fatalf("bought %v after the bars came", got)
			}
			r.e.publishWatch()
			if len(*asked) != 1 || len(r.e.watched().flagged) != 0 {
				t.Fatalf("backfills asked = %v, watch = %+v", *asked, r.e.watched())
			}
		})
	}
	t.Run("one a sleeve holds", func(t *testing.T) {
		r, bars, _ := setup(t, barsBack)
		r.check("10:01")
		// Both fill below their limits.
		r.quote("A000001", 9_990, time.Second)
		r.quote("A000002", 4_990, time.Second)
		r.check("10:02")
		if got := r.intents(); len(got) != 2 || got[0].State != StateFilled || got[1].State != StateFilled {
			t.Fatalf("intents = %+v", got)
		}
		bars.bars["A000002"] = Collected{Yahoo: "2026-12-18"}
		r.check("10:11")
		r.wantHalt(TriggerDailyStale)
	})
	// The halt of 2026-12-21: a stale symbol halted the account; once it is back, a new one without bars
	// keeps the halt no longer.
	t.Run("the halt lifts with a new symbol waiting", func(t *testing.T) {
		r, bars, _ := staleRig(t, func(r *rig) { r.quote("A000002", 5_000, time.Second) }, two)
		bars.bars["A000001"], bars.bars["A000002"] = barsBack, Collected{Toss: "2026-12-18"}
		r.check("10:11")
		r.check("10:21")
		r.wantActive()
		r.check("10:22")
		if got := bought(r); !slices.Equal(got, []string{"A000001"}) {
			t.Fatalf("bought %v after the lift", got)
		}
	})
	t.Run("a new pick waits for the next check", func(t *testing.T) {
		j := Judgment{Max: 5, MinGrade: 1, VetoDays: 30, Pool: &UniverseRule{Size: 2}}
		r := newRig(t, Sleeve{ID: "judgment", Weight: 0.1, PositionWeight: 0.25, Strategy: j})
		r.cfg.Pool = func(context.Context) (UniverseView, error) {
			return UniverseView{Week: "2026-12-21", Picks: []string{"H000001", "P000001"}}, nil
		}
		r.cfg.Collected = (&storedBars{}).read
		r.restart()
		books := map[string]*positions{"judgment": newPositions()}
		books["judgment"].lots["H000001"] = &lot{currency: "KRW", qty: 3, cost: 30_000, local: 30_000}
		r.e.compose(context.Background(), at(t, shared.Seoul, "2026-12-21 10:00:00"), books)
		if !r.e.stops("P000001", "KR", SideBuy) || r.e.stops("P000001", "KR", SideSell) || r.e.stops("H000001", "KR", SideBuy) {
			t.Fatalf("awaiting = %v", r.e.awaiting)
		}
	})
}

// storedBars are the made-up newest stored daily bars by symbol, and the error their read fails with.
type storedBars struct {
	bars map[string]Collected
	err  error
}

func (s *storedBars) read(context.Context, []string) (map[string]Collected, error) {
	return s.bars, s.err
}

// On Monday 2026-12-21 a newest bar of Tuesday the 15th is three finished sessions behind, one of
// Friday the 18th none.
var (
	barsBehind = Collected{Toss: "2026-12-15", Yahoo: "2026-12-18"}
	barsBack   = Collected{Toss: "2026-12-18", Yahoo: "2026-12-18"}
)

// staleRig is a guard rig resumed at 10:00 whose check at 10:01 halts it for A000001's stored daily
// bars: they are behind until the test brings them back.
func staleRig(t *testing.T, before func(*rig), sleeves ...Sleeve) (*rig, *storedBars, *Alerts) {
	t.Helper()
	r, _, _, alerts := guardRig(t, sleeves...)
	bars := &storedBars{bars: map[string]Collected{"A000001": barsBehind, "A000002": barsBack}}
	r.cfg.Collected = bars.read
	r.restart()
	r.begin()
	if before != nil {
		before(r)
	}
	r.check("10:01")
	r.wantHalt(TriggerDailyStale)
	return r, bars, alerts
}

// check ticks the engine at clock on Monday 2026-12-21 with each quoted symbol just traded.
func (r *rig) check(clock string) {
	r.t.Helper()
	r.at("2026-12-21 " + clock + ":00")
	for s, q := range r.board.quotes {
		if q.Price > 0 {
			r.quote(s, q.Price, time.Second)
		}
	}
	r.tick()
}

// The engine lifts its own daily_stale halt once two checks ten minutes apart find the stored daily
// bars back, and returns to the state before the halt. Anything else on the halt keeps it for the owner.
func TestDailyStaleHaltLiftsItself(t *testing.T) {
	ctx := context.Background()
	core := Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}
	newest := func(r *rig) AuditEntry {
		t.Helper()
		audit, err := r.ledger.Audit(ctx, 1)
		if err != nil || len(audit) != 1 {
			t.Fatalf("audit = %+v, %v", audit, err)
		}
		return audit[0]
	}
	t.Run("the bars come back", func(t *testing.T) {
		r, bars, alerts := staleRig(t, nil, core)
		if got := drain(alerts); !slices.Contains(got, "정지 상태: 정지(HALTED): 주체: 자동 · 이유: 일봉 수집 밀림\n수집이 돌아와 확인을 연속으로 통과하면 저절로 풀립니다.") {
			t.Fatalf("alerts of the halt = %q", got)
		}
		// Still behind: the halt stays however many checks pass.
		for _, clock := range []string{"10:11", "10:21", "10:31"} {
			r.check(clock)
		}
		r.wantHalt(TriggerDailyStale)
		// Back: the first check in ten minutes counts one, the next one ten minutes on lifts.
		bars.bars["A000001"] = barsBack
		for _, clock := range []string{"10:32", "10:40", "10:41", "10:42", "10:50"} {
			r.check(clock)
			r.wantHalt(TriggerDailyStale)
		}
		r.check("10:51")
		if st := r.state(); st.Mode != ModePaper || st.Halt != HaltActive || st.Reason != "daily_stale_cleared" ||
			st.ChangedBy != ActorAuto || !st.ChangedAt.Equal(r.clock) {
			t.Fatalf("state after the lift = %+v", st)
		}
		if e := newest(r); e.Actor.Kind != ActorAuto || e.Action != AuditResume || string(e.Detail) !=
			`{"from":{"mode":"paper","halt":"halted","reason":"daily_stale"},"to":{"mode":"paper","halt":"active","reason":"daily_stale_cleared"}}` {
			t.Fatalf("audit of the lift = %+v %s", e, e.Detail)
		}
		if got := drain(alerts); len(got) != 1 || got[0] != "자동 해제: 정상(ACTIVE): 주체: 자동 · 이유: 일봉 수집 밀림이 풀려 정지 전 상태로 돌아갑니다." {
			t.Fatalf("alerts of the lift = %q", got)
		}
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents before the first check after the lift = %+v", got)
		}
		// The next check trades again, and a later check of the bars keeps it active.
		r.check("10:52")
		if got := r.intents(); len(got) != 1 || got[0].State != StateAccepted {
			t.Fatalf("intents after the lift = %+v", got)
		}
		r.check("11:02")
		r.wantActive()
	})
	t.Run("behind again or unread while they come back", func(t *testing.T) {
		r, bars, _ := staleRig(t, nil, core)
		for _, step := range []struct {
			clock string
			bars  Collected
			err   error
		}{
			{"10:11", barsBack, nil},
			{"10:21", barsBehind, nil}, // behind again: the count starts anew
			{"10:31", barsBack, nil},
			{"10:41", barsBack, errors.New("made-up outage")}, // unread: anew again
			{"10:51", barsBack, nil},
		} {
			bars.bars["A000001"], bars.err = step.bars, step.err
			r.check(step.clock)
			r.wantHalt(TriggerDailyStale)
		}
		r.check("11:01")
		r.wantActive()
	})
	t.Run("a symbol without a quote is not told", func(t *testing.T) {
		two := Sleeve{ID: "core", Weight: 0.5, Strategy: &fixedTargets{targets: []Target{
			{Symbol: "A000001", Kind: TargetQuantity, Value: 20}, {Symbol: "A000002", Kind: TargetQuantity, Value: 20}}}}
		r, bars, _ := staleRig(t, func(r *rig) { r.quote("A000002", 5_000, time.Second) }, two)
		// The symbol behind loses its quote: the check that halted would pass it over, this one does not.
		quote := r.board.quotes["A000001"]
		delete(r.board.quotes, "A000001")
		for _, clock := range []string{"10:11", "10:21"} {
			r.check(clock)
		}
		r.wantHalt(TriggerDailyStale)
		bars.bars["A000001"] = barsBack
		for _, clock := range []string{"10:31", "10:41"} {
			r.check(clock)
		}
		r.wantHalt(TriggerDailyStale)
		r.board.quotes["A000001"] = quote
		r.check("10:51")
		r.wantHalt(TriggerDailyStale)
		r.check("11:01")
		r.wantActive()
	})
	t.Run("back to reducing", func(t *testing.T) {
		reduce := func(r *rig) {
			if _, changed, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltReducing, Reason: "made-up reason"}, r.clock); err != nil || !changed {
				t.Fatalf("reduce: %v, %v", changed, err)
			}
		}
		r, bars, alerts := staleRig(t, reduce, core)
		drain(alerts)
		bars.bars["A000001"] = barsBack
		r.check("10:11")
		r.check("10:21")
		if st := r.state(); st.Halt != HaltReducing || st.Reason != "made-up reason" || st.ChangedBy != ActorAuto {
			t.Fatalf("state after the lift = %+v", st)
		}
		if e := newest(r); e.Actor.Kind != ActorAuto || e.Action != AuditResume {
			t.Fatalf("audit of the lift = %+v", e)
		}
		if got := drain(alerts); len(got) != 1 ||
			got[0] != "자동 해제: 신규 매수 정지(REDUCING): 주체: 자동 · 이유: 일봉 수집 밀림이 풀려 정지 전 상태로 돌아갑니다.\n정지 전 이유: made-up reason" {
			t.Fatalf("alerts of the lift = %q", got)
		}
		// Reducing buys nothing.
		r.check("10:22")
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents under reducing = %+v", got)
		}
	})
	t.Run("a restart counts anew", func(t *testing.T) {
		r, bars, _ := staleRig(t, nil, core)
		bars.bars["A000001"] = barsBack
		r.check("10:11")
		r.restart()
		// The first check after the start reconciles and counts one, whenever the last one was.
		r.check("10:12")
		if !r.e.Reconciled() {
			t.Fatal("not reconciled after the restart")
		}
		r.check("10:21")
		r.wantHalt(TriggerDailyStale)
		r.check("10:22")
		r.wantActive()
	})
	// Another cause or the owner's own halt on the halt takes its place: only the owner resumes it.
	for _, tc := range []struct {
		name   string
		on     func(r *rig)
		reason string
		by     ActorKind
	}{
		{"another cause on it", func(r *rig) {
			r.board.quotes["A000001"] = Quote{Market: "KR", Currency: "KRW", Price: 0, At: r.clock}
			r.check("10:02")
			r.quote("A000001", 10_000, time.Second)
		}, string(TriggerBadPrice), ActorAuto},
		{"the owner's halt on the web on it", func(r *rig) {
			if _, changed, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up reason"}, r.clock); err != nil || !changed {
				t.Fatalf("halt: %v, %v", changed, err)
			}
		}, "made-up reason", ActorWeb},
		{"the owner's halt from Discord on it", func(r *rig) {
			if _, changed, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: discordActor, To: HaltHalted, Reason: "made-up reason"}, r.clock); err != nil || !changed {
				t.Fatalf("halt: %v, %v", changed, err)
			}
		}, "made-up reason", ActorDiscord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, bars, alerts := staleRig(t, nil, core)
			drain(alerts)
			tc.on(r)
			if e := newest(r); e.Actor.Kind != tc.by || e.Action != AuditHalt {
				t.Fatalf("audit of the halt on it = %+v", e)
			}
			if got := drain(alerts); len(got) != 1 || !strings.HasPrefix(got[0], "정지 상태: 정지(HALTED): 주체: "+actorText[tc.by]) ||
				strings.Contains(got[0], "저절로") {
				t.Fatalf("alerts of the halt on it = %q", got)
			}
			bars.bars["A000001"] = barsBack
			for _, clock := range []string{"10:11", "10:21", "10:31", "10:41"} {
				r.check(clock)
			}
			if st := r.state(); st.Halt != HaltHalted || st.Reason != tc.reason || st.ChangedBy != tc.by {
				t.Fatalf("state = %+v, want halted for %q by %s", st, tc.reason, tc.by)
			}
			if got := r.intents(); len(got) != 0 {
				t.Fatalf("intents = %+v", got)
			}
		})
	}
	t.Run("the owner's halt before the bars fall behind", func(t *testing.T) {
		r, _, _, _ := guardRig(t, core)
		bars := &storedBars{bars: map[string]Collected{"A000001": barsBehind}}
		r.cfg.Collected = bars.read
		r.restart()
		r.begin()
		if _, changed, err := r.e.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltHalted, Reason: "made-up reason"}, r.clock); err != nil || !changed {
			t.Fatalf("halt: %v, %v", changed, err)
		}
		r.check("10:01")
		bars.bars["A000001"] = barsBack
		for _, clock := range []string{"10:11", "10:21", "10:31"} {
			r.check(clock)
		}
		if st := r.state(); st.Halt != HaltHalted || st.Reason != "made-up reason" || st.ChangedBy != ActorWeb {
			t.Fatalf("state = %+v", st)
		}
	})
}

// A circuit breaker halts the engine and cancels its open orders; it stays halted when the market
// calms down. A sidecar, or references that do not read, hold the buys only while they last.
func TestMarketChecks(t *testing.T) {
	core := Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}
	t.Run("a KRX circuit breaker", func(t *testing.T) {
		r, refs, _, _ := guardRig(t, core)
		r.begin()
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 1 || got[0].State != StateAccepted {
			t.Fatalf("intents = %+v", got)
		}
		refs.levels["KR"][0].Last = 91.5
		r.at("2026-12-21 10:02:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		r.wantHalt(TriggerKRBreaker)
		refs.calm()
		r.at("2026-12-21 10:03:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		r.wantHalt(TriggerKRBreaker)
		if got := r.intents(); len(got) != 1 || got[0].State != StateCanceled {
			t.Fatalf("intents after the halt = %+v", got)
		}
	})
	t.Run("a US circuit breaker", func(t *testing.T) {
		r, refs, _, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("ZZZZ", 3)})
		r.atNY("2026-12-21 10:00:00")
		r.quote("ZZZZ", 100, time.Second)
		r.tick()
		r.resume()
		refs.levels["US"][0].Last = 92.5
		r.atNY("2026-12-21 10:01:00")
		r.quote("ZZZZ", 100, time.Second)
		r.tick()
		r.wantHalt(TriggerUSBreaker)
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents = %+v", got)
		}
	})
	for _, tc := range []struct {
		name  string
		bad   func(*references)
		alert string
	}{
		{"a sidecar", func(f *references) { f.levels["KR"][1].Last = 95.5 },
			"신규 매수 보류: KR 시장: 지수가 전일 종가에서 크게 움직여 사이드카로 추정합니다. 풀릴 때까지 신규 매수를 하지 않습니다."},
		{"references that do not read", func(f *references) { f.err = errors.New("made-up outage") },
			"신규 매수 보류: KR 시장: 서킷브레이커·사이드카 판단에 쓰는 지수를 읽지 못했습니다. 읽힐 때까지 신규 매수를 하지 않습니다."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, refs, _, alerts := guardRig(t, core)
			r.begin()
			tc.bad(refs)
			r.at("2026-12-21 10:01:00")
			r.quote("A000001", 10_000, time.Second)
			r.tick()
			r.wantActive()
			if got := r.intents(); len(got) != 0 {
				t.Fatalf("intents while buys are held = %+v", got)
			}
			refs.calm()
			refs.err = nil
			r.at("2026-12-21 10:02:00")
			r.quote("A000001", 10_000, time.Second)
			r.tick()
			if got := r.intents(); len(got) != 1 || got[0].Side != SideBuy {
				t.Fatalf("intents after the hold = %+v", got)
			}
			if got := drain(alerts); !slices.Equal(got[len(got)-2:], []string{tc.alert, "신규 매수 보류 해제: KR 시장의 신규 매수를 다시 합니다."}) {
				t.Fatalf("alerts = %q", got)
			}
		})
	}
}

// A symbol's flags block its orders while they last: every order for a VI, an investment warning or a
// stall, buys only for an overheated designation or flags that do not read.
func TestSymbolFlags(t *testing.T) {
	t.Run("a VI", func(t *testing.T) {
		r, _, warnings, alerts := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
		r.begin()
		warnings.flags = map[string][]string{"A000001": {FlagVI}}
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents in a VI = %+v", got)
		}
		warnings.flags = nil
		r.at("2026-12-21 10:02:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 1 {
			t.Fatalf("intents after the VI = %+v", got)
		}
		r.wantActive()
		want := []string{"종목 주문 금지: **A000001**: VI 발동. 풀리면 저절로 다시 주문합니다.",
			"종목 주문 금지 해제: **A000001**: 조건이 풀려 다시 주문할 수 있습니다."}
		if got := drain(alerts); !slices.Equal(got[len(got)-2:], want) {
			t.Fatalf("alerts = %q", got)
		}
	})
	t.Run("sells", func(t *testing.T) {
		core := hold("A000001", 20)
		r, _, warnings, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: core})
		r.startAndFill()
		core.targets[0].Value = 10
		warnings.flags = map[string][]string{"A000001": {FlagInvestmentWarning}}
		r.at("2026-12-21 10:40:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 1 {
			t.Fatalf("a sale under an investment warning: %+v", got)
		}
		warnings.flags = map[string][]string{"A000001": {FlagOverheated}}
		r.at("2026-12-21 10:41:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 2 || got[1].Side != SideSell || got[1].Quantity != 10 {
			t.Fatalf("a sale of an overheated symbol: %+v", got)
		}
	})
	t.Run("warnings that do not read", func(t *testing.T) {
		r, _, warnings, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
		r.begin()
		warnings.err = errors.New("made-up outage")
		r.at("2026-12-21 10:01:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 0 {
			t.Fatalf("intents with unknown warnings = %+v", got)
		}
	})
	t.Run("a stalled symbol", func(t *testing.T) {
		both := &fixedTargets{targets: []Target{{Symbol: "A000001", Kind: TargetQuantity, Value: 20},
			{Symbol: "A000002", Kind: TargetQuantity, Value: 5}}}
		r, _, _, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: both})
		r.begin()
		r.at("2026-12-21 10:05:00")
		r.quote("A000001", 10_000, time.Second)
		r.quote("A000002", 5_000, 4*time.Minute)
		r.tick()
		r.wantActive()
		if got := r.intents(); len(got) != 1 || got[0].Symbol != "A000001" {
			t.Fatalf("intents with A000002 stalled = %+v", got)
		}
		r.at("2026-12-21 10:06:00")
		r.quote("A000001", 10_000, time.Second)
		r.quote("A000002", 5_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 2 || got[1].Symbol != "A000002" {
			t.Fatalf("intents after A000002 traded = %+v", got)
		}
	})
	t.Run("KIS designations", func(t *testing.T) {
		r, _, _, _ := guardRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
		status := &flagSource{flags: map[string][]string{"A000001": {FlagManaged}}}
		r.cfg.Status = status.read
		r.restart()
		r.begin()
		for _, at := range []string{"2026-12-21 10:01:00", "2026-12-21 10:05:00"} {
			r.at(at)
			r.quote("A000001", 10_000, time.Second)
			r.tick()
		}
		if got := r.intents(); len(got) != 0 || status.calls != 1 {
			t.Fatalf("intents of a managed symbol = %+v, %d reads", got, status.calls)
		}
		// Read again after statusEvery; a read that fails is retried the next tick.
		status.flags, status.err = nil, errors.New("made-up outage")
		r.at("2026-12-21 10:11:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		status.err = nil
		r.at("2026-12-21 10:12:00")
		r.quote("A000001", 10_000, time.Second)
		r.tick()
		if got := r.intents(); len(got) != 1 || status.calls != 3 {
			t.Fatalf("intents = %+v, %d reads", got, status.calls)
		}
	})
}

// TossWarnings reads each symbol's buy cautions as flags; an unknown type is its own flag.
func TestTossWarnings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
		case "/api/v1/stocks/A000001/warnings":
			fmt.Fprint(w, `{"result":[{"warningType":"VI_DYNAMIC","exchange":"KRX","startDate":"2026-12-21","endDate":null},
				{"warningType":"OVERHEATED","exchange":"KRX","startDate":"2026-12-18","endDate":"2026-12-24"}]}`)
		case "/api/v1/stocks/A000002/warnings":
			fmt.Fprint(w, `{"result":[]}`)
		case "/api/v1/stocks/A000003/warnings":
			fmt.Fprint(w, `{"result":[{"warningType":"NEW_KIND","exchange":null,"startDate":null,"endDate":null}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"stock-not-found"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	read := TossWarnings(toss.New("made-up-id", "made-up-secret", srv.URL).Market())
	got, err := read(context.Background(), []string{"A000001", "A000002", "A000003"})
	want := map[string][]string{"A000001": {FlagVI, FlagOverheated}, "A000003": {"new_kind"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("flags = %v, %v", got, err)
	}
	if _, err := read(context.Background(), []string{"A000001", "GONE"}); err == nil {
		t.Fatal("a symbol Toss does not know read")
	}
}

// TossIndices reads KOSPI and KOSDAQ or SPY, and their previous close once a day.
func TestTossIndices(t *testing.T) {
	candles := 0
	kosdaqPrice := `,{"symbol":"KOSDAQ","timestamp":"2026-12-21T10:00:00+09:00","lastPrice":"690"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
		case "/api/v1/market-indicators/prices":
			if q.Get("symbols") != "KOSPI,KOSDAQ" {
				t.Errorf("indicator symbols %q", q.Get("symbols"))
			}
			fmt.Fprint(w, `{"result":[{"symbol":"KOSPI","timestamp":"2026-12-21T10:00:00+09:00","lastPrice":"2300.5"}`+kosdaqPrice+`]}`)
		case "/api/v1/market-indicators/KOSPI/candles", "/api/v1/market-indicators/KOSDAQ/candles":
			candles++
			if q.Get("interval") != "1d" {
				t.Errorf("candles query %v", q)
			}
			fmt.Fprint(w, `{"result":{"candles":[{"timestamp":"2026-12-21T00:00:00+09:00","closePrice":"2310"},
				{"timestamp":"2026-12-18T00:00:00+09:00","closePrice":"2500"},
				{"timestamp":"2026-12-17T00:00:00+09:00","closePrice":"2400"}],"nextBefore":null}}`)
		case "/api/v1/prices":
			fmt.Fprint(w, `{"result":[{"symbol":"SPY","timestamp":"2026-12-21T10:00:00-05:00","lastPrice":"480","currency":"USD"}]}`)
		case "/api/v1/candles":
			candles++
			if q.Get("symbol") != "SPY" || q.Get("interval") != "1d" {
				t.Errorf("candles query %v", q)
			}
			fmt.Fprint(w, `{"result":{"candles":[{"timestamp":"2026-12-21T00:00:00-05:00","closePrice":"481"},
				{"timestamp":"2026-12-18T00:00:00-05:00","closePrice":"520"}],"nextBefore":null}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	read := TossIndices(toss.New("made-up-id", "made-up-secret", srv.URL).Market())
	ctx := context.Background()
	seoul := func(s string) time.Time { return at(t, shared.Seoul, s) }
	for range 2 {
		got, err := read(ctx, "KR", seoul("2026-12-21 10:00:00"))
		want := []IndexLevel{{Name: "KOSPI", Last: 2300.5, PrevClose: 2500}, {Name: "KOSDAQ", Last: 690, PrevClose: 2500}}
		if err != nil || !slices.Equal(got, want) || candles != 2 {
			t.Fatalf("KR = %+v, %v, %d candle reads", got, err, candles)
		}
	}
	got, err := read(ctx, "US", seoul("2026-12-22 01:00:00"))
	if err != nil || !slices.Equal(got, []IndexLevel{{Name: "SPY", Last: 480, PrevClose: 520}}) || candles != 3 {
		t.Fatalf("US = %+v, %v, %d candle reads", got, err, candles)
	}
	kosdaqPrice = ""
	if _, err := read(ctx, "KR", seoul("2026-12-21 10:01:00")); err == nil {
		t.Fatal("KR without KOSDAQ read")
	}
	if got, err := read(ctx, "JP", seoul("2026-12-21 10:00:00")); got != nil || err != nil {
		t.Fatalf("an unknown market = %v, %v", got, err)
	}
}

// A backtest stops a circuit breaker's trading day and holds a sidecar's buys, as the stored indices'
// opening gaps show.
func TestBacktestMarketChecks(t *testing.T) {
	data := madeUpData(t, "2022-12-26", "2023-01-13", madeUpSymbol{"9B0001", "KR", 20_000, 0})
	data.Indices = map[string][]Bar{"KOSPI": {
		{Date: "2022-12-30", Open: 100, Close: 100},
		{Date: "2023-01-02", Open: 91, Close: 100},   // 9% down at the open: a circuit breaker
		{Date: "2023-01-03", Open: 95.5, Close: 100}, // 4.5% down: a sidecar
		{Date: "2023-01-04", Open: 100, Close: 100},
	}}
	cfg := BacktestConfig{Sleeves: []Sleeve{{ID: "core", Weight: 1, Strategy: hold("9B0001", 10)}}, Capital: 5_000_000,
		From: "2023-01-02", To: "2023-01-06"}
	l := backtestLedger(t)
	res, err := Backtest(context.Background(), l, cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	want := []MarketAction{
		{Date: "2023-01-02", Market: "KR", Action: "circuit_breaker", Level: 1, Reference: "KOSPI", Move: -0.09},
		{Date: "2023-01-03", Market: "KR", Action: "sidecar", Reference: "KOSPI", Move: -0.045},
	}
	if len(res.MarketActions) != len(want) {
		t.Fatalf("market actions = %+v", res.MarketActions)
	}
	for i, a := range res.MarketActions {
		w := want[i]
		if a.Date != w.Date || a.Market != w.Market || a.Action != w.Action || a.Level != w.Level || a.Reference != w.Reference ||
			math.Abs(a.Move-w.Move) > 1e-9 {
			t.Errorf("market action %d = %+v, want %+v", i, a, w)
		}
	}
	intents, err := l.Intents(context.Background(), time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(intents) != 1 || intents[0].CreatedAt.In(shared.Seoul).Format(shared.DateLayout) != "2023-01-04" {
		t.Fatalf("intents = %+v, %v", intents, err)
	}
}
