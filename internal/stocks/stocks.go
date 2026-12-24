package stocks

import (
	"context"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stocks/internal/brokerapi"
	tossapi "stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

const (
	maxStockUpstreamBody = 8 << 20
	maxStockQuoteSymbols = 100
	maxStockSearch       = 20

	stockInfoTTL     = 24 * time.Hour
	stockPriceTTL    = 15 * time.Second
	stockPrevTTL     = 10 * time.Minute
	stockCandlesTTL  = 10 * time.Minute
	stockIndicesTTL  = 30 * time.Second
	stockUniverseTTL = 24 * time.Hour

	stocksNotConfigured  = "stock quotes not configured"
	stocksUpstreamFailed = "stock quotes upstream failed"
	indexNotConfigured   = "not-configured"
	stockUpstream        = "upstream"
)

var newYork = shared.NewYork

// stockClient never follows redirects, so a request's cookies and keys never reach another host. A
// 3xx is treated as an upstream failure.
var stockClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var (
	errStockUpstream      = errors.New("stock upstream failed")
	errStockNotFound      = errors.New("stock not found")
	errStockNotConfigured = errors.New("stock quotes not configured")
)

// brokerErr turns the broker clients' errors into the stock errors; ctx and refused-path errors pass.
func brokerErr(err error) error {
	switch {
	case errors.Is(err, brokerapi.ErrUpstream):
		return errStockUpstream
	case errors.Is(err, brokerapi.ErrNotFound):
		return errStockNotFound
	}
	return err
}

// StockQuote is a last price with the change against the previous daily close.
type StockQuote struct {
	Symbol        string   `json:"symbol"`
	Name          string   `json:"name"`
	Market        string   `json:"market"`
	Currency      string   `json:"currency"`
	Price         float64  `json:"price"`
	PreviousClose *float64 `json:"previousClose"`
	Change        *float64 `json:"change"`
	ChangeRate    *float64 `json:"changeRate"`
	At            *string  `json:"at"`
}

// StockCandle is one daily, weekly or monthly bar, Date its first trading day, or one minute bar
// (1, 5 or 15 minutes) of the trading date Date that starts at At (RFC 3339, market time).
type StockCandle struct {
	Date   string  `json:"date"`
	At     string  `json:"at,omitempty"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
}

// StockSearchResult is one listed symbol.
type StockSearchResult struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
	Market string `json:"market"`
}

// MarketIndex is one index; Error is "not-configured" or "upstream" when it has no value.
type MarketIndex struct {
	Code       string   `json:"code"`
	Name       string   `json:"name"`
	Value      *float64 `json:"value"`
	Change     *float64 `json:"change"`
	ChangeRate *float64 `json:"changeRate"`
	At         *string  `json:"at"`
	Error      *string  `json:"error"`
	// History is the collected daily closes of the last indexHistoryDays days, oldest first, ending with
	// the current value when its trading date is newer. Empty for indices without collected candles.
	History []IndexClose `json:"history"`
	// date is the market-local trading date (YYYY-MM-DD) of Value; "" when unknown.
	date string
}

// IndexClose is one point of an index sparkline.
type IndexClose struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
}

type stockInfoEntry struct {
	at    time.Time
	known bool
	info  tossStockInfo
}

type priceEntry struct {
	at    time.Time
	price tossPrice
}

type prevEntry struct {
	at    time.Time
	date  string
	close float64
}

type candlesEntry struct {
	at      time.Time
	candles []StockCandle
}

type indicesEntry struct {
	at   time.Time
	list []MarketIndex
}

type universeEntry struct {
	at   time.Time
	list []StockSearchResult
}

// stocksService serves /api/stocks to the STOCKS_OWNER_EMAIL owner alone. It is market data only,
// fetched with the server's keys: neither client calls an account, balance, order or fill endpoint.
// Cached slices are shared between responses and never modified after they are stored.
type stocksService struct {
	owner     string                    // lowercase owner email
	toss      *tossClient               // nil: no Toss market capability (keys missing)
	live      *liveHub                  // Toss trade stream relay (stock_live.go); set with toss
	kis       *kisClient                // nil: no KIS market capability (keys missing)
	consensus consensusProvider         // kisConsensus when kis is set; nil: no consensus source
	dart      *dartSource               // OpenDART for events and fundamentals; unconfigured without DART_API_KEY
	marketMu  sync.Mutex                // one market-data fetch at a time (quotes, candles, indices, search, FX)
	infos     map[string]stockInfoEntry // 24h; known=false: Toss does not list the symbol
	prices    map[string]priceEntry     // 15s
	prevs     map[string]prevEntry      // previous close per symbol for one trading date, 10m
	candles   map[string]candlesEntry   // key symbol+"|"+interval, 10m
	minuteMu  sync.Mutex                // one minute-chart fetch at a time; quotes do not wait for it
	minutes   map[string]*minuteSeries  // one-minute history per symbol, under minuteMu
	indices   indicesEntry              // 30s
	fx        fxEntry                   // USD/KRW, stockFxTTL
	universe  map[string]universeEntry  // per market, 24h
	listedAt  time.Time                 // last /stocks/all call, spaced by toss.universeGap
	// sec gives the search the US companies' English names, which Toss's list lacks (set by New; nil:
	// Toss names alone). titles are the last ones read, by Toss symbol, and titlesDue when to read again.
	sec       *edgarSource
	titles    map[string]string
	titlesDue time.Time
}

// newStocksService returns nil when STOCKS_OWNER_EMAIL is empty, which disables /api/stocks.
func newStocksService(brokers Brokers) *stocksService {
	// Member accounts are gone: the owner's market data is for the owner alone (docs/architecture.md 5).
	// An environment file that still sets the old key starts the server with a warning.
	if os.Getenv("STOCKS_MEMBER_EMAILS") != "" {
		log.Print("stocks: STOCKS_MEMBER_EMAILS is no longer read; only STOCKS_OWNER_EMAIL can sign in")
	}
	owner := strings.ToLower(strings.TrimSpace(os.Getenv("STOCKS_OWNER_EMAIL")))
	if owner == "" {
		return nil
	}
	st := &stocksService{
		owner:    owner,
		infos:    map[string]stockInfoEntry{},
		prices:   map[string]priceEntry{},
		prevs:    map[string]prevEntry{},
		candles:  map[string]candlesEntry{},
		minutes:  map[string]*minuteSeries{},
		universe: map[string]universeEntry{},
		dart:     newDartSource(),
	}
	if brokers.Toss != nil {
		st.toss = newTossClient(brokers.Toss)
		st.live = newLiveHub(st.toss, tossapi.StreamURLFromEnv())
	} else {
		log.Print("stocks: toss disabled")
	}
	if brokers.KIS != nil {
		st.kis = &kisClient{market: brokers.KIS}
		// Broker consensus: Toss has no opinion, target price or estimate endpoint.
		st.consensus = kisConsensus{st.kis}
	} else {
		log.Print("stocks: kis disabled")
	}
	return st
}

// allowed reports whether the account with email may use /api/stocks: the owner only.
func (st *stocksService) allowed(email string) bool {
	return strings.ToLower(email) == st.owner
}

// stockSymbolRe matches Toss symbols: 6-character domestic codes and upper-case US tickers.
var stockSymbolRe = regexp.MustCompile(`^[0-9A-Z][0-9A-Z.\-]{0,11}$`)

var krSymbolRe = regexp.MustCompile(`^[0-9][0-9A-Z]{5}$`)

// SymbolMarket is the market of a symbol of Toss's form: "KR" for a 6-character domestic code, "US"
// for a ticker; false for anything else.
func SymbolMarket(symbol string) (string, bool) {
	if !stockSymbolRe.MatchString(symbol) {
		return "", false
	}
	return stockMarketOf(symbol), true
}

func stockMarketOf(symbol string) string {
	if krSymbolRe.MatchString(symbol) {
		return "KR"
	}
	return "US"
}

func stockCurrencyOf(symbol string) string {
	if krSymbolRe.MatchString(symbol) {
		return "KRW"
	}
	return "USD"
}

// stockCurrency keeps a broker-reported KRW/USD and otherwise derives the currency from the symbol.
func stockCurrency(reported, symbol string) string {
	if reported == "KRW" || reported == "USD" {
		return reported
	}
	return stockCurrencyOf(symbol)
}

// stockLocation is the market time zone of a symbol; daily candle timestamps are local midnight there.
func stockLocation(symbol string) *time.Location {
	if stockMarketOf(symbol) == "KR" {
		return shared.Seoul
	}
	return newYork
}

// stockTradingDate is the trading date of a price at t. A US trading date runs from 20:00 New York
// time the day before to 20:00 that day.
func stockTradingDate(symbol string, t time.Time) string {
	if stockMarketOf(symbol) == "KR" {
		return t.In(shared.Seoul).Format(shared.DateLayout)
	}
	return t.Add(4 * time.Hour).In(newYork).Format(shared.DateLayout)
}

// previousClose picks the close before tradingDate from the newest daily candles (newest first).
func previousClose(candles []tossCandle, tradingDate string, loc *time.Location) (float64, bool) {
	if len(candles) == 0 {
		return 0, false
	}
	if candles[0].At.In(loc).Format(shared.DateLayout) != tradingDate {
		return candles[0].Close, true
	}
	if len(candles) < 2 {
		return 0, false
	}
	return candles[1].Close, true
}

// numParser parses upstream number strings and remembers the first failure.
type numParser struct{ err error }

func (p *numParser) num(s string) float64 {
	if p.err != nil {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		p.err = errStockUpstream
		return 0
	}
	return v
}

func nameOr(name, symbol string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	return symbol
}

func uniqueSymbols(symbols []string) []string {
	seen := make(map[string]bool, len(symbols))
	out := make([]string, 0, len(symbols))
	for _, s := range symbols {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func timeString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(time.RFC3339)
	return &s
}

// readStockResponse sends req with stockClient and reads at most maxStockUpstreamBody bytes.
// Transport errors drop the URL, so logs never carry query values.
func readStockResponse(req *http.Request) ([]byte, int, http.Header, error) {
	resp, err := stockClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStockUpstreamBody+1))
	if err != nil {
		return nil, 0, nil, err
	}
	if len(data) > maxStockUpstreamBody {
		return nil, 0, nil, errors.New("response too large")
	}
	return data, resp.StatusCode, resp.Header, nil
}

// ownerOnly wraps h with the stocks account check (the owner) for the signed-in uid.
func (s *Server) ownerOnly(h func(http.ResponseWriter, *http.Request, int64)) func(http.ResponseWriter, *http.Request, int64) {
	return func(w http.ResponseWriter, r *http.Request, uid int64) {
		if s.stocks == nil {
			http.Error(w, "stocks not enabled", http.StatusForbidden)
			return
		}
		var email string
		if err := s.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id = ?`, uid).Scan(&email); err != nil {
			shared.InternalError(w, "read stocks user", err)
			return
		}
		if !s.stocks.allowed(email) {
			http.Error(w, "stocks not enabled", http.StatusForbidden)
			return
		}
		h(w, r, uid)
	}
}

func stockMarketError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errStockNotConfigured):
		http.Error(w, stocksNotConfigured, http.StatusServiceUnavailable)
	case errors.Is(err, errStockNotFound):
		http.Error(w, "unknown symbol", http.StatusNotFound)
	default:
		http.Error(w, stocksUpstreamFailed, http.StatusBadGateway)
	}
}

// listError treats a 404 from a Toss list endpoint as an upstream failure; only candles have unknown symbols.
func listError(err error) error {
	if errors.Is(err, errStockNotFound) {
		return errStockUpstream
	}
	return err
}

// ---- market data (Toss, KIS indices); callers hold marketMu ----

// loadInfos refreshes missing or stale symbol infos; symbols Toss omits are remembered as unknown.
func (st *stocksService) loadInfos(ctx context.Context, symbols []string) error {
	now := time.Now()
	var stale []string
	for _, sym := range symbols {
		if e, ok := st.infos[sym]; !ok || now.Sub(e.at) >= stockInfoTTL {
			stale = append(stale, sym)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	got, err := st.toss.stockInfos(ctx, stale)
	if err != nil {
		return err
	}
	for _, sym := range stale {
		st.infos[sym] = stockInfoEntry{at: now}
	}
	for _, info := range got {
		if _, asked := st.infos[info.Symbol]; asked {
			st.infos[info.Symbol] = stockInfoEntry{at: now, known: true, info: info}
		}
	}
	return nil
}

// previousCloseOf returns the cached or fetched close before date; key separates stocks from indices.
func (st *stocksService) previousCloseOf(key, date string, loc *time.Location, fetch func() ([]tossCandle, error)) (float64, bool) {
	if e, ok := st.prevs[key]; ok && e.date == date && time.Since(e.at) < stockPrevTTL {
		return e.close, true
	}
	candles, err := fetch()
	if err != nil {
		return 0, false
	}
	prev, ok := previousClose(candles, date, loc)
	if !ok || prev <= 0 {
		return 0, false
	}
	st.prevs[key] = prevEntry{at: time.Now(), date: date, close: prev}
	return prev, true
}

// quotes returns the quotes of the listed, active symbols among symbols.
func (st *stocksService) quotes(ctx context.Context, symbols []string) (map[string]StockQuote, error) {
	if st.toss == nil {
		return nil, errStockNotConfigured
	}
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	symbols = uniqueSymbols(symbols)
	if err := st.loadInfos(ctx, symbols); err != nil {
		return nil, err
	}
	now := time.Now()
	var active, stale []string
	for _, sym := range symbols {
		if e := st.infos[sym]; !e.known || e.info.Status != "ACTIVE" {
			continue
		}
		active = append(active, sym)
		if p, ok := st.prices[sym]; !ok || now.Sub(p.at) >= stockPriceTTL {
			stale = append(stale, sym)
		}
	}
	if len(stale) > 0 {
		got, err := st.toss.prices(ctx, stale)
		if err != nil {
			return nil, err
		}
		for _, sym := range stale {
			delete(st.prices, sym)
		}
		for _, p := range got {
			st.prices[p.Symbol] = priceEntry{at: now, price: p}
		}
	}
	out := make(map[string]StockQuote, len(active))
	for _, sym := range active {
		pe, ok := st.prices[sym]
		if !ok {
			continue
		}
		info := st.infos[sym].info
		q := StockQuote{
			Symbol:   sym,
			Name:     nameOr(info.Name, sym),
			Market:   info.Market,
			Currency: stockCurrency(info.Currency, sym),
			Price:    pe.price.Price,
			At:       timeString(pe.price.At),
		}
		if q.Market == "" {
			q.Market = stockMarketOf(sym)
		}
		at := now
		if pe.price.At != nil {
			at = *pe.price.At
		}
		prev, ok := st.previousCloseOf(sym, stockTradingDate(sym, at), stockLocation(sym), func() ([]tossCandle, error) {
			candles, _, err := st.toss.dailyCandles(ctx, sym, 2, "")
			return candles, err
		})
		if ok {
			change := q.Price - prev
			rate := change / prev * 100
			q.PreviousClose, q.Change, q.ChangeRate = &prev, &change, &rate
		}
		out[sym] = q
	}
	return out, nil
}

// stockNames returns the Toss names of symbols, asking Toss once for the unknown ones.
func (st *stocksService) stockNames(ctx context.Context, symbols []string) map[string]string {
	out := map[string]string{}
	for sym, info := range st.stockInfosOf(ctx, symbols) {
		if name := strings.TrimSpace(info.Name); name != "" {
			out[sym] = name
		}
	}
	return out
}

// stockInfosOf returns the Toss infos of the symbols Toss lists, asking Toss once for the unknown ones.
// A failed lookup returns what is cached; callers fall back to broker names or symbols.
func (st *stocksService) stockInfosOf(ctx context.Context, symbols []string) map[string]tossStockInfo {
	out := map[string]tossStockInfo{}
	if st.toss == nil || len(symbols) == 0 {
		return out
	}
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	symbols = uniqueSymbols(symbols)
	_ = st.loadInfos(ctx, symbols)
	for _, sym := range symbols {
		if e := st.infos[sym]; e.known {
			out[sym] = e.info
		}
	}
	return out
}

// stockCandlePages is the number of 200-day pages fetched per interval (about 1, 3 and 10 years).
var stockCandlePages = map[string]int{"day": 2, "week": 4, "month": 13}

func (st *stocksService) stockCandles(ctx context.Context, symbol, interval string) ([]StockCandle, error) {
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	key := symbol + "|" + interval
	now := time.Now()
	if e, ok := st.candles[key]; ok && now.Sub(e.at) < stockCandlesTTL {
		return e.candles, nil
	}
	var raw []tossCandle // newest first
	before := ""
	for range stockCandlePages[interval] {
		got, next, err := st.toss.dailyCandles(ctx, symbol, 200, before)
		if err != nil {
			return nil, err
		}
		raw = append(raw, got...)
		if next == "" || len(got) == 0 {
			break
		}
		before = next
	}
	loc := stockLocation(symbol)
	daily := make([]StockCandle, 0, len(raw))
	for i := len(raw) - 1; i >= 0; i-- {
		c := raw[i]
		daily = append(daily, StockCandle{Date: c.At.In(loc).Format(shared.DateLayout), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
	}
	out := groupCandles(daily, interval)
	for k, e := range st.candles {
		if now.Sub(e.at) >= stockCandlesTTL {
			delete(st.candles, k)
		}
	}
	st.candles[key] = candlesEntry{at: now, candles: out}
	return out, nil
}

// groupCandles merges oldest-first daily bars into weeks (by Monday) or months.
func groupCandles(daily []StockCandle, interval string) []StockCandle {
	if interval == "day" {
		return daily
	}
	out := make([]StockCandle, 0, len(daily)/4+1)
	lastKey := ""
	for _, c := range daily {
		key := candleGroupKey(c.Date, interval)
		if len(out) > 0 && key == lastKey {
			g := &out[len(out)-1]
			g.High = max(g.High, c.High)
			g.Low = min(g.Low, c.Low)
			g.Close = c.Close
			g.Volume += c.Volume
			continue
		}
		out = append(out, c)
		lastKey = key
	}
	return out
}

func candleGroupKey(date, interval string) string {
	if interval == "month" {
		return date[:7]
	}
	d, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return date
	}
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)).Format(shared.DateLayout)
}

// marketIndexList is the fixed index order; kis is the KIS code of a US index.
var marketIndexList = []struct{ code, name, kis string }{
	{"KOSPI", "코스피", ""},
	{"KOSDAQ", "코스닥", ""},
	{"SPX", "S&P 500", "SPX"},
	{"COMP", "나스닥 종합", "COMP"},
	{"DJI", "다우존스", ".DJI"},
}

// kisIndexCode is the KIS code of a marketIndexList code; "" for indices KIS does not serve.
func kisIndexCode(code string) string {
	for _, m := range marketIndexList {
		if m.code == code {
			return m.kis
		}
	}
	return ""
}

func (st *stocksService) marketIndices(ctx context.Context) []MarketIndex {
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	if !st.indices.at.IsZero() && time.Since(st.indices.at) < stockIndicesTTL {
		return st.indices.list
	}
	list := make([]MarketIndex, len(marketIndexList))
	for i, m := range marketIndexList {
		list[i] = MarketIndex{Code: m.code, Name: m.name}
	}
	var wg sync.WaitGroup
	wg.Go(func() { st.domesticIndices(ctx, list[:2]) })
	wg.Go(func() { st.overseasIndices(ctx, list[2:]) })
	wg.Wait()
	st.indices = indicesEntry{at: time.Now(), list: list}
	return list
}

func setIndexError(items []MarketIndex, reason string) {
	for i := range items {
		e := reason
		items[i].Error = &e
	}
}

// domesticIndices fills KOSPI and KOSDAQ from Toss market indicators.
func (st *stocksService) domesticIndices(ctx context.Context, items []MarketIndex) {
	if st.toss == nil {
		setIndexError(items, indexNotConfigured)
		return
	}
	codes := make([]string, len(items))
	for i := range items {
		codes[i] = items[i].Code
	}
	prices, err := st.toss.indicatorPrices(ctx, codes)
	if err != nil {
		setIndexError(items, stockUpstream)
		return
	}
	bySymbol := make(map[string]tossPrice, len(prices))
	for _, p := range prices {
		bySymbol[p.Symbol] = p
	}
	for i := range items {
		it := &items[i]
		p, ok := bySymbol[it.Code]
		if !ok {
			setIndexError(items[i:i+1], stockUpstream)
			continue
		}
		value := p.Price
		it.Value, it.At = &value, timeString(p.At)
		at := time.Now()
		if p.At != nil {
			at = *p.At
			it.date = at.In(shared.Seoul).Format(shared.DateLayout)
		}
		code := it.Code
		prev, ok := st.previousCloseOf("index:"+code, at.In(shared.Seoul).Format(shared.DateLayout), shared.Seoul, func() ([]tossCandle, error) {
			candles, _, err := st.toss.indicatorDailyCandles(ctx, code, 2, "")
			return candles, err
		})
		if ok {
			change := value - prev
			rate := change / prev * 100
			it.Change, it.ChangeRate = &change, &rate
		}
	}
}

// overseasIndices fills the US indices from KIS, one call per index.
func (st *stocksService) overseasIndices(ctx context.Context, items []MarketIndex) {
	if st.kis == nil {
		setIndexError(items, indexNotConfigured)
		return
	}
	for i := range items {
		value, change, rate, date, err := st.kis.overseasIndex(ctx, kisIndexCode(items[i].Code))
		if err != nil {
			setIndexError(items[i:i+1], stockUpstream)
			continue
		}
		items[i].Value, items[i].Change, items[i].ChangeRate, items[i].date = &value, &change, &rate, date
	}
}

// stockSearchMarkets is the listing order; it also ranks equal matches.
var stockSearchMarkets = []string{"KOSPI", "KOSDAQ", "NASDAQ", "NYSE", "AMEX"}

func (st *stocksService) universeOf(ctx context.Context, market string) ([]StockSearchResult, error) {
	if e, ok := st.universe[market]; ok && time.Since(e.at) < stockUniverseTTL {
		return e.list, nil
	}
	if wait := time.Until(st.listedAt.Add(st.toss.universeGap)); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	list, err := st.toss.listed(ctx, market)
	st.listedAt = time.Now()
	if err != nil {
		return nil, err
	}
	st.universe[market] = universeEntry{at: st.listedAt, list: list}
	return list, nil
}

// titlesRetry spaces the reads of the English names after a failed one, and titlesTimeout bounds how long
// a search waits for them.
const (
	titlesRetry   = 10 * time.Minute
	titlesTimeout = 5 * time.Second
)

var latinRe = regexp.MustCompile(`[A-Za-z]`)

// englishNames are the US companies' names as SEC lists them, in lower case by Toss symbol, read once in
// edgarTickerTTL. Without them (a failed read) the search goes on with Toss's Korean names.
func (st *stocksService) englishNames(ctx context.Context) map[string]string {
	now := time.Now()
	if st.sec == nil || now.Before(st.titlesDue) {
		return st.titles
	}
	// A search the page gave up on still reads the names for the next one.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), titlesTimeout)
	defer cancel()
	titles, err := st.sec.tickerTitles(ctx)
	if err != nil {
		log.Printf("stock search: English names: %v", err)
		st.titlesDue = now.Add(titlesRetry)
		return st.titles
	}
	st.titles, st.titlesDue = make(map[string]string, len(titles)), now.Add(edgarTickerTTL)
	for ticker, title := range titles {
		st.titles[strings.ReplaceAll(ticker, "-", ".")] = strings.ToLower(title)
	}
	return st.titles
}

// searchRank orders matches: 1 exact symbol, 2 symbol prefix, 3 name prefix, 4 name contains; 0 no match.
// english is the company's English name in lower case ("" for none), matched at the start of its words.
func searchRank(r StockSearchResult, english, upper, lower string) int {
	name := strings.ToLower(r.Name)
	switch {
	case r.Symbol == upper:
		return 1
	case strings.HasPrefix(r.Symbol, upper):
		return 2
	case strings.HasPrefix(name, lower), strings.HasPrefix(english, lower):
		return 3
	case strings.Contains(name, lower), strings.Contains(english, " "+lower):
		return 4
	}
	return 0
}

func (st *stocksService) search(ctx context.Context, q string) ([]StockSearchResult, error) {
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	type hit struct {
		r                     StockSearchResult
		rank, market, nameLen int
	}
	upper, lower := strings.ToUpper(q), strings.ToLower(q)
	var english map[string]string
	if latinRe.MatchString(q) {
		english = st.englishNames(ctx)
	}
	var hits []hit
	for mi, m := range stockSearchMarkets {
		list, err := st.universeOf(ctx, m)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			if rank := searchRank(r, english[r.Symbol], upper, lower); rank > 0 {
				hits = append(hits, hit{r: r, rank: rank, market: mi, nameLen: utf8.RuneCountInString(r.Name)})
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.market != b.market {
			return a.market < b.market
		}
		if a.nameLen != b.nameLen {
			return a.nameLen < b.nameLen
		}
		return a.r.Symbol < b.r.Symbol
	})
	out := make([]StockSearchResult, 0, min(len(hits), maxStockSearch))
	for _, h := range hits[:min(len(hits), maxStockSearch)] {
		out = append(out, h.r)
	}
	return out, nil
}

// ---- handlers ----

// quoteSymbols parses a comma-separated list of 1 to maxStockQuoteSymbols distinct symbols.
func quoteSymbols(raw string) ([]string, bool) {
	symbols := strings.Split(raw, ",")
	if raw == "" || len(symbols) > maxStockQuoteSymbols || len(uniqueSymbols(symbols)) != len(symbols) {
		return nil, false
	}
	for _, sym := range symbols {
		if !stockSymbolRe.MatchString(sym) {
			return nil, false
		}
	}
	return symbols, true
}

func (s *Server) getStockQuotes(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, ok := quoteSymbols(r.URL.Query().Get("symbols"))
	if !ok {
		http.Error(w, "invalid symbols", http.StatusBadRequest)
		return
	}
	got, err := s.stocks.quotes(r.Context(), symbols)
	if err != nil {
		stockMarketError(w, listError(err))
		return
	}
	out := make([]StockQuote, 0, len(got))
	for _, sym := range symbols {
		if q, ok := got[sym]; ok {
			out = append(out, q)
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// getStockNames answers the Toss names of the asked symbols, keyed by symbol; a symbol Toss does not
// list, or one a failed lookup left unknown, is left out. The names are cached for the server's life,
// so a page labels its order lists without asking for prices.
func (s *Server) getStockNames(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, ok := quoteSymbols(r.URL.Query().Get("symbols"))
	if !ok {
		http.Error(w, "invalid symbols", http.StatusBadRequest)
		return
	}
	if s.stocks.toss == nil {
		stockMarketError(w, errStockNotConfigured)
		return
	}
	shared.WriteJSON(w, http.StatusOK, s.stocks.stockNames(r.Context(), symbols))
}

// getStockCandles answers daily, weekly and monthly bars (interval day, week, month) or the minute
// bars (1m, 5m, 15m) of the newest days trading dates (1 to minuteMaxDays, default 1).
func (s *Server) getStockCandles(w http.ResponseWriter, r *http.Request, uid int64) {
	q := r.URL.Query()
	symbol, interval := q.Get("symbol"), q.Get("interval")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbols", http.StatusBadRequest)
		return
	}
	minutes, minute := minuteIntervals[interval]
	if _, ok := stockCandlePages[interval]; !ok && !minute {
		http.Error(w, "invalid interval", http.StatusBadRequest)
		return
	}
	days := 1
	if v := q.Get("days"); minute && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > minuteMaxDays {
			http.Error(w, "invalid days", http.StatusBadRequest)
			return
		}
		days = n
	}
	if s.stocks.toss == nil {
		stockMarketError(w, errStockNotConfigured)
		return
	}
	var candles []StockCandle
	var err error
	if minute {
		candles, err = s.stocks.minuteCandles(r.Context(), symbol, minutes, days)
	} else {
		candles, err = s.stocks.stockCandles(r.Context(), symbol, interval)
	}
	if err != nil {
		stockMarketError(w, err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, candles)
}

func (s *Server) getMarketIndices(w http.ResponseWriter, r *http.Request, uid int64) {
	// Failed items are cached for everyone, so a closed request must not cut the fetch short.
	list := s.stocks.marketIndices(context.WithoutCancel(r.Context()))
	out, err := s.withIndexHistory(r.Context(), list, time.Now())
	if err != nil {
		shared.InternalError(w, "read index history", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) searchStocks(w http.ResponseWriter, r *http.Request, uid int64) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(q); n < 1 || n > 40 {
		http.Error(w, "invalid query", http.StatusBadRequest)
		return
	}
	if s.stocks.toss == nil {
		stockMarketError(w, errStockNotConfigured)
		return
	}
	out, err := s.stocks.search(r.Context(), q)
	if err != nil {
		stockMarketError(w, listError(err))
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
