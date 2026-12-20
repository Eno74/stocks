package trading

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// Quote is the latest trade of a symbol as the engine reads it: its price and when it traded (zero when
// the broker reports no trade). Suspended means the symbol does not trade now (not listed, delisted or
// halted on KRX); BuyWarning that buying it calls for caution (a delisting trade).
type Quote struct {
	Market     string // "KR" or "US"
	Currency   string // "KRW" or "USD"
	Price      float64
	At         time.Time
	Suspended  bool
	BuyWarning bool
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

// TossCalendar reads Toss's market hours through the market-data capability of a Toss client
// (/api/v1/market-calendar/KR and US): the regular session of the day, for KRX up to its closing
// auction. A day Toss does not answer for, or without a regular session, is closed.
func TossCalendar(m *toss.Market) CalendarFunc {
	type hours struct {
		Start   string  `json:"startTime"`
		Auction *string `json:"singlePriceAuctionStartTime"`
		End     string  `json:"endTime"`
	}
	return func(ctx context.Context, market string, at time.Time) (Session, bool, error) {
		loc := shared.Seoul
		switch market {
		case "KR":
		case "US":
			loc = shared.NewYork
		default:
			return Session{}, false, nil
		}
		date := at.In(loc).Format(shared.DateLayout)
		var res struct {
			Today struct {
				Date       string `json:"date"`
				Integrated *struct {
					Regular *hours `json:"regularMarket"`
				} `json:"integrated"`
				Regular *hours `json:"regularMarket"`
			} `json:"today"`
		}
		if err := m.Get(ctx, "/api/v1/market-calendar/"+market, url.Values{"date": {date}}, &res); err != nil {
			return Session{}, false, err
		}
		regular := res.Today.Regular
		if market == "KR" {
			regular = nil
			if res.Today.Integrated != nil {
				regular = res.Today.Integrated.Regular
			}
		}
		if res.Today.Date != date || regular == nil {
			return Session{}, false, nil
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
// currency other than KRW or USD, has no quote.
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
				Symbol string `json:"symbol"`
				Status string `json:"status"`
				KR     *struct {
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
				if err != nil || !(price > 0) || math.IsInf(price, 0) {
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
