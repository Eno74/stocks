package stocks

import (
	"context"
	"math"
	"net/http"
	"time"

	"stocks/internal/shared"
)

// Market level: whether the S&P 500 and the KOSPI stand far above, under or near their 200-day average
// now, and what followed the month ends of the past in the same state (GET /api/stocks/market-level, the
// card on top of the auto-trading strategy screen). Shown only: the trading engine, the grades and the
// market weather do not read it.
//
// The state now comes from the stored index candles (stock_daily_candles). The past comes from the longer
// index history the Yahoo collector stores under its own symbols (stock_yahoo_candles, levelIndexes):
// each month end is judged on the closes up to it only, and what is measured starts the month after.

const (
	// levelAverageDays is the length of the moving average and levelOverheat how far above it a close
	// must be to count as overheated.
	levelAverageDays = 200
	levelOverheat    = 0.10
	// levelSpanDays: the closes of the average must lie within this many calendar days (200 sessions take
	// about 300), so a history with a hole in it gives no state rather than an old average.
	levelSpanDays = 340
	// levelMonthEndDays: a month whose last stored close is more than this many days before its last day
	// has no month end. The longest holidays close a market for about ten days.
	levelMonthEndDays = 11
	// levelHorizon is the months a past month end is measured over; month ends closer than that share
	// part of their year, so they count as one period (levelSample.add).
	levelHorizon = 12
	// levelEpsilon absorbs the rounding of the average: a close exactly on a bound is not past it.
	levelEpsilon = 1e-9
)

// The states of an index against its average.
const (
	levelHot    = "hot"    // more than levelOverheat above
	levelNormal = "normal" // from the average up to levelOverheat above, both included
	levelBelow  = "below"  // under the average
)

// levelIndex is one index of the card and where its past comes from. state is the Yahoo symbol whose
// closes give the past states, the same price index as code; value the one whose closes give the returns.
type levelIndex struct {
	code, market string
	loc          *time.Location
	state, value string
	dividends    bool // value reinvests dividends
}

// levelIndexes: Yahoo has the S&P 500 with dividends (from 1988) and the KOSPI only without them (from
// the end of 1996).
var levelIndexes = []levelIndex{
	{"SPX", "US", newYork, "^GSPC", "^SP500TR", true},
	{"KOSPI", "KR", shared.Seoul, "^KS11", "^KS11", false},
}

// levelHistoryStart is how far back the index histories are fetched: 200 sessions before the first month
// of the longest value series.
var levelHistoryStart = time.Date(1987, time.January, 1, 0, 0, 0, 0, time.UTC)

// symbols are the Yahoo symbols x needs, each once.
func (x levelIndex) symbols() []string {
	if x.state == x.value {
		return []string{x.state}
	}
	return []string{x.state, x.value}
}

// MarketLevels is the served answer. Rates are fractions (0.012 = 1.2%).
type MarketLevels struct {
	AverageDays int           `json:"averageDays"`
	Overheat    float64       `json:"overheat"`
	Indices     []MarketLevel `json:"indices"` // S&P 500, KOSPI
}

// MarketLevel is one index: State "hot", "normal" or "below", nil when the stored candles do not make an
// average (Days of the AverageDays closes are there). Date is the newest stored close, nil without one.
// PastStatus: "ok", "pending" (no history stored yet) or "failed" (the last fetch failed; what is stored
// is still served).
type MarketLevel struct {
	Code       string     `json:"code"`
	Date       *string    `json:"date"`
	State      *string    `json:"state"`
	Gap        *float64   `json:"gap"`        // close / average - 1
	YearReturn *float64   `json:"yearReturn"` // price return over one year
	Days       int        `json:"days"`
	PastStatus string     `json:"pastStatus"`
	Past       *LevelPast `json:"past"` // nil without a state or a history
}

// LevelPast is what followed the past month ends in the state of now (Same) and all of them (All), and the
// two ways to have held the index since the first: out of it, in cash without interest, during the month
// after each month end in the state (Sold), and always in it (Held). No costs or taxes are taken off.
type LevelPast struct {
	From      string      `json:"from"`    // first judged month, YYYY-MM
	Through   string      `json:"through"` // newest close of the history
	Dividends bool        `json:"dividends"`
	Same      LevelSample `json:"same"`
	All       LevelSample `json:"all"`
	Sold      LevelPath   `json:"sold"`
	Held      LevelPath   `json:"held"`
}

// LevelSample are month ends whose next year is over: how many, how many periods apart (see add), the mean
// return of that year and the share of them that rose; nil without any.
type LevelSample struct {
	Months  int      `json:"months"`
	Periods int      `json:"periods"`
	Mean    *float64 `json:"mean"`
	Up      *float64 `json:"up"`
}

// LevelPath is the yearly return and the deepest fall from a high, on month ends; nil without a month.
type LevelPath struct {
	Yearly   *float64 `json:"yearly"`
	Drawdown *float64 `json:"drawdown"`
}

// levelStateOf judges the newest of closes (oldest first, positive): its distance from the average of the
// last levelAverageDays closes. state is "" when fewer lie within levelSpanDays; days is how many do.
func levelStateOf(closes []dailyClose) (state string, gap float64, days int) {
	if len(closes) == 0 {
		return "", 0, 0
	}
	last := closes[len(closes)-1]
	from := addDate(last.date, -levelSpanDays)
	sum := 0.0
	for i := len(closes) - 1; i >= 0 && days < levelAverageDays && closes[i].date >= from; i-- {
		sum += closes[i].close
		days++
	}
	if days < levelAverageDays {
		return "", 0, days
	}
	gap = last.close/(sum/levelAverageDays) - 1
	switch {
	case gap > levelOverheat+levelEpsilon:
		state = levelHot
	case gap < -levelEpsilon:
		state = levelBelow
	default:
		state = levelNormal
	}
	return state, gap, days
}

// levelMonthEnd is the last close of a finished month: closes[at], month counted from year 0.
type levelMonthEnd struct{ month, at int }

// levelMonthEnds are the month ends of closes, oldest first. The newest month is left out until a close of
// a later one is there, and so is a month whose last days are missing (levelMonthEndDays).
func levelMonthEnds(closes []dailyClose) []levelMonthEnd {
	var out []levelMonthEnd
	for i := range len(closes) - 1 {
		if closes[i].date[:7] == closes[i+1].date[:7] {
			continue
		}
		day, err := time.Parse(shared.DateLayout, closes[i].date)
		if err != nil {
			continue
		}
		if next := day.AddDate(0, 0, levelMonthEndDays); next.Month() != day.Month() {
			out = append(out, levelMonthEnd{day.Year()*12 + int(day.Month()) - 1, i})
		}
	}
	return out
}

// levelSample collects the year after month ends given oldest first.
type levelSample struct {
	months, periods, up int
	sum                 float64
	period              int // month that opened the running period
}

// add counts month and the return of its next year. Periods are counted from the oldest month on: a month
// opens a new one when its year does not overlap the year of the month that opened the last one.
func (s *levelSample) add(month int, r float64) {
	if s.months == 0 || month-s.period >= levelHorizon {
		s.periods++
		s.period = month
	}
	s.months++
	s.sum += r
	if r > 0 {
		s.up++
	}
}

func (s levelSample) served() LevelSample {
	out := LevelSample{Months: s.months, Periods: s.periods}
	if s.months > 0 {
		out.Mean, out.Up = new(s.sum/float64(s.months)), new(float64(s.up)/float64(s.months))
	}
	return out
}

// levelPath compounds monthly growths.
type levelPath struct {
	months            int
	value, high, fall float64
}

func (p *levelPath) add(growth float64) {
	if p.months == 0 {
		p.value, p.high = 1, 1
	}
	p.months++
	p.value *= growth
	p.high = max(p.high, p.value)
	p.fall = min(p.fall, p.value/p.high-1)
}

func (p levelPath) served() LevelPath {
	if p.months == 0 {
		return LevelPath{}
	}
	return LevelPath{Yearly: new(math.Pow(p.value, 12/float64(p.months)) - 1), Drawdown: new(p.fall)}
}

// levelPastOf measures what followed the month ends in state. states gives each month end's state from the
// closes up to it; values the returns from that month end on. A month without a month end in values a year
// later is in no sample, and one without the next month's is in neither path. nil without a judged month.
func levelPastOf(state string, states, values []dailyClose) *LevelPast {
	priced := make(map[int]float64)
	for _, m := range levelMonthEnds(values) {
		priced[m.month] = values[m.at].close
	}
	first := -1
	var same, all levelSample
	var sold, held levelPath
	for _, m := range levelMonthEnds(states) {
		now, ok := priced[m.month]
		if !ok {
			continue
		}
		then, _, _ := levelStateOf(states[:m.at+1])
		if then == "" {
			continue
		}
		if first < 0 {
			first = m.month
		}
		if later, ok := priced[m.month+levelHorizon]; ok {
			r := later/now - 1
			all.add(m.month, r)
			if then == state {
				same.add(m.month, r)
			}
		}
		if next, ok := priced[m.month+1]; ok {
			held.add(next / now)
			if then == state {
				sold.add(1)
			} else {
				sold.add(next / now)
			}
		}
	}
	if first < 0 {
		return nil
	}
	return &LevelPast{
		From:    time.Date(first/12, time.Month(first%12+1), 1, 0, 0, 0, 0, time.UTC).Format("2006-01"),
		Through: min(states[len(states)-1].date, values[len(values)-1].date),
		Same:    same.served(), All: all.served(), Sold: sold.served(), Held: held.served(),
	}
}

// yahooPriceQuery reads closes without dividends; the total return index has them in its level.
const yahooPriceQuery = `SELECT date, close FROM stock_yahoo_candles WHERE symbol = ? AND date >= ? ORDER BY date`

// marketLevel reads and measures one index.
func (s *Server) marketLevel(ctx context.Context, x levelIndex, now time.Time) (MarketLevel, error) {
	out := MarketLevel{Code: x.code, PastStatus: "ok"}
	// Two years hold the average and the one-year return; a series that stopped longer ago has no state.
	closes, err := loadDailyCloses(ctx, s.db, indexClosesQuery, x.code, now.AddDate(-2, 0, 0).Format(shared.DateLayout))
	if err != nil {
		return out, err
	}
	closes = positiveCloses(closes)
	state, gap, days := levelStateOf(closes)
	out.Days = days
	if len(closes) > 0 {
		returns, err := periodReturns(x.code, closes)
		if err != nil {
			return out, err
		}
		out.Date = returns.Date
		if year := returns.Returns["1y"]; year != nil {
			out.YearReturn = &year.Change
		}
	}
	history := map[string][]dailyClose{}
	for _, symbol := range x.symbols() {
		got, err := loadDailyCloses(ctx, s.db, yahooPriceQuery, symbol, "")
		if err != nil {
			return out, err
		}
		if len(got) == 0 {
			out.PastStatus = "pending"
		}
		history[symbol] = got
	}
	if s.yahoo != nil && s.yahoo.levelFailed(x.code) {
		out.PastStatus = "failed"
	}
	if state == "" {
		return out, nil
	}
	out.State, out.Gap = &state, &gap
	if past := levelPastOf(state, history[x.state], history[x.value]); past != nil {
		past.Dividends = x.dividends
		out.Past = past
	}
	return out, nil
}

// getMarketLevel serves GET /api/stocks/market-level from stored rows; it never calls Yahoo.
func (s *Server) getMarketLevel(w http.ResponseWriter, r *http.Request, _ int64) {
	out := MarketLevels{AverageDays: levelAverageDays, Overheat: levelOverheat, Indices: make([]MarketLevel, len(levelIndexes))}
	for i, x := range levelIndexes {
		level, err := s.marketLevel(r.Context(), x, time.Now())
		if err != nil {
			shared.InternalError(w, "read market level", err)
			return
		}
		out.Indices[i] = level
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
