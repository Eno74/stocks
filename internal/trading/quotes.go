package trading

import (
	"context"
	"errors"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// Quote is the latest trade of a symbol as the engine reads it: its price and when it traded (zero when
// the broker reports no trade). Suspended means the symbol does not trade now (not listed, delisted or
// halted on KRX); BuyWarning that buying it calls for caution (a delisting trade). ETF marks an ETF or
// ETN, which KRX quotes in ticks of their own (tickSize).
type Quote struct {
	Market     string    `json:"market"`   // "KR" or "US"
	Currency   string    `json:"currency"` // "KRW" or "USD"
	Price      float64   `json:"price"`
	At         time.Time `json:"at"`
	Suspended  bool      `json:"suspended,omitempty"`
	BuyWarning bool      `json:"buyWarning,omitempty"`
	ETF        bool      `json:"etf,omitempty"`
}

// QuoteFunc reads the quotes of symbols; a symbol it cannot quote is missing from the answer.
type QuoteFunc func(ctx context.Context, symbols []string) (map[string]Quote, error)

// TossUSDKRW reads the USD/KRW mid rate (won per dollar) through the market-data capability of a Toss
// client: the rate the page shows (GET /api/stocks/fx), which the paper mode's virtual exchange uses.
func TossUSDKRW(m *toss.Market) func(context.Context) (float64, error) {
	return func(ctx context.Context) (float64, error) {
		var res struct {
			MidRate string `json:"midRate"`
		}
		if err := m.Get(ctx, "/api/v1/exchange-rate", url.Values{"baseCurrency": {"USD"}, "quoteCurrency": {"KRW"}}, &res); err != nil {
			return 0, err
		}
		rate, err := strconv.ParseFloat(strings.TrimSpace(res.MidRate), 64)
		if err != nil || !(rate > 0) || math.IsInf(rate, 0) {
			return 0, errTossQuote
		}
		return rate, nil
	}
}

// CalendarFunc reads the broker's own regular continuous session of market ("KR" or "US") on the
// market's date of at; ok is false when the broker has no regular session that day.
type CalendarFunc func(ctx context.Context, market string, at time.Time) (Session, bool, error)

// tossHours is a regular session of Toss's market calendar.
type tossHours struct {
	Start   string  `json:"startTime"`
	Auction *string `json:"singlePriceAuctionStartTime"`
	End     string  `json:"endTime"`
}

// tossRegular reads Toss's regular session of market ("KR" or "US") on its local date
// (/api/v1/market-calendar/KR and US, docs/trading.md 7): nil on a day without one, errTossOtherDate
// when Toss answers for another date. KR is the integrated (KRX and NXT) session.
func tossRegular(ctx context.Context, m *toss.Market, market, date string) (*tossHours, error) {
	var res struct {
		Today struct {
			Date       string `json:"date"`
			Integrated *struct {
				Regular *tossHours `json:"regularMarket"`
			} `json:"integrated"`
			Regular *tossHours `json:"regularMarket"`
		} `json:"today"`
	}
	if err := m.Get(ctx, "/api/v1/market-calendar/"+market, url.Values{"date": {date}}, &res); err != nil {
		return nil, err
	}
	regular := res.Today.Regular
	if market == "KR" {
		regular = nil
		if res.Today.Integrated != nil {
			regular = res.Today.Integrated.Regular
		}
	}
	if res.Today.Date != date {
		return nil, errTossOtherDate
	}
	return regular, nil
}

// errTossOtherDate is a market calendar answer for a date other than the one asked.
var errTossOtherDate = errors.New("toss market calendar: the answer is for another date")

// TossCalendar reads Toss's market hours through the market-data capability of a Toss client
// (/api/v1/market-calendar/KR and US): the regular session of the day, for KRX up to its closing
// auction. A day Toss does not answer for, or without a regular session, is closed.
func TossCalendar(m *toss.Market) CalendarFunc {
	return func(ctx context.Context, market string, at time.Time) (Session, bool, error) {
		loc := shared.MarketLocation(market)
		if loc == nil {
			return Session{}, false, nil
		}
		regular, err := tossRegular(ctx, m, market, at.In(loc).Format(shared.DateLayout))
		if errors.Is(err, errTossOtherDate) || err == nil && regular == nil {
			return Session{}, false, nil
		}
		if err != nil {
			return Session{}, false, err
		}
		end := regular.End
		if regular.Auction != nil {
			end = *regular.Auction
		}
		open, err := time.Parse(time.RFC3339, regular.Start)
		closing, err2 := time.Parse(time.RFC3339, end)
		if err != nil || err2 != nil || !open.Before(closing) {
			return Session{}, false, errTossQuote
		}
		return Session{Open: open, Close: closing}, true, nil
	}
}

// tossBatch is the most symbols one Toss list request takes.
const tossBatch = 200

// errTossQuote is a price, time, exchange rate or market session Toss sent that does not read.
var errTossQuote = errors.New("toss quotes: malformed price, time, exchange rate or session")

// TossQuotes reads quotes through the market-data capability of a Toss client (docs/trading.md 3), the
// same client and token the market data of the page uses: the last trade of /api/v1/prices and the
// listing and trading state of /api/v1/stocks. A symbol either endpoint leaves out, or priced in a
// currency other than KRW or USD, has no quote. A price at or below zero is kept for the data checks
// (guard.go) to halt on.
func TossQuotes(m *toss.Market) QuoteFunc {
	return func(ctx context.Context, symbols []string) (map[string]Quote, error) {
		out := make(map[string]Quote, len(symbols))
		for start := 0; start < len(symbols); start += tossBatch {
			q := url.Values{"symbols": {strings.Join(symbols[start:min(start+tossBatch, len(symbols))], ",")}}
			var prices []struct {
				Symbol    string  `json:"symbol"`
				Timestamp *string `json:"timestamp"`
				LastPrice string  `json:"lastPrice"`
				Currency  string  `json:"currency"`
			}
			if err := m.Get(ctx, "/api/v1/prices", q, &prices); err != nil {
				return nil, err
			}
			var infos []struct {
				Symbol   string `json:"symbol"`
				Status   string `json:"status"`
				Security string `json:"securityType"`
				KR       *struct {
					Liquidation bool `json:"liquidationTrading"`
					Suspended   bool `json:"krxTradingSuspended"`
				} `json:"koreanMarketDetail"`
			}
			if err := m.Get(ctx, "/api/v1/stocks", q, &infos); err != nil {
				return nil, err
			}
			listed := make(map[string]Quote, len(infos))
			for _, in := range infos {
				listed[in.Symbol] = Quote{
					Suspended:  in.Status != "ACTIVE" || in.KR != nil && in.KR.Suspended,
					BuyWarning: in.KR != nil && in.KR.Liquidation,
					ETF:        in.Security == "ETF" || in.Security == "ETN",
				}
			}
			for _, p := range prices {
				quote, ok := listed[p.Symbol]
				switch p.Currency {
				case "KRW":
					quote.Market = "KR"
				case "USD":
					quote.Market = "US"
				default:
					ok = false
				}
				if !ok {
					continue
				}
				price, err := strconv.ParseFloat(strings.TrimSpace(p.LastPrice), 64)
				if err != nil || math.IsNaN(price) || math.IsInf(price, 0) {
					return nil, errTossQuote
				}
				if p.Timestamp != nil {
					if quote.At, err = time.Parse(time.RFC3339, *p.Timestamp); err != nil {
						return nil, errTossQuote
					}
				}
				quote.Currency, quote.Price = p.Currency, price
				out[p.Symbol] = quote
			}
		}
		return out, nil
	}
}

// TossOrderbook reads the top of a symbol's order book through the market-data capability of a Toss
// client (/api/v1/orderbook, docs/trading.md 7 '주문 전 호가 확인'): the lowest ask and the highest bid
// with the volume quoted at each, whatever order Toss lists the levels in. A level at or below zero
// is no level, and a side without one is zero; a timestamp Toss leaves out is the zero time.
func TossOrderbook(m *toss.Market) OrderbookFunc {
	type level struct {
		Price  string `json:"price"`
		Volume string `json:"volume"`
	}
	read := func(l level) (float64, float64, error) {
		price, err := strconv.ParseFloat(strings.TrimSpace(l.Price), 64)
		volume, err2 := strconv.ParseFloat(strings.TrimSpace(l.Volume), 64)
		if err != nil || err2 != nil || math.IsInf(price, 0) || math.IsInf(volume, 0) {
			return 0, 0, errTossQuote
		}
		return price, volume, nil
	}
	return func(ctx context.Context, symbol string) (Orderbook, error) {
		var res struct {
			Timestamp *string `json:"timestamp"`
			Asks      []level `json:"asks"`
			Bids      []level `json:"bids"`
		}
		if err := m.Get(ctx, "/api/v1/orderbook", url.Values{"symbol": {symbol}}, &res); err != nil {
			return Orderbook{}, err
		}
		var out Orderbook
		if res.Timestamp != nil {
			at, err := time.Parse(time.RFC3339, *res.Timestamp)
			if err != nil {
				return Orderbook{}, errTossQuote
			}
			out.At = at
		}
		for _, l := range res.Asks {
			price, volume, err := read(l)
			if err != nil {
				return Orderbook{}, err
			}
			if price > 0 && (out.Ask == 0 || price < out.Ask) {
				out.Ask, out.AskVolume = price, volume
			}
		}
		for _, l := range res.Bids {
			price, volume, err := read(l)
			if err != nil {
				return Orderbook{}, err
			}
			if price > out.Bid {
				out.Bid, out.BidVolume = price, volume
			}
		}
		return out, nil
	}
}

// tossWarningFlags are the flags of Toss's buy cautions (StockWarning.warningType); a type it does not
// list is its own flag in lower case, which blocks buys.
var tossWarningFlags = map[string]string{
	"VI_STATIC": FlagVI, "VI_DYNAMIC": FlagVI, "VI_STATIC_AND_DYNAMIC": FlagVI,
	"INVESTMENT_WARNING": FlagInvestmentWarning, "INVESTMENT_RISK": FlagInvestmentRisk,
	"LIQUIDATION_TRADING": FlagLiquidation, "OVERHEATED": FlagOverheated, "STOCK_WARRANTS": FlagWarrants,
}

// TossWarnings reads the active buy cautions of symbols (/api/v1/stocks/{symbol}/warnings: VI within
// seconds, the designations daily) through the market-data capability of a Toss client, one call per
// symbol. Any call that fails fails the read.
func TossWarnings(m *toss.Market) FlagFunc {
	return func(ctx context.Context, symbols []string) (map[string][]string, error) {
		out := map[string][]string{}
		for _, symbol := range symbols {
			var warnings []struct {
				Type string `json:"warningType"`
			}
			if err := m.Get(ctx, "/api/v1/stocks/"+url.PathEscape(symbol)+"/warnings", nil, &warnings); err != nil {
				return nil, err
			}
			for _, w := range warnings {
				flag, ok := tossWarningFlags[w.Type]
				if !ok {
					flag = strings.ToLower(strings.TrimSpace(w.Type))
				}
				if flag == "" {
					return nil, errTossQuote
				}
				out[symbol] = append(out[symbol], flag)
			}
		}
		return out, nil
	}
}

// usBreakerProxy stands for the S&P 500 in the US circuit breaker check: Toss quotes no US index, and
// SPY tracks it.
const usBreakerProxy = "SPY"

// TossIndices reads the market references of the circuit breaker checks through the market-data
// capability of a Toss client: KOSPI and KOSDAQ for "KR" (/api/v1/market-indicators/prices and their
// daily candles), SPY for "US" (/api/v1/prices and /api/v1/candles). The previous close is the newest
// daily candle before the market's date of at, read once a reference and date. A reference Toss leaves
// out or that does not read fails the read.
func TossIndices(m *toss.Market) IndexFunc {
	type price struct {
		Symbol    string `json:"symbol"`
		LastPrice string `json:"lastPrice"`
	}
	// prevClose is a reference's previous close as read on the market's date today.
	type prevClose struct {
		today string
		value float64
	}
	var mu sync.Mutex
	prev := map[string]prevClose{}
	return func(ctx context.Context, market string, at time.Time) ([]IndexLevel, error) {
		names, loc, path := []string{"KOSPI", "KOSDAQ"}, shared.Seoul, "/api/v1/market-indicators/prices"
		switch market {
		case "KR":
		case "US":
			names, loc, path = []string{usBreakerProxy}, shared.NewYork, "/api/v1/prices"
		default:
			return nil, nil
		}
		today := at.In(loc).Format(shared.DateLayout)
		var prices []price
		if err := m.Get(ctx, path, url.Values{"symbols": {strings.Join(names, ",")}}, &prices); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		out := make([]IndexLevel, 0, len(names))
		for _, name := range names {
			i := slices.IndexFunc(prices, func(p price) bool { return p.Symbol == name })
			if i < 0 {
				return nil, errTossQuote
			}
			last, err := strconv.ParseFloat(strings.TrimSpace(prices[i].LastPrice), 64)
			if err != nil {
				return nil, errTossQuote
			}
			c, ok := prev[name]
			if !ok || c.today != today {
				candlePath, q := "/api/v1/market-indicators/"+name+"/candles", url.Values{"interval": {"1d"}, "count": {"3"}}
				if market == "US" {
					candlePath = "/api/v1/candles"
					q.Set("symbol", name)
				}
				var page struct {
					Candles []struct {
						Timestamp string `json:"timestamp"`
						Close     string `json:"closePrice"`
					} `json:"candles"`
				}
				if err := m.Get(ctx, candlePath, q, &page); err != nil {
					return nil, err
				}
				date := ""
				for _, k := range page.Candles {
					ts, err := time.Parse(time.RFC3339, k.Timestamp)
					v, err2 := strconv.ParseFloat(strings.TrimSpace(k.Close), 64)
					if err != nil || err2 != nil {
						return nil, errTossQuote
					}
					if d := ts.In(loc).Format(shared.DateLayout); d < today && d > date {
						date, c = d, prevClose{today: today, value: v}
					}
				}
				if date == "" {
					return nil, errTossQuote
				}
				prev[name] = c
			}
			out = append(out, IndexLevel{Name: name, Last: last, PrevClose: c.value})
		}
		return out, nil
	}
}
