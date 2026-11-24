// Package stocks serves /api/stocks/*: watchlists, ledgers and rules per account, and the shared
// market data (quotes, candles, events, consensus, fundamentals, flows, news, grades, market weather
// and sentiment) its background collectors store. The backtest command and the factor and range
// studies behind `backtest -study` and `backtest -range` also live here; no route reaches the studies.
package stocks

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
)

// Server holds the stocks market data clients, collectors and the shared database.
type Server struct {
	db     *sql.DB
	stocks *stocksService  // nil: DASHBOARD_STOCKS_EMAIL unset
	events *eventCollector // set with stocks
	// fundamentals and flows are set with stocks when KIS is configured; nil: no collector (tests run them themselves).
	fundamentals *fundamentalsCollector
	flows        *flowCollector
	// news is set with stocks when KIS is configured; nil: GET /api/stocks/news answers configured false.
	news *newsCollector
	// shortVolume is set with stocks: FINRA short volume, synced by the US candle collection.
	shortVolume *shortVolumeCollector
	// sentiment is set with stocks; nil (tests): the handler reads the stored rows with a fresh collector.
	sentiment *sentimentCollector

	weather *weatherCollector // FRED market weather; reports "unconfigured" without FRED_API_KEY

	gradePreviews gradePreviews // GET /api/stocks/grades/symbol for untracked symbols
	// universe is the grade universe by market (gradeUniverses; nil in tests unless set): collected
	// with the tracked symbols and the comparison set of accounts with fewer than gradeMinPeers.
	universe map[string][]string
	gradesMu sync.Mutex // one updateGrades at a time: the candle, consensus and fundamentals runs start it
}

// New builds the stocks server over db. Stocks stay disabled (every route answers 403) unless
// DASHBOARD_STOCKS_EMAIL is set.
func New(db *sql.DB) *Server {
	s := &Server{db: db}
	s.stocks = newStocksService()
	s.universe = gradeUniverses
	if s.stocks != nil {
		s.events = newEventCollector(s)
		s.events.estimates = newAlphaVantageSource()
		s.shortVolume = newShortVolumeCollector(s)
	}
	if s.stocks != nil && s.stocks.kis != nil {
		s.fundamentals = newFundamentalsCollector(s)
		s.fundamentals.edgar = newEdgarSource(s.stocks.owner)
		s.flows = newFlowCollector(s)
		s.news = newNewsCollector(s)
	}
	if s.stocks != nil {
		s.sentiment = newSentimentCollector(db, s.stocks.kis)
	}
	s.weather = newWeatherCollector(db)
	return s
}

// Start runs the background collectors New configured until ctx ends.
func (s *Server) Start(ctx context.Context) {
	if s.events != nil {
		go s.events.run(ctx)
	}
	if s.stocks != nil && (s.stocks.toss != nil || s.stocks.kis != nil) {
		go newCandleCollector(s).run(ctx)
	}
	if s.stocks != nil && s.stocks.consensus != nil {
		go newConsensusCollector(s).run(ctx)
	}
	if s.fundamentals != nil {
		go s.fundamentals.run(ctx)
	}
	if s.flows != nil {
		go s.flows.run(ctx)
	}
	if s.sentiment != nil {
		go s.sentiment.run(ctx)
	}
	if s.weather.configured() {
		go s.weather.run(ctx)
	}
}

// Register adds the stocks routes to mux. authed resolves the signed-in user; the stocks
// account check (owner or member) runs inside it.
func (s *Server) Register(mux *http.ServeMux, authed func(func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc) {
	stocksAuthed := func(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
		return authed(s.member(h))
	}
	mux.HandleFunc("GET /api/stocks/watchlist", stocksAuthed(s.getStockWatchlist))
	mux.HandleFunc("PUT /api/stocks/watchlist", stocksAuthed(s.putStockWatchlist))
	mux.HandleFunc("GET /api/stocks/accounts", stocksAuthed(s.listStockAccounts))
	mux.HandleFunc("POST /api/stocks/accounts", stocksAuthed(s.createStockAccount))
	mux.HandleFunc("PATCH /api/stocks/accounts/{id}", stocksAuthed(s.renameStockAccount))
	mux.HandleFunc("DELETE /api/stocks/accounts/{id}", stocksAuthed(s.deleteStockAccount))
	mux.HandleFunc("POST /api/stocks/manual-trades", stocksAuthed(s.createManualTrade))
	mux.HandleFunc("PATCH /api/stocks/manual-trades/{id}", stocksAuthed(s.updateManualTrade))
	mux.HandleFunc("DELETE /api/stocks/manual-trades/{id}", stocksAuthed(s.deleteManualTrade))
	mux.HandleFunc("GET /api/stocks/rules", stocksAuthed(s.listStockRules))
	mux.HandleFunc("POST /api/stocks/rules", stocksAuthed(s.createStockRule))
	mux.HandleFunc("PATCH /api/stocks/rules/{id}", stocksAuthed(s.updateStockRule))
	mux.HandleFunc("DELETE /api/stocks/rules/{id}", stocksAuthed(s.deleteStockRule))
	mux.HandleFunc("GET /api/stocks/search", stocksAuthed(s.searchStocks))
	mux.HandleFunc("GET /api/stocks/quotes", stocksAuthed(s.getStockQuotes))
	mux.HandleFunc("GET /api/stocks/candles", stocksAuthed(s.getStockCandles))
	mux.HandleFunc("GET /api/stocks/indices", stocksAuthed(s.getMarketIndices))
	mux.HandleFunc("GET /api/stocks/portfolio", stocksAuthed(s.getPortfolio))
	mux.HandleFunc("GET /api/stocks/trades", stocksAuthed(s.getStockTrades))
	mux.HandleFunc("GET /api/stocks/events", stocksAuthed(s.getStockEvents))
	mux.HandleFunc("GET /api/stocks/consensus", stocksAuthed(s.getStockConsensus))
	mux.HandleFunc("GET /api/stocks/grades", stocksAuthed(s.getStockGrades))
	mux.HandleFunc("GET /api/stocks/grades/history", stocksAuthed(s.getStockGradeHistory))
	mux.HandleFunc("GET /api/stocks/grades/symbol", stocksAuthed(s.getStockGrade))
	mux.HandleFunc("GET /api/stocks/grades/backtest", stocksAuthed(s.getStockGradeBacktest))
	mux.HandleFunc("GET /api/stocks/fundamentals", stocksAuthed(s.getStockFundamentals))
	mux.HandleFunc("GET /api/stocks/flows", stocksAuthed(s.getStockFlows))
	mux.HandleFunc("GET /api/stocks/market-weather", stocksAuthed(s.getMarketWeather))
	mux.HandleFunc("GET /api/stocks/sentiment", stocksAuthed(s.getMarketSentiment))
	mux.HandleFunc("GET /api/stocks/news", stocksAuthed(s.getStockNews))
}
