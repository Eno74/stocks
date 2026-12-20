package stocks

import (
	"fmt"
	"time"

	"stocks/internal/shared"
)

// The market-wide schedule of the weekly review (weekly_review.go): FOMC decisions, US CPI releases,
// option expiries and the exchanges' closures in a span of Seoul dates. The page computes the same
// schedule in the browser (web/src/stocks/marketSchedule.ts); the FOMC and CPI tables are the same
// official dates, and TestScheduleTablesMatchThePage keeps them so. A new year is a line in both.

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

// expiryEvents are the monthly option expiries in [from, to]: KOSPI 200 options on the second
// Thursday (the KRX trading day before when closed), US monthly options on the third Friday (the NYSE
// trading day before when closed); March, June, September and December are the quarterly ones.
func expiryEvents(from, to string) []ScheduleEvent {
	start, err := time.Parse(shared.DateLayout, from)
	if err != nil {
		return nil
	}
	krOpen := func(d time.Time) bool { open, _ := shared.TradingDay(shared.KRXHolidays, d); return open }
	usOpen := func(d time.Time) bool { open, _ := shared.TradingDay(shared.NYSEHolidays, d); return open }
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

// closureEvents are the KRX and NYSE weekday closures and the NYSE early closes in [from, to], each
// on its market's local date.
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
		if open, listed := shared.TradingDay(shared.KRXHolidays, d); !open && listed {
			out = append(out, ScheduleEvent{Date: date, Market: "KR", Title: "국내 증시 휴장"})
		}
		if open, listed := shared.TradingDay(shared.NYSEHolidays, d); !open && listed {
			out = append(out, ScheduleEvent{Date: date, Market: "US", Title: "미국 증시 휴장"})
		}
		if h, ok := shared.NYSESpecialHours[date]; ok {
			out = append(out, ScheduleEvent{Date: date, Market: "US", Title: fmt.Sprintf("미국 증시 %02d:%02d 조기 폐장(현지)", h.Close/60, h.Close%60)})
		}
	}
	return out
}
