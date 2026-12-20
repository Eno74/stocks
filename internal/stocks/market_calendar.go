package stocks

import (
	"log"
	"sync"
	"time"

	"stocks/internal/shared"
)

var krxHolidayUnknown, nyseHolidayUnknown sync.Map // year -> logged

// krxTradingDay reports whether the Korea Exchange trades on the Seoul date of t: a weekday that is
// not in shared.KRXHolidays. A year missing from the table counts every weekday, with one log line.
func krxTradingDay(t time.Time) bool {
	return exchangeDay("KRX", shared.KRXHolidays, &krxHolidayUnknown, t.In(shared.Seoul))
}

// nyseTradingDay reports whether NYSE trades on the New York date of t, as krxTradingDay does for KRX.
func nyseTradingDay(t time.Time) bool {
	return exchangeDay("NYSE", shared.NYSEHolidays, &nyseHolidayUnknown, t.In(newYork))
}

// exchangeDay reports whether local's date is a weekday missing from holidays. A year the table lacks
// counts every weekday and is logged once.
func exchangeDay(exchange string, holidays map[int][]string, unknown *sync.Map, local time.Time) bool {
	trading, listed := shared.TradingDay(holidays, local)
	if trading && !listed {
		if _, logged := unknown.LoadOrStore(local.Year(), true); !logged {
			log.Printf("no %s holiday list for %d (shared/calendar.go): every weekday counts as a trading day", exchange, local.Year())
		}
	}
	return trading
}

// regularSession reports whether market ("KR" or "US") is in its regular session at t: 09:00–15:30
// Seoul on a KRX trading day, 09:30–16:00 New York on an NYSE trading day. Pre-market, after-hours
// and NXT trading are outside it; an early close counts until 16:00 and a late open from 09:00.
func regularSession(market string, t time.Time) bool {
	hours, loc, day := shared.KRXHours, shared.Seoul, krxTradingDay
	if market == "US" {
		hours, loc, day = shared.NYSEHours, newYork, nyseTradingDay
	}
	local := t.In(loc)
	minute := local.Hour()*60 + local.Minute()
	return minute >= hours.Open && minute < hours.Close && day(local)
}
