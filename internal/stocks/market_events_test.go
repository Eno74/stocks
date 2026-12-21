package stocks

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// A KRX ETF's distribution months of the last year repeat: the record date is the month's last KRX
// trading day (2026-12-31 is the year-end closure) and the ex-date the trading day before it.
func TestProjectDistributions(t *testing.T) {
	past := []string{"2025-10-29", "2025-12-29", "2026-01-29", "2026-04-29", "2026-07-30", "2026-10-29", "2027-01-28"}
	dates, months := projectDistributions(past, "2026-12-21")
	want := []distributionDate{{"2026-12-30", "2026-12-29"}, {"2027-01-29", "2027-01-28"}, {"2027-04-30", "2027-04-29"},
		{"2027-07-30", "2027-07-29"}, {"2027-10-29", "2027-10-28"}}
	if !reflect.DeepEqual(dates, want) || !slices.Equal(months, []int{1, 4, 7, 10, 12}) {
		t.Fatalf("dates = %v, months %v", dates, months)
	}
	// An ex-date already past this month is not listed; no history, no projection.
	if dates, _ := projectDistributions([]string{"2026-01-29"}, "2027-01-29"); len(dates) != 0 {
		t.Fatalf("past ex-date listed: %v", dates)
	}
	if dates, months := projectDistributions(nil, "2026-12-21"); dates != nil || months != nil {
		t.Fatalf("no history: %v %v", dates, months)
	}
}

// The refresh keeps the projected ex-dates of the auto-trading ETFs only, replaces the stored ones,
// and the market calendar answer carries them.
func TestRefreshMarketEvents(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, true, false)
	ctx := context.Background()
	s.CollectAlso([]string{"9E0001", "005930", "AAPL"})
	for _, q := range []string{`('9E0001', '2026-04-29', 50)`, `('9E0001', '2026-10-29', 60)`, `('005930', '2026-12-26', 361)`} {
		if _, err := s.db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ` + q); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, shared.Seoul)
	if err := s.refreshMarketEvents(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.storedMarketEvents(ctx, "2026-12-01", "2027-12-31")
	if err != nil || len(got) != 2 {
		t.Fatalf("events = %+v (%v)", got, err)
	}
	if e := got[0]; e.Date != "2027-04-29" || e.Market != "KR" || e.Kind != EventDistribution || e.Symbol != "9E0001" ||
		e.Title != "가상 코스피 ETF 분배락" || e.Detail != "기준일 04/30 · 지난 1년 4·10월 분배로 추정" || !e.Estimated ||
		e.Source != marketEventsYahoo || e.FetchedAt != "2026-12-21T01:00:00Z" {
		t.Fatalf("first = %+v", e)
	}
	if got[1].Date != "2027-10-28" {
		t.Fatalf("second = %+v", got[1])
	}
	sched, err := s.distributionSchedule(ctx, "2027-04-26", "2027-05-02")
	if err != nil || len(sched) != 1 || sched[0].Title != "가상 코스피 ETF 분배락" || !sched[0].Estimated || *sched[0].Symbol != "9E0001" {
		t.Fatalf("weekly items = %+v (%v)", sched, err)
	}

	// A refresh with no distribution left replaces the stored rows.
	if _, err := s.db.Exec(`DELETE FROM stock_dividends`); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshMarketEvents(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got, err := s.storedMarketEvents(ctx, "2026-01-01", "2099-12-31"); err != nil || len(got) != 0 {
		t.Fatalf("after the refresh = %+v (%v)", got, err)
	}

	soon := time.Now().In(shared.Seoul).AddDate(0, 0, 3).Format(shared.DateLayout)
	if _, err := s.db.Exec(`INSERT INTO market_events (source, kind, market, date, symbol, title, detail, estimated, fetched_at)
		VALUES ('yahoo', 'distribution', 'KR', ?, '9E0001', 't', 'd', 1, 0)`, soon); err != nil {
		t.Fatal(err)
	}
	var cal MarketCalendar
	getStocksJSON(t, h, "/api/stocks/market-calendar", &cal)
	if len(cal.Markets) != 2 || len(cal.Events) != 1 || cal.Events[0].Date != soon || cal.Events[0].Symbol != "9E0001" {
		t.Fatalf("calendar events = %+v", cal.Events)
	}
}

// The KOSPI 200 review goes in at the June and December expiry's close, MSCI's at the KRX close before
// its effective date, and MSCI's announcement is listed on its own date.
func TestIndexReviewEvents(t *testing.T) {
	titles := func(from, to string) []string {
		var out []string
		for _, e := range indexReviewEvents(from, to) {
			out = append(out, e.Date+" "+e.Market+" "+e.Title)
		}
		return out
	}
	if got := titles("2027-05-01", "2027-06-30"); !slices.Equal(got, []string{
		"2027-05-10 US MSCI 5월 리뷰 발표", "2027-05-27 KR MSCI 5월 리뷰 종가 반영(05/28 적용)", "2027-06-10 KR 코스피200 정기변경 종가 반영(06/11 적용)",
	}) {
		t.Fatalf("May-June 2027 = %q", got)
	}
	if got := titles("2027-02-01", "2027-03-05"); !slices.Equal(got, []string{
		"2027-02-09 US MSCI 2월 리뷰 발표", "2027-02-26 KR MSCI 2월 리뷰 종가 반영(03/01 적용)",
	}) {
		t.Fatalf("February 2027 = %q", got)
	}
	if got := titles("2027-12-01", "2027-12-31"); !slices.Equal(got, []string{"2027-12-09 KR 코스피200 정기변경 종가 반영(12/10 적용)"}) {
		t.Fatalf("December 2027 = %q", got)
	}
}

// The weekly review lists the index reviews and the ETFs' ex-dates beside the rest, marking estimates.
func TestWeeklyScheduleLinesIndexAndDistributions(t *testing.T) {
	sc := WeeklySchedule{Rebalances: indexReviewEvents("2027-06-07", "2027-06-13"),
		Distributions: []ScheduleEvent{{Date: "2027-06-08", Market: "KR", Title: "가상 ETF 분배락", Estimated: true}}}
	got := strings.Join(weeklyScheduleLines(sc), "\n")
	if got != "06/08(화) · ETF 가상 ETF 분배락(추정)\n06/10(목) · 지수 코스피200 정기변경 종가 반영\\(06/11 적용\\)" {
		t.Fatalf("lines = %q", got)
	}
}
