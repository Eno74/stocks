package main

import (
	"context"
	"database/sql"
	"log"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/trading"
)

// tradingJob is the auto-trading engine loop when STOCKS_TRADING_MODE is paper (docs/trading.md 5), nil
// when it is off or cannot run; why is logged by variable name only. Its quotes and USD/KRW rate come
// through the market-data capability of tc, the Toss client stocks uses, so both share its one token.
// No order capability is built: the paper broker is in the server. No sleeve is configured yet, so the
// engine only reconciles and follows its own orders.
func tradingJob(db *sql.DB, tc *toss.Client) func(context.Context) {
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
	engine, err := trading.NewPaperEngine(db, cfg)
	if err != nil {
		log.Printf("%v: paper trading is off", err)
		return nil
	}
	log.Print("paper trading: halted until the paper broker reconciles, then under the saved halt state; no sleeve yet")
	return engine.Run
}
