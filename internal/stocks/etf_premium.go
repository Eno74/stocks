package stocks

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"sync"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// The ETF premium (docs/architecture.md 2 'ETF 괴리율'): a domestic ETF's market price against its net
// asset value per share, from KIS's ETF/ETN 현재가 quotation (inquire-price of etfetn), market data
// only. Toss's market data has no NAV. During the KRX regular session KIS's nav is the intraday
// estimate (iNAV) the exchange publishes; outside it the latest one, which after the close is the
// day's last estimate until the manager's final NAV (prdy_last_nav the next day). trc_errt is KIS's
// tracking error rate. The answer is shown and recorded only: no check of the trading engine reads it.

const (
	kisETFPriceTR = "FHPST02400000"
	// etfPremiumTTL is how long one read answers again: the page and the trading engine's watch share it.
	etfPremiumTTL = 20 * time.Second
	// tossETF is Toss's securityType of a domestic ETF (a US-listed one is FOREIGN_ETF).
	tossETF = "ETF"
)

// NAV kinds of an ETFPremium.
const (
	NAVIntraday = "inav" // read in the KRX regular session: the exchange's intraday estimate
	NAVLatest   = "nav"  // read outside it: the latest estimate or NAV KIS has
)

// ETFPremium is a domestic ETF's market price against its NAV per share at At: Premium is
// (Price ÷ NAV − 1) × 100, positive above the NAV. PrevNAV is the previous trading day's final NAV and
// TrackingError KIS's tracking error rate in percent, nil when KIS has none.
type ETFPremium struct {
	Symbol        string    `json:"symbol"`
	At            time.Time `json:"at"`
	NAVKind       string    `json:"navKind"`
	Price         float64   `json:"price"`
	NAV           float64   `json:"nav"`
	Premium       float64   `json:"premium"`
	PrevNAV       *float64  `json:"prevNav"`
	TrackingError *float64  `json:"trackingError"`
}

// ETFPremiumAnswer is GET /api/stocks/etf-premium: Configured is false without KIS keys, ETF whether
// Toss lists the symbol as a domestic ETF; Premium is set for one.
type ETFPremiumAnswer struct {
	Symbol     string      `json:"symbol"`
	Configured bool        `json:"configured"`
	ETF        bool        `json:"etf"`
	Premium    *ETFPremium `json:"premium"`
}

// etfPremiums keeps each symbol's latest read for etfPremiumTTL.
type etfPremiums struct {
	mu   sync.Mutex
	last map[string]ETFPremium
}

// etfPremium reads the KIS ETF quotation of symbol at now. A symbol without a price or a NAV is
// errStockNotFound.
func (c *kisClient) etfPremium(ctx context.Context, symbol string, now time.Time) (ETFPremium, error) {
	data, err := c.call(ctx, kisapi.ETFPricePath, kisETFPriceTR, url.Values{"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol}})
	if err != nil {
		return ETFPremium{}, err
	}
	var body struct {
		Output *struct {
			Price         string `json:"stck_prpr"`
			NAV           string `json:"nav"`
			PrevNAV       string `json:"prdy_last_nav"`
			TrackingError string `json:"trc_errt"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil || body.Output == nil {
		return ETFPremium{}, badKis(kisapi.ETFPricePath)
	}
	o := body.Output
	price, err1 := kisPositive(o.Price)
	nav, err2 := kisPositive(o.NAV)
	prev, err3 := kisPositive(o.PrevNAV)
	tracking, err4 := kisNumber(o.TrackingError)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return ETFPremium{}, badKis(kisapi.ETFPricePath)
	}
	if price == nil || nav == nil {
		return ETFPremium{}, errStockNotFound
	}
	p := ETFPremium{Symbol: symbol, At: now.UTC().Truncate(time.Second), NAVKind: NAVLatest, Price: *price, NAV: *nav,
		Premium: math.Round((*price / *nav - 1)*1e6) / 1e4, PrevNAV: prev, TrackingError: tracking}
	if regularSession("KR", now) {
		p.NAVKind = NAVIntraday
	}
	return p, nil
}

// ETFPremium is the premium of the domestic ETF symbol, read from KIS at most every etfPremiumTTL. It
// is errStockNotConfigured without KIS keys and errStockNotFound for a symbol KIS gives no NAV.
func (s *Server) ETFPremium(ctx context.Context, symbol string) (ETFPremium, error) {
	if !s.HasKIS() {
		return ETFPremium{}, errStockNotConfigured
	}
	now := time.Now()
	s.premiums.mu.Lock()
	p, ok := s.premiums.last[symbol]
	s.premiums.mu.Unlock()
	if ok && now.Sub(p.At) < etfPremiumTTL {
		return p, nil
	}
	p, err := s.stocks.kis.etfPremium(ctx, symbol, now)
	if err != nil {
		return ETFPremium{}, err
	}
	s.premiums.mu.Lock()
	if s.premiums.last == nil {
		s.premiums.last = map[string]ETFPremium{}
	}
	s.premiums.last[symbol] = p
	s.premiums.mu.Unlock()
	return p, nil
}

// getETFPremium answers the premium of one symbol for the stock page, which shows it only for an ETF.
func (s *Server) getETFPremium(w http.ResponseWriter, r *http.Request, _ int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	out := ETFPremiumAnswer{Symbol: symbol, Configured: s.HasKIS()}
	if out.Configured && stockMarketOf(symbol) == "KR" {
		out.ETF = s.stocks.stockInfosOf(r.Context(), []string{symbol})[symbol].SecurityType == tossETF
	}
	if out.ETF {
		p, err := s.ETFPremium(r.Context(), symbol)
		if err != nil {
			stockMarketError(w, err)
			return
		}
		out.Premium = &p
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
