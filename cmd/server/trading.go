package main

import (
	"context"
	"database/sql"
	"log"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// tradingJob is the auto-trading engine loop when STOCKS_TRADING_MODE is paper (docs/trading.md 5), nil
// when it is off or cannot run; why is logged by variable name only. Its quotes and USD/KRW rate come
// through the market-data capability of tc, the Toss client stocks uses, so both share its one token;
// its strategies' daily closes and earnings come from market's store, and the symbols they read join
// market's daily collections (so call it before the collectors start). No order capability is built:
// the paper broker is in the server.
func tradingJob(db *sql.DB, tc *toss.Client, market *stocks.Server) func(context.Context) {
	mode, err := trading.ModeFromEnv()
	if err != nil {
		log.Printf("%v: auto-trading is off", err)
		return nil
	}
	if mode == trading.ModeOff {
		return nil
	}
	if tc == nil {
		log.Print("TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: paper trading is off")
		return nil
	}
	cfg, problems := trading.ConfigFromEnv()
	for _, p := range problems {
		log.Print(p)
	}
	cfg.Quotes, cfg.USDKRW = trading.TossQuotes(tc.Market()), trading.TossUSDKRW(tc.Market())
	cfg.Daily, cfg.Earnings = tradingDaily(market), tradingEarnings(market)
	engine, err := trading.NewPaperEngine(db, cfg)
	if err != nil {
		log.Printf("%v: paper trading is off", err)
		return nil
	}
	market.CollectAlso(trading.SleeveSymbols(cfg.Sleeves))
	log.Printf("paper trading: %d sleeves; halted until the paper broker reconciles, then under the saved halt state", len(cfg.Sleeves))
	return engine.Run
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
