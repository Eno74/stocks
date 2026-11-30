package stocks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Summary: GET /api/summary is the one route another server reads, the dashboard's summary card
// (docs/design.md 7). It answers the owner's watchlist only, in watchlist order, and takes no
// argument that could pick another account. It writes nothing. The route is guarded by the
// summary token (internal/auth), not by a session, so it does not go through ownerOnly().

// summaryMaxItems bounds the answer to the head of the watchlist.
const summaryMaxItems = 20

// Summary is the answer of GET /api/summary. AsOf is the newest time any item's price is of
// (RFC 3339 UTC), nil when no item has a price. Weather is nil until every signal has a value.
type Summary struct {
	AsOf    *string       `json:"asOf"`
	Weather *string       `json:"weather"` // "clear", "partly" or "rain"
	Items   []SummaryItem `json:"items"`
}

// SummaryItem is one watchlist symbol. Price is the Toss quote, or without one the newest stored
// daily close; ChangeRate is its change against the close before it in percent (1.5 = +1.5%).
// A value that is not known is nil, never 0. Name is the symbol when Toss has not named it.
type SummaryItem struct {
	Symbol     string   `json:"symbol"`
	Name       string   `json:"name"`
	Currency   string   `json:"currency"`
	Price      *float64 `json:"price"`
	ChangeRate *float64 `json:"changeRate"`
	Grade      *int     `json:"grade"` // -2..2, the newest stored grade of the owner's list
}

// summaryWeather maps the market weather to the three words of the summary contract; a kind the
// contract does not name is nil.
func summaryWeather(weather string) *string {
	switch weather {
	case "clear", "rain":
	case "partly-cloudy":
		weather = "partly"
	default:
		return nil
	}
	return &weather
}

// ownerID is the owner's account, or false when the owner has not signed in yet.
func (s *Server) ownerID(ctx context.Context) (int64, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email FROM users ORDER BY id`)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid int64
		var email string
		if err := rows.Scan(&uid, &email); err != nil {
			return 0, false, err
		}
		if strings.ToLower(email) == s.stocks.owner {
			return uid, true, nil
		}
	}
	return 0, false, rows.Err()
}

// regularClose is the end of the regular session of symbol's market on date (15:30 Seoul, 16:00
// New York): the time a stored daily close is of.
func regularClose(symbol, date string) (time.Time, error) {
	d, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return time.Time{}, err
	}
	hour, minute := 16, 0
	if stockMarketOf(symbol) == "KR" {
		hour, minute = 15, 30
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, stockLocation(symbol)), nil
}

// storedClose fills price and change rate from the two newest stored daily closes of item's
// symbol and returns the time the newest is of; ok is false without a stored close.
func storedClose(ctx context.Context, q queryer, item *SummaryItem) (at time.Time, ok bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT date, close FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ? ORDER BY date DESC LIMIT 2`, item.Symbol)
	if err != nil {
		return at, false, err
	}
	defer rows.Close()
	var closes []dailyClose
	for rows.Next() {
		var c dailyClose
		if err := rows.Scan(&c.date, &c.close); err != nil {
			return at, false, err
		}
		closes = append(closes, c)
	}
	if err := rows.Err(); err != nil || len(closes) == 0 {
		return at, false, err
	}
	if at, err = regularClose(item.Symbol, closes[0].date); err != nil {
		return at, false, err
	}
	item.Price = &closes[0].close
	if len(closes) == 2 && closes[1].close > 0 {
		rate := (closes[0].close - closes[1].close) / closes[1].close * 100
		item.ChangeRate = &rate
	}
	return at, true, nil
}

// summaryOf assembles the owner's summary as of now.
func (s *Server) summaryOf(ctx context.Context, now time.Time) (Summary, error) {
	out := Summary{Items: []SummaryItem{}}
	c := s.weather
	if c == nil {
		c = &weatherCollector{db: s.db}
	}
	weather, err := c.weather(ctx)
	if err != nil {
		return out, err
	}
	if weather.Weather != nil {
		out.Weather = summaryWeather(*weather.Weather)
	}

	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return out, err
	}
	symbols, err := s.watchlistOf(ctx, uid)
	if err != nil {
		return out, err
	}
	symbols = symbols[:min(len(symbols), summaryMaxItems)]

	// Live quotes when Toss is configured and answers; the stored closes cover everything else.
	var quotes map[string]StockQuote
	names := map[string]string{}
	if s.stocks.toss != nil && len(symbols) > 0 {
		if quotes, err = s.stocks.quotes(ctx, symbols); err != nil {
			log.Printf("summary quotes: %v", err)
		} else {
			// Symbols without a quote (not trading) still have a name; this asks Toss nothing new.
			names = s.stocks.stockNames(ctx, symbols)
		}
	}
	var asOf time.Time
	for _, symbol := range symbols {
		item := SummaryItem{Symbol: symbol, Name: nameOr(names[symbol], symbol), Currency: stockCurrencyOf(symbol)}
		var at time.Time
		var priced bool
		if q, ok := quotes[symbol]; ok {
			item.Name, item.Currency, item.Price, item.ChangeRate = q.Name, q.Currency, &q.Price, q.ChangeRate
			if q.At != nil {
				at, err = time.Parse(time.RFC3339, *q.At)
				priced = err == nil
			}
		} else if at, priced, err = storedClose(ctx, s.db, &item); err != nil {
			return out, err
		}
		// Never ahead of now: a bar stored during its session is not a close yet.
		if priced && at.After(asOf) {
			asOf = at
			if asOf.After(now) {
				asOf = now
			}
		}
		var grade int
		switch err := s.db.QueryRowContext(ctx, `SELECT grade FROM stock_grades WHERE user_id = ? AND symbol = ?
			ORDER BY date DESC LIMIT 1`, uid, symbol).Scan(&grade); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return out, err
		case grade >= -gradeTop && grade <= gradeTop:
			item.Grade = &grade
		}
		out.Items = append(out.Items, item)
	}
	if !asOf.IsZero() {
		at := asOf.UTC().Format(time.RFC3339)
		out.AsOf = &at
	}
	return out, nil
}

// GetSummary serves GET /api/summary. The caller is the summary-token guard of internal/auth; no
// session or account is involved, and the answer is always the owner's.
func (s *Server) GetSummary(w http.ResponseWriter, r *http.Request) {
	if s.stocks == nil {
		http.Error(w, "stocks not enabled", http.StatusServiceUnavailable)
		return
	}
	out, err := s.summaryOf(r.Context(), time.Now())
	if err != nil {
		shared.InternalError(w, "read summary", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
