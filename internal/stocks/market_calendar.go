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

// nyseHolidays are the weekday closures of the New York Stock Exchange (and Nasdaq) by year, as NYSE
// lists them (nyse.com/markets/hours-calendars). The early closes (13:00) are not closures.
var nyseHolidays = map[int][]string{
	2026: {"01-01", "01-19", "02-16", "04-03", "05-25", "06-19", "07-03", "09-07", "11-26", "12-25"},
	2027: {"01-01", "01-18", "02-15", "03-26", "05-31", "06-18", "07-05", "09-06", "11-25", "12-24"},
}

var krxHolidayUnknown, nyseHolidayUnknown sync.Map // year -> logged

// krxTradingDay reports whether the Korea Exchange trades on the Seoul date of t: a weekday that is
// not in krxHolidays. A year missing from the table counts every weekday, with one log line.
func krxTradingDay(t time.Time) bool {
	return exchangeDay("KRX", krxHolidays, &krxHolidayUnknown, t.In(shared.Seoul))
}

// nyseTradingDay reports whether NYSE trades on the New York date of t, as krxTradingDay does for KRX.
func nyseTradingDay(t time.Time) bool {
	return exchangeDay("NYSE", nyseHolidays, &nyseHolidayUnknown, t.In(newYork))
}

// exchangeDay reports whether local's date is a weekday missing from holidays. A year the table lacks
// counts every weekday and is logged once.
func exchangeDay(exchange string, holidays map[int][]string, unknown *sync.Map, local time.Time) bool {
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	days, ok := holidays[local.Year()]
	if !ok {
		if _, logged := unknown.LoadOrStore(local.Year(), true); !logged {
			log.Printf("no %s holiday list for %d (market_calendar.go): every weekday counts as a trading day", exchange, local.Year())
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

// regularSession reports whether market ("KR" or "US") is in its regular session at t: 09:00–15:30
// Seoul on a KRX trading day, 09:30–16:00 New York on an NYSE trading day. Pre-market, after-hours
// and NXT trading are outside it; an early close counts until 16:00.
func regularSession(market string, t time.Time) bool {
	open, closing, loc, day := 9*60, 15*60+30, shared.Seoul, krxTradingDay
	if market == "US" {
		open, closing, loc, day = 9*60+30, 16*60, newYork, nyseTradingDay
	}
	local := t.In(loc)
	minute := local.Hour()*60 + local.Minute()
	return minute >= open && minute < closing && day(local)
}
