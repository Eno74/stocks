package stocks

import (
	"context"
	"encoding/json"
	"slices"
)

// The inputs of the auto-trading strategies (docs/trading.md 9): cmd/server hands these readers to
// internal/trading as function values, and the symbols the strategies read join the daily collections.

// CollectAlso adds symbols to the daily collections: the Toss daily candles and the Yahoo history,
// whose closes adjusted for dividends are the strategies' total returns. Call it before Start.
func (s *Server) CollectAlso(symbols []string) {
	s.trading = uniqueSymbols(append(slices.Clone(s.trading), symbols...))
}

// tradingSymbols are the symbols of CollectAlso in market.
func (s *Server) tradingSymbols(market string) []string {
	var out []string
	for _, sym := range s.trading {
		if stockMarketOf(sym) == market {
			out = append(out, sym)
		}
	}
	return out
}

// DailyClose is one stored Yahoo close of a symbol, adjusted for splits and dividends: its
// market-local date ('YYYY-MM-DD') and adj_close.
type DailyClose struct {
	Date  string
	Close float64
}

// TotalReturnCloses reads the stored Yahoo closes adjusted for splits and dividends of symbols from the
// date from on, oldest first, by symbol; a symbol without rows is missing.
func (s *Server) TotalReturnCloses(ctx context.Context, symbols []string, from string) (map[string][]DailyClose, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, adj_close FROM stock_yahoo_candles
		WHERE symbol IN (SELECT value FROM json_each(?)) AND date >= ? ORDER BY symbol, date`, string(list), from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DailyClose{}
	for rows.Next() {
		var symbol string
		var c DailyClose
		if err := rows.Scan(&symbol, &c.Date, &c.Close); err != nil {
			return nil, err
		}
		out[symbol] = append(out[symbol], c)
	}
	return out, rows.Err()
}

// EarningsReport is one stored Alpha Vantage quarter of a symbol (stock_quarterly_eps): the report's
// New York date, its timing ("pre", "post" or "" unknown), the mean analyst EPS estimate and the EPS as
// reported.
type EarningsReport struct {
	Symbol   string
	Date     string
	Timing   string
	Estimate float64
	EPS      float64
}

// EarningsReports reads the stored Alpha Vantage quarters of symbols that have a report date, an
// estimate and a reported EPS. Only what the earnings surprise view fetched is there (watchlist
// symbols, fetched when their tab asks); nothing is fetched here.
func (s *Server) EarningsReports(ctx context.Context, symbols []string) ([]EarningsReport, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, COALESCE(timing, ''), estimate, eps FROM stock_quarterly_eps
		WHERE source = 'alphavantage' AND symbol IN (SELECT value FROM json_each(?))
		AND date IS NOT NULL AND estimate IS NOT NULL AND eps IS NOT NULL ORDER BY symbol, date`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EarningsReport
	for rows.Next() {
		var r EarningsReport
		if err := rows.Scan(&r.Symbol, &r.Date, &r.Timing, &r.Estimate, &r.EPS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
