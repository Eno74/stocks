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
// (docs/trading.md 7): KRX 09:00–15:20 Seoul, NYSE 09:30–16:00 New York, as shared.MarketDay has the
// day from the fetched broker calendar and the built-in tables (the stricter of the two where both
// answer), so special hours (a late open, an early close) move it. It fails closed: ok is false on a
// weekend, a holiday, a weekday neither calendar covers, and an unknown market. Pre-market,
// after-hours and NXT trading are never in it.
func OrderSession(market string, at time.Time) (Session, bool) {
	day, known := shared.MarketDay(market, at)
	if !known || !day.Open {
		return Session{}, false
	}
	var auction time.Duration
	if market == "KR" {
		auction = krxClosingAuction
	}
	local := at.In(shared.MarketLocation(market))
	y, m, d := local.Date()
	loc := local.Location()
	open := time.Date(y, m, d, day.Hours.Open/60, day.Hours.Open%60, 0, 0, loc)
	closing := time.Date(y, m, d, day.Hours.Close/60, day.Hours.Close%60, 0, 0, loc).Add(-auction)
	if !open.Before(closing) {
		return Session{}, false
	}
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
