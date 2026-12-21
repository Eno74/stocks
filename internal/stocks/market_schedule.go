package stocks

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The market-wide schedule of the weekly review (weekly_review.go): FOMC decisions, US CPI releases,
// option expiries, the KOSPI 200 and MSCI index reviews and the exchanges' closures in a span of Seoul
// dates. Closures and the days that move an expiry or a review's close come from the merged calendar
// the order sessions use (shared.MarketDay). The page computes the same schedule in the browser
// (web/src/stocks/marketSchedule.ts); the FOMC, CPI and MSCI tables are the same official dates, and
// TestScheduleTablesMatchThePage keeps them so. A new year is a line in both.

// fomcDecisionDays are the second days of the FOMC meetings, New York dates (federalreserve.gov).
var fomcDecisionDays = []string{
	"2026-01-28", "2026-03-18", "2026-04-29", "2026-06-17", "2026-07-29", "2026-09-16", "2026-10-28", "2026-12-09",
	"2027-01-27", "2027-03-17", "2027-04-28", "2027-06-09", "2027-07-28", "2027-09-15", "2027-11-17",
}

// cpiReleases are the BLS CPI releases at 08:30 New York: release date and reference month.
var cpiReleases = [][2]string{
	{"2026-11-10", "2026-10"}, {"2026-12-10", "2026-11"}, {"2027-01-13", "2026-12"}, {"2027-02-11", "2027-01"},
	{"2027-03-10", "2027-02"}, {"2027-04-13", "2027-03"}, {"2027-05-12", "2027-04"}, {"2027-06-10", "2027-05"},
	{"2027-07-14", "2027-06"}, {"2027-08-11", "2027-07"}, {"2027-09-14", "2027-08"}, {"2027-10-14", "2027-09"},
	{"2027-11-10", "2027-10"}, {"2027-12-10", "2027-11"},
}

// msciReviews are MSCI's regular index reviews: the review's month, the announcement date and the
// effective date, as MSCI published them on 2026-11-11 (msci.com, "MSCI Announces the Next Eight Index
// Review Dates"). The changes go in at the close of the last trading day before the effective date.
var msciReviews = [][3]string{
	{"2027-02", "2027-02-09", "2027-03-01"}, {"2027-05", "2027-05-10", "2027-05-28"},
	{"2027-08", "2027-08-12", "2027-09-01"}, {"2027-11", "2027-11-11", "2027-12-01"},
	{"2028-02", "2028-02-10", "2028-03-01"}, {"2028-05", "2028-05-11", "2028-06-01"},
	{"2028-08", "2028-08-14", "2028-09-01"}, {"2028-11", "2028-11-13", "2028-12-01"},
}

// ScheduleEvent is one dated item of the weekly review's schedule: Date in Seoul for the FOMC and CPI
// releases, with Time "HH:MM" Seoul; else the market's local date, with an earnings release's timing
// ("장 전", "장 후") as Time when known. Market is "KR" or "US"; Symbol is set for earnings.
type ScheduleEvent struct {
	Date      string  `json:"date"`
	Time      *string `json:"time"`
	Market    string  `json:"market"`
	Title     string  `json:"title"`
	Symbol    *string `json:"symbol"`
	Estimated bool    `json:"estimated"`
}

// newYorkAt is the Seoul date and time of hour:minute New York on the New York date day.
func newYorkAt(day string, hour, minute int) (string, string) {
	d, err := time.ParseInLocation(shared.DateLayout, day, shared.NewYork)
	if err != nil {
		return day, ""
	}
	at := time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, shared.NewYork).In(shared.Seoul)
	return at.Format(shared.DateLayout), at.Format("15:04")
}

// indicatorEvents are the FOMC decisions and CPI releases whose Seoul date is in [from, to].
func indicatorEvents(from, to string) []ScheduleEvent {
	out := []ScheduleEvent{}
	add := func(date, clock, title string) {
		if date >= from && date <= to {
			out = append(out, ScheduleEvent{Date: date, Time: new(clock), Market: "US", Title: title})
		}
	}
	for _, day := range fomcDecisionDays {
		date, clock := newYorkAt(day, 14, 0)
		add(date, clock, "FOMC 금리 결정")
	}
	for _, r := range cpiReleases {
		date, clock := newYorkAt(r[0], 8, 30)
		var month int
		fmt.Sscanf(r[1][5:], "%d", &month)
		add(date, clock, fmt.Sprintf("미국 CPI (%d월)", month))
	}
	return out
}

// nthWeekday is the nth (1-based) weekday wd of a month.
func nthWeekday(year int, month time.Month, wd time.Weekday, n int) time.Time {
	first := time.Date(year, month, 1, 12, 0, 0, 0, time.UTC)
	return first.AddDate(0, 0, (int(wd)-int(first.Weekday())+7)%7+(n-1)*7)
}

// openOnOrBefore is the latest day at or before d that open trades on.
func openOnOrBefore(d time.Time, open func(time.Time) bool) time.Time {
	for !open(d) {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// sessionOn is the regular session of market on the date of d (a noon UTC date) from the merged
// calendar (shared.MarketDay: the broker's fetched calendar and the built-in tables); known is false
// for a weekday neither covers.
func sessionOn(market string, d time.Time) (shared.Day, bool) {
	return shared.MarketDay(market, time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, shared.MarketLocation(market)))
}

// openOn reports whether market trades on the date of d; a date the calendar does not know counts as
// a trading day, as the tables count a weekday of an unlisted year.
func openOn(market string, d time.Time) bool {
	day, known := sessionOn(market, d)
	return day.Open || !known
}

// expiryEvents are the monthly option expiries in [from, to]: KOSPI 200 options on the second
// Thursday (the KRX trading day before when closed), US monthly options on the third Friday (the NYSE
// trading day before when closed); March, June, September and December are the quarterly ones.
func expiryEvents(from, to string) []ScheduleEvent {
	start, err := time.Parse(shared.DateLayout, from)
	if err != nil {
		return nil
	}
	krOpen := func(d time.Time) bool { return openOn("KR", d) }
	usOpen := func(d time.Time) bool { return openOn("US", d) }
	out := []ScheduleEvent{}
	for m := time.Date(start.Year(), start.Month(), 1, 12, 0, 0, 0, time.UTC); m.Format(shared.DateLayout) <= to; m = m.AddDate(0, 1, 0) {
		quarter := m.Month()%3 == 0
		kr := openOnOrBefore(nthWeekday(m.Year(), m.Month(), time.Thursday, 2), krOpen).Format(shared.DateLayout)
		us := openOnOrBefore(nthWeekday(m.Year(), m.Month(), time.Friday, 3), usOpen).Format(shared.DateLayout)
		krTitle, usTitle := "국내 옵션 만기", "미국 옵션 만기"
		if quarter {
			krTitle, usTitle = "국내 선물·옵션 동시만기", "미국 트리플 위칭"
		}
		if kr >= from && kr <= to {
			out = append(out, ScheduleEvent{Date: kr, Market: "KR", Title: krTitle})
		}
		if us >= from && us <= to {
			out = append(out, ScheduleEvent{Date: us, Market: "US", Title: usTitle})
		}
	}
	return out
}

// indexReviewEvents are the index reviews in [from, to] that index funds trade at a close: the KOSPI
// 200's regular review in June and December, applied the trading day after the quarterly expiry (KRX
// 코스피200 지수 방법론), so the funds trade at the expiry's close; and MSCI's quarterly reviews, on
// their announcement date (New York) and at the KRX close before their effective date. The KOSPI 200
// review's announcement has no fixed date (a KRX notice, usually two to three weeks before) and is not
// listed.
func indexReviewEvents(from, to string) []ScheduleEvent {
	start, err := time.Parse(shared.DateLayout, from)
	if err != nil {
		return nil
	}
	krOpen := func(d time.Time) bool { return openOn("KR", d) }
	out := []ScheduleEvent{}
	add := func(date, market, title string) {
		if date >= from && date <= to {
			out = append(out, ScheduleEvent{Date: date, Market: market, Title: title})
		}
	}
	for m := time.Date(start.Year(), start.Month(), 1, 12, 0, 0, 0, time.UTC); m.Format(shared.DateLayout) <= to; m = m.AddDate(0, 1, 0) {
		if m.Month() != time.June && m.Month() != time.December {
			continue
		}
		expiry := openOnOrBefore(nthWeekday(m.Year(), m.Month(), time.Thursday, 2), krOpen)
		effective := expiry.AddDate(0, 0, 1)
		for !krOpen(effective) {
			effective = effective.AddDate(0, 0, 1)
		}
		add(expiry.Format(shared.DateLayout), "KR", fmt.Sprintf("코스피200 정기변경 종가 반영(%s 적용)", shortDate(effective.Format(shared.DateLayout))))
	}
	for _, r := range msciReviews {
		month, _ := strconv.Atoi(r[0][5:])
		add(r[1], "US", fmt.Sprintf("MSCI %d월 리뷰 발표", month))
		effective, err := time.Parse(shared.DateLayout, r[2])
		if err != nil {
			continue
		}
		last := openOnOrBefore(effective.AddDate(0, 0, -1), krOpen).Format(shared.DateLayout)
		add(last, "KR", fmt.Sprintf("MSCI %d월 리뷰 종가 반영(%s 적용)", month, shortDate(r[2])))
	}
	slices.SortStableFunc(out, func(a, b ScheduleEvent) int { return strings.Compare(a.Date, b.Date) })
	return out
}

// closureEvents are the KRX and NYSE weekday closures and the days whose regular session moves (a
// late open, an early close) in [from, to], each on its market's local date, from the merged calendar
// the order sessions use.
func closureEvents(from, to string) []ScheduleEvent {
	start, err := time.Parse(shared.DateLayout, from)
	if err != nil {
		return nil
	}
	out := []ScheduleEvent{}
	for d := start; d.Format(shared.DateLayout) <= to; d = d.AddDate(0, 0, 1) {
		date := d.Format(shared.DateLayout)
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		for _, m := range []struct {
			market, name string
			regular      shared.Hours
		}{{"KR", "국내", shared.KRXHours}, {"US", "미국", shared.NYSEHours}} {
			day, known := sessionOn(m.market, d)
			switch {
			case !known:
			case !day.Open:
				out = append(out, ScheduleEvent{Date: date, Market: m.market, Title: m.name + " 증시 휴장"})
			case day.Hours == m.regular:
			case day.Hours.Open == m.regular.Open:
				out = append(out, ScheduleEvent{Date: date, Market: m.market, Title: m.name + " 증시 " + clock(day.Hours.Close) + " 조기 폐장(현지)"})
			case day.Hours.Close == m.regular.Close:
				out = append(out, ScheduleEvent{Date: date, Market: m.market, Title: m.name + " 증시 " + clock(day.Hours.Open) + " 늦게 개장(현지)"})
			default:
				out = append(out, ScheduleEvent{Date: date, Market: m.market, Title: fmt.Sprintf("%s 증시 %s~%s 정규장(현지)", m.name,
					clock(day.Hours.Open), clock(day.Hours.Close))})
			}
		}
	}
	return out
}
