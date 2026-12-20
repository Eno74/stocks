package shared

import (
	"time"
	_ "time/tzdata" // America/New_York and Asia/Seoul even where the OS has no zone database
)

// NewYork is the America/New_York location of the US exchanges.
var NewYork, _ = time.LoadLocation("America/New_York")

// KRXHolidays are the weekday closures of the Korea Exchange by year, as KRX lists them (KRX 휴장일,
// open.krx.co.kr): public and substitute holidays, Labor Day, election days and the year-end closure.
// KRX publishes a year in December and may add a temporary holiday later; a new year or an added day
// is one line here (and in web/src/stocks/marketSchedule.ts).
var KRXHolidays = map[int][]string{
	2026: {"01-01", "02-16", "02-17", "02-18", "03-02", "05-01", "05-05", "05-25", "06-03", "07-17",
		"08-17", "09-24", "09-25", "10-05", "10-09", "12-25", "12-31"},
	2027: {"01-01", "02-08", "02-09", "03-01", "05-03", "05-05", "05-13", "07-19", "08-16", "09-14",
		"09-15", "09-16", "10-04", "10-11", "12-27", "12-31"},
}

// NYSEHolidays are the weekday closures of the New York Stock Exchange (and Nasdaq) by year, as NYSE
// lists them (nyse.com/markets/hours-calendars). Early closes are in NYSESpecialHours.
var NYSEHolidays = map[int][]string{
	2026: {"01-01", "01-19", "02-16", "04-03", "05-25", "06-19", "07-03", "09-07", "11-26", "12-25"},
	2027: {"01-01", "01-18", "02-15", "03-26", "05-31", "06-18", "07-05", "09-06", "11-25", "12-24"},
}

// Hours are a regular session's open and close in minutes after local midnight.
type Hours struct{ Open, Close int }

var (
	KRXHours  = Hours{9 * 60, 15*60 + 30} // Seoul
	NYSEHours = Hours{9*60 + 30, 16 * 60} // New York
)

// KRXSpecialHours are the KRX trading days whose regular session moves, by YYYY-MM-DD: the year's
// first session opens at 10:00, and on the college entrance exam day (수능) the session runs
// 10:00–16:30. KRX announces each; the exam day of a year is added when it does.
var KRXSpecialHours = map[string]Hours{
	"2026-11-19": {10 * 60, 16*60 + 30},
	"2027-01-04": {10 * 60, 15*60 + 30},
}

// NYSESpecialHours are the NYSE early closes (13:00 New York) by YYYY-MM-DD, as NYSE announces them
// with its holidays.
var NYSESpecialHours = map[string]Hours{
	"2026-11-27": {9*60 + 30, 13 * 60},
	"2026-12-24": {9*60 + 30, 13 * 60},
	"2027-11-26": {9*60 + 30, 13 * 60},
}

// TradingDay reports whether local's date is a weekday missing from holidays, and whether holidays
// lists local's year at all. A weekday of a year without a list counts as trading.
func TradingDay(holidays map[int][]string, local time.Time) (trading, listed bool) {
	days, listed := holidays[local.Year()]
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false, listed
	}
	date := local.Format("01-02")
	for _, d := range days {
		if d == date {
			return false, listed
		}
	}
	return true, listed
}
