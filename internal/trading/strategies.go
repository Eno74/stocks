package trading

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The strategies of the first sleeve mix (docs/trading.md 9): monthly accumulation of a broad stock
// ETF, a cash sleeve parked in a won ultra-short bond ETF, dual momentum among domestic listings of
// stock, gold and bond ETFs, and the drift after an earnings surprise. Each buys at cost up to a won budget, so a price
// move never makes it trade on its own, and sells only when its rule says so.

const (
	// dailySpan is how far back the engine reads daily closes: a 12-month lookback from the latest month
	// end, with room for holidays.
	dailySpan = 14 * 31 * 24 * time.Hour
	// momentumLookbackSlack is how much older than the lookback date its close may be (holidays).
	momentumLookbackSlack = 10
	// driftStaleDays: a candidate whose newest stored report is older than this has likely had a newer
	// release the store lacks.
	driftStaleDays = 120
	// minEstimate is the smallest estimate (in dollars) a surprise is measured against.
	minEstimate = 0.01
	// creditLagDays: the dual momentum's credit rule reads the high-yield spread dated at least this
	// many days before the month end. FRED posts a day's spread on the next US weekday and the server
	// stores it at 08:00 Seoul after that (storedFrom), so such a reading is stored before the new
	// month's first KRX session whatever the weekday, and the engine and a backtest read the same one.
	creditLagDays = 4
	// creditStaleDays: a latest reading older than this before the month end is no reading.
	creditStaleDays = 14
	// creditChangeDays: the change is against the last reading at least this many days earlier, as in
	// the market weather.
	creditChangeDays = 30
)

// wonPrice is one share of symbol in won at its quote (and the USD/KRW rate for a dollar symbol).
func (s Snapshot) wonPrice(symbol string) (float64, bool) {
	q, ok := s.Quotes[symbol]
	if !ok || !(q.Price > 0) {
		return 0, false
	}
	fx := wonPer(q.Currency, s.USDKRW)
	if !(fx > 0) {
		return 0, false
	}
	return q.Price * fx, true
}

// sleeveCost is the won cost of every holding of the sleeve.
func (s Snapshot) sleeveCost() float64 {
	sum := 0.0
	for _, c := range s.Cost {
		sum += c
	}
	return sum
}

// topUp buys symbol up to budget won at cost, within the sleeve's position cap at market value: the
// target is the shares held plus the whole shares the room buys, nil when not one share fits. leftover
// is the won of the room whole shares leave unbought. ok is false without a quote (or rate) of symbol.
func topUp(s Snapshot, symbol string, budget float64, evidence map[string]float64) (t *Target, leftover float64, ok bool) {
	price, ok := s.wonPrice(symbol)
	if !ok {
		return nil, 0, false
	}
	held, whole := s.Holdings[symbol], s.Capital
	if s.Equity > 0 {
		whole = s.Equity
	}
	room := math.Min(budget-s.Cost[symbol], s.PositionWeight*whole-held*price)
	if room <= 0 {
		return nil, 0, true
	}
	add := math.Floor(room / price)
	leftover = room - add*price
	if add < 1 {
		return nil, leftover, true
	}
	evidence["budget_krw"], evidence["cost_krw"], evidence["price_krw"] = budget, s.Cost[symbol], price
	return &Target{Symbol: symbol, Kind: TargetQuantity, Value: held + add, Evidence: evidence}, leftover, true
}

// sell is the target that sells all of symbol.
func sell(symbol string, evidence map[string]float64) Target {
	return Target{Symbol: symbol, Kind: TargetQuantity, Value: 0, Evidence: evidence}
}

// sellOthers are the targets that sell every holding keep does not name: a position the strategy's
// configuration no longer names ends.
func sellOthers(s Snapshot, keep map[string]bool) []Target {
	var out []Target
	for symbol, held := range s.Holdings {
		if held > 0 && !keep[symbol] {
			out = append(out, sell(symbol, map[string]float64{}))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Symbol < out[j].Symbol })
	return out
}

// Accumulate buys Symbol every month (정기 적립): the sleeve's capital is spread over Months
// installments, one due on Day of each month from the start month on (the month's last day when it is
// shorter; in the start month not before the start). On and after a due day it buys up to the
// installments due so far at cost, so an installment missed while the market or the server was closed
// is bought at the next chance and what whole shares leave over is the leftover. It never sells.
type Accumulate struct {
	Symbol string
	Day    int
	Months int
	// Start is the first installment's month; zero: the month the engine first ran (Snapshot.Started),
	// counted from that moment.
	Start time.Time
}

func (a Accumulate) Name() string      { return "accumulate" }
func (a Accumulate) Version() int      { return 1 }
func (a Accumulate) Symbols() []string { return []string{a.Symbol} }

// installments is how many installments are due at now (Seoul dates), at most Months.
func (a Accumulate) installments(start, now time.Time) int {
	start, now = start.In(shared.Seoul), now.In(shared.Seoul)
	k := 0
	for m := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, shared.Seoul); !m.After(now) && k < a.Months; m = m.AddDate(0, 1, 0) {
		if !now.Before(a.dueIn(start, m)) {
			k++
		}
	}
	return k
}

// dueIn is when the installment of the month that begins at m (Seoul) is due: Day of the month (its
// last day when it is shorter), not before start.
func (a Accumulate) dueIn(start, m time.Time) time.Time {
	last := m.AddDate(0, 1, -1).Day()
	due := time.Date(m.Year(), m.Month(), min(max(a.Day, 1), last), 0, 0, 0, 0, shared.Seoul)
	if due.Before(start) {
		return start
	}
	return due
}

// start is the first installment's month as of s.
func (a Accumulate) start(s Snapshot) time.Time {
	if a.Start.IsZero() {
		return s.Started
	}
	return a.Start
}

// due is when the next installment after s.Now is due; zero once all Months are due or without a start.
func (a Accumulate) due(s Snapshot) time.Time {
	start := a.start(s)
	if start.IsZero() {
		return time.Time{}
	}
	start = start.In(shared.Seoul)
	m := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, shared.Seoul)
	for range a.Months {
		if due := a.dueIn(start, m); s.Now.Before(due) {
			return due
		}
		m = m.AddDate(0, 1, 0)
	}
	return time.Time{}
}

func (a Accumulate) Decide(s Snapshot) Decision {
	start := a.start(s)
	if start.IsZero() || a.Months < 1 {
		return Decision{Rest: "no start month or installment count"}
	}
	k := a.installments(start, s.Now)
	if k == 0 {
		return Decision{Rest: "before the first installment"}
	}
	goal := s.Capital * float64(k) / float64(a.Months)
	ev := map[string]float64{"installment": float64(k), "months": float64(a.Months), "goal_krw": goal}
	t, leftover, ok := topUp(s, a.Symbol, goal-(s.sleeveCost()-s.Cost[a.Symbol]), ev)
	if !ok {
		return Decision{Rest: "no quote", Partial: true}
	}
	d := Decision{Leftover: leftover}
	if t != nil {
		d.Targets = []Target{*t}
	}
	return d
}

// Park keeps the cash sleeve in Symbol, a won ultra-short bond ETF (현금·초단기채): it buys up to the
// sleeve's capital at cost (its weight plus the other sleeves' leftovers) and sells whole shares once
// its cost is over that by at least one share at average cost. It is the sweep sleeve, so it reports
// no leftover of its own.
type Park struct{ Symbol string }

func (p Park) Name() string      { return "park" }
func (p Park) Version() int      { return 1 }
func (p Park) Symbols() []string { return []string{p.Symbol} }

func (p Park) Decide(s Snapshot) Decision {
	budget := s.Capital - (s.sleeveCost() - s.Cost[p.Symbol])
	held, cost := s.Holdings[p.Symbol], s.Cost[p.Symbol]
	ev := map[string]float64{"capital_krw": s.Capital}
	if held > 0 && cost > budget {
		over := math.Floor((cost - budget) / (cost / held))
		if over < 1 {
			return Decision{}
		}
		ev["budget_krw"], ev["cost_krw"] = budget, cost
		return Decision{Targets: []Target{{Symbol: p.Symbol, Kind: TargetQuantity, Value: held - over, Evidence: ev}}}
	}
	t, _, ok := topUp(s, p.Symbol, budget, ev)
	if !ok {
		return Decision{Rest: "no quote", Partial: true}
	}
	if t == nil {
		return Decision{}
	}
	return Decision{Targets: []Target{*t}}
}

// DualMomentum holds the Top of Candidates with the highest total return in won over the Months before
// the latest month end (KRX's last session of the month before now), each in an equal slot of the
// sleeve's capital (상대 모멘텀 상위 N개 균등). A slot whose candidate's return is not above Cash's over
// the same span (the cash return, 절대 모멘텀) holds Cash, the cash ETF, instead. The signal holds for
// the month: it buys the picks up to their slots at cost, sells the candidates it does not pick, and
// trims Cash to its slots. Only candidates with a close on or before the lookback's start compete (a
// later listing, or one whose history is not collected yet, is left out), so a backtest never ranks an
// ETF before it existed; with none left it holds still. The returns come from total-return daily
// closes; candidates must be priced in won (a domestic listing of a foreign index carries the exchange
// rate in its price), as no USD/KRW history is stored. Without the month end's close or the lookback's
// of a competing candidate or of Cash it holds still.
type DualMomentum struct {
	Candidates []string
	Cash       string
	Months     int
	Top        int
	// Credit cuts the picks' new buying under credit stress; the zero value never cuts.
	Credit CreditRule
	// Trend tests a pick against its moving average; the zero value keeps the cash test alone.
	Trend TrendRule
}

// TrendRule is the dual momentum's trend test of a pick (docs/trading.md 9): with Months set, a slot
// holds its pick only when the pick's month-end close is above the mean of its last Months month-end
// closes (movingAverage), in place of the cash test (절대 모멘텀), or with Both as well as it. The
// ranking is the same. Months 0 (the zero value) keeps the cash test alone.
type TrendRule struct {
	Months int
	Both   bool
}

// movingAverage is the close of closes on end exactly and the mean of the month-end closes of the
// months months ending with end's month: end's close and the last close of each month before it. ok is
// false without end's close or when a month has none.
func movingAverage(closes []Close, end time.Time, months int) (last, mean float64, ok bool) {
	endDate := end.Format(shared.DateLayout)
	month := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC)
	key := month.Format("2006-01")
	var sum float64
	n := 0
	for i := len(closes) - 1; i >= 0 && n < months; i-- {
		c := closes[i]
		if c.Date > endDate || c.Date[:7] > key {
			continue
		}
		if c.Date[:7] != key || !(c.Close > 0) || (n == 0 && c.Date != endDate) {
			return 0, 0, false
		}
		if n == 0 {
			last = c.Close
		}
		sum += c.Close
		n++
		month = month.AddDate(0, -1, 0)
		key = month.Format("2006-01")
	}
	if n < months {
		return 0, 0, false
	}
	return last, sum / float64(months), true
}

// CreditRule is the dual momentum's cut of new risk under credit stress (docs/trading.md 9): when the
// high-yield spread read before the month end (stress) is above Level, or rose by Rise or more
// over creditChangeDays, each pick's slot is bought only up to 1 - Cut of it and the rest of the slot
// holds the cash ETF. What a pick already holds above that stays: sales follow the momentum rules
// alone. Without a reading it does not cut. Cut 0 (the zero value) never cuts.
type CreditRule struct {
	Cut, Level, Rise float64
}

// creditReading is the spread the credit rule judged at a month end.
type creditReading struct {
	date          string
	value, change float64
	stress        bool
}

// stress reads the spread of points (oldest first) for the month end end: the latest reading dated
// creditLagDays or more before end, and no more than creditStaleDays before end, its change from the
// latest reading creditChangeDays or more before it, and whether either crosses c's thresholds. ok is
// false without both readings.
func (c CreditRule) stress(points []Observation, end time.Time) (creditReading, bool) {
	upTo := end.AddDate(0, 0, -creditLagDays).Format(shared.DateLayout)
	i := sort.Search(len(points), func(i int) bool { return points[i].Date > upTo }) - 1
	if i < 0 || points[i].Date < end.AddDate(0, 0, -creditStaleDays).Format(shared.DateLayout) {
		return creditReading{}, false
	}
	last := points[i]
	d, err := time.Parse(shared.DateLayout, last.Date)
	if err != nil {
		return creditReading{}, false
	}
	before := d.AddDate(0, 0, -creditChangeDays).Format(shared.DateLayout)
	j := sort.Search(i, func(j int) bool { return points[j].Date > before }) - 1
	if j < 0 {
		return creditReading{}, false
	}
	r := creditReading{date: last.Date, value: last.Value, change: last.Value - points[j].Value}
	r.stress = r.value > c.Level || r.change >= c.Rise
	return r, true
}

// CreditStress reports the month ends of the KRX sessions from from to to (Seoul dates, inclusive)
// whose spread in points crosses the thresholds of rule, and the ones without a reading: what the
// credit rule of a dual momentum judged in a run over that span (a session's month end is the last one
// before its month). sessions reports whether KRX had a session on a Seoul date.
func CreditStress(rule CreditRule, points []Observation, from, to time.Time, sessions func(time.Time) bool) (stressed, unread []string) {
	cal := Calendar(func(market string, day time.Time) bool { return market == "KR" && sessions(day) })
	seen := map[string]bool{}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		if !sessions(day) {
			continue
		}
		end, ok := monthEnd(cal, day)
		key := end.Format(shared.DateLayout)
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		switch r, ok := rule.stress(points, end); {
		case !ok:
			unread = append(unread, key)
		case r.stress:
			stressed = append(stressed, key)
		}
	}
	return stressed, unread
}

func (m DualMomentum) Name() string { return "dual_momentum" }

// due is when the month-end signal changes next: the first of the next Seoul month.
func (m DualMomentum) due(s Snapshot) time.Time { return nextMonth(s.Now) }

// nextMonth is the first of the Seoul month after now's.
func nextMonth(now time.Time) time.Time {
	l := now.In(shared.Seoul)
	return time.Date(l.Year(), l.Month()+1, 1, 0, 0, 0, 0, shared.Seoul)
}

// Version is 2, plus 1 with the credit rule on and 2 with the trend test in place of the cash test or
// 4 with both tests: each buys differently, so their signals stay apart.
func (m DualMomentum) Version() int {
	v := 2
	if m.Credit.Cut > 0 {
		v++
	}
	switch {
	case m.Trend.Months > 0 && m.Trend.Both:
		v += 4
	case m.Trend.Months > 0:
		v += 2
	}
	return v
}
func (m DualMomentum) Symbols() []string {
	return append(append([]string{}, m.Candidates...), m.Cash)
}

// monthEnd is the date of KRX's last session in cal before the Seoul month of now; ok is false when the
// calendar has none in the month before.
func monthEnd(cal Calendar, now time.Time) (time.Time, bool) {
	local := now.In(shared.Seoul)
	day := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, shared.Seoul)
	for range 31 {
		day = day.AddDate(0, 0, -1)
		if cal.on("KR", day) {
			return day, true
		}
	}
	return time.Time{}, false
}

// totalReturn is closes' return from the last close on or before from (no more than
// momentumLookbackSlack days earlier) to the close on end exactly.
func totalReturn(closes []Close, from, end time.Time) (float64, bool) {
	endDate, fromDate := end.Format(shared.DateLayout), from.Format(shared.DateLayout)
	earliest := from.AddDate(0, 0, -momentumLookbackSlack).Format(shared.DateLayout)
	var first, last *Close
	for i := range closes {
		c := &closes[i]
		if c.Date <= fromDate && c.Date >= earliest {
			first = c
		}
		if c.Date == endDate {
			last = c
		}
	}
	if first == nil || last == nil || !(first.Close > 0) || !(last.Close > 0) {
		return 0, false
	}
	return last.Close/first.Close - 1, true
}

// listedBy reports whether closes has one on or before from: the symbol traded at the lookback's start.
func listedBy(closes []Close, from time.Time) bool {
	return len(closes) > 0 && closes[0].Date <= from.Format(shared.DateLayout)
}

func (m DualMomentum) Decide(s Snapshot) Decision {
	if len(m.Candidates) == 0 || m.Cash == "" || m.Months < 1 || m.Top < 1 {
		return Decision{Rest: "no candidates, cash symbol or number of picks"}
	}
	end, ok := monthEnd(s.Calendar, s.Now)
	if !ok {
		return Decision{Rest: "the calendar has no KRX session in the month before"}
	}
	from := end.AddDate(0, -m.Months, 0)
	ev := map[string]float64{"month_end": float64(end.Year()*10000 + int(end.Month())*100 + end.Day())}
	cash, ok := totalReturn(s.Daily[m.Cash], from, end)
	if !ok {
		return Decision{Rest: "no month-end or lookback close of the cash symbol"}
	}
	ev["cash_return"] = cash
	type ranked struct {
		symbol string
		ret    float64
	}
	var field []ranked
	for _, c := range m.Candidates {
		if !listedBy(s.Daily[c], from) {
			continue
		}
		q, ok := s.Quotes[c]
		if !ok {
			return Decision{Rest: "no quote", Partial: true}
		}
		if q.Currency != "KRW" {
			return Decision{Rest: "a candidate is not priced in won and no USD/KRW history is stored"}
		}
		r, ok := totalReturn(s.Daily[c], from, end)
		if !ok {
			return Decision{Rest: "no month-end or lookback close of a candidate"}
		}
		ev["return_"+c] = r
		field = append(field, ranked{c, r})
	}
	if len(field) == 0 {
		return Decision{Rest: "no candidate has a close back to the lookback start"}
	}
	ev["candidates"] = float64(len(field))
	// The configured order breaks ties.
	sort.SliceStable(field, func(i, j int) bool { return field[i].ret > field[j].ret })
	var picks []string
	picked := map[string]bool{}
	for _, f := range field[:min(m.Top, len(field))] {
		pass := f.ret > cash
		if m.Trend.Months > 0 {
			last, mean, ok := movingAverage(s.Daily[f.symbol], end, m.Trend.Months)
			if !ok {
				return Decision{Rest: "no month-end close of a pick for its moving average"}
			}
			ev["ma_gap_"+f.symbol] = last/mean - 1
			pass = last > mean && (pass || !m.Trend.Both)
		}
		if pass {
			picks = append(picks, f.symbol)
			picked[f.symbol] = true
		}
	}
	var d Decision
	if len(picks) == 0 {
		switch {
		case m.Trend.Months > 0 && m.Trend.Both:
			d.Rest = "the best candidate is not above both cash and its moving average: every slot holds the cash symbol"
		case m.Trend.Months > 0:
			d.Rest = "the best candidate is not above its moving average: every slot holds the cash symbol"
		default:
			d.Rest = "the best candidate's return is not above cash: every slot holds the cash symbol"
		}
	}
	keepOf := 1.0 // the part of a pick's slot it buys up to
	if m.Credit.Cut > 0 {
		r, ok := m.Credit.stress(s.HighYield, end)
		switch {
		case !ok:
			ev["hy_stress"] = -1
			if d.Rest == "" {
				d.Rest = "no high-yield spread read before the month end: new buys are not cut"
			}
		case r.stress:
			ev["hy_stress"] = 1
			keepOf = 1 - m.Credit.Cut
			if d.Rest == "" && len(picks) > 0 {
				d.Rest = "the high-yield spread is under stress: the picks' new buys are cut and the rest holds the cash symbol"
			}
		default:
			ev["hy_stress"] = 0
		}
		if ok {
			date, _ := time.Parse(shared.DateLayout, r.date)
			ev["hy_spread"], ev["hy_change"] = r.value, r.change
			ev["hy_date"] = float64(date.Year()*10000 + int(date.Month())*100 + date.Day())
		}
	}
	keep := map[string]bool{m.Cash: true}
	for _, c := range m.Candidates {
		keep[c] = true
		if !picked[c] && s.Holdings[c] > 0 {
			d.Targets = append(d.Targets, sell(c, ev))
		}
	}
	d.Targets = append(d.Targets, sellOthers(s, keep)...)
	slot := s.Capital / float64(m.Top)
	// Cash holds the slots without a pick and what the credit rule cuts off a pick's slot: the slot less
	// the larger of the pick's budget and its cost (a pick held above its budget is not sold down).
	parked := slot * float64(m.Top-len(picks))
	for _, p := range picks {
		parked += slot - math.Max(slot*keepOf, math.Min(s.Cost[p], slot))
	}
	ev["picks"] = float64(len(picks))
	if held, cost := s.Holdings[m.Cash], s.Cost[m.Cash]; held > 0 && cost > parked {
		// Trim Cash to its part in whole shares at average cost; all of it when it has none.
		over := held
		if parked > 0 {
			over = math.Floor((cost - parked) / (cost / held))
		}
		if over >= 1 {
			d.Targets = append(d.Targets, Target{Symbol: m.Cash, Kind: TargetQuantity, Value: held - over, Evidence: ev})
		}
	}
	// Buys are in rank order and then Cash, within the capital the sleeve's holdings leave (a sale of
	// this decision frees its part once it fills).
	room := s.Capital - s.sleeveCost()
	buys := picks
	if parked > 0 {
		buys = append(slices.Clone(picks), m.Cash)
	}
	for _, symbol := range buys {
		want := slot * keepOf
		if symbol == m.Cash {
			want = parked
		}
		t, leftover, ok := topUp(s, symbol, math.Min(want, s.Cost[symbol]+math.Max(0, room)), maps.Clone(ev))
		if !ok {
			return Decision{Rest: "no quote", Partial: true}
		}
		if t != nil {
			price, _ := s.wonPrice(symbol)
			room -= (t.Value - s.Holdings[symbol]) * price
			d.Targets = append(d.Targets, *t)
		}
		d.Leftover += leftover
	}
	// Slots cut short by the room share what is left of it: count it once.
	d.Leftover = math.Min(d.Leftover, math.Max(0, room))
	return d
}

// EarningsDrift holds a candidate whose latest reported EPS beat the analysts' mean estimate for Hold
// NYSE sessions from the first regular session after the release (실적 발표 뒤 드리프트): the same day's
// session for a release before the open, the next one otherwise. It buys only in the first Entry
// sessions of that span (a later first sight of the data is not chased), up to PositionWeight of the
// sleeve per symbol at cost, and sells when the span ends. Only the stored reports are read, and only
// an estimate fetched before the release day (estimateKnown) counts: a report without one is no beat,
// so it buys nothing and ends a position, and is named in Rest. A candidate without a report, or whose
// newest is over driftStaleDays old, is left out and named in Rest; a position whose symbol has no
// report at all is held still.
type EarningsDrift struct {
	Candidates []string
	Hold       int
	Entry      int
}

func (e EarningsDrift) Name() string { return "earnings_drift" }

// Version 2: the surprise is measured only against the estimate stored before the release.
func (e EarningsDrift) Version() int      { return 2 }
func (e EarningsDrift) Symbols() []string { return append([]string{}, e.Candidates...) }

// driftWindow is the index at now of the NYSE session in cal of the span that starts after r (the
// session of today, or the next one when today has none): -1 before the span, ok false when the
// calendar cannot place the start.
func driftWindow(cal Calendar, r Earnings, now time.Time) (int, bool) {
	date, err := time.ParseInLocation(shared.DateLayout, r.Date, shared.NewYork)
	if err != nil {
		return 0, false
	}
	start := date
	if r.Timing != "pre" {
		start = start.AddDate(0, 0, 1)
	}
	found := false
	for range 10 {
		if cal.on("US", start) {
			found = true
			break
		}
		start = start.AddDate(0, 0, 1)
	}
	if !found {
		return 0, false
	}
	local := now.In(shared.NewYork)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shared.NewYork)
	if today.Before(start) {
		return -1, true
	}
	n := 0
	for d := start; d.Before(today) && n <= 2*driftStaleDays; d = d.AddDate(0, 0, 1) {
		if cal.on("US", d) {
			n++
		}
	}
	return n, true
}

func (e EarningsDrift) Decide(s Snapshot) Decision {
	var d Decision
	latest := map[string]Earnings{}
	for _, r := range s.Earnings {
		if l, ok := latest[r.Symbol]; !ok || r.Date > l.Date {
			latest[r.Symbol] = r
		}
	}
	staleBefore := s.Now.In(shared.NewYork).AddDate(0, 0, -driftStaleDays).Format(shared.DateLayout)
	candidate := map[string]bool{}
	missing, unknown := 0, 0
	room := s.Capital - s.sleeveCost()
	perSymbol := s.PositionWeight * s.Capital
	for _, c := range e.Candidates {
		candidate[c] = true
		r, ok := latest[c]
		if !ok || r.Date < staleBefore {
			missing++
		}
		if !ok {
			continue
		}
		known := estimateKnown(r)
		if !known && r.Date >= staleBefore {
			unknown++
		}
		idx, placed := driftWindow(s.Calendar, r, s.Now)
		beat := known && math.Abs(r.Estimate) >= minEstimate && r.EPS > r.Estimate
		active := placed && beat && idx >= 0 && idx < e.Hold
		if !active {
			if s.Holdings[c] > 0 && placed && idx >= 0 {
				d.Targets = append(d.Targets, sell(c, map[string]float64{"session": float64(idx)}))
			}
			continue
		}
		ev := map[string]float64{"session": float64(idx), "estimate": r.Estimate, "eps": r.EPS,
			"surprise": (r.EPS - r.Estimate) / math.Abs(r.Estimate)}
		if idx >= e.Entry {
			d.Leftover += math.Max(0, perSymbol-s.Cost[c])
			continue
		}
		budget := math.Min(perSymbol, s.Cost[c]+math.Max(0, room))
		t, leftover, ok := topUp(s, c, budget, ev)
		if !ok {
			return Decision{Rest: "no quote", Partial: true}
		}
		d.Leftover += leftover
		if t != nil {
			d.Targets = append(d.Targets, *t)
			price, _ := s.wonPrice(c)
			room -= (t.Value - s.Holdings[c]) * price
		}
	}
	d.Targets = append(d.Targets, sellOthers(s, candidate)...)
	var rest []string
	switch {
	case len(e.Candidates) == 0:
		rest = append(rest, "no candidates")
	case missing == len(e.Candidates):
		rest = append(rest, "no candidate has a fresh earnings report")
	case missing > 0:
		rest = append(rest, fmt.Sprintf("%d of %d candidates lack a fresh earnings report", missing, len(e.Candidates)))
	}
	if unknown > 0 {
		rest = append(rest, fmt.Sprintf("%d of %d candidates' latest reports have no estimate stored before the release",
			unknown, len(e.Candidates)))
	}
	d.Rest = strings.Join(rest, "; ")
	return d
}

// parseYearMonth reads 'YYYY-MM' as the first of that month in Seoul.
func parseYearMonth(v string) (time.Time, error) {
	return time.ParseInLocation("2006-01", strings.TrimSpace(v), shared.Seoul)
}

// parseDay reads a day of the month, 1 to 31.
func parseDay(v string) (int, bool) {
	d, err := strconv.Atoi(strings.TrimSpace(v))
	return d, err == nil && d >= 1 && d <= 31
}
