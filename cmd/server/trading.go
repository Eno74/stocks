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

// liveArmer is what a build that may place real orders hands tradingEngine: it checks the account of
// the environment and returns the function that builds the live adapter, and with it the order
// capability of tc. A dev build has none (docs/trading.md 1).
type liveArmer func(tc *toss.Client) (func() (trading.Adapter, error), error)

// tradingEngine is the auto-trading engine of STOCKS_TRADING_MODE (docs/trading.md 5) and the alerts
// it sends to the Discord trading channel (nil without one); a nil engine when trading is off or
// cannot run, why logged by variable name only. Its quotes, USD/KRW rate, market hours, market
// references and KRX buy cautions come through the market-data capability of tc, the Toss client
// stocks uses, so both share its one token; its strategies' daily closes and earnings, and the newest
// stored daily bars it checks, come from market's store, and the KRX symbols' designations from
// market's KIS quotations when it has KIS keys. The symbols the configured sleeves read join market's
// daily collections in every mode, so a backtest has their history (docs/trading.md 11; call it before
// the collectors start).
//
// In paper mode no order capability is built: the paper broker is in the server. Live mode needs
// STOCKS_TRADING_MODE=live, a current STOCKS_TRADING_LIVE_ACK, the account and a build with live; the
// engine it gives still builds no order capability before the owner allows live orders on the web. A
// process that does not start in live mode withdraws that permission, so the next live start asks again.
func tradingEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer) (*trading.Engine, *trading.Alerts) {
	cfg, problems := trading.ConfigFromEnv()
	market.CollectAlso(trading.SleeveSymbols(cfg.Sleeves))
	engine, alerts := buildEngine(db, tc, market, publicURL, live, cfg, problems)
	if engine == nil || engine.Mode() != trading.ModeLive {
		switch revoked, err := trading.NewLedger(db).RevokeLive(context.Background(), time.Now()); {
		case err != nil:
			log.Printf("withdraw the permission for live orders: %v: auto-trading is off", err)
			return nil, nil
		case revoked:
			log.Print("this server did not start in live mode: the saved permission for live orders is withdrawn")
		}
	}
	return engine, alerts
}

func buildEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer, cfg trading.Config,
	problems []string) (*trading.Engine, *trading.Alerts) {
	mode, err := trading.ModeFromEnv()
	if err != nil {
		log.Printf("%v: auto-trading is off", err)
		return nil, nil
	}
	if mode == trading.ModeOff {
		return nil, nil
	}
	if tc == nil {
		log.Print("TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: auto-trading is off")
		return nil, nil
	}
	var arm func() (trading.Adapter, error)
	if mode == trading.ModeLive {
		if live == nil {
			log.Print("STOCKS_TRADING_MODE: this build has no live mode: auto-trading is off")
			return nil, nil
		}
		if err := trading.LiveAckFromEnv(time.Now()); err != nil {
			log.Printf("%v: auto-trading is off", err)
			return nil, nil
		}
		if arm, err = live(tc); err != nil {
			log.Printf("%v: auto-trading is off", err)
			return nil, nil
		}
	}
	for _, p := range problems {
		log.Print(p)
	}
	cfg.Quotes, cfg.USDKRW = trading.TossQuotes(tc.Market()), trading.TossUSDKRW(tc.Market())
	cfg.Calendar = trading.TossCalendar(tc.Market())
	cfg.Indices, cfg.Warnings = trading.TossIndices(tc.Market()), trading.TossWarnings(tc.Market())
	cfg.Daily, cfg.Earnings = tradingDaily(market), tradingEarnings(market)
	cfg.Collected = tradingCollected(market)
	if market.HasKIS() {
		cfg.Status = tradingStatus(market)
	} else {
		log.Print("KIS_APP_KEY is empty: the trading engine does not see 관리종목 designations")
	}
	cfg.Alerts = tradingAlerts(publicURL)
	var engine *trading.Engine
	if mode == trading.ModeLive {
		engine, err = trading.NewLiveEngine(db, cfg, arm)
	} else {
		engine, err = trading.NewPaperEngine(db, cfg)
	}
	if err != nil {
		log.Printf("%v: auto-trading is off", err)
		return nil, nil
	}
	if mode == trading.ModeLive {
		log.Printf("LIVE trading: %d sleeves; no order capability until live orders are allowed on the web, then halted until "+
			"the broker reconciles and the owner resumes", len(cfg.Sleeves))
	} else {
		log.Printf("paper trading: %d sleeves; halted until the paper broker reconciles, then under the saved halt state", len(cfg.Sleeves))
	}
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

// tradingCollected reads the newest stored daily bars of symbols from market's store.
func tradingCollected(market *stocks.Server) trading.CollectedFunc {
	return func(ctx context.Context, symbols []string) (map[string]trading.Collected, error) {
		got, err := market.CollectedThrough(ctx, symbols)
		if err != nil {
			return nil, err
		}
		out := make(map[string]trading.Collected, len(got))
		for symbol, d := range got {
			out[symbol] = trading.Collected{Toss: d.Toss, Yahoo: d.Yahoo}
		}
		return out, nil
	}
}

// tradingStatus reads the KRX symbols' designations from market's KIS quotations as trading flags.
func tradingStatus(market *stocks.Server) trading.FlagFunc {
	return func(ctx context.Context, symbols []string) (map[string][]string, error) {
		got, err := market.SymbolStatus(ctx, symbols)
		if err != nil {
			return nil, err
		}
		out := map[string][]string{}
		for symbol, s := range got {
			if flags := (trading.KRXStatus{Managed: s.Managed, Halted: s.Halted, Liquidation: s.Liquidation, Overheated: s.Overheated,
				Warning: s.Warning}).Flags(); len(flags) > 0 {
				out[symbol] = flags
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
