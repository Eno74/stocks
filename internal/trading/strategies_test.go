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

// Every symbol, price, return and report here is made up.

func seoul(t *testing.T, s string) time.Time { return at(t, shared.Seoul, s) }
func ny(t *testing.T, s string) time.Time    { return at(t, shared.NewYork, s) }

func krQuote(price float64) Quote { return Quote{Market: "KR", Currency: "KRW", Price: price} }
func usQuote(price float64) Quote { return Quote{Market: "US", Currency: "USD", Price: price} }

// targetsOf reduces targets to symbol → shares.
func targetsOf(ts []Target) map[string]float64 {
	out := map[string]float64{}
	for _, t := range ts {
		if t.Kind != TargetQuantity {
			out[t.Symbol] = -1
			continue
		}
		out[t.Symbol] = t.Value
	}
	return out
}

func checkDecision(t *testing.T, name string, got Decision, targets map[string]float64, leftover float64, rest string, partial bool) {
	t.Helper()
	if g := targetsOf(got.Targets); !reflect.DeepEqual(g, targets) {
		t.Errorf("%s: targets = %v, want %v", name, g, targets)
	}
	if diff := got.Leftover - leftover; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("%s: leftover = %v, want %v", name, got.Leftover, leftover)
	}
	if got.Rest != rest || got.Partial != partial {
		t.Errorf("%s: rest %q partial %v, want %q %v", name, got.Rest, got.Partial, rest, partial)
	}
}

// Accumulation buys the installments due at cost, catches up on missed ones, stops at the last, never
// sells, and leaves what whole shares cannot buy as the leftover.
func TestAccumulate(t *testing.T) {
	start, _ := parseYearMonth("2027-01")
	a := Accumulate{Symbol: "A000001", Day: 10, Months: 12, Start: start}
	none := map[string]float64{}
	for _, tc := range []struct {
		name     string
		a        Accumulate
		now      string
		started  string
		price    float64
		held     float64
		cost     float64
		pw       float64
		targets  map[string]float64
		leftover float64
		rest     string
		partial  bool
	}{
		{name: "before the first due day", a: a, now: "2027-01-05 10:00:00", price: 30_000, targets: none, rest: "before the first installment"},
		{name: "first installment", a: a, now: "2027-01-10 09:30:00", price: 30_000, targets: map[string]float64{"A000001": 3}, leftover: 10_000},
		{name: "second installment carries the remainder", a: a, now: "2027-02-10 09:30:00", price: 30_000, held: 3, cost: 90_000,
			targets: map[string]float64{"A000001": 6}, leftover: 20_000},
		{name: "bought this month", a: a, now: "2027-02-20 09:30:00", price: 30_000, held: 6, cost: 180_000, targets: none, leftover: 20_000},
		{name: "missed months are caught up", a: a, now: "2027-04-15 09:30:00", price: 30_000, held: 3, cost: 90_000,
			targets: map[string]float64{"A000001": 13}, leftover: 10_000},
		{name: "the last installment caps the goal", a: a, now: "2028-06-10 09:30:00", price: 30_000, held: 36, cost: 1_080_000,
			targets: map[string]float64{"A000001": 40}},
		{name: "a short month's last day is the due day", a: Accumulate{Symbol: "A000001", Day: 31, Months: 12, Start: start},
			now: "2027-02-28 09:30:00", price: 30_000, held: 3, cost: 90_000, targets: map[string]float64{"A000001": 6}, leftover: 20_000},
		{name: "a rise never sells", a: a, now: "2027-02-20 09:30:00", price: 60_000, held: 6, cost: 180_000, targets: none, leftover: 20_000},
		{name: "the position cap trims", a: a, now: "2027-02-10 09:30:00", price: 30_000, held: 3, cost: 90_000, pw: 0.1,
			targets: map[string]float64{"A000001": 4}},
		{name: "started after the due day buys at the start", a: Accumulate{Symbol: "A000001", Day: 10, Months: 12},
			now: "2027-01-20 11:00:00", started: "2027-01-20 10:00:00", price: 30_000, targets: map[string]float64{"A000001": 3}, leftover: 10_000},
		{name: "no quote", a: a, now: "2027-01-10 09:30:00", targets: none, rest: "no quote", partial: true},
	} {
		s := Snapshot{Now: seoul(t, tc.now), Quotes: map[string]Quote{}, Holdings: map[string]float64{}, Cost: map[string]float64{},
			Capital: 1_200_000, PositionWeight: 1}
		if tc.pw > 0 {
			s.PositionWeight = tc.pw
		}
		if tc.started != "" {
			s.Started = seoul(t, tc.started)
		}
		if tc.price > 0 {
			s.Quotes["A000001"] = krQuote(tc.price)
		}
		if tc.held > 0 {
			s.Holdings["A000001"], s.Cost["A000001"] = tc.held, tc.cost
		}
		checkDecision(t, tc.name, tc.a.Decide(s), tc.targets, tc.leftover, tc.rest, tc.partial)
	}
}

// The cash sleeve fills its capital at cost and sells whole shares only once a full share is over it.
func TestPark(t *testing.T) {
	p := Park{Symbol: "C000001"}
	none := map[string]float64{}
	for _, tc := range []struct {
		name    string
		capital float64
		quoted  bool
		held    float64
		cost    float64
		targets map[string]float64
		partial bool
	}{
		{name: "fills its capital", capital: 1_000_000, quoted: true, targets: map[string]float64{"C000001": 10}},
		{name: "full", capital: 1_000_000, quoted: true, held: 10, cost: 1_000_000, targets: none},
		{name: "takes the others' leftovers", capital: 1_250_000, quoted: true, held: 10, cost: 1_000_000,
			targets: map[string]float64{"C000001": 12}},
		{name: "gives back whole shares", capital: 800_000, quoted: true, held: 10, cost: 1_000_000, targets: map[string]float64{"C000001": 8}},
		{name: "less than a share over stays", capital: 950_000, quoted: true, held: 10, cost: 1_000_000, targets: none},
		{name: "no quote", capital: 1_000_000, targets: none, partial: true},
	} {
		s := Snapshot{Now: seoul(t, "2027-01-11 10:00:00"), Quotes: map[string]Quote{}, Holdings: map[string]float64{},
			Cost: map[string]float64{}, Capital: tc.capital, PositionWeight: 1}
		if tc.quoted {
			s.Quotes["C000001"] = krQuote(100_000)
		}
		if tc.held > 0 {
			s.Holdings["C000001"], s.Cost["C000001"] = tc.held, tc.cost
		}
		rest := ""
		if tc.partial {
			rest = "no quote"
		}
		checkDecision(t, tc.name, p.Decide(s), tc.targets, 0, rest, tc.partial)
	}
}

// monthEnd is KRX's last session of the month before: 2026-12-31 is the year-end close.
func TestMonthEnd(t *testing.T) {
	for now, want := range map[string]string{
		"2027-02-03 10:00:00": "2027-01-29",
		"2027-01-05 10:00:00": "2026-12-30",
		"2027-01-01 00:30:00": "2026-12-30",
	} {
		got, ok := monthEnd(nil, seoul(t, now))
		if !ok || got.Format(shared.DateLayout) != want {
			t.Errorf("month end at %s = %v %v, want %s", now, got, ok, want)
		}
	}
	if _, ok := monthEnd(nil, seoul(t, "2031-03-02 10:00:00")); ok {
		t.Error("a month end in a year the calendar lacks")
	}
}

const belowCash = "the best candidate's return is not above cash: every slot holds the cash symbol"

// series is a made-up total-return series: dates and closes in pairs.
func series(v ...any) []Close {
	var out []Close
	for i := 0; i < len(v); i += 2 {
		out = append(out, Close{Date: v[i].(string), Close: float64(v[i+1].(int))})
	}
	return out
}

// Dual momentum holds the leader of the 12-month total returns to the latest month end, sells the
// others, and holds the cash ETF when the leader is not above cash; without the closes it holds still.
func TestDualMomentum(t *testing.T) {
	m := DualMomentum{Candidates: []string{"A000001", "A000002"}, Cash: "C000001", Months: 12, Top: 1}
	daily := func(a, b, cash []Close) map[string][]Close {
		return map[string][]Close{"A000001": a, "A000002": b, "C000001": cash}
	}
	a := series("2026-01-28", 99, "2026-01-29", 100, "2027-01-28", 119, "2027-01-29", 120) // +20%
	b := series("2026-01-27", 100, "2027-01-29", 110)                                      // +10%, lookback two days before
	cash := series("2026-01-29", 100, "2027-01-29", 103)                                   // +3%
	none := map[string]float64{}
	for _, tc := range []struct {
		name     string
		daily    map[string][]Close
		quotes   map[string]Quote
		held     map[string]float64
		cost     map[string]float64
		targets  map[string]float64
		leftover float64
		rest     string
		partial  bool
	}{
		{name: "buys the leader", daily: daily(a, b, cash), targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "switches", daily: daily(b, a, cash), held: map[string]float64{"A000001": 10}, cost: map[string]float64{"A000001": 300_000},
			targets: map[string]float64{"A000001": 0, "A000002": 11}, leftover: 10_000},
		{name: "holds the leader", daily: daily(a, b, cash), held: map[string]float64{"A000001": 18},
			cost: map[string]float64{"A000001": 720_000}, targets: none, leftover: 30_000},
		// The sale frees the slot for the cash ETF once it fills; until then what is left of it is the leftover.
		{name: "below cash moves to the cash ETF", daily: daily(a, b, series("2026-01-29", 100, "2027-01-29", 125)),
			held: map[string]float64{"A000001": 18}, cost: map[string]float64{"A000001": 720_000},
			targets: map[string]float64{"A000001": 0}, leftover: 30_000, rest: belowCash},
		{name: "equal to cash holds the cash ETF", daily: daily(a, b, series("2026-01-29", 100, "2027-01-29", 120)),
			targets: map[string]float64{"C000001": 7}, leftover: 50_000, rest: belowCash},
		{name: "a position no candidate names ends", daily: daily(a, b, cash), held: map[string]float64{"A000009": 3},
			cost: map[string]float64{"A000009": 90_000}, targets: map[string]float64{"A000009": 0, "A000001": 16}, leftover: 20_000},
		{name: "no month-end close", daily: daily(series("2026-01-29", 100, "2027-01-28", 120), b, cash),
			held: map[string]float64{"A000001": 18}, cost: map[string]float64{"A000001": 720_000},
			targets: none, rest: "no month-end or lookback close of a candidate"},
		{name: "lookback close too old", daily: daily(a, b, series("2026-01-10", 100, "2027-01-29", 103)),
			targets: none, rest: "no month-end or lookback close of the cash symbol"},
		{name: "no closes", daily: nil, targets: none, rest: "no month-end or lookback close of the cash symbol"},
		{name: "a dollar candidate", daily: daily(a, b, cash), quotes: map[string]Quote{"A000001": krQuote(40_000), "A000002": usQuote(30)},
			targets: none, rest: "a candidate is not priced in won and no USD/KRW history is stored"},
		{name: "no quote", daily: daily(a, b, cash), quotes: map[string]Quote{"A000001": krQuote(40_000)},
			targets: none, rest: "no quote", partial: true},
	} {
		s := Snapshot{Now: seoul(t, "2027-02-03 10:00:00"), Quotes: tc.quotes, Holdings: tc.held, Cost: tc.cost,
			Capital: 750_000, PositionWeight: 1, Daily: tc.daily}
		if s.Quotes == nil {
			s.Quotes = map[string]Quote{"A000001": krQuote(40_000), "A000002": krQuote(40_000), "C000001": krQuote(100_000)}
		}
		if s.Holdings == nil {
			s.Holdings, s.Cost = map[string]float64{}, map[string]float64{}
		}
		got := m.Decide(s)
		checkDecision(t, tc.name, got, tc.targets, tc.leftover, tc.rest, tc.partial)
		if tc.name == "buys the leader" {
			ev := got.Targets[0].Evidence
			if ev["return_A000001"] < 0.1999 || ev["return_A000001"] > 0.2001 || ev["cash_return"] < 0.0299 || ev["month_end"] != 20270129 {
				t.Errorf("evidence = %v", ev)
			}
		}
	}
}

func readings(v ...any) []Observation {
	var out []Observation
	for i := 0; i < len(v); i += 2 {
		out = append(out, Observation{Date: v[i].(string), Value: float64(v[i+1].(int)) / 100})
	}
	return out
}

// Under credit stress (the spread above the level, or a rise of Rise within a month) the pick is bought
// up to half its slot and the rest holds the cash ETF; nothing held is sold down for it, and the cut
// lifts with the stress. Only readings dated creditLagDays before the month end count, and without one
// (none, stale, or no reading a month earlier) nothing is cut.
func TestDualMomentumCredit(t *testing.T) {
	m := DualMomentum{Candidates: []string{"A000001", "A000002"}, Cash: "C000001", Months: 12, Top: 1,
		Credit: CreditRule{Cut: 0.5, Level: 5, Rise: 1}}
	daily := map[string][]Close{"A000001": series("2026-01-29", 100, "2027-01-29", 120), // +20%
		"A000002": series("2026-01-29", 100, "2027-01-29", 110), "C000001": series("2026-01-29", 100, "2027-01-29", 103)}
	// The month end is 2027-01-29: readings up to 2027-01-25 count.
	calm := readings("2026-12-20", 300, "2027-01-25", 320)
	level := readings("2026-12-20", 480, "2027-01-25", 550)
	rise := readings("2026-12-20", 300, "2027-01-25", 410)
	none := map[string]float64{}
	const stressed = "the high-yield spread is under stress: the picks' new buys are cut and the rest holds the cash symbol"
	const unread = "no high-yield spread read before the month end: new buys are not cut"
	for _, tc := range []struct {
		name     string
		spread   []Observation
		held     map[string]float64
		cost     map[string]float64
		targets  map[string]float64
		leftover float64
		rest     string
	}{
		{name: "calm buys the whole slot", spread: calm, targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "above the level", spread: level, targets: map[string]float64{"A000001": 9, "C000001": 3}, leftover: 90_000, rest: stressed},
		{name: "a rise of a point", spread: rise, targets: map[string]float64{"A000001": 9, "C000001": 3}, leftover: 90_000, rest: stressed},
		{name: "a full position is not sold down", spread: level, held: map[string]float64{"A000001": 18},
			cost: map[string]float64{"A000001": 720_000}, targets: none, leftover: 30_000, rest: stressed},
		{name: "the cut lifts with the stress", spread: calm, held: map[string]float64{"A000001": 9, "C000001": 3},
			cost: map[string]float64{"A000001": 360_000, "C000001": 300_000}, targets: map[string]float64{"C000001": 0, "A000001": 11},
			leftover: 10_000},
		{name: "a reading inside the lag does not count", spread: append(readings("2026-12-20", 300, "2027-01-25", 320),
			readings("2027-01-27", 900)...), targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "no reading", targets: map[string]float64{"A000001": 18}, leftover: 30_000, rest: unread},
		{name: "a stale reading", spread: readings("2026-11-20", 300, "2027-01-10", 900), targets: map[string]float64{"A000001": 18},
			leftover: 30_000, rest: unread},
		{name: "no reading a month before", spread: readings("2027-01-20", 900), targets: map[string]float64{"A000001": 18},
			leftover: 30_000, rest: unread},
	} {
		s := Snapshot{Now: seoul(t, "2027-02-03 10:00:00"), Holdings: tc.held, Cost: tc.cost, Capital: 750_000, PositionWeight: 1,
			Daily: daily, HighYield: tc.spread,
			Quotes: map[string]Quote{"A000001": krQuote(40_000), "A000002": krQuote(40_000), "C000001": krQuote(100_000)}}
		if s.Holdings == nil {
			s.Holdings, s.Cost = map[string]float64{}, map[string]float64{}
		}
		got := m.Decide(s)
		checkDecision(t, tc.name, got, tc.targets, tc.leftover, tc.rest, false)
		if tc.name == "a rise of a point" {
			ev := got.Targets[0].Evidence
			if ev["hy_stress"] != 1 || ev["hy_spread"] != 4.1 || math.Abs(ev["hy_change"]-1.1) > 1e-9 || ev["hy_date"] != 20270125 {
				t.Errorf("evidence = %v", ev)
			}
		}
	}
	if m.Version() != 3 || (DualMomentum{}).Version() != 2 {
		t.Errorf("versions %d and %d: the credit rule must keep its signals apart", m.Version(), DualMomentum{}.Version())
	}
}

// movingAverage takes the month end's own close and the last close of each month before it, and reads
// nothing without the month end's close or with a month missing.
func TestMovingAverage(t *testing.T) {
	closes := series("2026-10-30", 90, "2026-11-27", 100, "2026-11-30", 110, "2026-12-30", 120, "2027-01-29", 130,
		"2027-02-01", 999)
	end := seoul(t, "2027-01-29 00:00:00")
	for _, tc := range []struct {
		name       string
		closes     []Close
		end        time.Time
		months     int
		last, mean float64
		ok         bool
	}{
		{name: "three months", closes: closes, end: end, months: 3, last: 130, mean: 120, ok: true},
		{name: "four months", closes: closes, end: end, months: 4, last: 130, mean: 112.5, ok: true},
		{name: "a month before the closes", closes: closes, end: end, months: 5},
		{name: "no close on the month end", closes: closes, end: seoul(t, "2027-01-28 00:00:00"), months: 2},
		{name: "a month without a close", closes: series("2026-11-30", 110, "2027-01-29", 130), end: end, months: 3},
	} {
		last, mean, ok := movingAverage(tc.closes, tc.end, tc.months)
		if ok != tc.ok || last != tc.last || math.Abs(mean-tc.mean) > 1e-9 {
			t.Errorf("%s: %v %v %v, want %v %v %v", tc.name, last, mean, ok, tc.last, tc.mean, tc.ok)
		}
	}
}

// The trend test holds a pick only above its moving average of month-end closes: in place of the cash
// test it buys a pick below cash that is above its average, with Both it needs the two, and a pick
// below its average holds the cash ETF either way. The ranking does not change, and only the picks'
// averages are read.
func TestDualMomentumTrend(t *testing.T) {
	ma := DualMomentum{Candidates: []string{"A000001", "A000002"}, Cash: "C000001", Months: 12, Top: 1, Trend: TrendRule{Months: 3}}
	both := ma
	both.Trend.Both = true
	// Both lead at +20%: up ends above its 3-month average (115), down below its own (125).
	up := series("2026-01-29", 100, "2026-11-30", 110, "2026-12-30", 115, "2027-01-28", 119, "2027-01-29", 120)
	down := series("2026-01-29", 100, "2026-11-30", 130, "2026-12-30", 125, "2027-01-28", 119, "2027-01-29", 120)
	gap := series("2026-01-29", 100, "2026-11-30", 110, "2027-01-29", 120)
	second := series("2026-01-27", 100, "2027-01-29", 110) // +10%, no month-end closes between
	cash := series("2026-01-29", 100, "2027-01-29", 103)   // +3%
	rich := series("2026-01-29", 100, "2027-01-29", 125)   // +25%
	const belowMA = "the best candidate is not above its moving average: every slot holds the cash symbol"
	const belowBoth = "the best candidate is not above both cash and its moving average: every slot holds the cash symbol"
	none := map[string]float64{}
	for _, tc := range []struct {
		name     string
		m        DualMomentum
		a, cash  []Close
		held     map[string]float64
		cost     map[string]float64
		targets  map[string]float64
		leftover float64
		rest     string
	}{
		{name: "above its average buys", m: ma, a: up, cash: cash, targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "above its average buys below cash", m: ma, a: up, cash: rich, targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "below its average holds the cash ETF", m: ma, a: down, cash: cash, targets: map[string]float64{"C000001": 7},
			leftover: 50_000, rest: belowMA},
		{name: "below its average sells the pick", m: ma, a: down, cash: cash, held: map[string]float64{"A000001": 18},
			cost: map[string]float64{"A000001": 720_000}, targets: map[string]float64{"A000001": 0}, leftover: 30_000, rest: belowMA},
		{name: "both: above the two buys", m: both, a: up, cash: cash, targets: map[string]float64{"A000001": 18}, leftover: 30_000},
		{name: "both: below cash holds the cash ETF", m: both, a: up, cash: rich, targets: map[string]float64{"C000001": 7},
			leftover: 50_000, rest: belowBoth},
		{name: "both: below its average holds the cash ETF", m: both, a: down, cash: cash, targets: map[string]float64{"C000001": 7},
			leftover: 50_000, rest: belowBoth},
		{name: "a pick without its month-end closes holds still", m: ma, a: gap, cash: cash, held: map[string]float64{"A000001": 18},
			cost: map[string]float64{"A000001": 720_000}, targets: none, rest: "no month-end close of a pick for its moving average"},
	} {
		s := Snapshot{Now: seoul(t, "2027-02-03 10:00:00"), Holdings: tc.held, Cost: tc.cost, Capital: 750_000, PositionWeight: 1,
			Daily:  map[string][]Close{"A000001": tc.a, "A000002": second, "C000001": tc.cash},
			Quotes: map[string]Quote{"A000001": krQuote(40_000), "A000002": krQuote(40_000), "C000001": krQuote(100_000)}}
		if s.Holdings == nil {
			s.Holdings, s.Cost = map[string]float64{}, map[string]float64{}
		}
		got := tc.m.Decide(s)
		checkDecision(t, tc.name, got, tc.targets, tc.leftover, tc.rest, false)
		if tc.name == "below its average holds the cash ETF" {
			if ev := got.Targets[0].Evidence; math.Abs(ev["ma_gap_A000001"]+0.04) > 1e-9 {
				t.Errorf("evidence = %v", ev)
			}
		}
	}
	credit := CreditRule{Cut: 0.5, Level: 5, Rise: 1}
	for _, tc := range []struct {
		m    DualMomentum
		want int
	}{
		{DualMomentum{}, 2}, {DualMomentum{Credit: credit}, 3}, {ma, 4}, {DualMomentum{Trend: ma.Trend, Credit: credit}, 5},
		{both, 6}, {DualMomentum{Trend: both.Trend, Credit: credit}, 7},
	} {
		if got := tc.m.Version(); got != tc.want {
			t.Errorf("version of %+v %+v = %d, want %d: each rule keeps its signals apart", tc.m.Trend, tc.m.Credit, got, tc.want)
		}
	}
}

// A reading is stored the morning after FRED posts it on the next US weekday, so the reading the credit
// rule takes (creditLagDays before a month end) is stored before the next session on any weekday.
func TestStoredFrom(t *testing.T) {
	for date, want := range map[string]string{"2027-01-20": "2027-01-22 08:00:00", "2027-01-22": "2027-01-26 08:00:00",
		"2027-01-23": "2027-01-26 08:00:00"} {
		if got := storedFrom(date); !got.Equal(seoul(t, want)) {
			t.Errorf("storedFrom(%s) = %v, want %s", date, got, want)
		}
	}
	for i := range 5 { // month ends from Monday to Friday
		end := seoul(t, "2027-01-25 00:00:00").AddDate(0, 0, i)
		reading := end.AddDate(0, 0, -creditLagDays).Format(shared.DateLayout)
		if next := end.AddDate(0, 0, 1).Add(9 * time.Hour); storedFrom(reading).After(next) {
			t.Errorf("the reading of %s for the month end %s is stored at %v, after the next session", reading,
				end.Format(shared.DateLayout), storedFrom(reading))
		}
	}
}

// With more candidates the top ones hold equal slots, a slot whose candidate is not above cash holds
// the cash ETF, and only candidates with a close back to the lookback start compete.
func TestDualMomentumTop(t *testing.T) {
	m := DualMomentum{Candidates: []string{"A000001", "A000002", "A000003"}, Cash: "C000001", Months: 12, Top: 2}
	a := series("2026-01-29", 100, "2027-01-29", 120)      // +20%
	b := series("2026-01-29", 100, "2027-01-29", 110)      // +10%
	c := series("2026-01-29", 100, "2027-01-29", 105)      // +5%
	late := series("2026-06-01", 100, "2027-01-29", 160)   // +60%, listed after the lookback start
	cash := series("2026-01-29", 100, "2027-01-29", 103)   // +3%
	cash15 := series("2026-01-29", 100, "2027-01-29", 115) // +15%
	daily := func(a1, a2, a3, c1 []Close) map[string][]Close {
		return map[string][]Close{"A000001": a1, "A000002": a2, "A000003": a3, "C000001": c1}
	}
	quotes := map[string]Quote{"A000001": krQuote(40_000), "A000002": krQuote(40_000), "A000003": krQuote(40_000),
		"C000001": krQuote(100_000)}
	none := map[string]float64{}
	for _, tc := range []struct {
		name     string
		daily    map[string][]Close
		quotes   map[string]Quote
		held     map[string]float64
		cost     map[string]float64
		targets  map[string]float64
		leftover float64
		rest     string
	}{
		{name: "the two leaders in equal slots", daily: daily(a, b, c, cash),
			targets: map[string]float64{"A000001": 9, "A000002": 9}, leftover: 30_000},
		{name: "a slot below cash holds the cash ETF", daily: daily(a, b, c, cash15),
			targets: map[string]float64{"A000001": 9, "C000001": 3}, leftover: 90_000},
		{name: "every slot below cash", daily: daily(a, b, c, series("2026-01-29", 100, "2027-01-29", 130)),
			held: map[string]float64{"A000003": 9}, cost: map[string]float64{"A000003": 360_000},
			targets: map[string]float64{"A000003": 0, "C000001": 3}, leftover: 90_000, rest: belowCash},
		{name: "the cash ETF goes once both slots are picks", daily: daily(a, b, c, cash),
			held: map[string]float64{"C000001": 7}, cost: map[string]float64{"C000001": 700_000},
			targets: map[string]float64{"C000001": 0, "A000001": 1}, leftover: 10_000},
		{name: "the cash ETF is trimmed to its slot", daily: daily(a, b, c, cash15),
			held: map[string]float64{"C000001": 7}, cost: map[string]float64{"C000001": 700_000},
			targets: map[string]float64{"C000001": 4, "A000001": 1}, leftover: 10_000},
		{name: "the slots hold", daily: daily(b, a, c, cash),
			held: map[string]float64{"A000001": 9, "A000002": 9}, cost: map[string]float64{"A000001": 350_000, "A000002": 370_000},
			targets: none, leftover: 30_000},
		{name: "a later listing does not compete", daily: daily(a, late, c, cash),
			quotes:  map[string]Quote{"A000001": krQuote(40_000), "A000003": krQuote(40_000), "C000001": krQuote(100_000)},
			targets: map[string]float64{"A000001": 9, "A000003": 9}, leftover: 30_000},
		{name: "no candidate listed by the lookback start", daily: daily(late, late, late, cash),
			targets: none, rest: "no candidate has a close back to the lookback start"},
	} {
		s := Snapshot{Now: seoul(t, "2027-02-03 10:00:00"), Quotes: tc.quotes, Holdings: tc.held, Cost: tc.cost,
			Capital: 750_000, PositionWeight: 1, Daily: tc.daily}
		if s.Quotes == nil {
			s.Quotes = quotes
		}
		if s.Holdings == nil {
			s.Holdings, s.Cost = map[string]float64{}, map[string]float64{}
		}
		got := m.Decide(s)
		checkDecision(t, tc.name, got, tc.targets, tc.leftover, tc.rest, false)
	}
}

// The drift holds a beaten estimate's symbol from the next regular session for 20 sessions, buys only
// in the first two, sells at the end or on a miss, and rests where the reports are missing or stale.
// Only an estimate stored before the release day counts.
func TestEarningsDrift(t *testing.T) {
	d := EarningsDrift{Candidates: []string{"ZZZZ", "YYYY"}, Hold: 20, Entry: 2}
	// stored sets the estimate as fetched at New York time at ("YYYY-MM-DD HH:MM:SS").
	stored := func(e Earnings, at string) Earnings {
		e.EstimateAt = ny(t, at)
		return e
	}
	// known: fetched the evening before the release.
	known := func(e Earnings) Earnings {
		e.EstimateAt = ny(t, e.Date+" 00:00:00").Add(-6*time.Hour - 30*time.Minute)
		return e
	}
	beat := known(Earnings{Symbol: "ZZZZ", Date: "2027-01-26", Timing: "post", Estimate: 1.00, EPS: 1.10})
	other := known(Earnings{Symbol: "YYYY", Date: "2027-01-21", Timing: "pre", Estimate: 2.00, EPS: 1.90})
	unstored := beat
	unstored.Estimate, unstored.EstimateAt = 0, time.Time{}
	none := map[string]float64{}
	held := map[string]float64{"ZZZZ": 1}
	cost := map[string]float64{"ZZZZ": 28_000}
	for _, tc := range []struct {
		name     string
		d        EarningsDrift
		now      string
		reports  []Earnings
		price    float64
		held     map[string]float64
		cost     map[string]float64
		usdkrw   float64
		targets  map[string]float64
		leftover float64
		rest     string
		partial  bool
	}{
		{name: "the release day itself is before the span", d: d, now: "2027-01-26 17:00:00", reports: []Earnings{beat, other},
			targets: none},
		{name: "buys in the first session after a release after the close", d: d, now: "2027-01-27 10:00:00",
			reports: []Earnings{beat, other}, targets: map[string]float64{"ZZZZ": 1}, leftover: 22_000},
		{name: "a release before the open starts that day", d: d, now: "2027-01-26 10:00:00",
			reports: []Earnings{known(Earnings{Symbol: "ZZZZ", Date: "2027-01-26", Timing: "pre", Estimate: 1, EPS: 1.1}), other},
			targets: map[string]float64{"ZZZZ": 1}, leftover: 22_000},
		{name: "no estimate stored before the release: no beat, named", d: d, now: "2027-01-27 10:00:00",
			reports: []Earnings{unstored, other}, targets: none,
			rest: "1 of 2 candidates' latest reports have no estimate stored before the release"},
		{name: "an estimate fetched on the release day does not count", d: d, now: "2027-01-27 10:00:00",
			reports: []Earnings{stored(beat, "2027-01-26 08:00:00"), other}, targets: none,
			rest: "1 of 2 candidates' latest reports have no estimate stored before the release"},
		{name: "a position whose new report has no stored estimate ends", d: d, now: "2027-01-28 10:00:00", held: held, cost: cost,
			reports: []Earnings{unstored, other}, targets: map[string]float64{"ZZZZ": 0},
			rest: "1 of 2 candidates' latest reports have no estimate stored before the release"},
		{name: "second session still buys", d: d, now: "2027-01-28 10:00:00", reports: []Earnings{beat, other},
			targets: map[string]float64{"ZZZZ": 1}, leftover: 22_000},
		{name: "third session holds and buys nothing", d: d, now: "2027-01-29 10:00:00", reports: []Earnings{beat, other},
			targets: none, leftover: 50_000},
		// Jan 27 to Feb 24 are the 20 sessions (Feb 15 is a NYSE holiday).
		{name: "held through the twentieth session", d: d, now: "2027-02-24 10:00:00", reports: []Earnings{beat, other}, held: held,
			cost: cost, targets: none, leftover: 22_000},
		{name: "the session after the span sells", d: d, now: "2027-02-25 10:00:00", reports: []Earnings{beat, other},
			held: held, cost: cost, targets: map[string]float64{"ZZZZ": 0}},
		{name: "a miss sells", d: d, now: "2027-01-29 10:00:00", held: held, cost: cost,
			reports: []Earnings{known(Earnings{Symbol: "ZZZZ", Date: "2027-01-26", Timing: "post", Estimate: 1, EPS: 0.9}), other},
			targets: map[string]float64{"ZZZZ": 0}},
		{name: "a tiny estimate is no beat", d: d, now: "2027-01-27 10:00:00",
			reports: []Earnings{known(Earnings{Symbol: "ZZZZ", Date: "2027-01-26", Timing: "post", Estimate: 0.005, EPS: 0.5}), other},
			targets: none},
		{name: "a share over the position budget is all leftover", d: d, now: "2027-01-27 10:00:00", reports: []Earnings{beat, other},
			price: 50, targets: none, leftover: 50_000},
		{name: "a candidate without reports is named", d: d, now: "2027-01-27 10:00:00", reports: []Earnings{beat},
			targets: map[string]float64{"ZZZZ": 1}, leftover: 22_000, rest: "1 of 2 candidates lack a fresh earnings report"},
		{name: "no reports: rests and holds still", d: d, now: "2027-01-27 10:00:00", held: held, cost: cost,
			targets: none, rest: "no candidate has a fresh earnings report"},
		{name: "a stale report rests and its expired position ends", d: d, now: "2027-01-27 10:00:00", held: held, cost: cost,
			reports: []Earnings{known(Earnings{Symbol: "ZZZZ", Date: "2026-08-04", Timing: "post", Estimate: 1, EPS: 1.1}),
				known(Earnings{Symbol: "YYYY", Date: "2026-08-04", Timing: "post", Estimate: 1, EPS: 1.1})},
			targets: map[string]float64{"ZZZZ": 0}, rest: "no candidate has a fresh earnings report"},
		{name: "a position no candidate names ends", d: EarningsDrift{Candidates: []string{"YYYY"}, Hold: 20, Entry: 2},
			now: "2027-01-27 10:00:00", reports: []Earnings{other}, held: held, cost: cost, targets: map[string]float64{"ZZZZ": 0}},
		{name: "no candidates", d: EarningsDrift{Hold: 20, Entry: 2}, now: "2027-01-27 10:00:00", targets: none, rest: "no candidates"},
		{name: "no exchange rate", d: d, now: "2027-01-27 10:00:00", reports: []Earnings{beat, other}, usdkrw: -1,
			targets: none, rest: "no quote", partial: true},
	} {
		s := Snapshot{Now: ny(t, tc.now), Quotes: map[string]Quote{"ZZZZ": usQuote(20), "YYYY": usQuote(20)}, Holdings: tc.held,
			Cost: tc.cost, Capital: 250_000, PositionWeight: 0.2, USDKRW: 1_400, Earnings: tc.reports}
		if tc.price > 0 {
			s.Quotes["ZZZZ"] = usQuote(tc.price)
		}
		if tc.usdkrw < 0 {
			s.USDKRW = 0
		}
		if s.Holdings == nil {
			s.Holdings, s.Cost = map[string]float64{}, map[string]float64{}
		}
		checkDecision(t, tc.name, tc.d.Decide(s), tc.targets, tc.leftover, tc.rest, tc.partial)
	}
}

// withJudgment is the mix with the judgment sleeve, a tenth out of the cash sleeve's weight.
const withJudgment = "dca:0.55,cash:0.15,momentum:0.15,drift:0.05,judgment:0.10"

func clearSleeveEnv(t *testing.T) {
	for _, v := range []string{"STOCKS_TRADING_SLEEVES", "STOCKS_TRADING_DCA_SYMBOL", "STOCKS_TRADING_DCA_DAY", "STOCKS_TRADING_DCA_MONTHS",
		"STOCKS_TRADING_DCA_START", "STOCKS_TRADING_CASH_SYMBOL", "STOCKS_TRADING_MOMENTUM_SYMBOLS", "STOCKS_TRADING_MOMENTUM_TOP",
		"STOCKS_TRADING_DRIFT_SYMBOLS", "STOCKS_TRADING_JUDGMENT_SYMBOLS", "STOCKS_TRADING_JUDGMENT_MAX", "STOCKS_TRADING_JUDGMENT_MIN_GRADE",
		"STOCKS_TRADING_JUDGMENT_VETO_DAYS", "STOCKS_TRADING_JUDGMENT_EARNINGS_BEFORE", "STOCKS_TRADING_JUDGMENT_EARNINGS_AFTER",
		"STOCKS_TRADING_MOMENTUM_CREDIT_CUT", "STOCKS_TRADING_MOMENTUM_CREDIT_LEVEL", "STOCKS_TRADING_MOMENTUM_CREDIT_RISE",
		"STOCKS_TRADING_MOMENTUM_FILTER", "STOCKS_TRADING_MOMENTUM_MA_MONTHS", "STOCKS_TRADING_JUDGMENT_UNIVERSE_SIZE",
		"STOCKS_TRADING_JUDGMENT_MIN_TURNOVER", "STOCKS_TRADING_JUDGMENT_REVIEW"} {
		t.Setenv(v, "")
	}
	// The judgment sleeve on the watchlist's candidates, which these tests check; the rule's picks have
	// tests of their own (universe_test.go).
	t.Setenv("STOCKS_TRADING_JUDGMENT_UNIVERSE", "watchlist")
}

// The sleeve mix defaults to the owner's choice and its variables change it; what does not read runs
// no sleeve or leaves a kind out. The judgment sleeve's candidates are the watchlist unless named.
func TestSleevesFromEnv(t *testing.T) {
	watch := []string{"A000009", "XXXX"}
	type sleeve struct {
		id     string
		weight float64
		pw     float64
		sweep  bool
		syms   []string
	}
	for _, tc := range []struct {
		name     string
		env      map[string]string
		want     []sleeve
		problems int
	}{
		{name: "defaults", want: []sleeve{
			{"dca", 0.55, 1, false, []string{"360750"}},
			{"cash", 0.25, 1, true, []string{"153130"}},
			{"momentum", 0.15, 1, false, []string{"069500", "379800", "153130"}},
			{"drift", 0.05, 0.2, false, []string{}},
		}},
		{name: "with the judgment sleeve", env: map[string]string{"STOCKS_TRADING_SLEEVES": withJudgment}, want: []sleeve{
			{"dca", 0.55, 1, false, []string{"360750"}},
			{"cash", 0.15, 1, true, []string{"153130"}},
			{"momentum", 0.15, 1, false, []string{"069500", "379800", "153130"}},
			{"drift", 0.05, 0.2, false, []string{}},
			{"judgment", 0.10, 0.25, false, []string{"A000009", "XXXX"}},
		}},
		{name: "named judgment candidates", env: map[string]string{"STOCKS_TRADING_SLEEVES": "judgment:0.2:0.5",
			"STOCKS_TRADING_JUDGMENT_SYMBOLS": "A000001,ZZZZ"}, want: []sleeve{{"judgment", 0.2, 0.5, false, []string{"A000001", "ZZZZ"}}}},
		{name: "a bad judgment rule leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "cash:0.5,judgment:0.2",
			"STOCKS_TRADING_JUDGMENT_MAX": "0"}, want: []sleeve{{"cash", 0.5, 1, true, []string{"153130"}}}, problems: 1},
		{name: "changed", env: map[string]string{"STOCKS_TRADING_SLEEVES": "cash:0.5, dca:0.3:0.8 drift:0.2",
			"STOCKS_TRADING_DCA_SYMBOL": "A000001", "STOCKS_TRADING_CASH_SYMBOL": "C000001", "STOCKS_TRADING_DRIFT_SYMBOLS": "ZZZZ YYYY",
			"STOCKS_TRADING_DCA_START": "2027-03"},
			want: []sleeve{
				{"cash", 0.5, 1, true, []string{"C000001"}},
				{"dca", 0.3, 0.8, false, []string{"A000001"}},
				{"drift", 0.2, 0.2, false, []string{"ZZZZ", "YYYY"}},
			}},
		{name: "an unknown kind", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.5,swing:0.1"}, problems: 1},
		{name: "weights over 1", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.7,cash:0.4"}, problems: 1},
		{name: "a position weight over 1", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.5:1.5"}, problems: 1},
		{name: "a kind twice", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.2,dca:0.2"}, problems: 1},
		{name: "a bad day leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.5,cash:0.5",
			"STOCKS_TRADING_DCA_DAY": "32"}, want: []sleeve{{"cash", 0.5, 1, true, []string{"153130"}}}, problems: 1},
		{name: "a bad start month leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "dca:0.5",
			"STOCKS_TRADING_DCA_START": "March"}, problems: 1},
		{name: "more picks than candidates leave the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "momentum:0.5",
			"STOCKS_TRADING_MOMENTUM_TOP": "3"}, problems: 1},
		{name: "the cash symbol as a candidate leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "momentum:0.5",
			"STOCKS_TRADING_MOMENTUM_SYMBOLS": "069500,153130"}, problems: 1},
		{name: "a bad credit cut leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "momentum:0.5",
			"STOCKS_TRADING_MOMENTUM_CREDIT_CUT": "1.5"}, problems: 1},
		{name: "an unknown filter leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "momentum:0.5",
			"STOCKS_TRADING_MOMENTUM_FILTER": "sma"}, problems: 1},
		{name: "a moving average past the closes read leaves the kind out", env: map[string]string{"STOCKS_TRADING_SLEEVES": "momentum:0.5",
			"STOCKS_TRADING_MOMENTUM_FILTER": "ma", "STOCKS_TRADING_MOMENTUM_MA_MONTHS": "13"}, problems: 1},
	} {
		clearSleeveEnv(t)
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		got, problems := sleevesFromEnv(watch)
		if len(problems) != tc.problems {
			t.Errorf("%s: problems = %q", tc.name, problems)
		}
		var have []sleeve
		for _, s := range got {
			have = append(have, sleeve{s.ID, s.Weight, s.PositionWeight, s.Sweep, append([]string{}, s.Strategy.Symbols()...)})
		}
		if !reflect.DeepEqual(have, tc.want) {
			t.Errorf("%s: sleeves = %+v, want %+v", tc.name, have, tc.want)
		}
	}
	clearSleeveEnv(t)
	t.Setenv("STOCKS_TRADING_SLEEVES", withJudgment)
	t.Setenv("STOCKS_TRADING_DCA_START", "2027-03")
	t.Setenv("STOCKS_TRADING_DCA_DAY", "15")
	t.Setenv("STOCKS_TRADING_JUDGMENT_MAX", "4")
	t.Setenv("STOCKS_TRADING_JUDGMENT_MIN_GRADE", "2")
	t.Setenv("STOCKS_TRADING_JUDGMENT_VETO_DAYS", "60")
	t.Setenv("STOCKS_TRADING_JUDGMENT_EARNINGS_BEFORE", "5")
	t.Setenv("STOCKS_TRADING_JUDGMENT_EARNINGS_AFTER", "1")
	got, _ := sleevesFromEnv(watch)
	if a := got[0].Strategy.(Accumulate); a.Day != 15 || a.Months != 12 || !a.Start.Equal(seoul(t, "2027-03-01 00:00:00")) {
		t.Fatalf("dca = %+v", a)
	}
	if m := got[2].Strategy.(DualMomentum); m.Top != 1 || m.Credit != (CreditRule{Cut: 0, Level: 5, Rise: 1}) {
		t.Fatalf("momentum = %+v", m)
	}
	want := Judgment{Candidates: watch, Max: 4, MinGrade: 2, VetoDays: 60, Before: 5, After: 1}
	if j := got[4].Strategy.(Judgment); !reflect.DeepEqual(j, want) {
		t.Fatalf("judgment = %+v", j)
	}
	clearSleeveEnv(t)
	t.Setenv("STOCKS_TRADING_SLEEVES", withJudgment)
	got, _ = sleevesFromEnv(watch)
	want = Judgment{Candidates: watch, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}
	if j := got[4].Strategy.(Judgment); !reflect.DeepEqual(j, want) {
		t.Fatalf("the default judgment = %+v", j)
	}
	if got := FilingSymbols(got); !reflect.DeepEqual(got, watch) {
		t.Fatalf("filing symbols = %v", got)
	}
	t.Setenv("STOCKS_TRADING_MOMENTUM_SYMBOLS", "069500 379800 133690")
	t.Setenv("STOCKS_TRADING_MOMENTUM_TOP", "2")
	t.Setenv("STOCKS_TRADING_MOMENTUM_CREDIT_CUT", "0.5")
	t.Setenv("STOCKS_TRADING_MOMENTUM_CREDIT_LEVEL", "4.5")
	t.Setenv("STOCKS_TRADING_MOMENTUM_CREDIT_RISE", "0.75")
	got, _ = sleevesFromEnv(watch)
	if m := got[2].Strategy.(DualMomentum); m.Top != 2 || len(m.Candidates) != 3 || m.Credit != (CreditRule{Cut: 0.5, Level: 4.5, Rise: 0.75}) {
		t.Fatalf("momentum = %+v", m)
	}
	// The trend test is off by default, takes 10 months once named, and a month count alone does not
	// turn it on.
	for _, tc := range []struct {
		filter, months string
		want           TrendRule
	}{
		{"", "", TrendRule{}},
		{"cash", "6", TrendRule{}},
		{"", "6", TrendRule{}},
		{"ma", "", TrendRule{Months: 10}},
		{"both", "6", TrendRule{Months: 6, Both: true}},
	} {
		t.Setenv("STOCKS_TRADING_MOMENTUM_FILTER", tc.filter)
		t.Setenv("STOCKS_TRADING_MOMENTUM_MA_MONTHS", tc.months)
		got, problems := sleevesFromEnv(watch)
		if m := got[2].Strategy.(DualMomentum); len(problems) != 0 || m.Trend != tc.want {
			t.Errorf("filter %q months %q: trend %+v, problems %q, want %+v", tc.filter, tc.months, m.Trend, problems, tc.want)
		}
	}
}

// leftover is a test strategy that holds a symbol and reports a leftover.
type leftover struct {
	*fixedTargets
	left    float64
	partial bool
}

func (l *leftover) Decide(s Snapshot) Decision {
	d := l.fixedTargets.Decide(s)
	d.Leftover, d.Partial = l.left, l.partial
	return d
}

// The sweep sleeve's capital takes the other sleeves' leftovers, and waits while one of them lacks an
// input; an order over the order amount limit goes in parts.
func TestEngineSweepsLeftoversAndSplitsOrders(t *testing.T) {
	ctx := context.Background()
	core := &leftover{fixedTargets: hold("A000001", 2), left: 200_000, partial: true}
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: core},
		Sleeve{ID: "cash", Weight: 0.1, Strategy: Park{Symbol: "A000002"}, PositionWeight: 1, Sweep: true})
	r.at("2026-12-21 10:00:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 50_000, time.Second)
	r.tick()
	r.resume()
	r.at("2026-12-21 10:01:00")
	r.quote("A000001", 10_000, time.Second)
	r.quote("A000002", 50_000, time.Second)
	r.tick()
	if got := r.intents(); len(got) != 1 || got[0].Symbol != "A000001" {
		t.Fatalf("the sweep sleeve ran beside a partial sleeve: %+v", got)
	}

	core.partial = false
	r.at("2026-12-21 10:02:00")
	r.quote("A000001", 9_990, time.Second)
	r.quote("A000002", 50_000, time.Second)
	r.tick()
	got := r.intents()
	if len(got) != 2 || got[1].Sleeve != "cash" || got[1].Quantity != 10 || got[1].State != StateAccepted {
		t.Fatalf("the sweep sleeve's first part = %+v", got)
	}
	signals, err := r.ledger.Signals(ctx, r.clock, r.clock.Add(time.Second))
	if err != nil || len(signals) != 1 || signals[0].Target != 14 || signals[0].Strategy != "park" {
		t.Fatalf("signals = %+v, %v", signals, err)
	}
	var v RiskVerdict
	if err := json.Unmarshal(got[1].Risk, &v); err != nil || v.Outcome != RiskPass {
		t.Fatalf("risk = %s", got[1].Risk)
	}
}

// A sleeve's own position weight replaces the account's either way, and its row still tightens it.
func TestSleevePositionWeight(t *testing.T) {
	account := Limits{LimitCapitalKRW: 5_000_000, LimitPositionWeight: 0.6}
	for _, tc := range []struct {
		pw    float64
		saved []Limit
		want  float64
	}{
		{0, nil, 0.6},
		{1, nil, 1},
		{0.2, nil, 0.2},
		{0.2, []Limit{{Sleeve: "drift", Key: LimitPositionWeight, Value: 0.1}}, 0.1},
		{0.2, []Limit{{Sleeve: "drift", Key: LimitPositionWeight, Value: 0.5}}, 0.2},
	} {
		if got := SleeveLimits(account, "drift", 0.05, tc.pw, tc.saved)[LimitPositionWeight]; got != tc.want {
			t.Errorf("position weight %v with %v = %v, want %v", tc.pw, tc.saved, got, tc.want)
		}
	}
	if _, ok := SleeveLimits(Limits{LimitCapitalKRW: 1}, "drift", 1, 0.2, nil)[LimitPositionWeight]; ok {
		t.Error("a sleeve position weight without the account's")
	}
}
