package stocks

import (
	"context"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	tossapi "stocks/internal/brokerapi/toss"
)

// Toss Securities market data (prices, candles, indices, FX, listings) through the market-data
// capability of internal/brokerapi/toss, which holds the token and refuses every other path.

// tossClient decodes the Toss market-data endpoints this package reads.
type tossClient struct {
	market *tossapi.Market
	// universeGap spaces /stocks/all calls, whose rate group allows one call per second.
	universeGap time.Duration
}

func newTossClient(market *tossapi.Market) *tossClient {
	return &tossClient{market: market, universeGap: 1100 * time.Millisecond}
}

type tossStockInfo struct {
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Market   string `json:"market"`
	Currency string `json:"currency"`
	Status   string `json:"status"`
	IsinCode string `json:"isinCode"`
	ListDate string `json:"listDate"` // YYYY-MM-DD (KST) or empty
	// SecurityType is Toss's kind of listing: STOCK, ETF (domestic), FOREIGN_ETF and others.
	SecurityType string `json:"securityType"`
}

// tossPrice is a last price; At is nil when Toss sends no timestamp.
type tossPrice struct {
	Symbol string
	At     *time.Time
	Price  float64
}

type tossCandle struct {
	At                             time.Time
	Open, High, Low, Close, Volume float64
}

// call GETs a market-data path and decodes result into out; errors are the stock errors.
func (c *tossClient) call(ctx context.Context, path string, q url.Values, out any) error {
	return brokerErr(c.market.Get(ctx, path, q, out))
}

func badToss(path string) error {
	log.Printf("toss %s: malformed number or time", path)
	return errStockUpstream
}

// parseTossTime reads an ISO 8601 time; nil stays nil.
func parseTossTime(s *string) (*time.Time, error) {
	if s == nil {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// tossBatches splits symbols into the 200-symbol batches the list endpoints accept.
func tossBatches(symbols []string) [][]string {
	var out [][]string
	for len(symbols) > 200 {
		out = append(out, symbols[:200])
		symbols = symbols[200:]
	}
	if len(symbols) > 0 {
		out = append(out, symbols)
	}
	return out
}

func (c *tossClient) stockInfos(ctx context.Context, symbols []string) ([]tossStockInfo, error) {
	var out []tossStockInfo
	for _, batch := range tossBatches(symbols) {
		var got []tossStockInfo
		if err := c.call(ctx, "/api/v1/stocks", url.Values{"symbols": {strings.Join(batch, ",")}}, &got); err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

type tossPriceJSON struct {
	Symbol    string  `json:"symbol"`
	Timestamp *string `json:"timestamp"`
	LastPrice string  `json:"lastPrice"`
}

func parseTossPrices(path string, rows []tossPriceJSON) ([]tossPrice, error) {
	out := make([]tossPrice, 0, len(rows))
	for _, r := range rows {
		at, err := parseTossTime(r.Timestamp)
		var p numParser
		price := p.num(r.LastPrice)
		if err != nil || p.err != nil {
			return nil, badToss(path)
		}
		out = append(out, tossPrice{Symbol: r.Symbol, At: at, Price: price})
	}
	return out, nil
}

func (c *tossClient) prices(ctx context.Context, symbols []string) ([]tossPrice, error) {
	var out []tossPrice
	for _, batch := range tossBatches(symbols) {
		var rows []tossPriceJSON
		if err := c.call(ctx, "/api/v1/prices", url.Values{"symbols": {strings.Join(batch, ",")}}, &rows); err != nil {
			return nil, err
		}
		got, err := parseTossPrices("/api/v1/prices", rows)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

type tossCandlePage struct {
	Candles []struct {
		Timestamp string `json:"timestamp"`
		Open      string `json:"openPrice"`
		High      string `json:"highPrice"`
		Low       string `json:"lowPrice"`
		Close     string `json:"closePrice"`
		Volume    string `json:"volume"`
	} `json:"candles"`
	NextBefore *string `json:"nextBefore"`
}

func (c *tossClient) candlePage(ctx context.Context, path string, q url.Values) ([]tossCandle, string, error) {
	var page tossCandlePage
	if err := c.call(ctx, path, q, &page); err != nil {
		return nil, "", err
	}
	out := make([]tossCandle, 0, len(page.Candles))
	for _, r := range page.Candles {
		at, err := time.Parse(time.RFC3339, r.Timestamp)
		var p numParser
		k := tossCandle{At: at, Open: p.num(r.Open), High: p.num(r.High), Low: p.num(r.Low), Close: p.num(r.Close), Volume: p.num(r.Volume)}
		if err != nil || p.err != nil {
			return nil, "", badToss(path)
		}
		out = append(out, k)
	}
	next := ""
	if page.NextBefore != nil {
		next = *page.NextBefore
	}
	return out, next, nil
}

// dailyCandles returns up to count daily candles, newest first, and the cursor for older ones.
func (c *tossClient) dailyCandles(ctx context.Context, symbol string, count int, before string) ([]tossCandle, string, error) {
	q := url.Values{"symbol": {symbol}, "interval": {"1d"}, "count": {strconv.Itoa(count)}}
	if before != "" {
		q.Set("before", before)
	}
	return c.candlePage(ctx, "/api/v1/candles", q)
}

// minuteCandles returns up to 200 one-minute candles, newest first, at or before before ("" is the
// newest), and the cursor for older ones ("" when Toss has none).
func (c *tossClient) minuteCandles(ctx context.Context, symbol, before string) ([]tossCandle, string, error) {
	q := url.Values{"symbol": {symbol}, "interval": {"1m"}, "count": {"200"}}
	if before != "" {
		q.Set("before", before)
	}
	return c.candlePage(ctx, "/api/v1/candles", q)
}

func (c *tossClient) indicatorPrices(ctx context.Context, symbols []string) ([]tossPrice, error) {
	const path = "/api/v1/market-indicators/prices"
	var rows []tossPriceJSON
	if err := c.call(ctx, path, url.Values{"symbols": {strings.Join(symbols, ",")}}, &rows); err != nil {
		return nil, err
	}
	return parseTossPrices(path, rows)
}

// indicatorDailyCandles returns up to count daily index candles, newest first, and the cursor for older ones.
func (c *tossClient) indicatorDailyCandles(ctx context.Context, symbol string, count int, before string) ([]tossCandle, string, error) {
	q := url.Values{"interval": {"1d"}, "count": {strconv.Itoa(count)}}
	if before != "" {
		q.Set("before", before)
	}
	return c.candlePage(ctx, "/api/v1/market-indicators/"+url.PathEscape(symbol)+"/candles", q)
}

// usdKrw is the current USD/KRW mid rate.
func (c *tossClient) usdKrw(ctx context.Context) (float64, error) {
	var res struct {
		MidRate string `json:"midRate"`
	}
	if err := c.call(ctx, "/api/v1/exchange-rate", url.Values{"baseCurrency": {"USD"}, "quoteCurrency": {"KRW"}}, &res); err != nil {
		return 0, err
	}
	var p numParser
	rate := p.num(res.MidRate)
	if p.err != nil || rate <= 0 {
		return 0, badToss("/api/v1/exchange-rate")
	}
	return rate, nil
}

func (c *tossClient) listed(ctx context.Context, market string) ([]StockSearchResult, error) {
	var rows []struct {
		Symbol string `json:"symbol"`
		Name   string `json:"name"`
	}
	if err := c.call(ctx, "/api/v1/stocks/all", url.Values{"market": {market}}, &rows); err != nil {
		return nil, err
	}
	out := make([]StockSearchResult, 0, len(rows))
	for _, r := range rows {
		out = append(out, StockSearchResult{Symbol: r.Symbol, Name: nameOr(r.Name, r.Symbol), Market: market})
	}
	return out, nil
}
