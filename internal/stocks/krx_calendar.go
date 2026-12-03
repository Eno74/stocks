package stocks

import (
	"log"
	"sync"
	"time"

	"stocks/internal/shared"
)

// krxHolidays are the weekday closures of the Korea Exchange by year, as KRX lists them (KRX 휴장일,
// open.krx.co.kr): public and substitute holidays, Labor Day, election days and the year-end closure.
// KRX publishes a year in December and may add a temporary holiday later; a new year or an added day
// is one line here.
var krxHolidays = map[int][]string{
	2026: {"01-01", "02-16", "02-17", "02-18", "03-02", "05-01", "05-05", "05-25", "06-03", "07-17",
		"08-17", "09-24", "09-25", "10-05", "10-09", "12-25", "12-31"},
	2027: {"01-01", "02-08", "02-09", "03-01", "05-03", "05-05", "05-13", "07-19", "08-16", "09-14",
		"09-15", "09-16", "10-04", "10-11", "12-27", "12-31"},
}

var krxHolidayUnknown sync.Map // year -> logged

// krxTradingDay reports whether the Korea Exchange trades on the Seoul date of t: a weekday that is
// not in krxHolidays. A year missing from the table counts every weekday, with one log line.
func krxTradingDay(t time.Time) bool {
	local := t.In(shared.Seoul)
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	days, ok := krxHolidays[local.Year()]
	if !ok {
		if _, logged := krxHolidayUnknown.LoadOrStore(local.Year(), true); !logged {
			log.Printf("no KRX holiday list for %d (krx_calendar.go): every weekday counts as a trading day", local.Year())
		}
		return true
	}
	date := local.Format("01-02")
	for _, d := range days {
		if d == date {
			return false
		}
	}
	return true
}
