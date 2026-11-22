package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Toss Securities Open API (read-only market data, holdings and closed orders). Order and
// conditional-order endpoints are never called.

// tossClient holds the one valid access token of the client; issuing a new token revokes the old one.
type tossClient struct {
	base, id, secret string
	// universeGap spaces /stocks/all calls, whose rate group allows one call per second.
	universeGap time.Duration
	mu          sync.Mutex
	token       string
	expires     time.Time
}

func newTossClient(id, secret, base string) *tossClient {
	return &tossClient{base: base, id: id, secret: secret, universeGap: 1100 * time.Millisecond}
}

type tossStockInfo struct {
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Market   string `json:"market"`
	Currency string `json:"currency"`
	Status   string `json:"status"`
	IsinCode string `json:"isinCode"`
	ListDate string `json:"listDate"` // YYYY-MM-DD (KST) or empty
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

type tossAccount struct {
	No   string `json:"accountNo"`
	Seq  int64  `json:"accountSeq"`
	Type string `json:"accountType"`
}

// tossErrorCode extracts error.code (API errors) or the OAuth2 error string for logs.
func tossErrorCode(data []byte) string {
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &env) != nil || len(env.Error) == 0 {
		return ""
	}
	var code string
	if json.Unmarshal(env.Error, &code) == nil {
		return code
	}
	var api struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(env.Error, &api)
	return api.Code
}

func (c *tossClient) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.id}, "client_secret": {c.secret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	data, status, _, err := readStockResponse(req)
	if err != nil {
		log.Printf("toss /oauth2/token: %v", err)
		return "", errStockUpstream
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if status != http.StatusOK || json.Unmarshal(data, &tok) != nil || tok.AccessToken == "" {
		log.Printf("toss /oauth2/token: status %d %s", status, tossErrorCode(data))
		return "", errStockUpstream
	}
	c.token = tok.AccessToken
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// dropToken forgets a rejected token unless another request already replaced it.
func (c *tossClient) dropToken(used string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == used {
		c.token = ""
	}
}

// call GETs path and decodes result into out. A 401 drops the token and retries once, a 429 waits
// Retry-After (at most tossRetryWait) and retries twice; a 404 is errStockNotFound and every other
// failure errStockUpstream.
func (c *tossClient) call(ctx context.Context, path string, q url.Values, accountSeq int64, out any) error {
	throttled := 0
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return err
		}
		target := c.base + path
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if accountSeq > 0 {
			req.Header.Set("X-Tossinvest-Account", strconv.FormatInt(accountSeq, 10))
		}
		data, status, header, err := readStockResponse(req)
		if err != nil {
			log.Printf("toss %s: %v", path, err)
			return errStockUpstream
		}
		switch {
		case status == http.StatusUnauthorized && attempt == 0:
			c.dropToken(token)
			continue
		case status == http.StatusTooManyRequests && throttled < 2:
			throttled++
			if err := sleepCtx(ctx, retryAfter(header.Get("Retry-After"), tossRetryWait)); err != nil {
				return err
			}
			continue
		case status == http.StatusNotFound:
			return errStockNotFound
		case status/100 != 2:
			hint := ""
			if status == http.StatusForbidden {
				hint = " (allowed IP?)"
			}
			log.Printf("toss %s: status %d %s%s", path, status, tossErrorCode(data), hint)
			return errStockUpstream
		}
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(data, &env) != nil || len(env.Result) == 0 || json.Unmarshal(env.Result, out) != nil {
			log.Printf("toss %s: malformed response", path)
			return errStockUpstream
		}
		return nil
	}
}

// tossRetryWait caps the wait for a 429 answer.
const tossRetryWait = 3 * time.Second

// retryAfter reads a Retry-After seconds value; missing or unreadable is one second, and at most limit.
func retryAfter(v string, limit time.Duration) time.Duration {
	d := time.Second
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		d = time.Duration(n) * time.Second
	}
	return min(d, limit)
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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
		if err := c.call(ctx, "/api/v1/stocks", url.Values{"symbols": {strings.Join(batch, ",")}}, 0, &got); err != nil {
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
		if err := c.call(ctx, "/api/v1/prices", url.Values{"symbols": {strings.Join(batch, ",")}}, 0, &rows); err != nil {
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
	if err := c.call(ctx, path, q, 0, &page); err != nil {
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

func (c *tossClient) indicatorPrices(ctx context.Context, symbols []string) ([]tossPrice, error) {
	const path = "/api/v1/market-indicators/prices"
	var rows []tossPriceJSON
	if err := c.call(ctx, path, url.Values{"symbols": {strings.Join(symbols, ",")}}, 0, &rows); err != nil {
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

func (c *tossClient) usdKrw(ctx context.Context) (float64, error) {
	var res struct {
		MidRate string `json:"midRate"`
	}
	if err := c.call(ctx, "/api/v1/exchange-rate", url.Values{"baseCurrency": {"USD"}, "quoteCurrency": {"KRW"}}, 0, &res); err != nil {
		return 0, err
	}
	var p numParser
	rate := p.num(res.MidRate)
	if p.err != nil {
		return 0, badToss("/api/v1/exchange-rate")
	}
	return rate, nil
}

// brokerageAccounts lists the BROKERAGE accounts in accountSeq order.
func (c *tossClient) brokerageAccounts(ctx context.Context) ([]tossAccount, error) {
	var all []tossAccount
	if err := c.call(ctx, "/api/v1/accounts", nil, 0, &all); err != nil {
		return nil, err
	}
	out := make([]tossAccount, 0, len(all))
	for _, a := range all {
		if a.Type == "BROKERAGE" {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func (c *tossClient) holdings(ctx context.Context, seq int64) ([]StockHolding, error) {
	const path = "/api/v1/holdings"
	var res struct {
		Items []struct {
			Symbol       string `json:"symbol"`
			Name         string `json:"name"`
			Currency     string `json:"currency"`
			Quantity     string `json:"quantity"`
			LastPrice    string `json:"lastPrice"`
			AveragePrice string `json:"averagePurchasePrice"`
			MarketValue  struct {
				Amount string `json:"amount"`
			} `json:"marketValue"`
			ProfitLoss struct {
				Amount string `json:"amount"`
				Rate   string `json:"rate"`
			} `json:"profitLoss"`
		} `json:"items"`
	}
	if err := c.call(ctx, path, nil, seq, &res); err != nil {
		return nil, err
	}
	out := make([]StockHolding, 0, len(res.Items))
	for _, it := range res.Items {
		var p numParser
		h := StockHolding{
			Symbol:       it.Symbol,
			Name:         nameOr(it.Name, it.Symbol),
			Currency:     stockCurrency(it.Currency, it.Symbol),
			Quantity:     p.num(it.Quantity),
			AveragePrice: p.num(it.AveragePrice),
			Price:        p.ptr(it.LastPrice),
			MarketValue:  p.ptr(it.MarketValue.Amount),
			ProfitLoss:   p.ptr(it.ProfitLoss.Amount),
		}
		rate := p.num(it.ProfitLoss.Rate) * 100
		h.ProfitRate = &rate
		if p.err != nil {
			return nil, badToss(path)
		}
		out = append(out, h)
	}
	return out, nil
}

// closedOrders returns the filled closed orders of one account as trades, following up to 10 pages.
func (c *tossClient) closedOrders(ctx context.Context, seq int64, from, to string) ([]StockTrade, error) {
	const path = "/api/v1/orders"
	q := url.Values{"status": {"CLOSED"}, "from": {from}, "to": {to}, "limit": {"100"}}
	out := []StockTrade{}
	for range 10 {
		var res struct {
			Orders []struct {
				OrderID   string `json:"orderId"`
				Symbol    string `json:"symbol"`
				Side      string `json:"side"`
				Currency  string `json:"currency"`
				OrderedAt string `json:"orderedAt"`
				Execution struct {
					FilledQuantity     string  `json:"filledQuantity"`
					AverageFilledPrice *string `json:"averageFilledPrice"`
					FilledAmount       *string `json:"filledAmount"`
					Commission         *string `json:"commission"`
					Tax                *string `json:"tax"`
					FilledAt           *string `json:"filledAt"`
				} `json:"execution"`
			} `json:"orders"`
			HasNext    bool    `json:"hasNext"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := c.call(ctx, path, q, seq, &res); err != nil {
			return nil, err
		}
		for _, o := range res.Orders {
			var p numParser
			ex := o.Execution
			filled := p.num(ex.FilledQuantity)
			if p.err != nil {
				return nil, badToss(path)
			}
			side := strings.ToLower(o.Side)
			if filled <= 0 || (side != "buy" && side != "sell") {
				continue
			}
			when := o.OrderedAt
			if ex.FilledAt != nil {
				when = *ex.FilledAt
			}
			at, err := time.Parse(time.RFC3339, when)
			if err != nil {
				return nil, badToss(path)
			}
			t := StockTrade{
				ID:        "toss:" + o.OrderID,
				AccountID: fmt.Sprintf("toss:%d", seq),
				Broker:    "toss",
				Date:      at.In(seoul).Format(dateLayout),
				Symbol:    o.Symbol,
				Side:      side,
				Quantity:  filled,
				Price:     p.opt(ex.AverageFilledPrice),
				Amount:    p.opt(ex.FilledAmount),
				Currency:  stockCurrency(o.Currency, o.Symbol),
			}
			commission, tax := p.opt(ex.Commission), p.opt(ex.Tax)
			if commission != nil || tax != nil {
				fee := 0.0
				for _, v := range []*float64{commission, tax} {
					if v != nil {
						fee += *v
					}
				}
				t.Fee = &fee
			}
			if p.err != nil {
				return nil, badToss(path)
			}
			out = append(out, t)
		}
		if !res.HasNext || res.NextCursor == nil || *res.NextCursor == "" {
			break
		}
		q.Set("cursor", *res.NextCursor)
	}
	return out, nil
}

func (c *tossClient) listed(ctx context.Context, market string) ([]StockSearchResult, error) {
	var rows []struct {
		Symbol string `json:"symbol"`
		Name   string `json:"name"`
	}
	if err := c.call(ctx, "/api/v1/stocks/all", url.Values{"market": {market}}, 0, &rows); err != nil {
		return nil, err
	}
	out := make([]StockSearchResult, 0, len(rows))
	for _, r := range rows {
		out = append(out, StockSearchResult{Symbol: r.Symbol, Name: nameOr(r.Name, r.Symbol), Market: market})
	}
	return out, nil
}
