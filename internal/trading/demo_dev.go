//go:build dev

package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// This file exists only in a build made with -tags dev: the auto-trading part of the demo, made-up
// sleeves on made-up symbols (a second character that is a letter, which no KRX code has) and a
// ledger of made-up orders.

// demoQuotes are the demo's latest trades: four won ETFs and one dollar stock.
var demoQuotes = map[string]Quote{
	"0DTF01": {Market: "KR", Currency: "KRW", Price: 21_450, ETF: true},
	"0DTF02": {Market: "KR", Currency: "KRW", Price: 105_230, ETF: true},
	"0DTF03": {Market: "KR", Currency: "KRW", Price: 36_900, ETF: true},
	"0DTF04": {Market: "KR", Currency: "KRW", Price: 18_650, ETF: true},
	"ACM1":   {Market: "US", Currency: "USD", Price: 41.2},
}

const demoUSDKRW = 1_385

// demoOrder is one made-up order: placed ago before now, and how it ended.
type demoOrder struct {
	ago            time.Duration
	sleeve, symbol string
	side           string
	qty, price     float64
	end            EventKind // filled, canceled, accepted (still open), rejected (by the price band check) or stuck (filled, its answer lost)
	fx             float64   // won per dollar of a dollar fill
	// book is how its quote book went: "" one tick wide, "held" wide for a few checks before it was
	// sent, "skip" wide to the window's end, the buy skipped for the day (spread.go).
	book     string
	evidence map[string]float64 // the strategy's evidence
	note     *SignalNote        // what the engine saw around the order; nil for none
}

var demoOrders = []demoOrder{
	{ago: 72 * time.Hour, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 12, price: 21_100, end: EventFilled,
		evidence: map[string]float64{"installment": 1, "months": 12, "goal_krw": 229_166, "cost_krw": 0, "price_krw": 21_100}},
	{ago: 72*time.Hour - 2*time.Minute, sleeve: "cash", symbol: "0DTF02", side: SideBuy, qty: 7, price: 104_900, end: EventFilled,
		evidence: map[string]float64{"capital_krw": 750_000, "cost_krw": 0, "price_krw": 104_900},
		note:     &SignalNote{Want: 7, Shares: 7, Order: 7}},
	// The momentum sleeve parks the slot its second candidate does not take in the cash ETF, the same day.
	{ago: 72*time.Hour - 4*time.Minute, sleeve: "momentum", symbol: "0DTF02", side: SideBuy, qty: 3, price: 104_950, end: EventFilled,
		evidence: map[string]float64{"return_0DTF03": 0.021, "return_0DTF04": 0.124, "cash_return": 0.031, "candidates": 2, "picks": 1,
			"budget_krw": 375_000, "cost_krw": 0, "price_krw": 104_950},
		note: &SignalNote{Want: 3, Shares: 3, Order: 3}},
	{ago: 49 * time.Hour, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 4, price: 21_300, end: EventFilled, book: "held",
		evidence: map[string]float64{"installment": 1, "months": 12, "goal_krw": 229_166, "cost_krw": 253_200, "price_krw": 21_300}},
	{ago: 48 * time.Hour, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 20, price: 18_400, end: EventFilled,
		evidence: map[string]float64{"return_0DTF03": 0.021, "return_0DTF04": 0.124, "cash_return": 0.031, "candidates": 2, "picks": 1,
			"price_krw": 18_400},
		note: &SignalNote{Want: 20, Shares: 20, Order: 20}},
	{ago: 47 * time.Hour, sleeve: "drift", symbol: "ACM1", side: SideBuy, qty: 1, price: 40.1, end: EventFilled, fx: 1_380,
		evidence: map[string]float64{"session": 0, "estimate": 0.82, "eps": 0.91, "surprise": 0.1098},
		note:     &SignalNote{Want: 1, Shares: 1, Order: 1}},
	{ago: 30 * time.Hour, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 5, price: 18_300, end: EventCanceled,
		evidence: map[string]float64{"return_0DTF03": 0.081, "return_0DTF04": 0.124, "cash_return": 0.031, "picks": 1, "price_krw": 18_300}},
	{ago: 27 * time.Hour, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 5, price: 18_350, end: EventRejected, book: "skip",
		evidence: map[string]float64{"return_0DTF03": 0.081, "return_0DTF04": 0.124, "cash_return": 0.031, "picks": 1, "price_krw": 18_350}},
	{ago: 26 * time.Hour, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 3, price: 21_900, end: EventRejected,
		evidence: map[string]float64{"installment": 1, "months": 12, "goal_krw": 229_166, "price_krw": 21_900}},
	// Its answer was lost: the panel releases it with the 4 shares at 36,850 won the paper broker filled.
	{ago: 25*time.Hour + 30*time.Minute, sleeve: "momentum", symbol: "0DTF03", side: SideBuy, qty: 4, price: 36_850, end: EventStuck,
		evidence: map[string]float64{"return_0DTF03": 0.081, "return_0DTF04": 0.124, "cash_return": 0.031, "picks": 2, "price_krw": 36_850}},
	{ago: 3 * time.Hour, sleeve: "cash", symbol: "0DTF02", side: SideSell, qty: 1, price: 105_600, end: EventFilled,
		evidence: map[string]float64{"capital_krw": 1_100_000, "budget_krw": 640_000, "cost_krw": 734_300, "price_krw": 105_600},
		note:     &SignalNote{Held: 7, Want: 6, Shares: 6, Order: 1}},
	// The stocks sleeve's best pick, which the reviewer passed; the next pick waits on its results release.
	{ago: 2 * time.Hour, sleeve: "stocks", symbol: "ACM1", side: SideBuy, qty: 1, price: 41.0, end: EventFilled, fx: 1_385,
		evidence: map[string]float64{"month_end": 20261130, "rank": 1, "grade": 2, "score": 0.91, "picks": 2, "budget_krw": 100_000,
			"cost_krw": 0, "price_krw": 56_785},
		note: &SignalNote{Rest: "1 of 2 picks wait on a veto (earnings 1)", Want: 1, Shares: 1, Order: 1}},
	{ago: 10 * time.Minute, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 2, price: 21_450, end: EventAccepted,
		evidence: map[string]float64{"installment": 1, "months": 12, "goal_krw": 229_166, "price_krw": 21_450}},
}

// demoTrialOrders are book B's made-up orders: its two sleeves bought whole over two days.
var demoTrialOrders = []demoOrder{
	{ago: 72*time.Hour - 30*time.Second, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 23, price: 21_100, end: EventFilled,
		evidence: map[string]float64{"installment": 1, "months": 1, "goal_krw": 3_500_000, "cost_krw": 0, "price_krw": 21_100},
		note:     &SignalNote{Want: 165, Shares: 165, Order: 23}},
	{ago: 72*time.Hour - 90*time.Second, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 27, price: 18_400, end: EventFilled,
		evidence: map[string]float64{"return_0DTF03": 0.021, "return_0DTF04": 0.124, "cash_return": 0.031, "candidates": 2, "picks": 1,
			"price_krw": 18_400},
		note: &SignalNote{Want: 81, Shares: 81, Order: 27}},
	{ago: 48*time.Hour - 30*time.Second, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 142, price: 21_300, end: EventFilled,
		evidence: map[string]float64{"installment": 1, "months": 1, "goal_krw": 3_500_000, "cost_krw": 485_300, "price_krw": 21_300},
		note:     &SignalNote{Held: 23, Want: 165, Shares: 165, Order: 142}},
	{ago: 48*time.Hour - 90*time.Second, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 54, price: 18_500, end: EventFilled,
		evidence: map[string]float64{"return_0DTF03": 0.021, "return_0DTF04": 0.124, "cash_return": 0.031, "candidates": 2, "picks": 1,
			"cost_krw": 496_800, "price_krw": 18_500},
		note: &SignalNote{Held: 27, Want: 81, Shares: 81, Order: 54}},
}

// demoDaily is the made-up daily closes of the dca sleeve's symbol, the benchmark of the performance
// screen (report.go): the weekdays of the 45 days before now.
func demoDaily(now time.Time) DailyFunc {
	var closes []Close
	day := now.In(shared.Seoul)
	for i := 45; i >= 1; i-- {
		d := day.AddDate(0, 0, -i)
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		closes = append(closes, Close{Date: d.Format(shared.DateLayout), Close: 21_300 - float64(i)*12 + float64((i*37)%11-5)*25})
	}
	return func(_ context.Context, symbols []string, _ string) (map[string][]Close, error) {
		out := map[string][]Close{}
		if slices.Contains(symbols, "0DTF01") {
			out["0DTF01"] = closes
		}
		return out, nil
	}
}

// demoNAVs are the made-up NAV per share of each demo ETF over its price: 0DTF01 and 0DTF04 stand for
// ETFs whose holdings trade abroad, and 0DTF04 trades beyond the overseas alert limit.
var demoNAVs = map[string]float64{"0DTF01": 0.9962, "0DTF02": 1.0001, "0DTF03": 0.9991, "0DTF04": 0.9768}

// demoOverseas are the demo ETFs whose holdings trade abroad.
var demoOverseas = map[string]bool{"0DTF01": true, "0DTF04": true}

// demoPremium is a made-up intraday premium read of a demo ETF at price, at at.
func demoPremium(symbol string, price float64, at time.Time) *PremiumRecord {
	nav := round(price*demoNAVs[symbol], 2)
	limit := 1.0
	if demoOverseas[symbol] {
		limit = 2
	}
	return &PremiumRecord{State: PremiumOK, At: &at, NAVKind: NAVIntraday, Price: price, NAV: nav,
		Premium: new(round((price/nav-1)*100, 4)), PrevNAV: new(round(nav*0.998, 2)), TrackingError: new(0.12), Limit: limit,
		Overseas: demoOverseas[symbol]}
}

// demoPremiumWatch is a watch that read the demo ETFs a minute before now: it is never run.
func demoPremiumWatch(now time.Time) *PremiumWatch {
	w := &PremiumWatch{read: func(context.Context, string) (Premium, error) { return Premium{}, errTossQuote },
		limits: PremiumLimits{Domestic: defaultPremiumDomestic, Overseas: defaultPremiumOverseas}, overseas: demoOverseas,
		now: time.Now, latest: map[string]PremiumRecord{}, alerted: map[string]string{}}
	for symbol := range demoNAVs {
		w.latest[symbol] = *demoPremium(symbol, demoQuotes[symbol].Price, now.Add(-time.Minute).UTC().Truncate(time.Second))
	}
	return w
}

// NewDemoEngine is the engine of the demo on db at now: the first sleeve mix on made-up symbols and a
// ledger of made-up orders, halts and limits over the three days before now. It is never run, so it
// reads no quote and orders nothing; its latest quotes are made up and it counts as reconciled, so the
// page can halt and resume it.
func NewDemoEngine(db *sql.DB, now time.Time) (*Engine, *Selector, error) {
	cfg := Config{
		Sleeves: []Sleeve{
			{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: Accumulate{Symbol: "0DTF01", Day: 1, Months: defaultDCAMonths}},
			{ID: "cash", Weight: 0.15, PositionWeight: 1, Strategy: Park{Symbol: "0DTF02"}, Sweep: true},
			{ID: "momentum", Weight: 0.15, PositionWeight: 1,
				Strategy: DualMomentum{Candidates: []string{"0DTF03", "0DTF04"}, Cash: "0DTF02", Months: momentumMonths, Top: momentumTop}},
			{ID: "drift", Weight: 0.05, PositionWeight: 0.2,
				Strategy: EarningsDrift{Candidates: []string{"ACM1"}, Hold: driftHold, Entry: driftEntry}},
			{ID: "stocks", Weight: 0.10, PositionWeight: 0.25, Strategy: Stocks{Candidates: []string{"0DST02"}, Max: defaultStocksMax,
				MinGrade: defaultStocksMinGrade, VetoDays: defaultStocksVetoDays, Before: defaultStocksBefore, After: defaultStocksAfter}},
		},
		Universe: map[string]bool{},
		// The made-up accumulated ETF and momentum candidate stand for the S&P 500 listings.
		SP500: map[string]string{"0DTF01": "S&P 500", "0DTF04": "S&P 500"},
		// 0DTF02 stands for the cash sleeve's short-term bond ETF, 0DTF03 for the domestic momentum candidate.
		Funds:    map[string]string{"0DTF01": fundForeignEquity, "0DTF02": fundBond, "0DTF03": fundDomesticEquity, "0DTF04": fundForeignEquity},
		Daily:    demoDaily(now),
		Premiums: demoPremiumWatch(now),
	}
	for symbol := range demoQuotes {
		cfg.Universe[symbol] = true
	}
	// Book B beside it: 70% of the S&P 500 listing and 30% of momentum, compounding, in its second round.
	trial := cfg
	trial.Sleeves = []Sleeve{
		{ID: "dca", Weight: 0.7, PositionWeight: 1, Strategy: Accumulate{Symbol: "0DTF01", Day: 1, Months: 1}},
		{ID: "momentum", Weight: 0.3, PositionWeight: 1, Strategy: DualMomentum{Candidates: []string{"0DTF03", "0DTF04"}, Cash: "0DTF02",
			Months: momentumMonths, Top: momentumTop, Trend: TrendRule{Months: 6, Both: true}}},
	}
	trial.Caps = map[string]float64{LimitDrawdown: 0.35, LimitPositionWeight: 0.9}
	trial.Compound, trial.Round = true, 2
	e, err := NewPaperBooks(db, cfg, trial)
	if err != nil {
		return nil, nil, err
	}
	if err := seedDemoLedger(context.Background(), e.ledger, cfg.Sleeves, now); err != nil {
		return nil, nil, err
	}
	if err := seedDemoTrial(context.Background(), e.trial.ledger, trial.Sleeves, now); err != nil {
		return nil, nil, err
	}
	if err := e.trial.joinRound(context.Background()); err != nil {
		return nil, nil, err
	}
	selector, err := demoSelector(context.Background(), db, now)
	if err != nil {
		return nil, nil, err
	}
	e.trial.reconciled.Store(true)
	quotes := map[string]Quote{}
	for symbol, q := range demoQuotes {
		q.At = now.Add(-3 * time.Second)
		quotes[symbol] = q
	}
	e.seen.Store(&seenMarket{at: now.Add(-20 * time.Second), mkt: market{quotes: quotes, usdkrw: demoUSDKRW}})
	e.reconciled.Store(true)
	e.next.Store(demoOutlook(now, 3))
	e.trial.next.Store(&Outlook{At: now.Add(-20 * time.Second), Halt: HaltActive, Sleeves: []SleeveOutlook{
		{ID: "dca", Strategy: "accumulate", Leftover: 14_100},
		{ID: "momentum", Strategy: "dual_momentum", Due: nextMonth(now), Leftover: 4_200},
	}})
	return e, selector, nil
}

// demoOutlook is a made-up outlook of the demo's sleeves at now: the dca installment waiting for the
// KRX order window (or for the order ahead of it while the window is open), the momentum sleeve's cash
// slot topping up cashShares, and the other sleeves resting for reasons their strategies log.
func demoOutlook(now time.Time, cashShares float64) *Outlook {
	limits := ResolveLimits(nil, PaperDefaults, nil)
	at, skip := nextOpen("KR", now, limits), skipWindow
	if !at.After(now) {
		at, skip = now.Add(tradeEvery), skipBusy
	}
	next := nextMonth(now)
	return &Outlook{At: now.Add(-20 * time.Second), Halt: HaltActive, Sleeves: []SleeveOutlook{
		{ID: "dca", Strategy: "accumulate", Due: next,
			Orders: []PendingOrder{{Symbol: "0DTF01", Market: "KR", Side: SideBuy, Shares: 10, Skip: skip, At: at}}},
		{ID: "cash", Strategy: "park"},
		{ID: "momentum", Strategy: "dual_momentum", Due: next,
			Rest:   "the best candidate's return is not above cash: every slot holds the cash symbol",
			Orders: []PendingOrder{{Symbol: "0DTF02", Market: "KR", Side: SideBuy, Shares: cashShares, Skip: skip, At: at}}},
		{ID: "drift", Strategy: "earnings_drift", Leftover: 41_200,
			Rest: "1 of 1 candidates' latest reports have no estimate stored before the release"},
		{ID: "stocks", Strategy: "stocks", Due: next, Leftover: 23_400, Rest: "1 of 2 picks wait on a veto (earnings 1)"},
	}}
}

// demoSelector is a rule selection of made-up stocks for the page: this week's pick, reviewed, and two
// overrides of the owner. It is never run, so it picks and asks nothing.
func demoSelector(ctx context.Context, db *sql.DB, now time.Time) (*Selector, error) {
	j := Stocks{Max: defaultStocksMax, MinGrade: defaultStocksMinGrade, VetoDays: defaultStocksVetoDays,
		Pool: &UniverseRule{Size: 4, MinTurnover: defaultUniverseTurnover, MaxPrice: 100_000, Review: true}}
	s := NewSelector(db, j, PoolSource{}, &ReviewHook{URL: "http://127.0.0.1:9/review", Key: "made-up review key"}, nil)
	week, created := weekOf(now), now.Add(-3*time.Hour)
	if _, err := db.ExecContext(ctx, `INSERT INTO trading_universe_runs (week, created_at, rule, review_due, closed_at)
		VALUES (?, ?, '{}', ?, ?)`, week, created.UnixMilli(), created.Add(reviewWindow).UnixMilli(),
		created.Add(40*time.Minute).UnixMilli()); err != nil {
		return nil, err
	}
	for i, p := range []PoolPick{
		{Symbol: "ACM1", Market: "US", Grade: 2, Score: 0.95, Price: 62_400, Turnover: 85e9, Picked: true},
		{Symbol: "0DST01", Market: "KR", Grade: 2, Score: 0.91, Price: 48_550, Turnover: 31e9, Picked: true},
		{Symbol: "ACM2", Market: "US", Grade: 1, Score: 0.84, Price: 91_000, Turnover: 120e9, Picked: true},
		{Symbol: "0DST02", Market: "KR", Grade: 1, Score: 0.79, Price: 23_400, Turnover: 12e9, Picked: true},
		{Symbol: "ACM3", Market: "US", Grade: 1, Score: 0.76, Price: 152_000, Turnover: 64e9, Why: poolPrice},
		{Symbol: "0DST03", Market: "KR", Grade: 1, Score: 0.72, Price: 8_900, Turnover: 4e9, Why: poolTurnover},
		{Symbol: "0DST04", Market: "KR", Grade: 1, Score: 0.70, Price: 31_200, Turnover: 22e9, Why: poolFiling},
		{Symbol: "ACM4", Market: "US", Grade: 1, Score: 0.66, Price: 77_000, Turnover: 40e9, Why: poolBeyondTop},
		{Symbol: "0DST05", Market: "KR", Grade: 0, Score: 0.52, Price: 54_000, Turnover: 18e9, Why: poolGrade},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO trading_universe_picks
			(week, symbol, market, rank, grade, score, price_krw, turnover_krw, picked, why) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			week, p.Symbol, p.Market, i+1, p.Grade, p.Score, p.Price, p.Turnover, p.Picked, p.Why); err != nil {
			return nil, err
		}
	}
	for _, r := range []UniverseReview{
		{Symbol: "ACM1", Verdict: verdictPass, Reason: "등급과 거래대금 모두 안정적, 실적 발표는 다음 달"},
		{Symbol: "0DST01", Verdict: verdictHold, Reason: "유상증자 검토 보도가 나와 공시 확인 전까지 보류"},
		{Symbol: "ACM2", Verdict: verdictPass, Reason: "특이 사항 없음"},
		{Symbol: "0DST02", Verdict: verdictPass, Reason: "업황 회복 기대, 변동성은 큰 편"},
		{Symbol: "0DST06", Verdict: verdictPass, Reason: "직접 포함 종목, 특이 사항 없음"},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO trading_universe_reviews (week, symbol, verdict, reason, at) VALUES (?, ?, ?, ?, ?)`,
			week, r.Symbol, r.Verdict, r.Reason, created.Add(20*time.Minute).UnixMilli()); err != nil {
			return nil, err
		}
	}
	owner := Actor{Kind: ActorWeb, UserID: 1, Session: IdentityRef("demo login")}
	if err := s.SetOverride(ctx, "0DST06", overrideInclude, "직접 보는 종목", owner, now.Add(-30*time.Hour)); err != nil {
		return nil, err
	}
	if err := s.SetOverride(ctx, "ACM4", overrideExclude, "같은 업종 종목을 이미 들고 있음", owner, now.Add(-26*time.Hour)); err != nil {
		return nil, err
	}
	return s, nil
}

// seedDemoTrial writes book B's made-up record to l: its second round started with book A, the same two
// trading days at closes of its own, the second below the first so the screen shows a fall from a high.
func seedDemoTrial(ctx context.Context, l *Ledger, sleeves []Sleeve, now time.Time) error {
	if err := l.startRound(ctx, 2, State{Mode: ModePaper, Halt: HaltActive, Reason: "STOCKS_TRADING_B_ROUND"},
		now.Add(-74*time.Hour)); err != nil {
		return err
	}
	strategies := map[string]Strategy{}
	for _, s := range sleeves {
		strategies[s.ID] = s.Strategy
	}
	for i, o := range demoTrialOrders {
		if err := seedDemoOrder(ctx, l, strategies[o.sleeve], o, now.Add(-o.ago), "B"+strconv.Itoa(i+1)); err != nil {
			return err
		}
	}
	unrealized := map[string][2]float64{"dca": {31_400, 18_200}, "momentum": {16_900, 9_700}}
	for i, day := range []string{tradingDay(now.Add(-48 * time.Hour)), tradingDay(now.Add(-24 * time.Hour))} {
		for _, s := range sleeves {
			p := DailyPnL{Date: day, Broker: BrokerPaper, Sleeve: s.ID, Unrealized: unrealized[s.ID][i],
				Capital: PaperDefaults[LimitCapitalKRW] * s.Weight}
			if err := l.RecordPnL(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func seedDemoLedger(ctx context.Context, l *Ledger, sleeves []Sleeve, now time.Time) error {
	owner := Actor{Kind: ActorWeb, UserID: 1, Session: IdentityRef("demo login")}
	start := now.Add(-74 * time.Hour)
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltHalted, Reason: "STOCKS_TRADING_MODE"}, Actor{Kind: ActorAuto}, AuditMode, start); err != nil {
		return err
	}
	if err := l.SetLimit(ctx, "", LimitDailyOrders, 10, owner, start.Add(30*time.Minute)); err != nil {
		return err
	}
	for _, h := range []struct {
		at     time.Time
		to     Halt
		reason string
	}{
		{start.Add(time.Hour), HaltActive, "대사 확인"},
		{now.Add(-25 * time.Hour), HaltHalted, "점검"},
		{now.Add(-24 * time.Hour), HaltActive, "점검 끝"},
	} {
		r := HaltRequest{Actor: owner, To: h.to, Reason: h.reason, Confirmed: true, Reconciled: true}
		if _, _, err := l.ApplyHalt(ctx, r, h.at); err != nil {
			return err
		}
	}
	strategies := map[string]Strategy{}
	for _, s := range sleeves {
		strategies[s.ID] = s.Strategy
	}
	for i, o := range demoOrders {
		if err := seedDemoOrder(ctx, l, strategies[o.sleeve], o, now.Add(-o.ago), strconv.Itoa(i+1)); err != nil {
			return err
		}
	}
	// The owner's own orders in the app, which the ledger does not know: a sale of the bot's shares of two
	// sleeves, and two buys like the stuck order, the second at a price its limit rules out.
	for i, o := range []struct {
		ago        time.Duration
		symbol     string
		side       string
		qty, price float64
	}{{26 * time.Hour, "0DTF02", SideSell, 8, 105_400}, {25 * time.Hour, "0DTF03", SideBuy, 4, 36_700}, {24 * time.Hour, "0DTF03", SideBuy, 4, 37_050}} {
		id := strconv.Itoa(len(demoOrders) + i + 1)
		if err := seedDemoPaper(ctx, l.db, Intent{ClientOrderID: "made-up-app-" + id, Symbol: o.symbol, Market: "KR", Currency: "KRW", Side: o.side,
			OrderType: OrderLimit, Quantity: o.qty, LimitPrice: o.price, CreatedAt: now.Add(-o.ago)}, EventFilled, id); err != nil {
			return err
		}
	}
	// A made-up distribution of the cash sleeve's ETF on 7 shares, of the latest KRX ex-date whose
	// estimated pay date has come, booked at the start of that day.
	today := tradingDay(now)
	ex := now.In(shared.Seoul)
	for {
		ex = ex.AddDate(0, 0, -1)
		if day, _ := shared.TableDay("KR", ex); day.Open && payDate("KR", ex.Format(shared.DateLayout)) <= today {
			break
		}
	}
	pay := payDate("KR", ex.Format(shared.DateLayout))
	booked, _ := exCutoff(pay)
	d := BookedDividend{Broker: BrokerPaper, Sleeve: "cash", Symbol: "0DTF02", Market: "KR", Currency: "KRW",
		ExDate: ex.Format(shared.DateLayout), PayDate: pay, Shares: 7, Amount: 35, Rate: DividendTaxKR, FX: 1,
		At: booked.Add(time.Minute)}
	if d.At.After(now) {
		d.At = now
	}
	d.Net = d.gross() * (1 - d.Rate)
	if _, err := l.bookDividends(ctx, []BookedDividend{d}); err != nil {
		return err
	}
	// The two trading days before today, at made-up closes.
	unrealized := map[string][2]float64{"dca": {1_800, 2_900}, "cash": {600, 1_400}, "momentum": {2_500, 4_100}, "drift": {-900, 650}, "stocks": {300, -200}}
	for i, day := range []string{tradingDay(now.Add(-48 * time.Hour)), tradingDay(now.Add(-24 * time.Hour))} {
		for _, s := range sleeves {
			p := DailyPnL{Date: day, Broker: BrokerPaper, Sleeve: s.ID, Unrealized: unrealized[s.ID][i],
				Capital: PaperDefaults[LimitCapitalKRW] * s.Weight}
			if err := l.RecordPnL(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoOrder writes o's signal, intent and events at at; brokerID is its paper order id.
func seedDemoOrder(ctx context.Context, l *Ledger, s Strategy, o demoOrder, at time.Time, brokerID string) error {
	q := demoQuotes[o.symbol]
	evidence, err := json.Marshal(o.evidence)
	if err != nil {
		return err
	}
	var note []byte
	if o.note != nil {
		if note, err = json.Marshal(o.note); err != nil {
			return err
		}
	}
	signal, err := l.RecordSignal(ctx, Signal{Sleeve: o.sleeve, Strategy: s.Name(), Version: s.Version(), Mode: ModePaper,
		AsOf: at.Add(-2 * time.Second), Symbol: o.symbol, TargetKind: TargetQuantity, Target: o.qty, Evidence: evidence, CreatedAt: at,
		Note: note})
	if err != nil {
		return err
	}
	passed := o.end != EventRejected
	verdict := RiskVerdict{Outcome: RiskPass, Quantity: o.qty,
		Sleeve:  RiskResult{Outcome: RiskPass, Quantity: o.qty, Checks: []RiskCheck{{Check: "order_amount", Value: o.qty * o.price, Limit: new(500_000.0), OK: true}}},
		Account: RiskResult{Outcome: RiskPass, Quantity: o.qty, Checks: []RiskCheck{{Check: "daily_orders", Value: 1, Limit: new(10.0), OK: true}}}}
	order := Order{Symbol: o.symbol, Market: q.Market, Currency: q.Currency, Side: o.side, OrderType: OrderLimit, Quantity: o.qty,
		LimitPrice: o.price}
	tick := tickSize(q.Market, o.price, q.ETF)
	switch {
	case o.book == "skip":
		// LP quotes gone to the window's end: eight ticks wide.
		book := CheckBook(order, &Orderbook{At: at.Add(-time.Second), Bid: o.price - 8*tick, Ask: o.price, BidVolume: 300,
			AskVolume: 150}, q.ETF, at, Guard{}.withDefaults(), true)
		verdict.Book, verdict.Outcome, verdict.Quantity, passed = &book, RiskReject, 0, false
	case passed:
		// A made-up book one tick wide, the ask at the order's price.
		book := CheckBook(order, &Orderbook{At: at.Add(-time.Second), Bid: o.price - tick, Ask: o.price, BidVolume: 1_200,
			AskVolume: 900}, q.ETF, at, Guard{}.withDefaults(), false)
		if o.book == "held" {
			book.Held = &BookHold{Since: at.Add(-4 * time.Minute), Checks: 4, Bid: o.price - 6*tick, Ask: o.price + tick,
				SpreadBp: round(7*tick/(o.price-2.5*tick)*1e4, 2), LastPrice: o.price}
		}
		verdict.Book = &book
		if q.ETF {
			verdict.Premium = demoPremium(o.symbol, o.price, at)
		}
	default:
		verdict.Outcome, verdict.Quantity = RiskReject, 0
		verdict.Account = RiskResult{Outcome: RiskReject, Checks: []RiskCheck{{Check: "price_band", Value: 0.031, Limit: new(0.02), OK: false}}}
	}
	risk, err := json.Marshal(verdict)
	if err != nil {
		return err
	}
	in := Intent{ClientOrderID: newClientOrderID(), Sleeve: o.sleeve, SignalID: signal, Broker: BrokerPaper, Mode: ModePaper,
		Symbol: o.symbol, Market: q.Market, Currency: q.Currency, Side: o.side, OrderType: OrderLimit, Quantity: o.qty,
		LimitPrice: o.price, ExpectedAmount: o.qty * o.price, RiskPassed: passed, Risk: risk, CreatedAt: at}
	if in.ID, err = l.RecordIntent(ctx, in); err != nil || !passed {
		return err
	}
	fx := 1.0
	if q.Currency == "USD" {
		fx = o.fx
	}
	if l.book == BookA {
		if err := seedDemoPaper(ctx, l.db, in, o.end, brokerID); err != nil {
			return err
		}
	}
	events := []OrderEvent{{Kind: EventSent}, {Kind: EventAccepted, BrokerOrderID: brokerID}}
	switch o.end {
	case EventStuck:
		events = []OrderEvent{{Kind: EventSent}, {Kind: EventUnknown}, {Kind: EventStuck}}
	case EventFilled:
		events = append(events, OrderEvent{Kind: EventFilled, FilledQuantity: o.qty, AvgPrice: o.price, FX: fx, BrokerOrderID: brokerID})
	case EventCanceled:
		events = append(events, OrderEvent{Kind: EventCanceled, BrokerOrderID: brokerID})
	}
	for i, ev := range events {
		ev.IntentID, ev.At = in.ID, at.Add(time.Duration(i)*time.Minute)
		if _, err := l.AppendEvent(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

// seedDemoPaper writes in's order, that ended as end, to the paper broker's account as its order id: a
// release of the stuck one and the sales made in the app are compared with it.
func seedDemoPaper(ctx context.Context, db *sql.DB, in Intent, end EventKind, id string) error {
	state := map[EventKind]OrderState{EventFilled: OrderFilled, EventStuck: OrderFilled, EventCanceled: OrderCanceled, EventAccepted: OrderOpen}[end]
	var avg, filledAt any
	if state == OrderFilled {
		avg, filledAt = in.LimitPrice, in.CreatedAt.Add(time.Minute).UnixMilli()
	}
	_, err := db.ExecContext(ctx, `INSERT INTO paper_orders (id, client_order_id, symbol, market, currency, side, order_type, quantity,
			limit_price, state, avg_price, filled_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, in.ClientOrderID, in.Symbol, in.Market, in.Currency, in.Side, in.OrderType,
		in.Quantity, in.LimitPrice, state, avg, filledAt, in.CreatedAt.UnixMilli())
	return err
}

// demoPositions are the made-up holdings of the demo's real account: four of the demo market's made-up
// companies, one of them a fraction of a share, and the demo's accumulated ETF. prev is the previous
// close.
var demoPositions = []struct {
	symbol, name, market, currency string
	quantity, avg, price, prev     float64
}{
	{"0DEMO1", "가람전자", "KR", "KRW", 8, 231_500, 263_000, 251_300},
	{"0DEMO3", "다온바이오", "KR", "KRW", 30, 92_400, 81_700, 78_400},
	{"0DTF01", "가람 미국대형주", "KR", "KRW", 21, 21_190, 21_450, 21_350},
	{"ACM1", "Acme Robotics", "US", "USD", 6, 312.4, 369.7, 368.49},
	{"CYN1", "Cyan Cloud Systems", "US", "USD", 2.5, 78.2, 70.98, 71.4},
}

// DemoAccount is the made-up real account of the demo: the holdings above, valued as Toss does, at
// the demo's USD/KRW rate. It calls no broker.
func DemoAccount() *RealAccount {
	var p toss.Portfolio
	var cost, prev float64 // won at the demo's rate
	add := func(m *toss.Money, currency string, v float64) {
		if currency == "USD" {
			m.USD += v
		} else {
			m.KRW += v
		}
	}
	for _, d := range demoPositions {
		pos := toss.Position{Symbol: d.symbol, Name: d.name, Market: d.market, Currency: d.currency, Quantity: d.quantity,
			AvgPrice: d.avg, Price: d.price, Cost: d.quantity * d.avg, Value: d.quantity * d.price,
			DayPnL: d.quantity * (d.price - d.prev), DayRate: d.price/d.prev - 1}
		pos.PnL, pos.PnLRate = pos.Value-pos.Cost, pos.Value/pos.Cost-1
		p.Positions = append(p.Positions, pos)
		add(&p.Cost, d.currency, pos.Cost)
		add(&p.Value, d.currency, pos.Value)
		add(&p.PnL, d.currency, pos.PnL)
		add(&p.DayPnL, d.currency, pos.DayPnL)
		fx := 1.0
		if d.currency == "USD" {
			fx = demoUSDKRW
		}
		cost += pos.Cost * fx
		prev += d.quantity * d.prev * fx
	}
	value := p.Value.KRW + p.Value.USD*demoUSDKRW
	p.PnLRate, p.DayRate = value/cost-1, value/prev-1
	return &RealAccount{
		Holdings: func(context.Context) (toss.Portfolio, error) { return p, nil },
		USDKRW:   func(context.Context) (float64, error) { return demoUSDKRW, nil },
	}
}
