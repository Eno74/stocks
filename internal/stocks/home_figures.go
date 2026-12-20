package stocks

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"stocks/internal/shared"
)

// Figures of the home and the watchlist rail read from what the collectors stored; neither route calls
// a provider. GET /api/stocks/watchlist/figures gives each watchlist symbol its newest market cap (the
// heatmap's tile sizes) and its daily closes of the last month (the rail's lines). GET
// /api/stocks/recent-filings lists the watchlist's filings and broker report changes of the last week
// (the home's 새 공시·리포트 and the 아침 요약's 새 자료 line).

const (
	// recentFilingsWindow is how far back a filing or report counts as new: the morning summary's lookback.
	recentFilingsWindow = morningLookback
	// recentFilingsMax caps the list; the stock tab's filings sub-tab has the rest.
	recentFilingsMax = 8
)

// WatchFigures is one watchlist symbol's stored figures. MarketCap is the newest fundamentals
// snapshot's (price × shares, in Currency) as of CapDate; both nil without one. Closes are the stored
// daily closes from one month before the newest one, oldest first.
type WatchFigures struct {
	Symbol    string        `json:"symbol"`
	Currency  string        `json:"currency"`
	MarketCap *float64      `json:"marketCap"`
	CapDate   *string       `json:"capDate"`
	Closes    []MarketPoint `json:"closes"`
}

// WatchlistFigures answers GET /api/stocks/watchlist/figures in watchlist order. Configured: the server
// has the KIS key the market caps come from.
type WatchlistFigures struct {
	Configured bool           `json:"configured"`
	Items      []WatchFigures `json:"items"`
}

// monthCloses reads symbol's stored closes from one month before its newest close, oldest first.
func monthCloses(ctx context.Context, q queryer, symbol string) ([]MarketPoint, error) {
	out := []MarketPoint{}
	var newest string
	if err := q.QueryRowContext(ctx, `SELECT coalesce(max(date), '') FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ?`, symbol).Scan(&newest); err != nil || newest == "" {
		return out, err
	}
	asOf, err := time.Parse(shared.DateLayout, newest)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT date, close FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ? AND date >= ? ORDER BY date`, symbol, monthsBefore(asOf, 1).Format(shared.DateLayout))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p MarketPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Server) getWatchlistFigures(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, err := s.watchlistOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	caps, err := latestFundamentals(r.Context(), s.db, symbols)
	if err != nil {
		shared.InternalError(w, "read fundamentals", err)
		return
	}
	out := WatchlistFigures{Configured: s.stocks.kis != nil, Items: make([]WatchFigures, 0, len(symbols))}
	missing := false
	for _, symbol := range symbols {
		row := WatchFigures{Symbol: symbol, Currency: stockCurrencyOf(symbol)}
		if f, ok := caps[symbol]; ok {
			row.MarketCap = f.MarketCap
			row.CapDate = &f.Date
		} else {
			missing = true
		}
		if row.Closes, err = monthCloses(r.Context(), s.db, symbol); err != nil {
			shared.InternalError(w, "read closes", err)
			return
		}
		out.Items = append(out.Items, row)
	}
	// A symbol just added has no snapshot until the collector's next run; ask for it now.
	if missing && s.fundamentals != nil {
		s.fundamentals.kick()
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// RecentFiling is one new item of a watchlist symbol: a filing (Filing set) or the broker opinion and
// target price changes of one Seoul date (Report set: the first of them by broker; Changes: how many
// there were, 0 for a filing). Date is the filing's market-local date or the changes' date.
type RecentFiling struct {
	Symbol  string           `json:"symbol"`
	Name    string           `json:"name"`
	Date    string           `json:"date"`
	Filing  *StockDisclosure `json:"filing"`
	Report  *ConsensusChange `json:"report"`
	Changes int              `json:"changes"`
}

// RecentFilings answers GET /api/stocks/recent-filings: the watchlist's filings and days of broker report
// changes of the last recentFilingsWindow, newest first, at most recentFilingsMax. DART: domestic
// filings are read (DART_API_KEY is set). Consensus: the server collects broker reports (KIS key).
type RecentFilings struct {
	DART      bool           `json:"dart"`
	Consensus bool           `json:"consensus"`
	Items     []RecentFiling `json:"items"`
}

// recentFilings reads the stored disclosure copies and consensus changes of symbols; it never fetches.
// Projected releases are not filings, and consensus-wide and EPS estimate changes are not reports.
func (s *Server) recentFilings(ctx context.Context, symbols []string, now time.Time) (RecentFilings, error) {
	out := RecentFilings{
		DART:      s.disclosures != nil && s.disclosures.dart.configured(),
		Consensus: s.stocks.consensus != nil,
		Items:     []RecentFiling{},
	}
	from := now.Add(-recentFilingsWindow)
	names := s.stocks.stockNames(ctx, symbols)
	for _, symbol := range symbols {
		name := cmp.Or(names[symbol], symbol)
		// A domestic copy without the DART key is as unconfigured as the timeline says.
		if s.disclosures != nil && (out.DART || stockMarketOf(symbol) != "KR") {
			st, err := s.disclosures.load(ctx, symbol)
			if err != nil {
				return out, err
			}
			if st != nil {
				fromDay, today := marketToday(symbol, from), marketToday(symbol, now)
				for _, x := range st.items {
					if !x.Estimated && x.Date >= fromDay && x.Date <= today {
						out.Items = append(out.Items, RecentFiling{Symbol: symbol, Name: name, Date: x.Date, Filing: &x})
					}
				}
			}
		}
		latest, err := latestConsensus(ctx, s.db, symbol, "")
		if err != nil {
			return out, err
		}
		if latest == nil {
			continue
		}
		_, changes, err := consensusSince(ctx, s.db, symbol, latest.Source, from.In(shared.Seoul).Format(shared.DateLayout))
		if err != nil {
			return out, err
		}
		// One item per date; changes come newest first, then by broker.
		for _, ch := range changes {
			if ch.Broker == nil || ch.Field == "eps" {
				continue
			}
			if last := len(out.Items) - 1; last >= 0 && out.Items[last].Report != nil && out.Items[last].Symbol == symbol && out.Items[last].Date == ch.Date {
				out.Items[last].Changes++
				continue
			}
			out.Items = append(out.Items, RecentFiling{Symbol: symbol, Name: name, Date: ch.Date, Report: &ch, Changes: 1})
		}
	}
	// Newest first; on one date an accepted time goes first, then filings before reports.
	slices.SortStableFunc(out.Items, func(a, b RecentFiling) int {
		return cmp.Or(cmp.Compare(b.Date, a.Date), cmp.Compare(filingAt(b), filingAt(a)), cmp.Compare(filingRank(a), filingRank(b)))
	})
	out.Items = out.Items[:min(len(out.Items), recentFilingsMax)]
	return out, nil
}

func filingAt(f RecentFiling) string {
	if f.Filing == nil || f.Filing.At == nil {
		return ""
	}
	return *f.Filing.At
}

func filingRank(f RecentFiling) int {
	if f.Filing != nil {
		return 0
	}
	return 1
}

func (s *Server) getRecentFilings(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, err := s.watchlistOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	now := time.Now()
	if s.disclosures != nil {
		now = s.disclosures.now()
	}
	out, err := s.recentFilings(r.Context(), symbols, now)
	if err != nil {
		shared.InternalError(w, "recent filings", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
