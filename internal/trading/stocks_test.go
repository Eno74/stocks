package trading

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"
)

// Every symbol, price, grade and filing here is made up.

// judgedCandidates are the candidates of judgedSnapshot, best grade first.
var judgedCandidates = []string{"A000001", "ZZZZ", "A000002", "A000003", "A000004", "YYYY"}

// judgedSnapshot is the stocks sleeve's view on Monday 2027-02-01, the first session after the month
// end of Friday 2027-01-29: 1,000,000 won, at most a quarter of it in one stock, and six candidates
// graded +2, +2, +1, +1, 0 and -1 on the Thursday before, each with filings read an hour ago.
func judgedSnapshot(t *testing.T) Snapshot {
	now := seoul(t, "2027-02-01 09:30:00")
	s := Snapshot{Now: now, Capital: 1_000_000, PositionWeight: 0.25, USDKRW: 1_400,
		Quotes: map[string]Quote{"A000001": krQuote(50_000), "ZZZZ": usQuote(100), "A000002": krQuote(30_000), "A000003": krQuote(20_000),
			"A000004": krQuote(10_000), "YYYY": usQuote(50)},
		Holdings: map[string]float64{}, Cost: map[string]float64{}, Grades: map[string][]Grade{}, Filings: map[string]FilingCover{}}
	for i, g := range []Grade{{Grade: 2, Score: 0.95}, {Grade: 2, Score: 0.90}, {Grade: 1, Score: 0.70}, {Grade: 1, Score: 0.65},
		{Grade: 0, Score: 0.50}, {Grade: -1, Score: 0.30}} {
		g.Date = "2027-01-28"
		symbol := judgedCandidates[i]
		s.Grades[symbol] = []Grade{{Date: "2027-01-27", Grade: -2, Score: 0.01}, g}
		s.Filings[symbol] = FilingCover{From: "2024-01-20", ReadAt: now.Add(-time.Hour), Company: true}
	}
	return s
}

// top3 picks three stocks, a quarter of the sleeve each: 5 of A000001, 1 of ZZZZ (140,000 won a share,
// 110,000 left over) and 8 of A000002 (10,000 left over).
var top3 = Stocks{Candidates: judgedCandidates, Max: 3, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}

// The sleeve ranks its candidates by the grade stored before the month end and buys the best ones in
// equal shares; a later grade, a grade too old, a fund and a missing grade change the ranking only as
// the rule says.
func TestStocksRanks(t *testing.T) {
	top := map[string]float64{"A000001": 5, "ZZZZ": 1, "A000002": 8}
	next := map[string]float64{"ZZZZ": 1, "A000002": 8, "A000003": 12}
	for _, tc := range []struct {
		name     string
		j        Stocks
		change   func(s *Snapshot)
		targets  map[string]float64
		leftover float64
		rest     string
		partial  bool
	}{
		{name: "the three best", j: top3, targets: top, leftover: 120_000},
		{name: "five of at most a quarter each", j: Stocks{Candidates: judgedCandidates, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3},
			targets: map[string]float64{"A000001": 4, "ZZZZ": 1, "A000002": 6, "A000003": 10}, leftover: 80_000},
		{name: "a higher floor", j: Stocks{Candidates: judgedCandidates, Max: 3, MinGrade: 2, VetoDays: 30, Before: 7, After: 3},
			targets: map[string]float64{"A000001": 5, "ZZZZ": 1}, leftover: 110_000},
		{name: "grades of the month end and later are not read", j: top3, change: func(s *Snapshot) {
			s.Grades["A000004"] = append(s.Grades["A000004"], Grade{"2027-01-29", 2, 0.99}, Grade{"2027-02-01", 2, 0.99})
			s.Grades["A000001"] = append(s.Grades["A000001"], Grade{"2027-01-29", -2, 0.01}, Grade{"2027-02-01", -2, 0.01})
		}, targets: top, leftover: 120_000},
		{name: "a grade too old does not rank", j: top3, change: func(s *Snapshot) {
			s.Grades["A000001"] = []Grade{{"2027-01-18", 2, 0.95}}
		}, targets: next, leftover: 130_000},
		{name: "a fund does not rank", j: top3, change: func(s *Snapshot) {
			s.Filings["A000001"] = FilingCover{From: "2024-01-20", ReadAt: s.Now.Add(-time.Hour)}
		}, targets: next, leftover: 130_000},
		{name: "filings never read do not rank", j: top3, change: func(s *Snapshot) { delete(s.Filings, "A000001") },
			targets: next, leftover: 130_000},
		{name: "nobody reaches the floor", j: top3, change: func(s *Snapshot) {
			for symbol := range s.Grades {
				s.Grades[symbol] = []Grade{{"2027-01-28", 0, 0.5}}
			}
			s.Holdings["A000003"], s.Cost["A000003"] = 5, 100_000
		}, targets: map[string]float64{"A000003": 0}, rest: "no candidate's grade reaches the floor"},
		{name: "no grades at all", j: top3, change: func(s *Snapshot) {
			s.Grades = nil
			s.Holdings["A000003"], s.Cost["A000003"] = 5, 100_000
		}, targets: map[string]float64{}, rest: "no candidate has a grade stored before the month end and filings of a company"},
		{name: "no quote of a pick", j: top3, change: func(s *Snapshot) { delete(s.Quotes, "ZZZZ") },
			targets: map[string]float64{}, rest: "no quote", partial: true},
		{name: "no candidates", j: Stocks{Max: 3}, change: func(s *Snapshot) { s.Holdings["A000003"], s.Cost["A000003"] = 5, 100_000 },
			targets: map[string]float64{"A000003": 0}, rest: "no candidates"},
	} {
		s := judgedSnapshot(t)
		if tc.change != nil {
			tc.change(&s)
		}
		checkDecision(t, tc.name, tc.j.Decide(s), tc.targets, tc.leftover, tc.rest, tc.partial)
	}
}

// A ranked holding that is no pick is sold and so is one the candidates no longer name; a holding that
// cannot be ranked is held; the buys wait for the room the holdings leave, and a pick is never trimmed.
func TestStocksSellsAndHolds(t *testing.T) {
	s := judgedSnapshot(t)
	s.Holdings = map[string]float64{"A000003": 5, "A000004": 10, "OLD1": 3}
	s.Cost = map[string]float64{"A000003": 100_000, "A000004": 100_000, "OLD1": 60_000}
	d := top3.Decide(s)
	checkDecision(t, "sells", d, map[string]float64{"OLD1": 0, "A000003": 0, "A000004": 0, "A000001": 5, "ZZZZ": 1, "A000002": 8}, 120_000, "", false)
	var sold Target
	for _, target := range d.Targets {
		if target.Symbol == "A000004" {
			sold = target
		}
	}
	if want := map[string]float64{"month_end": 20270129, "rank": 5, "grade": 0, "score": 0.5}; !maps.Equal(sold.Evidence, want) {
		t.Fatalf("evidence of the sale = %v", sold.Evidence)
	}

	s = judgedSnapshot(t)
	s.Holdings, s.Cost = map[string]float64{"A000004": 10, "YYYY": 2}, map[string]float64{"A000004": 100_000, "YYYY": 140_000}
	delete(s.Grades, "A000004")
	delete(s.Filings, "YYYY")
	checkDecision(t, "holdings that do not rank", top3.Decide(s), map[string]float64{"A000001": 5, "ZZZZ": 1, "A000002": 8}, 120_000,
		"2 holdings without a grade or filings are held", false)

	// 900,000 won are in A000002, a pick over its share: 100,000 buy two of A000001 and nothing else.
	s = judgedSnapshot(t)
	s.Holdings, s.Cost = map[string]float64{"A000002": 30}, map[string]float64{"A000002": 900_000}
	checkDecision(t, "room", top3.Decide(s), map[string]float64{"A000001": 2}, 0, "", false)
}

// A veto keeps a pick from being entered, and nothing else: its place in the ranking stays, the next
// candidate does not take it, and a holding under a veto is not sold.
func TestStocksVetoes(t *testing.T) {
	rest := map[string]float64{"ZZZZ": 1, "A000002": 8}
	all := map[string]float64{"A000001": 5, "ZZZZ": 1, "A000002": 8}
	notice := func(symbol string, kind NoticeKind, dates ...string) func(*Snapshot) {
		return func(s *Snapshot) {
			for _, date := range dates {
				s.Notices = append(s.Notices, Notice{Symbol: symbol, Date: date, Kind: kind})
			}
		}
	}
	both := func(changes ...func(*Snapshot)) func(*Snapshot) {
		return func(s *Snapshot) {
			for _, change := range changes {
				change(s)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Snapshot)
		why    string // "" when A000001 is entered
	}{
		{name: "a paid-in capital increase 30 days ago", change: notice("A000001", NoticeOffering, "2027-01-02"), why: "offering"},
		{name: "one 31 days ago", change: notice("A000001", NoticeOffering, "2027-01-01")},
		{name: "an audit opinion", change: notice("A000001", NoticeAudit, "2027-01-20"), why: "audit"},
		{name: "a trading halt", change: notice("A000001", NoticeHalt, "2027-02-01"), why: "trading_halt"},
		{name: "a listing warning", change: notice("A000001", NoticeDesignation, "2027-01-15"), why: "designation"},
		{name: "another stock's filing", change: notice("A000004", NoticeOffering, "2027-01-20")},
		{name: "results three days ago", change: notice("A000001", NoticeEarnings, "2027-01-29"), why: "earnings"},
		{name: "results four days ago", change: notice("A000001", NoticeEarnings, "2027-01-28")},
		{name: "results announced for a week from now", change: notice("A000001", NoticeEarningsDue, "2027-02-08"), why: "earnings"},
		{name: "results announced for eight days from now", change: notice("A000001", NoticeEarningsDue, "2027-02-09")},
		{name: "an announced date two days ago", change: notice("A000001", NoticeEarningsDue, "2027-01-30"), why: "earnings"},
		{name: "results expected in four days, a year after the last", change: notice("A000001", NoticeEarnings, "2026-02-06"), why: "earnings"},
		{name: "results expected in eight days", change: notice("A000001", NoticeEarnings, "2026-02-10")},
		{name: "results expected and not out for two weeks", change: notice("A000001", NoticeEarnings, "2026-01-19"), why: "earnings"},
		{name: "results expected long ago", change: notice("A000001", NoticeEarnings, "2025-12-20")},
		{name: "this year's results are out", change: notice("A000001", NoticeEarnings, "2026-02-06", "2027-01-20")},
		{name: "this year's results are announced for later", change: both(notice("A000001", NoticeEarnings, "2026-02-06"),
			notice("A000001", NoticeEarningsDue, "2027-02-20"))},
		{name: "a suspended stock", change: func(s *Snapshot) {
			q := s.Quotes["A000001"]
			q.Suspended = true
			s.Quotes["A000001"] = q
		}, why: "halted"},
		{name: "a stock under a buy warning", change: func(s *Snapshot) {
			q := s.Quotes["A000001"]
			q.BuyWarning = true
			s.Quotes["A000001"] = q
		}, why: "halted"},
		{name: "filings read 25 hours ago", change: func(s *Snapshot) {
			s.Filings["A000001"] = FilingCover{From: "2024-01-20", ReadAt: s.Now.Add(-25 * time.Hour), Company: true}
		}, why: "filings unread"},
		{name: "filings that reach back 29 days", change: func(s *Snapshot) {
			s.Filings["A000001"] = FilingCover{From: "2027-01-03", ReadAt: s.Now.Add(-time.Hour), Company: true}
		}, why: "filings unread"},
		{name: "filings that reach back 30 days", change: func(s *Snapshot) {
			s.Filings["A000001"] = FilingCover{From: "2027-01-02", ReadAt: s.Now.Add(-time.Hour), Company: true}
		}},
	} {
		s := judgedSnapshot(t)
		tc.change(&s)
		if tc.why == "" {
			checkDecision(t, tc.name, top3.Decide(s), all, 120_000, "", false)
			continue
		}
		wantRest := "1 of 3 picks wait on a veto (" + tc.why + " 1)"
		checkDecision(t, tc.name, top3.Decide(s), rest, 120_000, wantRest, false)
		// Held, it is neither sold nor added to.
		s.Holdings["A000001"], s.Cost["A000001"] = 2, 100_000
		checkDecision(t, tc.name+", held", top3.Decide(s), rest, 120_000, wantRest, false)
	}

	// A US stock's days are New York's: at 09:30 in Seoul it is still Sunday 2027-01-31 there, three
	// days after a release of Thursday.
	s := judgedSnapshot(t)
	notice("ZZZZ", NoticeEarnings, "2027-01-28")(&s)
	notice("A000002", NoticeOffering, "2027-01-20")(&s)
	checkDecision(t, "two vetoes", top3.Decide(s), map[string]float64{"A000001": 5}, 0, "2 of 3 picks wait on a veto (earnings 1, offering 1)", false)
}

// A pick whose one share costs more than its share is not bought and its share is left over. One held
// at a cost over its share is neither added to nor sold while it is a pick, and is sold like any other
// holding once it is none.
func TestStocksDearShare(t *testing.T) {
	five := Stocks{Candidates: judgedCandidates, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}
	held := func(s *Snapshot) { s.Holdings["ZZZZ"], s.Cost["ZZZZ"] = 1, 392_000 }
	for _, tc := range []struct {
		name     string
		change   func(s *Snapshot)
		targets  map[string]float64
		leftover float64
	}{
		{"not bought", func(*Snapshot) {}, map[string]float64{"A000001": 4, "A000002": 6, "A000003": 10}, 220_000},
		{"held", held, map[string]float64{"A000001": 4, "A000002": 6, "A000003": 10}, 20_000},
		{"held and no longer a pick", func(s *Snapshot) {
			held(s)
			s.Grades["ZZZZ"] = []Grade{{"2027-01-28", 0, 0.5}}
		}, map[string]float64{"A000001": 4, "ZZZZ": 0, "A000002": 6, "A000003": 10}, 20_000},
	} {
		s := judgedSnapshot(t)
		s.Quotes["ZZZZ"] = usQuote(280) // 392,000 won; a pick's share is 200,000
		tc.change(&s)
		checkDecision(t, tc.name, five.Decide(s), tc.targets, tc.leftover, "", false)
	}
}

// A holding over the sleeve's position weight halts nothing and blocks neither the sleeve's other buys
// nor its own sale.
func TestEngineStocksDearHolding(t *testing.T) {
	r := newRig(t, Sleeve{ID: "stocks", Weight: 0.1, PositionWeight: 1, Strategy: hold("A000001", 1)})
	// A limit order fills once the price moves past its limit.
	step := func(at string, dear, other float64) {
		r.at(at)
		r.quote("A000001", dear, time.Second)
		r.quote("A000002", other, time.Second)
		r.tick()
	}
	step("2027-02-01 10:00:00", 180_000, 5_000)
	r.resume()
	step("2027-02-01 10:01:00", 180_000, 5_000)
	step("2027-02-01 10:02:00", 179_800, 5_000)

	// About 180,000 won of the sleeve's 500,000: over a pick's 100,000 and the weight's 125,000.
	grade := 2
	r.cfg.Sleeves = []Sleeve{{ID: "stocks", Weight: 0.1, PositionWeight: 0.25,
		Strategy: Stocks{Candidates: []string{"A000001", "A000002"}, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}}}
	r.cfg.Grades = func(context.Context, []string, string) (map[string][]Grade, error) {
		return map[string][]Grade{"A000001": {{"2027-01-28", grade, 0.9}}, "A000002": {{"2027-01-28", 1, 0.5}}}, nil
	}
	r.cfg.Notices = func(context.Context, []string, string) ([]Notice, map[string]FilingCover, error) {
		cover := FilingCover{From: "2024-02-01", ReadAt: r.clock.Add(-time.Hour), Company: true}
		return nil, map[string]FilingCover{"A000001": cover, "A000002": cover}, nil
	}
	r.restart()
	step("2027-02-01 11:00:00", 190_000, 5_000)
	step("2027-02-01 11:01:00", 190_000, 4_990)
	got := r.intents()
	if len(got) != 2 || got[0].Symbol != "A000001" || got[0].State != StateFilled ||
		got[1].Symbol != "A000002" || got[1].Side != SideBuy || got[1].Quantity != 20 || got[1].State != StateFilled {
		t.Fatalf("intents beside the dear holding = %+v", got)
	}
	r.wantActive()

	grade = 0
	r.restart()
	step("2027-02-01 12:00:00", 190_000, 5_000)
	step("2027-02-01 12:01:00", 190_200, 5_000)
	got = r.intents()
	if len(got) != 3 || got[2].Symbol != "A000001" || got[2].Side != SideSell || got[2].Quantity != 1 || got[2].State != StateFilled {
		t.Fatalf("intents once it is no pick = %+v", got)
	}
	r.wantActive()
}

// The engine reads the sleeve's grades and notices and orders its picks behind the halt state, the
// market measures and the risk check like any other sleeve's.
func TestEngineStocksSleeve(t *testing.T) {
	j := Stocks{Candidates: []string{"A000001", "A000002"}, Max: 5, MinGrade: 1, VetoDays: 30, Before: 7, After: 3}
	r, _, warnings, _ := guardRig(t, Sleeve{ID: "stocks", Weight: 0.1, PositionWeight: 0.25, Strategy: j})
	var gradesFrom, noticesFrom string
	r.cfg.Grades = func(_ context.Context, _ []string, from string) (map[string][]Grade, error) {
		gradesFrom = from
		return map[string][]Grade{"A000001": {{"2027-01-28", 2, 0.9}}, "A000002": {{"2027-01-28", 0, 0.5}}}, nil
	}
	r.cfg.Notices = func(_ context.Context, _ []string, from string) ([]Notice, map[string]FilingCover, error) {
		noticesFrom = from
		cover := FilingCover{From: "2024-02-01", ReadAt: r.clock.Add(-time.Hour), Company: true}
		return nil, map[string]FilingCover{"A000001": cover, "A000002": cover}, nil
	}
	r.restart()
	step := func(at string) {
		r.at(at)
		r.quote("A000001", 10_000, time.Second)
		r.quote("A000002", 5_000, time.Second)
		r.tick()
	}

	step("2027-02-01 10:00:00")
	if got := r.intents(); len(got) != 0 {
		t.Fatalf("a halted engine decided %+v", got)
	}
	r.resume()
	warnings.flags = map[string][]string{"A000001": {FlagInvestmentWarning}}
	step("2027-02-01 10:01:00")
	if got := r.intents(); len(got) != 0 {
		t.Fatalf("intents under an investment warning = %+v", got)
	}
	if gradesFrom != "2026-12-03" || noticesFrom != "2025-12-28" {
		t.Fatalf("grades read from %s, notices from %s", gradesFrom, noticesFrom)
	}
	warnings.flags = nil
	step("2027-02-01 10:02:00")
	got := r.intents()
	// A fifth of the sleeve's 500,000 won: ten shares.
	if len(got) != 1 || got[0].Sleeve != "stocks" || got[0].Symbol != "A000001" || got[0].Side != SideBuy || got[0].Quantity != 10 {
		t.Fatalf("intents = %+v", got)
	}
	var v RiskVerdict
	if err := json.Unmarshal(got[0].Risk, &v); err != nil || v.Outcome != RiskPass || v.Sleeve.Outcome != RiskPass || v.Account.Outcome != RiskPass {
		t.Fatalf("risk = %s, %v", got[0].Risk, err)
	}
	signals, err := r.ledger.Signals(context.Background(), r.clock, r.clock.Add(time.Second))
	if err != nil || len(signals) != 1 || signals[0].Strategy != "stocks" {
		t.Fatalf("signals = %+v, %v", signals, err)
	}
	var evidence map[string]float64
	if err := json.Unmarshal(signals[0].Evidence, &evidence); err != nil || evidence["rank"] != 1 || evidence["grade"] != 2 ||
		evidence["month_end"] != 20270129 || evidence["picks"] != 1 {
		t.Fatalf("evidence = %s, %v", signals[0].Evidence, err)
	}
}
