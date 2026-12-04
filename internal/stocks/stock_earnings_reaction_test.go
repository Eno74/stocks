package stocks

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/testutil"
)

func releaseLines(rs []earningsRelease) string {
	var out []string
	for _, r := range rs {
		line := r.date + " " + r.source
		if r.timing != nil {
			line += " " + *r.timing
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// TestEarningsReleases: one DART date per quarter (the first preliminary results, else the periodic
// report, never a correction), EDGAR 8-K Item 2.02 filings with their timing, Alpha Vantage only
// without a filing near it, and nothing projected or ahead of today.
func TestEarningsReleases(t *testing.T) {
	at := func(s string) *string { return &s }
	dart := []StockDisclosure{
		// Quarter to 2026-09-30: preliminary results twice (first and with the final results) and a correction.
		{Date: "2026-10-08", Kind: disclosureEarnings, Source: "dart", Title: "연결재무제표기준영업(잠정)실적(공정공시)"},
		{Date: "2026-10-30", Kind: disclosureEarnings, Source: "dart", Title: "연결재무제표기준영업(잠정)실적(공정공시)"},
		{Date: "2026-10-06", Kind: disclosureEarnings, Source: "dart", Title: "[기재정정]연결재무제표기준영업(잠정)실적(공정공시)"},
		{Date: "2026-11-14", Kind: disclosurePeriodic, Source: "dart", Title: "분기보고서 (2026.09)"},
		// Quarter to 2026-06-30: no preliminary results, the half-year report stands in.
		{Date: "2026-08-14", Kind: disclosurePeriodic, Source: "dart", Title: "반기보고서 (2026.06)"},
		// Quarter to 2025-12-31: the annual report 26 days before the next quarter's results still counts.
		{Date: "2026-03-16", Kind: disclosurePeriodic, Source: "dart", Title: "사업보고서 (2025.12)"},
		{Date: "2026-04-11", Kind: disclosureEarnings, Source: "dart", Title: "연결재무제표기준영업(잠정)실적(공정공시)"},
		// Quarter to 2023-09-30 ends before the timeline: its preliminary results may be older than it.
		{Date: "2023-11-14", Kind: disclosurePeriodic, Source: "dart", Title: "분기보고서 (2023.09)"},
		// Not results, projected, or not yet.
		{Date: "2026-09-01", Kind: disclosureEarnings, Source: "dart", Title: "결산실적공시예고"},
		{Date: "2026-11-20", Kind: disclosureCurrent, Source: "dart", Title: "기업설명회(IR)개최(안내공시)"},
		{Date: "2027-01-07", Kind: disclosureEarnings, Source: "dart", Title: "실적 발표 예상", Estimated: true},
	}
	got := releaseLines(earningsReleases(dart, "2023-11-25", "2026-12-04"))
	want := "2026-10-08 dart\n2026-08-14 dart\n2026-04-11 dart\n2026-03-16 dart"
	if got != want {
		t.Errorf("dart releases\n%s\nwant\n%s", got, want)
	}

	edgar := []StockDisclosure{
		// 16:05 New York: after the close.
		{Date: "2026-10-30", At: at("2026-10-30T20:05:00Z"), Kind: disclosureEarnings, Form: "8-K", Source: "edgar"},
		// The same results filed again a week later, and an amendment.
		{Date: "2026-11-06", At: at("2026-11-06T12:00:00Z"), Kind: disclosureEarnings, Form: "8-K", Source: "edgar"},
		{Date: "2026-11-02", At: at("2026-11-02T12:00:00Z"), Kind: disclosureEarnings, Form: "8-K/A", Source: "edgar"},
		// 07:00 New York: before the open.
		{Date: "2026-07-31", At: at("2026-07-31T11:00:00Z"), Kind: disclosureEarnings, Form: "8-K", Source: "edgar"},
		// 11:00 New York: during the session.
		{Date: "2026-05-01", At: at("2026-05-01T15:00:00Z"), Kind: disclosureEarnings, Form: "8-K", Source: "edgar"},
		{Date: "2026-04-20", At: at("2026-04-20T15:00:00Z"), Kind: disclosureCurrent, Form: "8-K", Source: "edgar"},
		// Today's announced date without its 8-K yet, and one already filed for.
		{Date: "2026-12-04", Kind: disclosureEarnings, Timing: at("pre"), Source: "alphavantage"},
		{Date: "2026-10-30", Kind: disclosureEarnings, Timing: at("post"), Source: "alphavantage"},
		{Date: "2027-01-29", Kind: disclosureEarnings, Source: "edgar", Estimated: true},
	}
	got = releaseLines(earningsReleases(edgar, "2023-11-25", "2026-12-04"))
	want = "2026-12-04 alphavantage pre\n2026-10-30 edgar post\n2026-07-31 edgar pre\n2026-05-01 edgar"
	if got != want {
		t.Errorf("edgar releases\n%s\nwant\n%s", got, want)
	}

	var many []StockDisclosure
	for q := range 20 {
		many = append(many, StockDisclosure{Date: addDate("2026-11-01", -91*q), Kind: disclosureEarnings, Form: "8-K", Source: "edgar"})
	}
	if rs := earningsReleases(many, "2020-01-01", "2026-12-04"); len(rs) != reactionMaxReleases || rs[0].date != "2026-11-01" {
		t.Errorf("%d releases from %s, want the newest %d", len(rs), rs[0].date, reactionMaxReleases)
	}
}

// reactionCloses gives each date a close of start + step per trading day.
func reactionCloses(dates []string, start, step float64) []dailyClose {
	out := make([]dailyClose, len(dates))
	for i, d := range dates {
		out[i] = dailyClose{date: d, close: start + step*float64(i)}
	}
	return out
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

// TestMeasureReaction: the base is the close before the first session that could trade on the news;
// horizons count sessions from there and stay empty until stored; the index moves over the same dates.
func TestMeasureReaction(t *testing.T) {
	// 2026-10-30 is a Friday; 2026-11-03 is missing (a holiday) from the stock and the index alike.
	dates := tradingDays(t, "2026-10-26", "2026-11-30", "2026-11-03")
	closes := reactionCloses(dates, 100, 1)
	index := map[string]float64{}
	for i, d := range dates {
		if d != "2026-11-05" { // one index close missing
			index[d] = 1000 + 5*float64(i)
		}
	}
	closeOn := func(cs []dailyClose, date string) float64 {
		for _, c := range cs {
			if c.date == date {
				return c.close
			}
		}
		t.Fatalf("no close on %s", date)
		return 0
	}
	for _, tc := range []struct {
		name   string
		r      earningsRelease
		base   string
		days   [3]string // close date per horizon, "" for none yet
		closes []dailyClose
	}{
		{"pre", earningsRelease{date: "2026-10-30", timing: new("pre")}, "2026-10-29", [3]string{"2026-10-30", "2026-11-06", "2026-11-27"}, closes},
		{"unknown time trades the same day", earningsRelease{date: "2026-10-30"}, "2026-10-29", [3]string{"2026-10-30", "2026-11-06", "2026-11-27"}, closes},
		{"index close missing", earningsRelease{date: "2026-10-29"}, "2026-10-28", [3]string{"2026-10-29", "2026-11-05", "2026-11-26"}, closes},
		// After Friday's close: Monday is the first session, Friday's close the base.
		{"post", earningsRelease{date: "2026-10-30", timing: new("post")}, "2026-10-30", [3]string{"2026-11-02", "2026-11-09", "2026-11-30"}, closes},
		// On a Sunday: Monday trades it, Friday is the base.
		{"weekend", earningsRelease{date: "2026-11-01"}, "2026-10-30", [3]string{"2026-11-02", "2026-11-09", "2026-11-30"}, closes},
		{"pending", earningsRelease{date: "2026-11-24"}, "2026-11-23", [3]string{"2026-11-24", "2026-11-30", ""}, closes},
		{"today before its close", earningsRelease{date: "2026-12-01"}, "2026-11-30", [3]string{}, closes},
		{"series starts after", earningsRelease{date: "2026-10-26"}, "", [3]string{}, closes},
		{"halted before", earningsRelease{date: "2026-11-30"}, "", [3]string{}, closes[:3]},
		{"halted after", earningsRelease{date: "2026-10-28"}, "", [3]string{}, slices.Concat(closes[:2], closes[len(closes)-2:])},
	} {
		base, moves, n := measureReaction(tc.closes, index, tc.r)
		if tc.base == "" {
			if base != nil || n != 0 || slices.ContainsFunc(moves, func(m *ReactionMove) bool { return m != nil }) {
				t.Errorf("%s: base %v, %d moves, want unmeasured", tc.name, base, n)
			}
			continue
		}
		if base == nil || base.date != tc.base {
			t.Errorf("%s: base %v, want %s", tc.name, base, tc.base)
			continue
		}
		for h, day := range tc.days {
			m := moves[h]
			if day == "" {
				if m != nil {
					t.Errorf("%s: day %d = %+v, want none yet", tc.name, reactionHorizons[h], *m)
				}
				continue
			}
			if m == nil || m.Date != day || !approx(m.Change, closeOn(closes, day)/closeOn(closes, tc.base)-1) {
				t.Errorf("%s: day %d = %+v, want %s", tc.name, reactionHorizons[h], m, day)
				continue
			}
			ib, ik := index[tc.base], index[day]
			if ik == 0 {
				if m.Index != nil || m.Excess != nil {
					t.Errorf("%s: day %d index %v without an index close", tc.name, reactionHorizons[h], *m.Index)
				}
				continue
			}
			if m.Index == nil || !approx(*m.Index, ik/ib-1) || m.Excess == nil || !approx(*m.Excess, m.Change-(ik/ib-1)) {
				t.Errorf("%s: day %d index %v excess %v", tc.name, reactionHorizons[h], m.Index, m.Excess)
			}
		}
	}
}

func TestReactionStats(t *testing.T) {
	move := func(change float64, excess *float64) *ReactionMove {
		return &ReactionMove{Change: change, Excess: excess}
	}
	releases := []EarningsReaction{
		{Moves: []*ReactionMove{move(0.04, new(0.03)), move(0.10, nil), nil}},
		{Moves: []*ReactionMove{move(-0.02, new(-0.01)), move(-0.05, new(0.01)), nil}},
		{Moves: []*ReactionMove{move(0.01, new(0.02)), nil, nil}},
		{Moves: []*ReactionMove{nil, nil, nil}},
	}
	got := reactionStats(releases)
	day1, day5, day20 := got[0], got[1], got[2]
	if day1.Days != 1 || day1.Count != 3 || day1.Up != 2 || !approx(*day1.Mean, 0.01) || !approx(*day1.Median, 0.01) ||
		!approx(*day1.MeanAbs, 0.07/3) || day1.ExcessCount != 3 || day1.Beat != 2 || !approx(*day1.MeanExcess, 0.04/3) {
		t.Errorf("day 1 %s", statLine(day1))
	}
	if day5.Count != 2 || !approx(*day5.Median, 0.025) || day5.ExcessCount != 1 || day5.Beat != 1 || !approx(*day5.MeanExcess, 0.01) {
		t.Errorf("day 5 %s", statLine(day5))
	}
	if day20.Days != 20 || day20.Count != 0 || day20.Mean != nil || day20.Median != nil || day20.MeanExcess != nil {
		t.Errorf("day 20 %s", statLine(day20))
	}
}

func statLine(st ReactionStat) string {
	v := func(p *float64) string {
		if p == nil {
			return "nil"
		}
		return fmt.Sprint(*p)
	}
	return fmt.Sprintf("days %d count %d up %d mean %s median %s abs %s excess %d/%d %s",
		st.Days, st.Count, st.Up, v(st.Mean), v(st.Median), v(st.MeanAbs), st.Beat, st.ExcessCount, v(st.MeanExcess))
}

// TestStockEarningsReactionRoute: the EDGAR release of the disclosure fake (after the close) measured
// on the Yahoo adjusted closes when they reach as far as the Toss closes, on the Toss closes otherwise,
// against the S&P 500; a domestic symbol's DART releases against its Toss market's index.
func TestStockEarningsReactionRoute(t *testing.T) {
	now := time.Now()
	f := newFakeDisclosureUpstreams(t, now)
	s, h := disclosuresTestServer(t, f, "dartkey")
	release := addDate(marketToday("AAPL", now), -340)
	dates := tradingDays(t, addDate(release, -14), addDate(release, 45))
	insert := func(query, symbol string, closes []dailyClose) {
		t.Helper()
		for _, c := range closes {
			if _, err := s.db.Exec(query, symbol, c.date, c.close); err != nil {
				t.Fatal(err)
			}
		}
	}
	const tossInsert = `INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume) VALUES ('stock', ?, ?, 0, 0, 0, ?, 0)`
	const indexInsert = `INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume) VALUES ('index', ?, ?, 0, 0, 0, ?, 0)`
	const yahooInsert = `INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume) VALUES (?, ?, 0, 0, 0, 0, ?, 0)`
	toss := reactionCloses(dates, 100, 1)
	spx := reactionCloses(dates, 5000, 10)
	yahoo := reactionCloses(dates, 50, 1)
	insert(tossInsert, "AAPL", toss)
	insert(indexInsert, "SPX", spx)
	insert(indexInsert, "KOSPI", spx) // a decoy: a US symbol compares with the S&P 500
	// Yahoo stops two sessions after the release.
	base := slices.IndexFunc(dates, func(d string) bool { return d > release }) - 1
	insert(yahooInsert, "AAPL", yahoo[:base+3])

	// The timeline card asks at the same time; the first fetch serves both.
	timeline := make(chan int)
	go func() {
		timeline <- testutil.Do(h, "GET", "/api/stocks/disclosures?symbol=AAPL", "").Code
	}()
	var got StockEarningsReactions
	getStocksJSON(t, h, "/api/stocks/earnings-reaction?symbol=AAPL", &got)
	if code := <-timeline; code != 200 {
		t.Fatalf("timeline %d", code)
	}
	if got.Source != "edgar" || got.Status != "ok" || got.Index != "SPX" || !slices.Equal(got.Horizons, reactionHorizons) ||
		len(got.Releases) != 1 || len(got.Stats) != 3 {
		t.Fatalf("answer %+v", got)
	}
	check := func(want string, closes []dailyClose) {
		t.Helper()
		r := got.Releases[0]
		if r.Date != release || r.Timing == nil || *r.Timing != "post" || r.Source != "edgar" ||
			r.Base == nil || *r.Base != dates[base] || r.Prices == nil || *r.Prices != want {
			t.Fatalf("release %+v, want %s base %s on %s", r, release, dates[base], want)
		}
		for h, days := range reactionHorizons {
			m := r.Moves[h]
			k := base + days
			change := closes[k].close/closes[base].close - 1
			idx := spx[k].close/spx[base].close - 1
			if m == nil || m.Date != dates[k] || !approx(m.Change, change) || m.Index == nil || !approx(*m.Index, idx) ||
				!approx(*m.Excess, change-idx) {
				t.Errorf("%s day %d = %+v, want %s %v", want, days, m, dates[k], change)
			}
			if st := got.Stats[h]; st.Count != 1 || st.Up != 1 || st.Beat != 1 || !approx(*st.Mean, change) {
				t.Errorf("%s day %d stats %s", want, days, statLine(st))
			}
		}
	}
	check("toss", toss)

	insert(yahooInsert, "AAPL", yahoo[base+3:])
	getStocksJSON(t, h, "/api/stocks/earnings-reaction?symbol=AAPL", &got)
	check("yahoo", yahoo)

	// The timeline was fetched once for both answers.
	f.mu.Lock()
	edgarCalls := f.calls["/submissions/CIK0000320193.json"]
	f.mu.Unlock()
	if edgarCalls != 1 {
		t.Errorf("EDGAR asked %d times", edgarCalls)
	}

	for symbol, market := range map[string]string{"091990": "KOSDAQ", "005930": "KOSPI", "0DEMO1": "", "AAPL": "NASDAQ"} {
		want := map[string]string{"091990": "KOSDAQ", "005930": "KOSPI", "0DEMO1": "KOSPI", "AAPL": "SPX"}[symbol]
		if got := reactionIndex(symbol, market); got != want {
			t.Errorf("index of %s (%q) = %s, want %s", symbol, market, got, want)
		}
	}
	getStocksJSON(t, h, "/api/stocks/earnings-reaction?symbol=005930", &got)
	kr := marketToday("005930", now)
	var releases []string
	for _, r := range got.Releases {
		if r.Source != "dart" || r.Timing != nil || r.Base != nil || r.Prices != nil {
			t.Errorf("domestic release %+v", r)
		}
		releases = append(releases, r.Date)
	}
	if got.Source != "dart" || got.Index != "KOSPI" || !slices.Contains(releases, addDate(kr, -30)) ||
		!slices.Contains(releases, addDate(kr, -330)) || got.Stats[0].Count != 0 {
		t.Errorf("domestic answer %+v", got)
	}
}
