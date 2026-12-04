package stocks

import (
	"fmt"
	"testing"
	"time"

	"stocks/internal/shared"
)

func TestThesisScorecardRoute(t *testing.T) {
	s, h := thesesTestServer(t)
	owner := ownerUID(t, s)
	seoul := func(v string) int64 {
		at, err := time.ParseInLocation("2006-01-02 15:04", v, shared.Seoul)
		if err != nil {
			t.Fatal(err)
		}
		return at.UnixMilli()
	}
	add := func(uid int64, symbol, direction string, start, target float64, startDate string, startAt int64, deadline, status string, date, price any) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price, start_date, start_at,
			target_price, deadline, note, created_at, updated_at, status, resolved_date, resolved_price)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, 0, ?, ?, ?)`,
			uid, symbol, symbol, stockCurrencyOf(symbol), direction, start, startDate, startAt, target, deadline, status, date, price); err != nil {
			t.Fatal(err)
		}
	}
	// Written after the 11-02 close: the index base is 11-02's close. +10% against KOSPI's +5%.
	add(owner, "005930", "up", 100, 110, "2026-11-02", seoul("2026-11-02 16:00"), "2026-12-31", thesisAchieved, "2026-11-10", 110.0)
	// Written during the 11-03 session: the base is the close before, 11-02's. The price rose 4% and
	// KOSPI 10%; for a fall that is -4% against -10%.
	add(owner, "005930", "down", 100, 90, "2026-11-03", seoul("2026-11-03 10:00"), "2026-11-12", thesisExpired, "2026-11-12", 104.0)
	// No SPX closes: measured without the index.
	add(owner, "AAPL", "up", 200, 220, "2026-10-01", 0, "2027-01-31", thesisAchieved, "2026-11-05", 220.0)
	// Expired without a trading day in its window: a miss without a return.
	add(owner, "AAPL", "up", 200, 250, "2026-11-01", 0, "2026-11-20", thesisExpired, nil, nil)
	add(owner, "AAPL", "up", 200, 300, "2026-11-01", 0, "2027-06-30", thesisOpen, nil, nil)
	add(owner, "AAPL", "down", 200, 150, "2026-11-01", 0, "2027-06-30", thesisCanceled, nil, nil)
	res, err := s.db.Exec(`INSERT INTO users (google_sub, email, created_at) VALUES ('sub-b', 'b@example.com', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := res.LastInsertId()
	add(other, "005930", "up", 100, 110, "2026-11-02", 0, "2026-12-31", thesisAchieved, "2026-11-10", 150.0)
	for date, v := range map[string]float64{"2026-10-30": 1900, "2026-11-02": 2000, "2026-11-03": 2050, "2026-11-10": 2100, "2026-11-12": 2200} {
		if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
			VALUES ('index', 'KOSPI', ?, ?, ?, ?, ?, 0)`, date, v, v, v, v); err != nil {
			t.Fatal(err)
		}
	}

	var got ThesisScorecard
	getStocksJSON(t, h, "/api/stocks/theses/scorecard", &got)
	total := got.Total
	if total.Judged != 4 || total.Achieved != 2 || !near(total.HitRate, 0.5) || total.Measured != 3 || !near(total.MeanReturn, 0.16/3) ||
		total.Indexed != 2 || !near(total.MeanIndex, -0.025) || !near(total.MeanExcess, 0.055) || total.Beat != 2 {
		t.Fatalf("total = %+v", scoreText(total))
	}
	if got.Open != 1 || got.Canceled != 1 || got.Recent.Judged != 4 {
		t.Fatalf("open %d, canceled %d, recent %+v", got.Open, got.Canceled, scoreText(got.Recent))
	}
	counts := func(groups []ThesisScoreGroup) map[string][2]int {
		out := map[string][2]int{}
		for _, g := range groups {
			out[g.Key] = [2]int{g.Achieved, g.Judged}
		}
		return out
	}
	if c := counts(got.Directions); len(c) != 2 || c["up"] != [2]int{2, 3} || c["down"] != [2]int{0, 1} {
		t.Fatalf("directions = %v", c)
	}
	if c := counts(got.Terms); len(c) != 5 || c["1m"] != [2]int{0, 2} || c["3m"] != [2]int{1, 1} || c["6m"] != [2]int{1, 1} || c["1y"] != [2]int{} || c["long"] != [2]int{} {
		t.Fatalf("terms = %v", c)
	}
	// The six months to the current one in Seoul.
	if len(got.Months) != 6 || got.Months[5].Key != time.Now().In(shared.Seoul).Format("2006-01") {
		t.Fatalf("months = %+v", got.Months)
	}
}

func scoreText(sc ThesisScore) map[string]any {
	return map[string]any{"judged": sc.Judged, "achieved": sc.Achieved, "hit": deref(sc.HitRate), "measured": sc.Measured,
		"return": deref(sc.MeanReturn), "indexed": sc.Indexed, "index": deref(sc.MeanIndex), "excess": deref(sc.MeanExcess), "beat": sc.Beat}
}

func TestScoreThesesRecentAndMonths(t *testing.T) {
	var list []scoredThesis
	// Twelve decisions, one a month from 2025-12 to 2026-11; the four newest hit.
	for i := range 12 {
		month := time.Date(2025, 12+time.Month(i), 15, 0, 0, 0, 0, time.UTC)
		list = append(list, scoredThesis{direction: "up", decided: month.Format("2006-01-02"), days: 400, achieved: i >= 8, ret: new(float64(i) / 100)})
	}
	got := scoreTheses(list, "2026-12-04")
	if got.Recent.Judged != 10 || got.Recent.Achieved != 4 || !near(got.Recent.MeanReturn, 0.065) || got.Recent.MeanExcess != nil {
		t.Fatalf("recent = %+v", scoreText(got.Recent))
	}
	var months []string
	for _, m := range got.Months {
		months = append(months, m.Key)
		if want := m.Key >= "2026-08" && m.Key <= "2026-11"; (m.Achieved == 1) != want || (m.Judged == 1) != (m.Key <= "2026-11") {
			t.Errorf("month %s = %+v", m.Key, scoreText(m.ThesisScore))
		}
	}
	if want := "[2026-07 2026-08 2026-09 2026-10 2026-11 2026-12]"; fmt.Sprint(months) != want {
		t.Fatalf("months = %v, want %s", months, want)
	}
	if g := got.Months[5]; g.HitRate != nil || g.MeanReturn != nil {
		t.Fatalf("an empty month = %+v", scoreText(g.ThesisScore))
	}
	if long := got.Terms[4]; long.Key != "long" || long.Judged != 12 {
		t.Fatalf("terms = %+v", got.Terms)
	}
}
