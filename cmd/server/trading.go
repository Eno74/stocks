package main

import (
	"context"
	"database/sql"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"stocks/internal/auth"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// tossAccount is the owner's real Toss account the account screen shows (GET /api/trading/account),
// read through the read-only asset capability of tc whatever the trading mode: the account
// TOSS_ACCOUNT_SEQ names, else the one brokerage account of Toss's account list. Nil without a Toss
// client, or with a TOSS_ACCOUNT_SEQ that is not a number.
func tossAccount(tc *toss.Client) *trading.RealAccount {
	if tc == nil {
		return nil
	}
	assets, err := tc.Assets(strings.TrimSpace(os.Getenv("TOSS_ACCOUNT_SEQ")))
	if err != nil {
		log.Print("TOSS_ACCOUNT_SEQ is not an account sequence number: the real account is not shown")
		return nil
	}
	return trading.TossAccount(assets, tc.Market())
}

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
// designations from market's KIS quotations when it has KIS keys. The stocks sleeve's candidates are
// the owner's watchlist as it is at the start. The symbols the configured sleeves read join market's
// daily collections in every mode, so a backtest has their history (docs/trading.md 11), and the
// filings a sleeve vetoes on are kept fresh; once an engine runs, so do the symbols its sleeves read
// now, and those without stored bars are fetched at its asking (docs/trading.md 6). Call it before
// the collectors start.
//
// In paper mode no order capability is built: the paper broker is in the server. Live mode needs
// STOCKS_TRADING_MODE=live, a current STOCKS_TRADING_LIVE_ACK, the account and a build with live; the
// engine it gives still builds no order capability before the owner allows live orders on the web. A
// process that does not start in live mode withdraws that permission, so the next live start asks again.
func tradingEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer,
	hook *trading.ReviewHook) (*trading.Engine, *trading.Alerts, *trading.Selector) {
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
	var selector *trading.Selector
	judged := slices.ContainsFunc(append(slices.Clone(cfg.Sleeves), trial.Sleeves...),
		func(s trading.Sleeve) bool { j, ok := s.Strategy.(trading.Stocks); return ok && j.Pool == nil })
	if err != nil && judged {
		// Without its candidates the stocks sleeve would sell what it holds.
		log.Printf("read the owner's watchlist: %v: auto-trading is off", err)
	} else {
		var b *trading.Config
		if bookB {
			b = &trial
		}
		engine, alerts, selector = buildEngine(db, tc, market, publicURL, live, cfg, b, problems, hook)
		if engine != nil {
			// A rule-picked stocks sleeve's candidates change by the week: they join the collections
			// as they are picked.
			market.CollectAlsoOf(engine.Symbols)
		}
	}
	if engine == nil || engine.Mode() != trading.ModeLive {
		switch revoked, err := trading.NewLedger(db).RevokeLive(context.Background(), time.Now()); {
		case err != nil:
			log.Printf("withdraw the permission for live orders: %v: auto-trading is off", err)
			return nil, nil, nil
		case revoked:
			log.Print("this server did not start in live mode: the saved permission for live orders is withdrawn")
		}
	}
	return engine, alerts, selector
}

// reviewHook is the outside reviewer of STOCKS_TRADING_REVIEW_WEBHOOK (http/https for the existing
// inline recipient, lookup+https for ID-only notifications; one setting switches both directions) and
// STOCKS_TRADING_REVIEW_KEY (at least 32 characters; the same key opens the reviewer's routes), with
// the public origin its routes are named under; nil, why logged by variable name, without both.
func reviewHook(publicURL string) *trading.ReviewHook {
	raw, key := strings.TrimSpace(os.Getenv("STOCKS_TRADING_REVIEW_WEBHOOK")), strings.TrimSpace(os.Getenv("STOCKS_TRADING_REVIEW_KEY"))
	if raw == "" {
		log.Print("STOCKS_TRADING_REVIEW_WEBHOOK is empty: the weekly candidates and the Discord questions go to no reviewer")
		return nil
	}
	raw, lookup := strings.CutPrefix(raw, "lookup+")
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "https" && (lookup || u.Scheme != "http")) || u.Host == "" {
		log.Print("STOCKS_TRADING_REVIEW_WEBHOOK is not an http, https or lookup+https URL: no reviewer is asked")
		return nil
	}
	if len(key) < 32 {
		log.Print("STOCKS_TRADING_REVIEW_KEY is empty or shorter than 32 characters: no reviewer is asked")
		return nil
	}
	return &trading.ReviewHook{URL: raw, Key: key, Link: publicURL, Lookup: lookup}
}

// poolSource reads the rule selection's pool from market's store (the owner's watchlist and the grade
// universe, their Toss daily candles, grades and stored filings) and the USD/KRW rate through the
// market-data capability of tc.
func poolSource(market *stocks.Server, tc *toss.Client) trading.PoolSource {
	return trading.PoolSource{
		Symbols: func(ctx context.Context) ([]string, error) {
			watch, err := market.OwnerWatchlist(ctx)
			return market.Pool(watch), err
		},
		Bars: func(ctx context.Context, symbols []string, from string) (map[string]trading.PriceHistory, error) {
			got, err := market.PoolBars(ctx, symbols, from)
			if err != nil {
				return nil, err
			}
			return tradingHistories(got), nil
		},
		Grades:  poolGrades(market),
		Notices: tradingNotices(market),
		USDKRW:  trading.TossUSDKRW(tc.Market()),
	}
}

// tradingHistories are market's price histories as the strategies read them.
func tradingHistories(got map[string]stocks.PriceHistory) map[string]trading.PriceHistory {
	out := make(map[string]trading.PriceHistory, len(got))
	for symbol, h := range got {
		ph := trading.PriceHistory{Market: h.Market, Currency: h.Currency, Bars: make([]trading.Bar, len(h.Bars))}
		for i, b := range h.Bars {
			ph.Bars[i] = trading.Bar{Date: b.Date, Open: b.Open, Close: b.Close, Volume: b.Volume}
		}
		out[symbol] = ph
	}
	return out
}

// poolGrades reads the grades of a rule-picked stocks sleeve: the owner's stored grades of the
// watchlist's stocks, and the pool's composite grades (Server.PoolGrades) of the others.
func poolGrades(market *stocks.Server) trading.GradesFunc {
	stored, pool := tradingGrades(market.StoredGrades), tradingGrades(market.PoolGrades)
	return func(ctx context.Context, symbols []string, from string) (map[string][]trading.Grade, error) {
		out, err := stored(ctx, symbols, from)
		if err != nil {
			return nil, err
		}
		var rest []string
		for _, s := range symbols {
			if _, ok := out[s]; !ok {
				rest = append(rest, s)
			}
		}
		if len(rest) == 0 {
			return out, nil
		}
		more, err := pool(ctx, rest, from)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, more)
		return out, nil
	}
}

// buildEngine is the engine of cfg in the mode of the environment; in paper mode with trial, book B's
// configuration (STOCKS_TRADING_BOOK_B), the pair of paper books. Live mode runs no book B.
func buildEngine(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string, live liveArmer, cfg trading.Config,
	trial *trading.Config, problems []string, hook *trading.ReviewHook) (*trading.Engine, *trading.Alerts, *trading.Selector) {
	mode, err := trading.ModeFromEnv()
	if err != nil {
		log.Printf("%v: auto-trading is off", err)
		return nil, nil, nil
	}
	if mode == trading.ModeOff {
		return nil, nil, nil
	}
	if tc == nil {
		log.Print("TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: auto-trading is off")
		return nil, nil, nil
	}
	var arm func() (trading.Adapter, error)
	if mode == trading.ModeLive {
		if live == nil {
			log.Print("STOCKS_TRADING_MODE: this build has no live mode: auto-trading is off")
			return nil, nil, nil
		}
		if err := trading.LiveAckFromEnv(time.Now()); err != nil {
			log.Printf("%v: auto-trading is off", err)
			return nil, nil, nil
		}
		if arm, err = live(tc); err != nil {
			log.Printf("%v: auto-trading is off", err)
			return nil, nil, nil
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
	cfg.Backfill = market.Backfill
	cfg.Dividends = tradingDividends(market)
	cfg.Splits, cfg.Adjusted, cfg.Recollect = tradingSplits(market), tradingAdjusted(market), market.Recollect
	cfg.Alerts = tradingAlerts(publicURL)
	var selector *trading.Selector
	var trialSleeves []trading.Sleeve
	if trial != nil && mode != trading.ModeLive {
		trialSleeves = trial.Sleeves
	}
	if j, ok := trading.PoolStocks(cfg.Sleeves, trialSleeves); ok {
		// The stocks sleeve's candidates are the rule's weekly pick: the grades of stocks beyond the
		// watchlist are the pool's, and the filings of the picks are kept fresh for the entry veto.
		cfg.Grades = poolGrades(market)
		selector = trading.NewSelector(db, j, poolSource(market, tc), hook, cfg.Alerts)
		cfg.Pool = selector.View
		market.KeepFilingsOf(selector.Watched)
	}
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
		return nil, nil, nil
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
	switch {
	case !cfg.Stop.On:
		log.Print("broker stop: off (STOCKS_TRADING_BROKER_STOP): no stop is kept at the broker")
	case mode != trading.ModeLive:
		log.Print("broker stop: STOCKS_TRADING_BROKER_STOP is on, but only the live mode keeps stops at the broker: the paper books place none")
	default:
		log.Print("broker stop: on: each holding keeps a stop loss at the broker once live orders are allowed and resumed")
	}
	switch {
	case mode != trading.ModeLive:
		log.Print("dollar cash: off: only the live mode reads the account's dollars (STOCKS_TRADING_USD_*): the paper books order as before")
	case cfg.Dollars.Unchecked:
		log.Print("dollar cash: STOCKS_TRADING_USD_CHECK is off: dollar buys go out without a read of the account's dollars")
	default:
		log.Print("dollar cash: a dollar buy is sent only when the account's dollars cover the whole order")
	}
	switch {
	case mode != trading.ModeLive:
	case cfg.Dollars.Target() > 0:
		log.Printf("dollar target: on: the owner is reminded from %d days before each month's first day while the account's dollars are under it",
			cfg.Dollars.Days)
	default:
		log.Print("dollar target: off (STOCKS_TRADING_USD_MONTHLY, STOCKS_TRADING_USD_ALERT_DAYS): no reminder is sent")
	}
	if selector != nil {
		log.Print("the stocks sleeve's candidates are the rule's weekly pick from the collected stocks")
	}
	return engine, cfg.Alerts, selector
}

// ownerBar is the owner's bar on the paper books' comparison and the backtest's adjusted run
// (STOCKS_TRADING_AB_MIN_DAYS, STOCKS_TRADING_AB_MAX_DRAWDOWN_RISE).
func ownerBar() trading.OwnerBar {
	bar, problems := trading.OwnerBarFromEnv()
	for _, p := range problems {
		log.Print(p)
	}
	return bar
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

// tradingSplits reads the splits stored with market's Yahoo history, which the ledger counts its shares by
// (docs/trading.md 8 '액면분할과 병합').
func tradingSplits(market *stocks.Server) trading.SplitFunc {
	return func(ctx context.Context, symbols []string, from string) ([]trading.Split, error) {
		got, err := market.TradingSplits(ctx, symbols, from)
		if err != nil {
			return nil, err
		}
		out := make([]trading.Split, len(got))
		for i, s := range got {
			out[i] = trading.Split(s)
		}
		return out, nil
	}
}

// tradingAdjusted reads a symbol's stored split-adjusted closes at Toss and at Yahoo.
func tradingAdjusted(market *stocks.Server) trading.AdjustedFunc {
	return func(ctx context.Context, symbol, from string) ([]trading.Close, []trading.Close, error) {
		toss, yahoo, err := market.SplitAdjustedCloses(ctx, symbol, from)
		if err != nil {
			return nil, nil, err
		}
		closes := func(list []stocks.DailyClose) []trading.Close {
			out := make([]trading.Close, len(list))
			for i, c := range list {
				out[i] = trading.Close{Date: c.Date, Close: c.Close}
			}
			return out
		}
		return closes(toss), closes(yahoo), nil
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
