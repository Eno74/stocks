package shared

import (
	"maps"
	"sync"
	"time"
	_ "time/tzdata" // America/New_York and Asia/Seoul even where the OS has no zone database
)

// NewYork is the America/New_York location of the US exchanges.
var NewYork, _ = time.LoadLocation("America/New_York")

// KRXHolidays are the weekday closures of the Korea Exchange by year, as KRX lists them (KRX 휴장일,
// open.krx.co.kr): public and substitute holidays, Labor Day, election days and the year-end closure.
// KRX publishes a year in December and may add a temporary holiday later. These built-in tables are
// the fallback and the second opinion of the calendar the server reads from the broker every day
// (MarketDay); a new year or an added day is one line here (and in web/src/stocks/marketSchedule.ts).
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

// Hours are a regular session's open and close in minutes after local midnight. A KRX close is the
// end of its closing auction.
type Hours struct{ Open, Close int }

var (
	KRXHours  = Hours{9 * 60, 15*60 + 30} // Seoul
	NYSEHours = Hours{9*60 + 30, 16 * 60} // New York
)

// KRXSpecialHours are the KRX trading days whose regular session moves, by YYYY-MM-DD: the year's
// first session opens at 10:00, and on the college entrance exam day (수능) the session runs
// 10:00–16:30. KRX announces each a few weeks ahead; the exam day is the Ministry of Education's
// (2027-11-18, announced 2025-06-01) with the hours KRX has set for it every year.
var KRXSpecialHours = map[string]Hours{
	"2026-11-19": {10 * 60, 16*60 + 30},
	"2027-01-04": {10 * 60, 15*60 + 30},
	"2027-11-18": {10 * 60, 16*60 + 30},
}

// NYSESpecialHours are the NYSE early closes (13:00 New York) by YYYY-MM-DD, as NYSE announces them
// with its holidays.
var NYSESpecialHours = map[string]Hours{
	"2026-11-27": {9*60 + 30, 13 * 60},
	"2026-12-24": {9*60 + 30, 13 * 60},
	"2027-11-26": {9*60 + 30, 13 * 60},
}

// Day is one market date: whether the regular session runs and, when it does, its hours.
type Day struct {
	Open  bool
	Hours Hours
}

// Stricter is the conservative merge of two answers for one date: closed when either is, else the
// later open and the earlier close (closed when that leaves nothing).
func Stricter(a, b Day) Day {
	if !a.Open || !b.Open {
		return Day{}
	}
	h := Hours{Open: max(a.Hours.Open, b.Hours.Open), Close: min(a.Hours.Close, b.Hours.Close)}
	if h.Open >= h.Close {
		return Day{}
	}
	return Day{Open: true, Hours: h}
}

// MarketLocation is the location of market ("KR" Seoul, "US" New York); nil for another market.
func MarketLocation(market string) *time.Location {
	switch market {
	case "KR":
		return Seoul
	case "US":
		return NewYork
	}
	return nil
}

func weekend(local time.Time) bool {
	wd := local.Weekday()
	return wd == time.Saturday || wd == time.Sunday
}

// TableDay is the built-in tables' answer for market on the date of local (in the market's location):
// closed on a weekend or a listed holiday, else the regular hours or the special hours of the date.
// listed is false when the tables lack local's year (or the market).
func TableDay(market string, local time.Time) (day Day, listed bool) {
	holidays, hours, special := KRXHolidays, KRXHours, KRXSpecialHours
	switch market {
	case "KR":
	case "US":
		holidays, hours, special = NYSEHolidays, NYSEHours, NYSESpecialHours
	default:
		return Day{}, false
	}
	days, listed := holidays[local.Year()]
	if weekend(local) {
		return Day{}, listed
	}
	date := local.Format("01-02")
	for _, d := range days {
		if d == date {
			return Day{}, listed
		}
	}
	if h, ok := special[local.Format(DateLayout)]; ok {
		hours = h
	}
	return Day{Open: true, Hours: hours}, listed
}

// Fetched is the calendar of one market read from an outside source (the broker's market calendar):
// its days by market-local YYYY-MM-DD, where it came from and when the newest day was read.
type Fetched struct {
	Source string
	At     time.Time
	Days   map[string]Day
}

var (
	fetchedMu sync.RWMutex
	fetched   = map[string]Fetched{}
)

// SetFetched replaces the fetched calendar of market; a calendar without days removes it.
func SetFetched(market string, f Fetched) {
	fetchedMu.Lock()
	defer fetchedMu.Unlock()
	if len(f.Days) == 0 {
		delete(fetched, market)
		return
	}
	f.Days = maps.Clone(f.Days)
	fetched[market] = f
}

// FetchedOf is the fetched calendar of market (without its days) and whether there is one.
func FetchedOf(market string) (Fetched, bool) {
	fetchedMu.RLock()
	defer fetchedMu.RUnlock()
	f, ok := fetched[market]
	f.Days = nil
	return f, ok
}

func fetchedDay(market, date string) (Day, bool) {
	fetchedMu.RLock()
	defer fetchedMu.RUnlock()
	d, ok := fetched[market].Days[date]
	return d, ok
}

// MarketDay is the regular session of market ("KR" or "US") on the date of t in the market's
// location, from the fetched calendar and the built-in tables (docs/trading.md 7): where both answer,
// the stricter of the two (Stricter); where one does, its answer. known is false for a weekday neither
// covers and for an unknown market; a weekend is always known and closed.
func MarketDay(market string, t time.Time) (day Day, known bool) {
	loc := MarketLocation(market)
	if loc == nil {
		return Day{}, false
	}
	local := t.In(loc)
	if weekend(local) {
		return Day{}, true
	}
	table, listed := TableDay(market, local)
	got, ok := fetchedDay(market, local.Format(DateLayout))
	switch {
	case ok && listed:
		return Stricter(got, table), true
	case ok:
		return got, true
	case listed:
		return table, true
	}
	return Day{}, false
}
