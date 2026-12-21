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
// Each closure maps MM-DD to the name the page shows (휴장(성탄절)). NXT closes on the same days.
var KRXHolidays = map[int]map[string]string{
	2026: {"01-01": "신정", "02-16": "설날", "02-17": "설날", "02-18": "설날", "03-02": "삼일절 대체", "05-01": "노동절",
		"05-05": "어린이날", "05-25": "부처님오신날 대체", "06-03": "지방선거", "07-17": "제헌절", "08-17": "광복절 대체",
		"09-24": "추석", "09-25": "추석", "10-05": "개천절 대체", "10-09": "한글날", "12-25": "성탄절", "12-31": "연말 휴장"},
	2027: {"01-01": "신정", "02-08": "설날", "02-09": "설날 대체", "03-01": "삼일절", "05-03": "노동절 대체", "05-05": "어린이날",
		"05-13": "부처님오신날", "07-19": "제헌절 대체", "08-16": "광복절 대체", "09-14": "추석", "09-15": "추석", "09-16": "추석",
		"10-04": "개천절 대체", "10-11": "한글날 대체", "12-27": "성탄절 대체", "12-31": "연말 휴장"},
}

// NYSEHolidays are the weekday closures of the New York Stock Exchange (and Nasdaq, which closes on the
// same days) by year, as NYSE lists them (nyse.com/markets/hours-calendars), with the names the page
// shows. Early closes are in NYSESpecialHours.
var NYSEHolidays = map[int]map[string]string{
	2026: {"01-01": "신정", "01-19": "마틴 루서 킹 데이", "02-16": "대통령의 날", "04-03": "성금요일", "05-25": "메모리얼 데이",
		"06-19": "준틴스", "07-03": "독립기념일 대체", "09-07": "노동절", "11-26": "추수감사절", "12-25": "성탄절"},
	2027: {"01-01": "신정", "01-18": "마틴 루서 킹 데이", "02-15": "대통령의 날", "03-26": "성금요일", "05-31": "메모리얼 데이",
		"06-18": "준틴스 대체", "07-05": "독립기념일 대체", "09-06": "노동절", "11-25": "추수감사절", "12-24": "성탄절 대체"},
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
	if _, closed := days[local.Format("01-02")]; closed {
		return Day{}, listed
	}
	if h, ok := special[local.Format(DateLayout)]; ok {
		hours = h
	}
	return Day{Open: true, Hours: hours}, listed
}

// HolidayName is the built-in tables' name of the closure of market ("KR" or "US") on the date of local
// (in the market's location); "" for a day the tables do not list as a holiday.
func HolidayName(market string, local time.Time) string {
	holidays := KRXHolidays
	if market == "US" {
		holidays = NYSEHolidays
	} else if market != "KR" {
		return ""
	}
	return holidays[local.Year()][local.Format("01-02")]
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
