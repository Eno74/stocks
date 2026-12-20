package trading

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// The holiday calendar refresh (docs/trading.md 7 '휴장일 표 갱신'): once a day the server reads the
// broker's regular session of every weekday of the coming weeks, keeps it in market_calendar with its
// source and read time, and hands shared the fresh days, which shared.MarketDay merges with the
// built-in tables. Where they differ the stricter answer holds and the owner is told.
const (
	// CalendarSourceToss names Toss's market calendar (/api/v1/market-calendar/KR and US).
	CalendarSourceToss = "toss"
	// calendarAhead is how many days are read, today first.
	calendarAhead = 45
	// calendarNeed is how many days, today first, must have a fetched answer; a weekday without one is
	// answered by the built-in tables alone and alerted.
	calendarNeed = 30
	// calendarFresh is how old a stored day may be and still be used.
	calendarFresh = 7 * 24 * time.Hour
	// calendarRefresh is how often the days are read again; a refresh with a problem is tried again
	// after calendarRetry.
	calendarRefresh = 24 * time.Hour
	calendarRetry   = time.Hour
	// calendarPace spaces the reads: Toss's MARKET_INFO group, which the exchange rate shares, takes 3 a
	// second.
	calendarPace = 500 * time.Millisecond
	// calendarListed caps the disagreements one alert lists.
	calendarListed = 10
)

// CalendarDayFunc reads the broker's regular session of market ("KR" or "US") on a market-local date
// (YYYY-MM-DD). An answer that cannot be had is an error, never a closed day.
type CalendarDayFunc func(ctx context.Context, market, date string) (shared.Day, error)

// TossCalendarDay reads a day of Toss's market calendar through the market-data capability of a Toss
// client. A KRX day counts only with the KRX closing auction (Toss leaves it out when only NXT trades),
// and its session ends 10 minutes after the auction starts; the open is rounded up to the minute and
// the close down.
func TossCalendarDay(m *toss.Market) CalendarDayFunc {
	return func(ctx context.Context, market, date string) (shared.Day, error) {
		loc := shared.MarketLocation(market)
		if loc == nil {
			return shared.Day{}, fmt.Errorf("toss market calendar: unknown market %q", market)
		}
		regular, err := tossRegular(ctx, m, market, date)
		if err != nil {
			return shared.Day{}, err
		}
		if regular == nil || market == "KR" && regular.Auction == nil {
			return shared.Day{}, nil
		}
		open, err := time.Parse(time.RFC3339, regular.Start)
		end, err2 := time.Parse(time.RFC3339, regular.End)
		if err != nil || err2 != nil {
			return shared.Day{}, errTossQuote
		}
		if market == "KR" {
			auction, err := time.Parse(time.RFC3339, *regular.Auction)
			if err != nil {
				return shared.Day{}, errTossQuote
			}
			end = auction.Add(krxClosingAuction)
		}
		open, end = open.In(loc), end.In(loc)
		if open.Format(shared.DateLayout) != date || end.Format(shared.DateLayout) != date {
			return shared.Day{}, errTossQuote
		}
		opening := int(math.Ceil(float64(open.Hour()*3600+open.Minute()*60+open.Second()) / 60))
		closing := end.Hour()*60 + end.Minute()
		if opening >= closing {
			return shared.Day{}, errTossQuote
		}
		return shared.Day{Open: true, Hours: shared.Hours{Open: opening, Close: closing}}, nil
	}
}

// CalendarRefresher keeps the fetched market calendar: Run reads it once a day (Refresh), stores it
// and hands it to shared (Load). Its alerts go to the trading channel; nil alerts only log.
type CalendarRefresher struct {
	db     *sql.DB
	read   CalendarDayFunc
	source string
	alerts *Alerts
	pace   time.Duration
	// days are the fresh stored days last loaded, by market and date.
	days map[string]map[string]shared.Day
	// failing is whether the owner was told of a refresh problem that has not cleared.
	failing bool
	// told are the disagreements alerted, by market, date and both answers.
	told map[string]bool
}

// NewCalendarRefresher reads the calendar through read, naming it source in market_calendar.
func NewCalendarRefresher(db *sql.DB, read CalendarDayFunc, source string, alerts *Alerts) *CalendarRefresher {
	return &CalendarRefresher{db: db, read: read, source: source, alerts: alerts, pace: calendarPace, told: map[string]bool{}}
}

var calendarMarkets = []string{"KR", "US"}

// Run loads the stored calendar, then refreshes it when it is a day old, and an hour after a refresh
// with a problem, until ctx ends.
func (c *CalendarRefresher) Run(ctx context.Context) {
	last, err := c.Load(ctx, time.Now())
	if err != nil {
		log.Printf("market calendar: load: %v", err)
	}
	for {
		if now := time.Now(); now.Sub(last) >= calendarRefresh {
			if c.Refresh(ctx, now) {
				last = now
			}
		}
		if shared.Sleep(ctx, calendarRetry) != nil {
			return
		}
	}
}

// Load hands shared the days of market_calendar read from c's source within calendarFresh of now, and
// returns when the newest of them was read (zero without any).
func (c *CalendarRefresher) Load(ctx context.Context, now time.Time) (time.Time, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT market, date, open, open_min, close_min, fetched_at FROM market_calendar
		WHERE source = ? AND fetched_at >= ?`, c.source, now.Add(-calendarFresh).UnixMilli())
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	days := map[string]map[string]shared.Day{}
	at := map[string]int64{}
	for rows.Next() {
		var (
			market, date string
			open         bool
			openMin      sql.NullInt64
			closeMin     sql.NullInt64
			fetched      int64
		)
		if err := rows.Scan(&market, &date, &open, &openMin, &closeMin, &fetched); err != nil {
			return time.Time{}, err
		}
		if days[market] == nil {
			days[market] = map[string]shared.Day{}
		}
		day := shared.Day{Open: open}
		if open {
			day.Hours = shared.Hours{Open: int(openMin.Int64), Close: int(closeMin.Int64)}
		}
		days[market][date] = day
		at[market] = max(at[market], fetched)
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, err
	}
	var newest int64
	for _, market := range calendarMarkets {
		shared.SetFetched(market, shared.Fetched{Source: c.source, At: time.UnixMilli(at[market]), Days: days[market]})
		newest = max(newest, at[market])
	}
	c.days = days
	if newest == 0 {
		return time.Time{}, nil
	}
	return time.UnixMilli(newest), nil
}

// store keeps market's day of date as read at now.
func (c *CalendarRefresher) store(ctx context.Context, market, date string, day shared.Day, now time.Time) error {
	var openMin, closeMin any
	if day.Open {
		openMin, closeMin = day.Hours.Open, day.Hours.Close
	}
	_, err := c.db.ExecContext(ctx, `INSERT INTO market_calendar (market, date, open, open_min, close_min, source, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (market, date) DO UPDATE SET open = excluded.open, open_min = excluded.open_min,
		close_min = excluded.close_min, source = excluded.source, fetched_at = excluded.fetched_at`,
		market, date, day.Open, openMin, closeMin, c.source, now.UnixMilli())
	return err
}

// weekdays are the weekdays of the n days from market's date of now, at noon in its location.
func weekdays(market string, now time.Time, n int) []time.Time {
	loc := shared.MarketLocation(market)
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), local.Day(), 12, 0, 0, 0, loc)
	var out []time.Time
	for i := range n {
		d := start.AddDate(0, 0, i)
		if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday {
			out = append(out, d)
		}
	}
	return out
}

// Refresh reads every weekday of the next calendarAhead days of each market, stores what it read and
// loads the calendar again. It alerts once when a read fails or a weekday of the next calendarNeed days
// has no fresh answer (the built-in tables then answer alone) and once when that clears, and once for
// each day the fetched calendar and the built-in tables answer differently. It reports whether there
// was no problem.
func (c *CalendarRefresher) Refresh(ctx context.Context, now time.Time) bool {
	var problems []string
	for _, market := range calendarMarkets {
		failed := 0
		for i, d := range weekdays(market, now, calendarAhead) {
			if i > 0 && shared.Sleep(ctx, c.pace) != nil {
				return false
			}
			date := d.Format(shared.DateLayout)
			day, err := c.read(ctx, market, date)
			if err == nil {
				err = c.store(ctx, market, date, day, now)
			}
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				log.Printf("market calendar: %s %s: %v", market, date, err)
				failed++
			}
		}
		if failed > 0 {
			problems = append(problems, fmt.Sprintf("%s %d일을 읽지 못했습니다.", market, failed))
		}
	}
	if _, err := c.Load(ctx, now); err != nil {
		log.Printf("market calendar: load: %v", err)
		problems = append(problems, "저장한 표를 읽지 못했습니다.")
	}
	for _, market := range calendarMarkets {
		missing := 0
		for _, d := range weekdays(market, now, calendarNeed) {
			if _, ok := c.days[market][d.Format(shared.DateLayout)]; !ok {
				missing++
			}
		}
		if missing > 0 {
			problems = append(problems, fmt.Sprintf("%s 다음 %d일 가운데 평일 %d일은 받은 표가 없어 내장 표로만 판단합니다.", market, calendarNeed, missing))
		}
	}
	c.reportDisagreements(now)
	switch {
	case len(problems) > 0 && !c.failing:
		c.failing = true
		log.Printf("market calendar: %s", strings.Join(problems, " "))
		c.alerts.calendarFailed(problems, now)
	case len(problems) > 0:
		log.Printf("market calendar: %s", strings.Join(problems, " "))
	case c.failing:
		c.failing = false
		log.Print("market calendar: refreshed again")
		c.alerts.calendarRecovered(now)
	}
	return len(problems) == 0
}

// dayText is a day as an alert shows it: 휴장 or its hours.
func dayText(d shared.Day) string {
	if !d.Open {
		return "휴장"
	}
	return fmt.Sprintf("%02d:%02d–%02d:%02d", d.Hours.Open/60, d.Hours.Open%60, d.Hours.Close/60, d.Hours.Close%60)
}

// reportDisagreements alerts the days of the next calendarAhead days, not alerted before, whose fetched
// answer differs from the built-in tables' in a year the tables list.
func (c *CalendarRefresher) reportDisagreements(now time.Time) {
	var lines []string
	for _, market := range calendarMarkets {
		for _, d := range weekdays(market, now, calendarAhead) {
			date := d.Format(shared.DateLayout)
			got, ok := c.days[market][date]
			table, listed := shared.TableDay(market, d)
			if !ok || !listed || got == table {
				continue
			}
			line := fmt.Sprintf("%s %s: %s %s, 내장 표 %s → %s", market, date, c.source, dayText(got), dayText(table),
				dayText(shared.Stricter(got, table)))
			if c.told[line] {
				continue
			}
			c.told[line] = true
			log.Printf("market calendar: differs from the built-in table: %s %s", market, date)
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 {
		c.alerts.calendarDisagrees(lines, now)
	}
}
