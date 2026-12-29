package stocks

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
)

// The inputs of the auto-trading strategies (docs/trading.md 9): cmd/server hands these readers to
// internal/trading as function values, and the symbols the strategies read join the daily collections.
// The filings side is in trading_filings.go.

// CollectAlso adds symbols to the daily collections: the Toss daily candles and the Yahoo history,
// whose closes adjusted for dividends are the strategies' total returns. Call it before Start.
func (s *Server) CollectAlso(symbols []string) {
	s.trading = uniqueSymbols(append(slices.Clone(s.trading), symbols...))
}

// CollectAlsoOf adds to the daily collections, beside CollectAlso's, the symbols more names at each
// run: the trading engine's sleeve symbols as they are now, which a rule-picked stocks sleeve changes
// by the week. more must be safe to call from any goroutine. Call it before Start.
func (s *Server) CollectAlsoOf(more func() []string) { s.moreTrading = more }

// tradingSymbols are the symbols of CollectAlso and CollectAlsoOf in market.
func (s *Server) tradingSymbols(market string) []string {
	all := s.trading
	if s.moreTrading != nil {
		all = uniqueSymbols(append(slices.Clone(all), s.moreTrading()...))
	}
	var out []string
	for _, sym := range all {
		if stockMarketOf(sym) == market {
			out = append(out, sym)
		}
	}
	return out
}

// backfillRetry is how long a symbol Backfill took waits before Backfill takes it again: the engine
// asks for a symbol at every check until its bars are stored, and one a source does not list never
// gets them.
const backfillRetry = time.Hour

// backfills are the symbols Backfill was asked for and not yet fetched, when each was last taken, and
// the signal that wakes the run (runBackfill).
type backfills struct {
	mu      sync.Mutex
	pending map[string]bool
	taken   map[string]time.Time
	wake    chan struct{}
}

// Backfill fetches, soon and in the background, the Toss daily candles and the Yahoo history of
// symbols: the trading engine asks for the sleeve symbols that have no stored bars yet, such as a new
// pick of the stocks sleeve, so their buys need not wait for the next market's collection. It does
// not block; the run skips a symbol it took within backfillRetry. The symbols must also be ones the daily
// collections fetch (CollectAlso, CollectAlsoOf), or the next Yahoo collection prunes their history.
func (s *Server) Backfill(symbols []string) {
	b := &s.backfills
	b.mu.Lock()
	if b.pending == nil {
		b.pending, b.taken = map[string]bool{}, map[string]time.Time{}
	}
	added := false
	for _, sym := range symbols {
		if stockSymbolRe.MatchString(sym) {
			b.pending[sym], added = true, true
		}
	}
	b.mu.Unlock()
	if added {
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
}

// Recollect fetches symbols as Backfill does, whenever they were last taken: the trading engine asks
// for the splits of its holdings around their market's open and while it doubts one, at a pace of its
// own.
func (s *Server) Recollect(symbols []string) {
	b := &s.backfills
	b.mu.Lock()
	for _, sym := range symbols {
		delete(b.taken, sym)
	}
	b.mu.Unlock()
	s.Backfill(symbols)
}

// runBackfill fetches what Backfill asked for each time it is woken, until ctx ends.
func (s *Server) runBackfill(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.backfills.wake:
		}
		s.backfill(ctx, time.Now())
	}
}

// backfill fetches the pending symbols of Backfill as the daily collections do (each series synced:
// a symbol without rows is fetched whole), after any collection in progress. Symbols stay out of the
// log.
func (s *Server) backfill(ctx context.Context, now time.Time) {
	b := &s.backfills
	b.mu.Lock()
	var symbols []string
	for _, sym := range slices.Sorted(maps.Keys(b.pending)) {
		if at, ok := b.taken[sym]; !ok || now.Sub(at) >= backfillRetry || now.Before(at) {
			symbols = append(symbols, sym)
			b.taken[sym] = now
		}
	}
	clear(b.pending)
	b.mu.Unlock()
	if len(symbols) == 0 {
		return
	}
	s.collecting.Lock()
	defer s.collecting.Unlock()
	c := newCandleCollector(s)
	rows, failed, yrows := 0, 0, 0
	for _, m := range candleMarkets {
		var list []string
		for _, sym := range symbols {
			if stockMarketOf(sym) == m.market {
				list = append(list, sym)
			}
		}
		if len(list) == 0 {
			continue
		}
		if toss := s.stocks.toss; toss != nil {
			for _, sym := range list {
				n, err := c.sync(ctx, c.stockSeries(toss, sym), now)
				if err != nil {
					failed++
				}
				rows += n
			}
		}
		if s.yahoo != nil {
			n, _, err := s.yahoo.syncAll(ctx, m.market, list, now)
			yrows += n
			if err != nil {
				log.Printf("backfill: yahoo %s: %v", m.market, err)
			}
		}
	}
	log.Printf("backfill: %d symbols, %d candle rows written, %d failed, %d yahoo rows written", len(symbols), rows, failed, yrows)
}

// OwnerWatchlist is the owner's watchlist in its order, the candidates of the stocks sleeve; none
// without an owner or before the owner first signed in.
func (s *Server) OwnerWatchlist(ctx context.Context) ([]string, error) {
	if s.stocks == nil {
		return nil, nil
	}
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return nil, err
	}
	return s.watchlistOf(ctx, uid)
}

// StoredWatchlist is every stored watchlist symbol by its place in the lists: what the backtest
// command, which reads a database file without an owner, takes for the owner's watchlist (the service
// has one account).
func (s *Server) StoredWatchlist(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM stock_watchlist GROUP BY symbol ORDER BY min(position), symbol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var symbol string
		if err := rows.Scan(&symbol); err != nil {
			return nil, err
		}
		out = append(out, symbol)
	}
	return out, rows.Err()
}

// TradingGrade is the composite grade of a symbol on one of its trading days: the market-local date,
// the grade (+2 favorable to -2) and the 0..1 score it was cut from.
type TradingGrade struct {
	Date  string
	Grade int
	Score float64
}

// StoredGrades reads the owner's stored grades (stock_grades) of symbols from the date from on, oldest
// first, by symbol: the values the daily run stored, which only the watchlist's symbols have. A symbol
// without rows is missing.
func (s *Server) StoredGrades(ctx context.Context, symbols []string, from string) (map[string][]TradingGrade, error) {
	out := map[string][]TradingGrade{}
	if s.stocks == nil {
		return out, nil
	}
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return out, err
	}
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, grade, score FROM stock_grades
		WHERE user_id = ? AND symbol IN (SELECT value FROM json_each(?)) AND date >= ? ORDER BY symbol, date`, uid, string(list), from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var symbol string
		var g TradingGrade
		if err := rows.Scan(&symbol, &g.Date, &g.Grade, &g.Score); err != nil {
			return nil, err
		}
		out[symbol] = append(out[symbol], g)
	}
	return out, rows.Err()
}

// PriceGrades grades symbols on each of their stored trading days from the daily candles alone, for a
// backtest of the strategies: the stored grades reach back gradeHistoryDays only and are rewritten by
// a rebuild, so they are not what was stored on a past day. It is the grade backtest's reconstruction
// (stock_backtest.go): the momentum factor, ranked as the daily run ranks it as of that day among the
// grade universe of the symbol's market (as an account under gradeMinPeers symbols is graded; with
// the hysteresis), whatever the number of symbols, so a symbol's grade does not depend on what else is
// asked. That is the whole grade of both markets; the universe is today's list. The grades dated from
// on, oldest first, by symbol.
func (s *Server) PriceGrades(ctx context.Context, symbols []string, from string) (map[string][]TradingGrade, error) {
	symbols = uniqueSymbols(symbols)
	own, err := loadBacktestSeries(ctx, s.db, symbols)
	if err != nil {
		return nil, err
	}
	var universe []*gradeSeries
	if len(symbols) > 0 {
		var others []string
		for _, market := range []string{"KR", "US"} {
			if !slices.ContainsFunc(symbols, func(sym string) bool { return stockMarketOf(sym) == market }) {
				continue
			}
			for _, sym := range s.universe[market] {
				if !slices.Contains(symbols, sym) {
					others = append(others, sym)
				}
			}
		}
		if universe, err = loadBacktestSeries(ctx, s.db, others); err != nil {
			return nil, err
		}
	}
	groups, inUniverse := gradeGroups(own, universe)
	if s.universe != nil {
		// Symbols that are the universe themselves still rank within their market.
		groups, inUniverse = marketGroups(own, universe), true
	}
	var days []int
	for _, se := range own {
		days = append(days, se.days...)
	}
	slices.Sort(days)
	days = slices.Compact(days)
	out := map[string][]TradingGrade{}
	prev := map[*gradeSeries]*int{}
	for _, day := range days {
		for se, r := range scoreGroups(groups, inUniverse, own, day) {
			g := applyHysteresis(r.score, prev[se])
			prev[se] = &g
			if date := dayDate(day); date >= from {
				out[se.symbol] = append(out[se.symbol], TradingGrade{Date: date, Grade: g, Score: r.score})
			}
		}
	}
	return out, nil
}

// PointInTimeUniverse is a backtest's grade universe as it was on each day (docs/trading.md 11 '시점별
// 종목 범위'): the stocks that were ever members, whether one was a member of its market's universe on
// a market-local date, and the daily bars of stocks the store has no candles of (delisted ones, or
// ones never collected), oldest first.
type PointInTimeUniverse struct {
	Symbols []string
	Member  func(symbol, date string) bool
	Bars    map[string][]PriceBar
}

// PointInTimeGrades is PriceGrades among the members of each day: on every trading day of symbols,
// each market's cross-section is that day's members of u, and a symbol that is not a member that day
// is placed among them without moving them (scoreDayAmong). A stock's candles are the stored ones, or
// u's bars when none are stored. The grades of every day, oldest first, by symbol.
func (s *Server) PointInTimeGrades(ctx context.Context, symbols []string, u PointInTimeUniverse) (map[string][]TradingGrade, error) {
	asked := uniqueSymbols(symbols)
	groups := map[string][]*gradeSeries{}
	own := map[*gradeSeries]bool{}
	for _, sym := range uniqueSymbols(append(slices.Clone(asked), u.Symbols...)) {
		candles, err := loadGradeCandles(ctx, s.db, sym, "")
		if err != nil {
			return nil, err
		}
		if len(candles) == 0 {
			for _, b := range u.Bars[sym] {
				candles = append(candles, gradeCandle{date: b.Date, high: max(b.Open, b.Close), close: b.Close, volume: b.Volume})
			}
		}
		se, err := newGradeSeries(sym, candles, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		market := stockMarketOf(sym)
		groups[market] = append(groups[market], se)
		if slices.Contains(asked, sym) {
			own[se] = true
		}
	}
	var days []int
	for se := range own {
		days = append(days, se.days...)
	}
	slices.Sort(days)
	days = slices.Compact(days)
	out := map[string][]TradingGrade{}
	prev := map[*gradeSeries]*int{}
	for _, day := range days {
		date := dayDate(day)
		for _, market := range []string{"KR", "US"} {
			group := groups[market]
			for se, r := range scoreDayAmong(group, day, func(k int) bool { return u.Member(group[k].symbol, date) }) {
				if !own[se] {
					continue
				}
				g := applyHysteresis(r.score, prev[se])
				prev[se] = &g
				out[se.symbol] = append(out[se.symbol], TradingGrade{Date: date, Grade: g, Score: r.score})
			}
		}
	}
	return out, nil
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
// New York date, its timing ("pre", "post" or "" unknown) and the EPS as reported, with the mean
// analyst EPS estimate of the quarter stored before the release (stock_release_estimates) and when it
// was fetched; EstimateAt zero and Estimate 0 when none was. Alpha Vantage's own estimate of the
// quarter, recorded after the release, is not used.
type EarningsReport struct {
	Symbol     string
	Date       string
	Timing     string
	Estimate   float64
	EstimateAt time.Time
	EPS        float64
}

// EarningsReports reads the stored Alpha Vantage quarters of symbols that have a report date and a
// reported EPS, each with its estimate stored before the release (estimateBefore). The quarters are
// what the earnings surprise view and the events collector fetched (watchlist symbols when their tab
// asks, the watched releases after each release); nothing is fetched here.
func (s *Server) EarningsReports(ctx context.Context, symbols []string) ([]EarningsReport, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	estimates, err := releaseEstimatesOf(ctx, s.db, symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, period_end, date, COALESCE(timing, ''), eps FROM stock_quarterly_eps
		WHERE source = 'alphavantage' AND symbol IN (SELECT value FROM json_each(?))
		AND date IS NOT NULL AND eps IS NOT NULL ORDER BY symbol, date`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EarningsReport
	for rows.Next() {
		var r EarningsReport
		var periodEnd string
		if err := rows.Scan(&r.Symbol, &periodEnd, &r.Date, &r.Timing, &r.EPS); err != nil {
			return nil, err
		}
		if e := estimateBefore(estimates[r.Symbol], periodEnd, r.Date); e != nil {
			r.Estimate, r.EstimateAt = e.eps, e.fetchedAt
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PriceBar is one stored daily bar of a symbol: its market-local date, the open and close adjusted for
// splits only, and the shares traded. Low is the day's lowest trade on the same basis where the read
// carries it (TradingPrices), else 0.
type PriceBar struct {
	Date        string
	Open, Close float64
	Volume      float64
	Low         float64
}

// PriceHistory is a symbol's market ("KR" or "US"), currency and stored daily bars, oldest first.
type PriceHistory struct {
	Market   string
	Currency string
	Bars     []PriceBar
}

// TradingPrices reads, for a backtest of the strategies, each symbol's stored daily bars up to the date
// to (inclusive), adjusted for splits only: a backtest books the stored distributions as cash. They are
// Toss's daily candles, and Yahoo's split-adjusted open and close on the dates Toss has none (Yahoo goes
// back further). Toss adjusts a KRX ETF's candles for its distributions too; such a series is turned
// back with the stored distributions (splitAdjusted), so it meets Yahoo's where the two sources join. A
// symbol without any bar is missing.
func (s *Server) TradingPrices(ctx context.Context, symbols []string, to string) (map[string]PriceHistory, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	// Every stored bar and distribution, also those after to: Toss's adjustment of a bar depends on the
	// distributions after it.
	type stored struct {
		toss, yahoo []PriceBar
		dists       []Distribution
	}
	bySymbol := map[string]*stored{}
	of := func(symbol string) *stored {
		st := bySymbol[symbol]
		if st == nil {
			st = &stored{}
			bySymbol[symbol] = st
		}
		return st
	}
	rows, err := s.db.QueryContext(ctx, `SELECT 1, symbol, date, open, close, volume, low FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol IN (SELECT value FROM json_each(?1))
		UNION ALL
		SELECT 0, symbol, date, open, close, volume, low FROM stock_yahoo_candles WHERE symbol IN (SELECT value FROM json_each(?1))
		ORDER BY 2, 3`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var toss bool
		var symbol string
		var b PriceBar
		if err := rows.Scan(&toss, &symbol, &b.Date, &b.Open, &b.Close, &b.Volume, &b.Low); err != nil {
			return nil, err
		}
		if st := of(symbol); toss {
			st.toss = append(st.toss, b)
		} else {
			st.yahoo = append(st.yahoo, b)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	drows, err := s.db.QueryContext(ctx, `SELECT symbol, date, amount FROM stock_dividends
		WHERE symbol IN (SELECT value FROM json_each(?)) ORDER BY symbol, date`, string(list))
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var d Distribution
		if err := drows.Scan(&d.Symbol, &d.Date, &d.Amount); err != nil {
			return nil, err
		}
		st := of(d.Symbol)
		st.dists = append(st.dists, d)
	}
	if err := drows.Err(); err != nil {
		return nil, err
	}

	out := map[string]PriceHistory{}
	for symbol, st := range bySymbol {
		toss, yahoo := splitAdjusted(st.toss, st.yahoo, st.dists), st.yahoo
		var bars []PriceBar
		for i, j := 0, 0; i < len(toss) || j < len(yahoo); {
			var b PriceBar
			if j == len(yahoo) || i < len(toss) && toss[i].Date <= yahoo[j].Date {
				if j < len(yahoo) && yahoo[j].Date == toss[i].Date {
					j++
				}
				b, i = toss[i], i+1
			} else {
				b, j = yahoo[j], j+1
			}
			if b.Date > to {
				break
			}
			bars = append(bars, b)
		}
		if len(bars) > 0 {
			out[symbol] = PriceHistory{Market: stockMarketOf(symbol), Currency: stockCurrencyOf(symbol), Bars: bars}
		}
	}
	return out, nil
}

// splitAdjusted is toss, a symbol's stored Toss daily candles (oldest first), adjusted for splits only.
// Toss adjusts a KRX ETF's candles for its distributions as well (each bar before an ex-date times 1 −
// amount ÷ the close before it) and a stock's for splits only. yahoo, the symbol's split-adjusted Yahoo
// bars, tells the two apart: on the dates both have, an adjusted toss's closes over yahoo's lie nearer
// the factors of the symbol's stored distributions (dists, oldest first) than 1. Such a series is
// divided by those factors. A distribution Toss adjusted for and Yahoo does not list stays in the
// result as price: no step on its ex-date, and the bars before it as much under Yahoo's.
func splitAdjusted(toss, yahoo []PriceBar, dists []Distribution) []PriceBar {
	if len(toss) == 0 || len(dists) == 0 {
		return toss
	}
	// factors walks back from the newest bar: Toss has adjusted for no distribution after it. The bars
	// before an ex-date carry the factor g of the bars after it times 1 − amount ÷ the unadjusted close
	// before it, Toss's close c over their own factor f: f = g × (1 − a × f ÷ c), f = g × c ÷ (c + a × g).
	factors := make([]float64, len(toss))
	f, k := 1.0, len(dists)-1
	newest := toss[len(toss)-1].Date
	for i := len(toss) - 1; i >= 0; i-- {
		for ; k >= 0 && dists[k].Date > toss[i].Date; k-- {
			if c, a := toss[i].Close, dists[k].Amount; dists[k].Date <= newest && c > 0 && a > 0 {
				f *= c / (c + a*f)
			}
		}
		factors[i] = f
	}
	var near, far float64
	j := 0
	for i, b := range toss {
		for j < len(yahoo) && yahoo[j].Date < b.Date {
			j++
		}
		if j == len(yahoo) {
			break
		}
		if yahoo[j].Date != b.Date || factors[i] == 1 || !(b.Close > 0) || !(yahoo[j].Close > 0) {
			continue
		}
		r := math.Log(b.Close / yahoo[j].Close)
		near += math.Abs(r - math.Log(factors[i]))
		far += math.Abs(r)
	}
	if !(near < far) {
		return toss
	}
	out := make([]PriceBar, len(toss))
	for i, b := range toss {
		out[i] = PriceBar{Date: b.Date, Open: b.Open / factors[i], Close: b.Close / factors[i], Volume: b.Volume, Low: b.Low / factors[i]}
	}
	return out
}

// Distribution is one stored cash dividend of a symbol: per share in its currency on its market-local
// ex-date, adjusted for later splits.
type Distribution struct {
	Symbol string
	Date   string
	Amount float64
}

// TradingDividends reads the stored dividends of symbols with an ex-date from from to to (inclusive;
// "" leaves that end open), oldest first: a backtest's up to its end, the trading ledger's since its
// first fill.
func (s *Server) TradingDividends(ctx context.Context, symbols []string, from, to string) ([]Distribution, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, amount FROM stock_dividends
		WHERE symbol IN (SELECT value FROM json_each(?)) AND date >= ? AND (? = '' OR date <= ?) ORDER BY date, symbol`,
		string(list), from, to, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Distribution
	for rows.Next() {
		var d Distribution
		if err := rows.Scan(&d.Symbol, &d.Date, &d.Amount); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// StoredSplit is one stored split or reverse split of a symbol: from its market-local ex-date on,
// Denominator shares are Numerator shares.
type StoredSplit struct {
	Symbol                 string
	Date                   string
	Numerator, Denominator float64
}

// TradingSplits reads the stored splits of symbols with an ex-date from from on, oldest first: what the
// trading ledger counts its shares by.
func (s *Server) TradingSplits(ctx context.Context, symbols []string, from string) ([]StoredSplit, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, numerator, denominator FROM stock_splits
		WHERE symbol IN (SELECT value FROM json_each(?)) AND date >= ? ORDER BY date, symbol`, string(list), from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredSplit
	for rows.Next() {
		var sp StoredSplit
		if err := rows.Scan(&sp.Symbol, &sp.Date, &sp.Numerator, &sp.Denominator); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// SplitAdjustedCloses reads the stored daily closes of symbol from from on, oldest first, of the two
// sources that adjust them for splits: Toss's candles and Yahoo's history.
func (s *Server) SplitAdjustedCloses(ctx context.Context, symbol, from string) (toss, yahoo []DailyClose, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT 'toss', date, close FROM stock_daily_candles
			WHERE kind = 'stock' AND symbol = ?1 AND date >= ?2
		UNION ALL SELECT 'yahoo', date, close FROM stock_yahoo_candles WHERE symbol = ?1 AND date >= ?2 ORDER BY 1, 2`, symbol, from)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var c DailyClose
		if err := rows.Scan(&source, &c.Date, &c.Close); err != nil {
			return nil, nil, err
		}
		if source == "toss" {
			toss = append(toss, c)
		} else {
			yahoo = append(yahoo, c)
		}
	}
	return toss, yahoo, rows.Err()
}

// TradingIndexBars reads, for a backtest's market checks, every stored daily index series (KOSPI and
// KOSDAQ from Toss, SPX, COMP and DJI from KIS) up to the date to (inclusive), oldest first, by index.
func (s *Server) TradingIndexBars(ctx context.Context, to string) (map[string][]PriceBar, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date, open, close FROM stock_daily_candles
		WHERE kind = 'index' AND date <= ? ORDER BY symbol, date`, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]PriceBar{}
	for rows.Next() {
		var symbol string
		var b PriceBar
		if err := rows.Scan(&symbol, &b.Date, &b.Open, &b.Close); err != nil {
			return nil, err
		}
		out[symbol] = append(out[symbol], b)
	}
	return out, rows.Err()
}

// CollectedDates are the market-local dates of a symbol's newest stored daily bars: Toss's daily
// candles and Yahoo's history ("" for none).
type CollectedDates struct {
	Toss, Yahoo string
}

// CollectedThrough reads the newest stored daily bars of symbols, which the trading engine checks to
// see the daily collections failing. A symbol with none in either store is missing.
func (s *Server) CollectedThrough(ctx context.Context, symbols []string) (map[string]CollectedDates, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, MAX(date), 'toss' FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol IN (SELECT value FROM json_each(?1)) GROUP BY symbol
		UNION ALL
		SELECT symbol, MAX(date), 'yahoo' FROM stock_yahoo_candles WHERE symbol IN (SELECT value FROM json_each(?1)) GROUP BY symbol`,
		string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]CollectedDates{}
	for rows.Next() {
		var symbol, date, source string
		if err := rows.Scan(&symbol, &date, &source); err != nil {
			return nil, err
		}
		d := out[symbol]
		if source == "toss" {
			d.Toss = date
		} else {
			d.Yahoo = date
		}
		out[symbol] = d
	}
	return out, rows.Err()
}

// HasKIS reports whether the server reads KIS quotations (KIS_APP_KEY): SymbolStatus needs them.
func (s *Server) HasKIS() bool { return s.stocks != nil && s.stocks.kis != nil }

// KRXState is a domestic symbol's state in KIS's current price quotation (주식현재가 시세): designated
// 관리종목 (mang_issu_cls_code), stopped for now (temp_stop_yn), in a delisting trade (sltr_yn),
// designated 단기과열 (short_over_yn), and its market warning code (mrkt_warn_cls_code: "00" none, "01"
// 투자주의, "02" 투자경고, "03" 투자위험).
type KRXState struct {
	Managed, Halted, Liquidation, Overheated bool
	Warning                                  string
}

// SymbolStatus reads the KRXState of domestic symbols from KIS, one quotation per symbol; any that
// fails fails the read. A yes-or-no field counts as yes unless it is blank, "N" or "0".
func (s *Server) SymbolStatus(ctx context.Context, symbols []string) (map[string]KRXState, error) {
	if !s.HasKIS() {
		return nil, errStockNotConfigured
	}
	yes := func(v string) bool {
		switch strings.TrimSpace(v) {
		case "", "N", "0", "00":
			return false
		}
		return true
	}
	out := make(map[string]KRXState, len(symbols))
	for _, symbol := range symbols {
		data, err := s.stocks.kis.call(ctx, kisapi.DomesticPricePath, kisDomesticPriceTR,
			url.Values{"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol}})
		if err != nil {
			return nil, err
		}
		var body struct {
			Output *struct {
				Managed     string `json:"mang_issu_cls_code"`
				Halted      string `json:"temp_stop_yn"`
				Liquidation string `json:"sltr_yn"`
				Overheated  string `json:"short_over_yn"`
				Warning     string `json:"mrkt_warn_cls_code"`
			} `json:"output"`
		}
		if json.Unmarshal(data, &body) != nil || body.Output == nil {
			return nil, badKis(kisapi.DomesticPricePath)
		}
		o := body.Output
		out[symbol] = KRXState{Managed: yes(o.Managed), Halted: yes(o.Halted), Liquidation: yes(o.Liquidation),
			Overheated: yes(o.Overheated), Warning: strings.TrimSpace(o.Warning)}
	}
	return out, nil
}
