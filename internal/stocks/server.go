// Package stocks serves /api/stocks/*: watchlists per account, and the shared market data (quotes,
// live prices, candles, events, consensus, fundamentals, valuation bands, flows, news, filings, insider
// trades, 13F institutional holdings, grades, market weather, sentiment and market flows) its background
// collectors store. The backtest command and the factor and range studies behind `backtest -study` and
// `backtest -range` also live here; no route reaches the studies.
package stocks

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"sync/atomic"

	kisapi "stocks/internal/brokerapi/kis"
	tossapi "stocks/internal/brokerapi/toss"
)

// Brokers are the market-data capabilities of the broker clients cmd/server builds; the package never
// sees the clients themselves. A nil field turns that source off.
type Brokers struct {
	Toss *tossapi.Market
	KIS  *kisapi.Market
}

// queryer is a *sql.DB or *sql.Tx for the readers that run in and out of a transaction.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Server holds the stocks market data clients, collectors and the shared database.
type Server struct {
	db     *sql.DB
	stocks *stocksService  // nil: STOCKS_OWNER_EMAIL unset
	events *eventCollector // set with stocks
	// disclosures is set with stocks: the per-symbol DART and EDGAR filing timeline.
	disclosures *disclosureService
	// digests is set with stocks when STOCKS_DEEPSEEK_API_KEY is: the daily AI filing summaries.
	digests *filingDigester
	// insiders is set with stocks: Form 4 and DART insider and major-holder trades of watchlist symbols.
	insiders *insiderService
	// institutions is set with stocks: SEC 13F holdings of the followed managers (STOCKS_13F_MANAGERS).
	institutions *institutionService
	// surprises is set with stocks: Alpha Vantage EPS estimates against EDGAR EPS of US watchlist symbols.
	surprises *surpriseService
	// valuations is set with stocks: EDGAR and DART quarters behind the multiple bands of watchlist symbols.
	valuations *valuationService
	// fundamentals and flows are set with stocks when KIS is configured; nil: no collector (tests run them themselves).
	fundamentals *fundamentalsCollector
	flows        *flowCollector
	// news is set with stocks when KIS is configured; nil: GET /api/stocks/news answers configured false.
	news *newsCollector
	// shortVolume is set with stocks: FINRA short volume, synced by the US candle collection.
	shortVolume *shortVolumeCollector
	// yahoo is set with stocks: Yahoo daily history, splits and dividends, synced by each candle collection.
	yahoo *yahooCollector
	// options is set with stocks: Yahoo option metrics of tracked US symbols, after the US candle collection.
	options *optionCollector
	// sentiment is set with stocks; nil (tests): the handler reads the stored rows with a fresh collector.
	sentiment *sentimentCollector
	// marketFlows is set with stocks, like sentiment: the market-wide flows of the home page's 수급.
	marketFlows *marketFlowCollector
	// etfFlows are the ETFs whose listed shares the market flows follow (WatchETFFlows).
	etfFlows []string

	weather *weatherCollector // FRED market weather; reports "unconfigured" without FRED_API_KEY

	gradePreviews gradePreviews // GET /api/stocks/grades/symbol for untracked symbols
	// universe is the grade universe by market (gradeUniverses; nil in tests unless set): collected
	// with the tracked symbols and the comparison set of accounts with fewer than gradeMinPeers.
	universe map[string][]string
	// trading holds the symbols the auto-trading strategies read (CollectAlso), collected daily with
	// the tracked ones; filings those whose stored filings are kept fresh for them (KeepFilings);
	// releases those whose estimates are asked daily before each release and whose reports are fetched
	// after it (WatchReleases).
	trading  []string
	filings  []string
	releases []string
	// moreFilings, when set, names more symbols whose filings are kept fresh at each refresh
	// (KeepFilingsOf): the auto-trading rule's picks, which change by the week.
	moreFilings func(context.Context) ([]string, error)
	// moreTrading, when set, names more symbols the daily collections fetch at each run
	// (CollectAlsoOf): the trading engine's sleeve symbols now.
	moreTrading func() []string
	// backfills are the symbols the trading engine asked to fetch now (Backfill); collecting is held
	// through a candle collection (with its Yahoo run) and a backfill, so their calls do not overlap.
	backfills  backfills
	collecting sync.Mutex
	// poolGrades caches the composite grades of the pool (PoolGrades).
	poolGrades poolGradeCache
	gradesMu   sync.Mutex // one updateGrades at a time: the candle, consensus and fundamentals runs start it
	// alertsOn is set once PriceAlerts started the Discord alerts: GET /api/stocks/alerts reports it.
	alertsOn atomic.Bool
	// morningAt is set once RunMorningSummary started: GET /api/stocks/morning-summary reports it.
	morningAt atomic.Pointer[MorningTime]
	// weekly is set once RunWeeklyReview started: GET /api/stocks/weekly-reviews reports it.
	weekly atomic.Pointer[weeklyState]
	// premiums keeps the latest ETF premium reads (etf_premium.go).
	premiums etfPremiums
}

// New builds the stocks server over db and the brokers' market data. Stocks stay disabled (every
// route answers 403) unless STOCKS_OWNER_EMAIL is set.
func New(db *sql.DB, brokers Brokers) *Server {
	s := &Server{db: db}
	s.backfills.wake = make(chan struct{}, 1)
	s.stocks = newStocksService(brokers)
	s.universe = gradeUniverses
	if s.stocks != nil {
		s.stocks.sec = newEdgarSource(s.stocks.owner)
		s.events = newEventCollector(s)
		s.disclosures = newDisclosureService(s)
		s.digests = newFilingDigester(s)
		s.insiders = newInsiderService(s)
		s.institutions = newInstitutionService(s)
		s.surprises = newSurpriseService(s)
		s.valuations = newValuationService(s)
		s.events.estimates = newAlphaVantageSource()
		s.shortVolume = newShortVolumeCollector(s)
		s.yahoo = newYahooCollector(s)
		s.options = newOptionCollector(s)
	}
	if s.stocks != nil && s.stocks.kis != nil {
		s.fundamentals = newFundamentalsCollector(s)
		s.fundamentals.edgar = newEdgarSource(s.stocks.owner)
		s.fundamentals.income = &incomeSource{edgar: newEdgarSource(s.stocks.owner)}
		s.flows = newFlowCollector(s)
		s.news = newNewsCollector(s)
	}
	if s.stocks != nil {
		s.sentiment = newSentimentCollector(db, s.stocks.kis)
		s.marketFlows = newMarketFlowCollector(s)
	}
	s.weather = newWeatherCollector(db)
	return s
}

// Enabled reports whether an owner is configured; without one every route answers 403.
func (s *Server) Enabled() bool { return s.stocks != nil }

// StockNames returns the Toss names of symbols (cached for the server's life, Toss asked once for the
// unknown ones); a symbol without one is absent. The trading alerts and Discord replies label stocks
// with it.
func (s *Server) StockNames(ctx context.Context, symbols []string) map[string]string {
	if s.stocks == nil {
		return map[string]string{}
	}
	return s.stocks.stockNames(ctx, symbols)
}

// Allowed reports whether the account with email may sign in and use /api/stocks: the owner
// (STOCKS_OWNER_EMAIL) and nobody else.
func (s *Server) Allowed(email string) bool { return s.stocks != nil && s.stocks.allowed(email) }

// Start runs the background collectors New configured until ctx ends.
func (s *Server) Start(ctx context.Context) {
	if s.events != nil {
		go s.events.run(ctx)
	}
	if s.digests != nil {
		go s.digests.run(ctx)
	}
	if s.disclosures != nil && (len(s.filings) > 0 || s.moreFilings != nil) {
		go s.keepFilings(ctx)
	}
	if s.stocks != nil && (s.stocks.toss != nil || s.stocks.kis != nil) {
		go newCandleCollector(s).run(ctx)
		go s.runBackfill(ctx)
	}
	if s.stocks != nil && s.stocks.live != nil {
		go s.stocks.live.run(ctx)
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
	if s.marketFlows != nil {
		go s.marketFlows.run(ctx)
	}
	if s.weather.configured() {
		go s.weather.run(ctx)
	}
	if s.stocks != nil {
		go s.runMarketEvents(ctx)
	}
}

// Register adds the stocks routes to mux. authed resolves the signed-in user; the stocks
// account check (the owner) runs inside it.
func (s *Server) Register(mux *http.ServeMux, authed func(func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc) {
	stocksAuthed := func(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
		return authed(s.ownerOnly(h))
	}
	mux.HandleFunc("GET /api/stocks/watchlist", stocksAuthed(s.getStockWatchlist))
	mux.HandleFunc("PUT /api/stocks/watchlist", stocksAuthed(s.putStockWatchlist))
	mux.HandleFunc("GET /api/stocks/watchlist/figures", stocksAuthed(s.getWatchlistFigures))
	mux.HandleFunc("GET /api/stocks/recent-filings", stocksAuthed(s.getRecentFilings))
	mux.HandleFunc("GET /api/stocks/search", stocksAuthed(s.searchStocks))
	mux.HandleFunc("GET /api/stocks/quotes", stocksAuthed(s.getStockQuotes))
	mux.HandleFunc("GET /api/stocks/names", stocksAuthed(s.getStockNames))
	mux.HandleFunc("GET /api/stocks/candles", stocksAuthed(s.getStockCandles))
	mux.HandleFunc("GET /api/stocks/live", stocksAuthed(s.getStockLive))
	mux.HandleFunc("GET /api/stocks/indices", stocksAuthed(s.getMarketIndices))
	mux.HandleFunc("GET /api/stocks/fx", stocksAuthed(s.getStockFx))
	mux.HandleFunc("GET /api/stocks/events", stocksAuthed(s.getStockEvents))
	mux.HandleFunc("GET /api/stocks/market-calendar", stocksAuthed(s.getMarketCalendar))
	mux.HandleFunc("GET /api/stocks/consensus", stocksAuthed(s.getStockConsensus))
	mux.HandleFunc("GET /api/stocks/grades", stocksAuthed(s.getStockGrades))
	mux.HandleFunc("GET /api/stocks/grades/history", stocksAuthed(s.getStockGradeHistory))
	mux.HandleFunc("GET /api/stocks/grades/symbol", stocksAuthed(s.getStockGrade))
	mux.HandleFunc("GET /api/stocks/grades/backtest", stocksAuthed(s.getStockGradeBacktest))
	mux.HandleFunc("GET /api/stocks/returns", stocksAuthed(s.getStockReturns))
	mux.HandleFunc("GET /api/stocks/correlation", stocksAuthed(s.getStockCorrelation))
	mux.HandleFunc("GET /api/stocks/fundamentals", stocksAuthed(s.getStockFundamentals))
	mux.HandleFunc("GET /api/stocks/flows", stocksAuthed(s.getStockFlows))
	mux.HandleFunc("GET /api/stocks/etf-premium", stocksAuthed(s.getETFPremium))
	mux.HandleFunc("GET /api/stocks/market-weather", stocksAuthed(s.getMarketWeather))
	mux.HandleFunc("GET /api/stocks/market-level", stocksAuthed(s.getMarketLevel))
	mux.HandleFunc("GET /api/stocks/sentiment", stocksAuthed(s.getMarketSentiment))
	mux.HandleFunc("GET /api/stocks/market-flows", stocksAuthed(s.getMarketFlows))
	mux.HandleFunc("GET /api/stocks/news", stocksAuthed(s.getStockNews))
	mux.HandleFunc("GET /api/stocks/disclosures", stocksAuthed(s.getStockDisclosures))
	mux.HandleFunc("GET /api/stocks/filing-digests", stocksAuthed(s.getFilingDigests))
	mux.HandleFunc("GET /api/stocks/earnings-reaction", stocksAuthed(s.getStockEarningsReaction))
	mux.HandleFunc("GET /api/stocks/earnings-surprise", stocksAuthed(s.getStockEarningsSurprise))
	mux.HandleFunc("GET /api/stocks/valuation", stocksAuthed(s.getStockValuation))
	mux.HandleFunc("GET /api/stocks/insiders", stocksAuthed(s.getStockInsiders))
	mux.HandleFunc("GET /api/stocks/options", stocksAuthed(s.getStockOptions))
	mux.HandleFunc("GET /api/stocks/institutions", stocksAuthed(s.getStockInstitutions))
	mux.HandleFunc("GET /api/stocks/theses", stocksAuthed(s.getStockTheses))
	mux.HandleFunc("GET /api/stocks/theses/scorecard", stocksAuthed(s.getThesisScorecard))
	mux.HandleFunc("POST /api/stocks/theses", stocksAuthed(s.postStockThesis))
	mux.HandleFunc("PATCH /api/stocks/theses/{id}", stocksAuthed(s.patchStockThesis))
	mux.HandleFunc("POST /api/stocks/theses/{id}/cancel", stocksAuthed(s.cancelStockThesis))
	mux.HandleFunc("GET /api/stocks/alerts", stocksAuthed(s.getStockAlerts))
	mux.HandleFunc("PUT /api/stocks/alerts/settings", stocksAuthed(s.putAlertSettings))
	mux.HandleFunc("POST /api/stocks/alerts", stocksAuthed(s.postPriceAlert))
	mux.HandleFunc("DELETE /api/stocks/alerts/{id}", stocksAuthed(s.deletePriceAlert))
	mux.HandleFunc("GET /api/stocks/morning-summary", stocksAuthed(s.getMorningSummary))
	mux.HandleFunc("GET /api/stocks/weekly-reviews", stocksAuthed(s.getWeeklyReviews))
}
