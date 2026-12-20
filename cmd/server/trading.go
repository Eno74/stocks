package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"time"

	"stocks/internal/auth"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// tradingEngine is the auto-trading engine when STOCKS_TRADING_MODE is paper (docs/trading.md 5) and
// the alerts it sends to the Discord trading channel (nil without one); a nil engine when trading is
// off or cannot run, why logged by variable name only. Its quotes and USD/KRW rate come through the
// market-data capability of tc, the Toss client stocks uses, so both share its one token; its
// strategies' daily closes and earnings come from market's store. The symbols the configured sleeves
// read join market's daily collections in every mode, so a backtest has their history (docs/trading.md
// 11; call it before the collectors start). No order capability is built: the paper broker is in the
// server.
func tradingEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string) (*trading.Engine, *trading.Alerts) {
	cfg, problems := trading.ConfigFromEnv()
	market.CollectAlso(trading.SleeveSymbols(cfg.Sleeves))
	mode, err := trading.ModeFromEnv()
	if err != nil {
		log.Printf("%v: auto-trading is off", err)
		return nil, nil
	}
	if mode == trading.ModeOff {
		return nil, nil
	}
	if tc == nil {
		log.Print("TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: paper trading is off")
		return nil, nil
	}
	for _, p := range problems {
		log.Print(p)
	}
	cfg.Quotes, cfg.USDKRW = trading.TossQuotes(tc.Market()), trading.TossUSDKRW(tc.Market())
	cfg.Daily, cfg.Earnings = tradingDaily(market), tradingEarnings(market)
	cfg.Alerts = tradingAlerts(publicURL)
	engine, err := trading.NewPaperEngine(db, cfg)
	if err != nil {
		log.Printf("%v: paper trading is off", err)
		return nil, nil
	}
	log.Printf("paper trading: %d sleeves; halted until the paper broker reconciles, then under the saved halt state", len(cfg.Sleeves))
	return engine, cfg.Alerts
}

// webSession is what the trading API reads of a request's session: its audit reference and whether
// it signed in recently (auth.RecentLogin).
func webSession(r *http.Request) trading.WebSession {
	s, _ := auth.SessionOf(r)
	return trading.WebSession{Ref: trading.SessionRef(s.TokenHash), Recent: s.Recent(time.Now())}
}

// tradingDaily reads the strategies' total-return closes from market's Yahoo history.
func tradingDaily(market *stocks.Server) trading.DailyFunc {
	return func(ctx context.Context, symbols []string, from string) (map[string][]trading.Close, error) {
		got, err := market.TotalReturnCloses(ctx, symbols, from)
		if err != nil {
			return nil, err
		}
		out := make(map[string][]trading.Close, len(got))
		for symbol, closes := range got {
			for _, c := range closes {
				out[symbol] = append(out[symbol], trading.Close{Date: c.Date, Close: c.Close})
			}
		}
		return out, nil
	}
}

// tradingEarnings reads the strategies' earnings reports from market's store.
func tradingEarnings(market *stocks.Server) trading.EarningsFunc {
	return func(ctx context.Context, symbols []string) ([]trading.Earnings, error) {
		got, err := market.EarningsReports(ctx, symbols)
		if err != nil {
			return nil, err
		}
		out := make([]trading.Earnings, 0, len(got))
		for _, r := range got {
			out = append(out, trading.Earnings{Symbol: r.Symbol, Date: r.Date, Timing: r.Timing, Estimate: r.Estimate, EPS: r.EPS})
		}
		return out, nil
	}
}
