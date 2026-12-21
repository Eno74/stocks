package trading

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

const (
	// gradeSpan is how far back the engine reads stored grades: the month since the latest month end,
	// with room for gradeSlack.
	gradeSpan = 60 * 24 * time.Hour
	// gradeSlack is how many days before the month end a candidate's grade may be dated (holidays).
	gradeSlack = 10
	// noticeSpan is how far back the engine reads notices: the releases of a year, which the next ones
	// are expected from, and the longest veto.
	noticeSpan = 400 * 24 * time.Hour
	// filingsFresh is how old the read of a candidate's filings may be when it is entered.
	filingsFresh = 24 * time.Hour
	// releaseCycle is how many days after a results release the next year's is expected (52 weeks), and
	// releaseGap how many days around that date a release or an announced date stands for it: the
	// projection of the stock events.
	releaseCycle = 364
	releaseGap   = 30
)

// Stocks holds the best-graded stocks of Candidates (종목 판단): once a month it ranks them by the
// composite grade stored before the latest month end (KRX's last session of the month before now;
// each candidate's newest grade dated before that day, at most gradeSlack days earlier, so both
// markets' grades of the signal are stored before the month starts and no later grade moves it) and
// picks the first Max whose grade is MinGrade or better. A pick is bought at cost up to its share of
// the sleeve's capital, 1/Max of it and at most PositionWeight; a ranked holding that is no pick is
// sold; nothing else trades in the month. A pick held in no share whose one share costs more than its
// share buys one share, best rank first, once the other picks took their shares, when the share fits
// in what is left of the sleeve's capital (less the vetoed picks' shares and the leftover) and under
// PositionWeight.
//
// A veto blocks only the entry of a pick, never its place in the ranking or a sale: an adverse filing
// (a Notice of an adverse kind) in the last VetoDays days, a results release in the last After days or
// one due within Before days (announced, or expected a year after the last one while this year's is
// not out), a quote that is suspended or under a buy warning, and filings that were not read within
// filingsFresh or do not reach back VetoDays. Its money waits in the sleeve as won.
//
// A candidate ranks only with a grade of the signal and with stored filings of a company (an ETF or a
// fund has none). A holding that does not rank (its grade or its filings are missing) is held still,
// and so is every holding while no candidate ranks: a missing input never sells. Only a holding
// Candidates no longer names is sold whatever is missing.
//
// With a Pool rule, Candidates are not configured: each week the rule picks them from the collected
// stocks (universe.go) and the engine (or a backtest) sets them before each decision, with the stocks
// the sleeve holds.
type Stocks struct {
	Candidates []string
	Max        int
	MinGrade   int
	VetoDays   int
	Before     int
	After      int
	Pool       *UniverseRule `json:"pool,omitempty"`
}

func (j Stocks) Name() string { return "stocks" }

// Version is 3, plus 1 for a sleeve whose candidates a rule picks, so its signals stay apart from those
// of the watchlist's candidates; 1 and 2 were the same before a pick dearer than its share bought one
// share.
func (j Stocks) Version() int {
	if j.Pool != nil {
		return 4
	}
	return 3
}

func (j Stocks) Symbols() []string { return append([]string{}, j.Candidates...) }

// dayOf is the day number of a 'YYYY-MM-DD' date.
func dayOf(date string) (int, bool) {
	t, err := time.Parse(shared.DateLayout, date)
	return int(t.Unix() / 86400), err == nil
}

// gradeBefore is the newest of grades (oldest first) dated from oldest on and before end.
func gradeBefore(grades []Grade, oldest, end string) (Grade, bool) {
	for i := len(grades) - 1; i >= 0; i-- {
		if g := grades[i]; g.Date < end {
			return g, g.Date >= oldest
		}
	}
	return Grade{}, false
}

// veto is why symbol, quoted q, may not be entered at s.Now ("" when it may).
func (j Stocks) veto(s Snapshot, symbol string, q Quote) string {
	if q.Suspended || q.BuyWarning {
		return "halted"
	}
	loc := shared.Seoul
	if q.Market == "US" {
		loc = shared.NewYork
	}
	today, _ := dayOf(s.Now.In(loc).Format(shared.DateLayout))
	f := s.Filings[symbol]
	if from, ok := dayOf(f.From); !ok || from > today-j.VetoDays || s.Now.Sub(f.ReadAt) > filingsFresh {
		return "filings unread"
	}
	var released, due []int
	for _, n := range s.Notices {
		day, ok := dayOf(n.Date)
		if n.Symbol != symbol || !ok {
			continue
		}
		age := today - day
		switch {
		case n.Kind.adverse():
			if age >= 0 && age <= j.VetoDays {
				return string(n.Kind)
			}
		case n.Kind == NoticeEarnings:
			if age >= 0 && age <= j.After {
				return "earnings"
			}
			released = append(released, day)
		case n.Kind == NoticeEarningsDue:
			if age >= -j.Before && age <= j.After {
				return "earnings"
			}
			due = append(due, day)
		}
	}
	// A release is expected again a year later, until this year's is out or announced.
	for _, r := range released {
		expected := r + releaseCycle
		if today < expected-j.Before || today > expected+releaseGap {
			continue
		}
		covered := false
		for _, other := range released {
			covered = covered || other >= expected-releaseGap
		}
		for _, d := range due {
			covered = covered || d >= expected-releaseGap && d <= expected+releaseGap
		}
		if !covered {
			return "earnings"
		}
	}
	return ""
}

// due is when the month-end ranking changes next: the first of the next Seoul month.
func (j Stocks) due(s Snapshot) time.Time { return nextMonth(s.Now) }

func (j Stocks) Decide(s Snapshot) Decision {
	candidate := map[string]bool{}
	for _, c := range j.Candidates {
		candidate[c] = true
	}
	d := Decision{Targets: sellOthers(s, candidate)}
	if len(j.Candidates) == 0 || j.Max < 1 {
		d.Rest = "no candidates"
		if j.Pool != nil {
			d.Rest = "no candidates picked yet"
		}
		return d
	}
	end, ok := monthEnd(s.Calendar, s.Now)
	if !ok {
		d.Rest = "the calendar has no KRX session in the month before"
		return d
	}
	endDate := end.Format(shared.DateLayout)
	oldest := end.AddDate(0, 0, -gradeSlack).Format(shared.DateLayout)
	type ranked struct {
		symbol string
		grade  Grade
	}
	var ranks []ranked
	unranked := 0
	for _, c := range j.Candidates {
		if g, ok := gradeBefore(s.Grades[c], oldest, endDate); ok && s.Filings[c].Company {
			ranks = append(ranks, ranked{c, g})
		} else if s.Holdings[c] > 0 {
			unranked++
		}
	}
	if len(ranks) == 0 {
		d.Rest = "no candidate has a grade stored before the month end and filings of a company"
		return d
	}
	sort.Slice(ranks, func(a, b int) bool {
		x, y := ranks[a], ranks[b]
		if x.grade.Grade != y.grade.Grade {
			return x.grade.Grade > y.grade.Grade
		}
		if x.grade.Score != y.grade.Score {
			return x.grade.Score > y.grade.Score
		}
		return x.symbol < y.symbol
	})
	monthEndValue := float64(end.Year()*10000 + int(end.Month())*100 + end.Day())
	evidence := func(rank int, g Grade) map[string]float64 {
		return map[string]float64{"month_end": monthEndValue, "rank": float64(rank), "grade": float64(g.Grade), "score": g.Score}
	}
	// picks are the ranks of the picked candidates, best first.
	var picks []int
	for i, r := range ranks {
		switch {
		case r.grade.Grade >= j.MinGrade && len(picks) < j.Max:
			picks = append(picks, i+1)
		case s.Holdings[r.symbol] > 0:
			d.Targets = append(d.Targets, sell(r.symbol, evidence(i+1, r.grade)))
		}
	}

	perName := s.Capital * math.Min(s.PositionWeight, 1/float64(j.Max))
	room := s.Capital - s.sleeveCost()
	// reserved is the won the vetoed picks' shares wait on; dear are the ranks of the picks held in no
	// share whose one share costs more than a pick's share, best first.
	reserved := 0.0
	var dear []int
	vetoes := map[string]int{}
	for _, rank := range picks {
		p := ranks[rank-1]
		q, ok := s.Quotes[p.symbol]
		if !ok {
			return Decision{Rest: "no quote", Partial: true}
		}
		if why := j.veto(s, p.symbol, q); why != "" {
			vetoes[why]++
			reserved += math.Max(0, perName-s.Cost[p.symbol])
			continue
		}
		price, ok := s.wonPrice(p.symbol)
		if !ok {
			return Decision{Rest: "no quote", Partial: true}
		}
		if s.Holdings[p.symbol] <= 0 && price > perName {
			dear = append(dear, rank)
			continue
		}
		ev := evidence(rank, p.grade)
		ev["picks"] = float64(len(picks))
		t, leftover, _ := topUp(s, p.symbol, math.Min(perName, s.Cost[p.symbol]+math.Max(0, room)), ev)
		d.Leftover += leftover
		if t != nil {
			d.Targets = append(d.Targets, *t)
			room -= (t.Value - s.Holdings[p.symbol]) * price
		}
	}
	// A dear pick buys one share, best rank first, when it fits in the won the other picks leave (less
	// what the vetoed picks wait on and what is already left over to the sweep sleeve) and under the
	// sleeve's position cap; otherwise its share is left over.
	for _, rank := range dear {
		p := ranks[rank-1]
		price, _ := s.wonPrice(p.symbol)
		if free := room - reserved - d.Leftover; price > free || price > s.PositionWeight*s.Capital {
			d.Leftover += math.Max(0, math.Min(perName, free))
			continue
		}
		ev := evidence(rank, p.grade)
		ev["picks"] = float64(len(picks))
		ev["budget_krw"], ev["cost_krw"], ev["price_krw"] = perName, 0, price
		d.Targets = append(d.Targets, Target{Symbol: p.symbol, Kind: TargetQuantity, Value: 1, Evidence: ev})
		room -= price
	}
	var rests []string
	switch {
	case len(picks) == 0:
		rests = append(rests, "no candidate's grade reaches the floor")
	case len(vetoes) > 0:
		reasons := make([]string, 0, len(vetoes))
		total := 0
		for why, n := range vetoes {
			reasons = append(reasons, fmt.Sprintf("%s %d", why, n))
			total += n
		}
		sort.Strings(reasons)
		rests = append(rests, fmt.Sprintf("%d of %d picks wait on a veto (%s)", total, len(picks), strings.Join(reasons, ", ")))
	}
	if unranked > 0 {
		rests = append(rests, fmt.Sprintf("%d holdings without a grade or filings are held", unranked))
	}
	d.Rest = strings.Join(rests, "; ")
	return d
}
