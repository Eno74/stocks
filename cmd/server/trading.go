package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"slices"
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
// stocks uses, so both share its one token; its strategies' daily closes, earnings, grades and filing
// notices, and the newest stored daily bars it checks, come from market's store, and the KRX symbols'
// designations from market's KIS quotations when it has KIS keys. The judgment sleeve's candidates are
// the owner's watchlist as it is at the start. The symbols the configured sleeves read join market's
// daily collections in every mode, so a backtest has their history (docs/trading.md 11), and the
// filings a sleeve vetoes on are kept fresh; call it before the collectors start.
//
// In paper mode no order capability is built: the paper broker is in the server. Live mode needs
// STOCKS_TRADING_MODE=live, a current STOCKS_TRADING_LIVE_ACK, the account and a build with live; the
// engine it gives still builds no order capability before the owner allows live orders on the web. A
// process that does not start in live mode withdraws that permission, so the next live start asks again.
func tradingEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer) (*trading.Engine, *trading.Alerts) {
	watch, err := market.OwnerWatchlist(context.Background())
	cfg, problems := trading.ConfigFromEnv(watch)
	trial, bookB, more := trading.TrialFromEnv(cfg, watch)
	for _, p := range more {
		problems = append(problems, "book B: "+p)
	}
	symbols := trading.SleeveSymbols(append(slices.Clone(cfg.Sleeves), trial.Sleeves...))
	market.CollectAlso(symbols)
	market.WatchETFFlows(trading.OverseasListings(symbols))
	market.KeepFilings(trading.FilingSymbols(append(slices.Clone(cfg.Sleeves), trial.Sleeves...)))
	market.WatchReleases(trading.EarningsSymbols(append(slices.Clone(cfg.Sleeves), trial.Sleeves...)))
	var engine *trading.Engine
	var alerts *trading.Alerts
	judged := slices.ContainsFunc(append(slices.Clone(cfg.Sleeves), trial.Sleeves...),
		func(s trading.Sleeve) bool { _, ok := s.Strategy.(trading.Judgment); return ok })
	if err != nil && judged {
		// Without its candidates the judgment sleeve would sell what it holds.
		log.Printf("read the owner's watchlist: %v: auto-trading is off", err)
	} else {
		var b *trading.Config
		if bookB {
			b = &trial
		}
		engine, alerts = buildEngine(db, tc, market, publicURL, live, cfg, b, problems)
	}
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

// buildEngine is the engine of cfg in the mode of the environment; in paper mode with trial, book B's
// configuration (STOCKS_TRADING_BOOK_B), the pair of paper books. Live mode runs no book B.
func buildEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer, cfg trading.Config,
	trial *trading.Config, problems []string) (*trading.Engine, *trading.Alerts) {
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
	cfg.Orderbook = trading.TossOrderbook(tc.Market())
	cfg.Calendar = trading.TossCalendar(tc.Market())
	cfg.Indices, cfg.Warnings = trading.TossIndices(tc.Market()), trading.TossWarnings(tc.Market())
	cfg.Daily, cfg.Earnings = tradingDaily(market), tradingEarnings(market)
	cfg.Grades, cfg.Notices = tradingGrades(market.StoredGrades), tradingNotices(market)
	cfg.Collected, cfg.HighYield = tradingCollected(market), tradingHighYield(market)
	cfg.Dividends = tradingDividends(market)
	cfg.Alerts = tradingAlerts(publicURL)
	if market.HasKIS() {
		cfg.Status = tradingStatus(market)
		limits, problems := trading.PremiumLimitsFromEnv()
		for _, p := range problems {
			log.Print(p)
		}
		cfg.Premiums = trading.NewPremiumWatch(tradingPremium(market), cfg.Sleeves, limits, cfg.Alerts)
	} else {
		log.Print("KIS_APP_KEY is empty: the trading engine does not see 관리종목 designations or ETF premiums")
	}
	var engine *trading.Engine
	switch {
	case mode == trading.ModeLive:
		if trial != nil {
			log.Print("STOCKS_TRADING_BOOK_B: live mode runs no book B")
		}
		engine, err = trading.NewLiveEngine(db, cfg, arm)
	case trial != nil:
		engine, err = trading.NewPaperBooks(db, cfg, *trial)
	default:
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
	if engine.Trial() != nil {
		log.Printf("paper book B beside it: %d sleeves on the same checks and readings, a ledger and paper broker of its own",
			len(trial.Sleeves))
	}
	return engine, cfg.Alerts
}

// abMinDays is how many trading days the comparison of the paper books needs before it is judged
// (STOCKS_TRADING_AB_MIN_DAYS).
func abMinDays() int {
	days, problems := trading.ABMinDaysFromEnv()
	for _, p := range problems {
		log.Print(p)
	}
	return days
}

// marketCalendar is the daily refresh of the holiday calendar from Toss's market calendar
// (docs/trading.md 7 '휴장일 표 갱신') through the market-data capability of tc, nil without a Toss
// client (a demo has none): the built-in tables alone answer then. Its alerts go with the trading
// alerts, which only log when nil.
func marketCalendar(db *sql.DB, tc *toss.Client, alerts *trading.Alerts) *trading.CalendarRefresher {
	if tc == nil {
		log.Print("no Toss client: the holiday calendar is the built-in tables only")
		return nil
	}
	return trading.NewCalendarRefresher(db, trading.TossCalendarDay(tc.Market()), trading.CalendarSourceToss, alerts)
}

// webIdentity is the audit reference of the tailnet login of a request that passed auth.Authed.
func webIdentity(r *http.Request) []byte { return trading.IdentityRef(auth.LoginOf(r)) }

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

// tradingDividends reads the distributions stored with market's Yahoo history, which the ledger books
// (docs/trading.md 8 '분배금').
func tradingDividends(market *stocks.Server) trading.DividendFunc {
	return func(ctx context.Context, symbols []string, from string) ([]trading.Dividend, error) {
		got, err := market.TradingDividends(ctx, symbols, from, "")
		if err != nil {
			return nil, err
		}
		out := make([]trading.Dividend, len(got))
		for i, d := range got {
			out[i] = trading.Dividend{Symbol: d.Symbol, Date: d.Date, Amount: d.Amount}
		}
		return out, nil
	}
}

// tradingHighYield reads the high-yield spread the market weather stored (stocks.HighYieldSeries).
func tradingHighYield(market *stocks.Server) trading.SeriesFunc {
	return func(ctx context.Context) ([]trading.Observation, error) {
		points, err := market.StoredSeries(ctx, stocks.HighYieldSeries)
		if err != nil {
			return nil, err
		}
		out := make([]trading.Observation, len(points))
		for i, p := range points {
			out[i] = trading.Observation{Date: p.Date, Value: p.Value}
		}
		return out, nil
	}
}

// tradingPremium reads a KRX ETF's premium from market's KIS quotations (stocks.Server.ETFPremium).
func tradingPremium(market *stocks.Server) trading.PremiumFunc {
	return func(ctx context.Context, symbol string) (trading.Premium, error) {
		p, err := market.ETFPremium(ctx, symbol)
		if err != nil {
			return trading.Premium{}, err
		}
		return trading.Premium{At: p.At, Intraday: p.NAVKind == stocks.NAVIntraday, Price: p.Price, NAV: p.NAV, Premium: p.Premium,
			PrevNAV: p.PrevNAV, TrackingError: p.TrackingError}, nil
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

// tradingGrades hands the strategies the grades read reads: the owner's stored grades for the engine
// (Server.StoredGrades), the ones made from the stored candles for a backtest (Server.PriceGrades).
func tradingGrades(read func(context.Context, []string, string) (map[string][]stocks.TradingGrade, error)) trading.GradesFunc {
	return func(ctx context.Context, symbols []string, from string) (map[string][]trading.Grade, error) {
		got, err := read(ctx, symbols, from)
		if err != nil {
			return nil, err
		}
		out := make(map[string][]trading.Grade, len(got))
		for symbol, grades := range got {
			for _, g := range grades {
				out[symbol] = append(out[symbol], trading.Grade(g))
			}
		}
		return out, nil
	}
}

// noticeKinds are the strategies' names of the notices market reads out of its stored filings.
var noticeKinds = map[string]trading.NoticeKind{
	stocks.NoticeEarnings:    trading.NoticeEarnings,
	stocks.NoticeEarningsDue: trading.NoticeEarningsDue,
	stocks.NoticeOffering:    trading.NoticeOffering,
	stocks.NoticeAudit:       trading.NoticeAudit,
	stocks.NoticeHalt:        trading.NoticeHalt,
	stocks.NoticeDesignation: trading.NoticeDesignation,
}

// tradingNotices reads the strategies' notices, and how far the filings behind them reach, from
// market's stored filings.
func tradingNotices(market *stocks.Server) trading.NoticesFunc {
	return func(ctx context.Context, symbols []string, from string) ([]trading.Notice, map[string]trading.FilingCover, error) {
		got, covers, err := market.FilingNotices(ctx, symbols, from)
		if err != nil {
			return nil, nil, err
		}
		notices := make([]trading.Notice, 0, len(got))
		for _, n := range got {
			if kind, ok := noticeKinds[n.Kind]; ok {
				notices = append(notices, trading.Notice{Symbol: n.Symbol, Date: n.Date, Kind: kind})
			}
		}
		filings := make(map[string]trading.FilingCover, len(covers))
		for symbol, c := range covers {
			filings[symbol] = trading.FilingCover(c)
		}
		return notices, filings, nil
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
			out = append(out, trading.Earnings{Symbol: r.Symbol, Date: r.Date, Timing: r.Timing, Estimate: r.Estimate,
				EstimateAt: r.EstimateAt, EPS: r.EPS})
		}
		return out, nil
	}
}
