package stocks

import (
	"context"
	"net/http"
	"sort"
	"time"

	"dashboard/internal/shared"
)

// Watchlist period returns (#96): GET /api/stocks/returns compares the account's watchlist over fixed
// periods on the stored daily closes of stock_daily_candles. It calls no upstream and stores nothing.
// Each symbol is measured on its own series, so each market's holidays come from its own candles.

// returnPeriods are the compared periods in display order. target is the calendar date whose close is
// the base; on a closed day the base is the close of the trading day before it.
var returnPeriods = []struct {
	id     string
	target func(asOf time.Time) time.Time
}{
	{"1d", func(t time.Time) time.Time { return t.AddDate(0, 0, -1) }},
	{"1w", func(t time.Time) time.Time { return t.AddDate(0, 0, -7) }},
	{"1m", func(t time.Time) time.Time { return monthsBefore(t, 1) }},
	{"3m", func(t time.Time) time.Time { return monthsBefore(t, 3) }},
	{"6m", func(t time.Time) time.Time { return monthsBefore(t, 6) }},
	{"1y", func(t time.Time) time.Time { return monthsBefore(t, 12) }},
	{"ytd", func(t time.Time) time.Time { return time.Date(t.Year()-1, time.December, 31, 0, 0, 0, 0, time.UTC) }},
}

// StockPeriodReturn is one period's price return of a symbol in its own currency.
type StockPeriodReturn struct {
	From   string  `json:"from"`   // trading date of the base close
	Change float64 `json:"change"` // newest close / base close - 1 (0.012 = 1.2%)
}

// StockReturns is one watchlist symbol's returns as of its newest stored close. Date and Close are nil
// without stored candles; a period is nil when the series starts after its target date.
type StockReturns struct {
	Symbol  string                        `json:"symbol"`
	Date    *string                       `json:"date"`
	Close   *float64                      `json:"close"`
	Returns map[string]*StockPeriodReturn `json:"returns"`
}

type dailyClose struct {
	date  string
	close float64
}

// monthsBefore is the same day n months before t, or that month's last day when it is shorter
// (03-31 → 02-28); AddDate would roll over into the next month instead.
func monthsBefore(t time.Time, n int) time.Time {
	first := time.Date(t.Year(), t.Month()-time.Month(n), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(t.Day(), last)-1)
}

// periodReturns measures every period of closes (oldest first, one per date) against the newest close.
func periodReturns(symbol string, closes []dailyClose) (StockReturns, error) {
	out := StockReturns{Symbol: symbol, Returns: make(map[string]*StockPeriodReturn, len(returnPeriods))}
	for _, p := range returnPeriods {
		out.Returns[p.id] = nil
	}
	if len(closes) == 0 {
		return out, nil
	}
	last := closes[len(closes)-1]
	asOf, err := time.Parse(shared.DateLayout, last.date)
	if err != nil {
		return out, err
	}
	out.Date, out.Close = &last.date, &last.close
	for _, p := range returnPeriods {
		target := p.target(asOf).Format(shared.DateLayout)
		// The newest close on or before target; none means the series starts after it.
		i := sort.Search(len(closes), func(i int) bool { return closes[i].date > target }) - 1
		if i < 0 || closes[i].close <= 0 {
			continue
		}
		out.Returns[p.id] = &StockPeriodReturn{From: closes[i].date, Change: last.close/closes[i].close - 1}
	}
	return out, nil
}

// loadReturnCloses reads symbol's stored closes from the base of the longest period on, oldest first.
func loadReturnCloses(ctx context.Context, q queryer, symbol string) ([]dailyClose, error) {
	var newest string
	if err := q.QueryRowContext(ctx, `SELECT coalesce(max(date), '') FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ?`, symbol).Scan(&newest); err != nil || newest == "" {
		return nil, err
	}
	asOf, err := time.Parse(shared.DateLayout, newest)
	if err != nil {
		return nil, err
	}
	earliest := newest
	for _, p := range returnPeriods {
		earliest = min(earliest, p.target(asOf).Format(shared.DateLayout))
	}
	rows, err := q.QueryContext(ctx, `SELECT date, close FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ? AND date >= coalesce((SELECT max(date) FROM stock_daily_candles
			WHERE kind = 'stock' AND symbol = ? AND date <= ?), ?)
		ORDER BY date`, symbol, symbol, earliest, earliest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dailyClose
	for rows.Next() {
		var c dailyClose
		if err := rows.Scan(&c.date, &c.close); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// getStockReturns answers the period returns of the account's watchlist, in watchlist order.
func (s *Server) getStockReturns(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, err := s.watchlistOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	out := make([]StockReturns, 0, len(symbols))
	for _, symbol := range symbols {
		closes, err := loadReturnCloses(r.Context(), s.db, symbol)
		if err != nil {
			shared.InternalError(w, "load stock closes", err)
			return
		}
		row, err := periodReturns(symbol, closes)
		if err != nil {
			shared.InternalError(w, "measure stock returns", err)
			return
		}
		out = append(out, row)
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
