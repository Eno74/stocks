package trading

import (
	"time"

	"stocks/internal/shared"
)

// krxClosingAuction is the closing single-price auction that ends every KRX session; orders keep out
// of it. The opening auction is before the open, and NYSE trades continuously until its close.
const krxClosingAuction = 10 * time.Minute

// Session is a span of one trading day.
type Session struct{ Open, Close time.Time }

// Contains reports whether t is in [Open, Close).
func (s Session) Contains(t time.Time) bool { return !t.Before(s.Open) && t.Before(s.Close) }

// OrderSession is the continuous regular session of market ("KR" or "US") on the local date of at
// (docs/trading.md 7): KRX 09:00–15:20 Seoul, NYSE 09:30–16:00 New York, moved on the days of
// shared.KRXSpecialHours and shared.NYSESpecialHours. It fails closed: ok is false on a weekend, a
// holiday, a date whose year the holiday table lacks, and an unknown market. Pre-market, after-hours
// and NXT trading are never in it.
func OrderSession(market string, at time.Time) (Session, bool) {
	var (
		loc      *time.Location
		holidays map[int][]string
		hours    shared.Hours
		special  map[string]shared.Hours
		auction  time.Duration
	)
	switch market {
	case "KR":
		loc, holidays, hours, special, auction = shared.Seoul, shared.KRXHolidays, shared.KRXHours, shared.KRXSpecialHours, krxClosingAuction
	case "US":
		loc, holidays, hours, special = shared.NewYork, shared.NYSEHolidays, shared.NYSEHours, shared.NYSESpecialHours
	default:
		return Session{}, false
	}
	local := at.In(loc)
	if trading, listed := shared.TradingDay(holidays, local); !trading || !listed {
		return Session{}, false
	}
	if h, ok := special[local.Format(shared.DateLayout)]; ok {
		hours = h
	}
	y, m, d := local.Date()
	open := time.Date(y, m, d, hours.Open/60, hours.Open%60, 0, 0, loc)
	closing := time.Date(y, m, d, hours.Close/60, hours.Close%60, 0, 0, loc).Add(-auction)
	return Session{Open: open, Close: closing}, true
}

// OrderWindow is when orders may go on the local date of at: OrderSession narrowed by
// LimitWindowOpenMin after its open and LimitWindowCloseMin before its close. ok is false without a
// session, with either margin unset, or when the margins leave nothing.
func OrderWindow(market string, at time.Time, lim Limits) (Session, bool) {
	s, ok := OrderSession(market, at)
	if !ok {
		return Session{}, false
	}
	after, okOpen := lim[LimitWindowOpenMin]
	before, okClose := lim[LimitWindowCloseMin]
	if !okOpen || !okClose {
		return Session{}, false
	}
	s.Open = s.Open.Add(minutes(after))
	s.Close = s.Close.Add(-minutes(before))
	if !s.Open.Before(s.Close) {
		return Session{}, false
	}
	return s, true
}

func minutes(m float64) time.Duration { return time.Duration(m * float64(time.Minute)) }
