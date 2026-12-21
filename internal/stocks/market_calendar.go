package stocks

import (
	"log"
	"net/http"
	"sync"
	"time"

	"stocks/internal/shared"
)

var krxHolidayUnknown, nyseHolidayUnknown sync.Map // year -> logged

// krxTradingDay reports whether the Korea Exchange trades on the Seoul date of t, as shared.MarketDay
// has it (the fetched broker calendar and the built-in tables). A weekday neither covers counts as
// trading, with one log line a year.
func krxTradingDay(t time.Time) bool {
	day, _ := exchangeDay("KR", &krxHolidayUnknown, t)
	return day.Open
}

// nyseTradingDay reports whether NYSE trades on the New York date of t, as krxTradingDay does for KRX.
func nyseTradingDay(t time.Time) bool {
	day, _ := exchangeDay("US", &nyseHolidayUnknown, t)
	return day.Open
}

// exchangeDay is market's day at t (shared.MarketDay). A weekday neither calendar covers is a regular
// trading day and is logged once a year; local is t in the market's location.
func exchangeDay(market string, unknown *sync.Map, t time.Time) (day shared.Day, local time.Time) {
	local = t.In(shared.MarketLocation(market))
	day, known := shared.MarketDay(market, local)
	if known {
		return day, local
	}
	if _, logged := unknown.LoadOrStore(local.Year(), true); !logged {
		log.Printf("no %s holiday list for %d (shared/calendar.go) and no fetched calendar: every weekday counts as a trading day",
			market, local.Year())
	}
	hours := shared.KRXHours
	if market == "US" {
		hours = shared.NYSEHours
	}
	return shared.Day{Open: true, Hours: hours}, local
}

// regularSession reports whether market ("KR" or "US") is in its regular session at t: 09:00–15:30
// Seoul on a KRX trading day, 09:30–16:00 New York on an NYSE trading day, moved on a day of special
// hours (a late open, an early close). Pre-market, after-hours and NXT trading are outside it.
func regularSession(market string, t time.Time) bool {
	unknown := &krxHolidayUnknown
	if market == "US" {
		unknown = &nyseHolidayUnknown
	}
	day, local := exchangeDay(market, unknown, t)
	minute := local.Hour()*60 + local.Minute()
	return day.Open && minute >= day.Hours.Open && minute < day.Hours.Close
}

// calendarBack is how far before today the market calendar answer starts: the month's option expiry
// and export dates the page works out may lie a few weeks back.
const calendarBack = 62 * 24 * time.Hour

// MarketCalendar is the answer of GET /api/stocks/market-calendar: each market's closed weekdays and
// days of special hours from calendarBack before today through the last day the calendars cover, and
// the stored market events (market_events.go) dated from calendarBack before today on.
type MarketCalendar struct {
	Markets []MarketCalendarMarket `json:"markets"`
	Events  []MarketEvent          `json:"events"`
}

// MarketCalendarMarket is one market's calendar. Dates are the market's own (YYYY-MM-DD), times its
// wall clock (HH:MM; a KRX close is the end of the closing auction). Source and FetchedAt name the
// fetched calendar in use (null when only the built-in tables answer).
type MarketCalendarMarket struct {
	Market    string              `json:"market"`
	From      string              `json:"from"`
	To        string              `json:"to"`
	Closed    []MarketClosedDay   `json:"closed"`
	Hours     []MarketSpecialHour `json:"hours"`
	Source    *string             `json:"source"`
	FetchedAt *string             `json:"fetchedAt"`
}

// MarketClosedDay is a closed weekday and the built-in tables' name of the holiday (null for a closure
// only the fetched calendar has).
type MarketClosedDay struct {
	Date string  `json:"date"`
	Name *string `json:"name"`
}

// MarketSpecialHour is a trading day whose regular session is not the usual one.
type MarketSpecialHour struct {
	Date  string `json:"date"`
	Open  string `json:"open"`
	Close string `json:"close"`
}

func clock(minutes int) string {
	return time.Date(2000, 1, 1, minutes/60, minutes%60, 0, 0, time.UTC).Format("15:04")
}

// marketCalendar is market's calendar answer at now. It ends on the last day of the latest year the
// built-in table lists, or of the fetched calendar when that reaches further.
func marketCalendar(market string, now time.Time) MarketCalendarMarket {
	loc := shared.MarketLocation(market)
	regular, holidays := shared.KRXHours, shared.KRXHolidays
	if market == "US" {
		regular, holidays = shared.NYSEHours, shared.NYSEHolidays
	}
	from := now.In(loc).Add(-calendarBack)
	from = time.Date(from.Year(), from.Month(), from.Day(), 12, 0, 0, 0, loc)
	last := from.Year()
	for y := range holidays {
		last = max(last, y)
	}
	to := time.Date(last, 12, 31, 12, 0, 0, 0, loc)
	out := MarketCalendarMarket{Market: market, From: from.Format(shared.DateLayout), Closed: []MarketClosedDay{}, Hours: []MarketSpecialHour{}}
	if f, ok := shared.FetchedOf(market); ok {
		at := f.At.UTC().Format(time.RFC3339)
		out.Source, out.FetchedAt = &f.Source, &at
		// The fetched days reach a few weeks past today.
		if end := now.In(loc).AddDate(0, 0, 120); end.After(to) {
			to = end
		}
	}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		day, known := shared.MarketDay(market, d)
		if !known {
			continue
		}
		out.To = d.Format(shared.DateLayout)
		switch {
		case !day.Open:
			closed := MarketClosedDay{Date: out.To}
			if name := shared.HolidayName(market, d); name != "" {
				closed.Name = &name
			}
			out.Closed = append(out.Closed, closed)
		case day.Hours != regular:
			out.Hours = append(out.Hours, MarketSpecialHour{Date: out.To, Open: clock(day.Hours.Open), Close: clock(day.Hours.Close)})
		}
	}
	return out
}

// getMarketCalendar answers the market calendar the order sessions and the market lookups use, with
// the stored market events.
func (s *Server) getMarketCalendar(w http.ResponseWriter, r *http.Request, _ int64) {
	now := time.Now()
	events, err := s.storedMarketEvents(r.Context(), now.In(shared.Seoul).Add(-calendarBack).Format(shared.DateLayout), "9999-12-31")
	if err != nil {
		shared.InternalError(w, "read market events", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, MarketCalendar{Markets: []MarketCalendarMarket{marketCalendar("KR", now), marketCalendar("US", now)},
		Events: events})
}
