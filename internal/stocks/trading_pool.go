package stocks

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"stocks/internal/shared"
)

// The pool the auto-trading rule picks the judgment sleeve's candidates from each week (docs/trading.md
// 9 '종목 자동 선정'): the collected stocks, their recent bars with volumes, and their composite grades.

// poolGradeTTL is how long a computation of the pool's grades serves: the grades change after each
// market's daily collection, and the engine asks every ten minutes.
const poolGradeTTL = time.Hour

// poolGradeCache is the latest computation of the pool's grades (PoolGrades), one at a time.
type poolGradeCache struct {
	mu     sync.Mutex
	at     time.Time
	grades map[string][]TradingGrade
}

// Pool is the stocks the rule picks from: watch (the owner's watchlist) and the grade universe of both
// markets, the stocks the candle collection fetches every day, sorted.
func (s *Server) Pool(watch []string) []string {
	out := slices.Clone(watch)
	for _, market := range []string{"KR", "US"} {
		out = append(out, s.universe[market]...)
	}
	out = uniqueSymbols(out)
	slices.Sort(out)
	return out
}

// PoolBars reads the stored Toss daily candles of symbols from the date from on, closes and volumes,
// oldest first, by symbol; a symbol without any is missing.
func (s *Server) PoolBars(ctx context.Context, symbols []string, from string) (map[string]PriceHistory, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, open, close, volume FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol IN (SELECT value FROM json_each(?)) AND date >= ? ORDER BY symbol, date`, string(list), from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PriceHistory{}
	for rows.Next() {
		var symbol string
		var b PriceBar
		if err := rows.Scan(&symbol, &b.Date, &b.Open, &b.Close, &b.Volume); err != nil {
			return nil, err
		}
		ph := out[symbol]
		ph.Market, ph.Currency, ph.Bars = stockMarketOf(symbol), stockCurrencyOf(symbol), append(ph.Bars, b)
		out[symbol] = ph
	}
	return out, rows.Err()
}

// PoolGrades are the composite grades of symbols from the date from on, oldest first, by symbol, as the
// daily run grades an account under gradeMinPeers symbols: every stock of the pool (the owner's
// watchlist and the grade universe) ranked within its market on each day of the last gradeHistoryDays
// from the inputs of that day, with the hysteresis from the first of them. Unlike the stored grades
// they are computed again each hour (poolGradeTTL) from what is stored then, so a factor source a
// stock gained since moves its past grades too. A symbol without a grade is missing.
func (s *Server) PoolGrades(ctx context.Context, symbols []string, from string) (map[string][]TradingGrade, error) {
	c := &s.poolGrades
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.grades == nil || now.Sub(c.at) >= poolGradeTTL {
		grades, err := s.computePoolGrades(ctx, now)
		if err != nil {
			return nil, err
		}
		c.grades, c.at = grades, now
	}
	out := map[string][]TradingGrade{}
	for _, sym := range symbols {
		for _, g := range c.grades[sym] {
			if g.Date >= from {
				out[sym] = append(out[sym], g)
			}
		}
	}
	return out, nil
}

// computePoolGrades grades the pool at now (PoolGrades).
func (s *Server) computePoolGrades(ctx context.Context, now time.Time) (map[string][]TradingGrade, error) {
	watch, err := s.OwnerWatchlist(ctx)
	if err != nil {
		return nil, err
	}
	today := now.In(shared.Seoul)
	loadFrom := today.AddDate(0, 0, -gradeCandleDays).Format(shared.DateLayout)
	windowFrom := today.AddDate(0, 0, -gradeHistoryDays).Format(shared.DateLayout)
	var series []*gradeSeries
	for _, sym := range s.Pool(watch) {
		se, err := loadGradeSeries(ctx, s.db, sym, loadFrom)
		if err != nil {
			return nil, err
		}
		series = append(series, se)
	}
	groups := marketGroups(series, nil)
	var days []int
	for _, se := range series {
		for i, d := range se.dates {
			if d >= windowFrom {
				days = append(days, se.days[i])
			}
		}
	}
	slices.Sort(days)
	days = slices.Compact(days)
	out := map[string][]TradingGrade{}
	prev := map[*gradeSeries]*int{}
	for _, day := range days {
		for se, r := range scoreGroups(groups, true, series, day) {
			g := applyHysteresis(r.score, prev[se])
			prev[se] = &g
			out[se.symbol] = append(out[se.symbol], TradingGrade{Date: se.dates[se.indexAt(day)], Grade: g, Score: r.score})
		}
	}
	return out, nil
}
