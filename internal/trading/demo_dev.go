//go:build dev

package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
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
	end            EventKind // filled, canceled, accepted (still open) or rejected (by the price band check)
	fx             float64   // won per dollar of a dollar fill
}

var demoOrders = []demoOrder{
	{ago: 72 * time.Hour, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 12, price: 21_100, end: EventFilled},
	{ago: 72*time.Hour - 2*time.Minute, sleeve: "cash", symbol: "0DTF02", side: SideBuy, qty: 11, price: 104_900, end: EventFilled},
	{ago: 48 * time.Hour, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 25, price: 18_400, end: EventFilled},
	{ago: 47 * time.Hour, sleeve: "drift", symbol: "ACM1", side: SideBuy, qty: 1, price: 40.1, end: EventFilled, fx: 1_380},
	{ago: 30 * time.Hour, sleeve: "momentum", symbol: "0DTF04", side: SideBuy, qty: 5, price: 18_300, end: EventCanceled},
	{ago: 26 * time.Hour, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 3, price: 21_900, end: EventRejected},
	{ago: 3 * time.Hour, sleeve: "cash", symbol: "0DTF02", side: SideSell, qty: 1, price: 105_600, end: EventFilled},
	{ago: 10 * time.Minute, sleeve: "dca", symbol: "0DTF01", side: SideBuy, qty: 2, price: 21_450, end: EventAccepted},
}

// NewDemoEngine is the engine of the demo on db at now: the first sleeve mix on made-up symbols and a
// ledger of made-up orders, halts and limits over the three days before now. It is never run, so it
// reads no quote and orders nothing; its latest quotes are made up and it counts as reconciled, so the
// page can halt and resume it.
func NewDemoEngine(db *sql.DB, now time.Time) (*Engine, error) {
	cfg := Config{
		Sleeves: []Sleeve{
			{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: Accumulate{Symbol: "0DTF01", Day: 1, Months: defaultDCAMonths}},
			{ID: "cash", Weight: 0.25, PositionWeight: 1, Strategy: Park{Symbol: "0DTF02"}, Sweep: true},
			{ID: "momentum", Weight: 0.15, PositionWeight: 1,
				Strategy: DualMomentum{Candidates: []string{"0DTF03", "0DTF04"}, Cash: "0DTF02", Months: momentumMonths, Top: momentumTop}},
			{ID: "drift", Weight: 0.05, PositionWeight: 0.2,
				Strategy: EarningsDrift{Candidates: []string{"ACM1"}, Hold: driftHold, Entry: driftEntry}},
		},
		Universe: map[string]bool{},
		// The made-up accumulated ETF and momentum candidate stand for the S&P 500 listings.
		SP500: map[string]string{"0DTF01": "S&P 500", "0DTF04": "S&P 500"},
	}
	for symbol := range demoQuotes {
		cfg.Universe[symbol] = true
	}
	e, err := NewPaperEngine(db, cfg)
	if err != nil {
		return nil, err
	}
	if err := seedDemoLedger(context.Background(), e.ledger, cfg.Sleeves, now); err != nil {
		return nil, err
	}
	quotes := map[string]Quote{}
	for symbol, q := range demoQuotes {
		q.At = now.Add(-3 * time.Second)
		quotes[symbol] = q
	}
	e.seen.Store(&seenMarket{at: now.Add(-20 * time.Second), mkt: market{quotes: quotes, usdkrw: demoUSDKRW}})
	e.reconciled.Store(true)
	return e, nil
}

func seedDemoLedger(ctx context.Context, l *Ledger, sleeves []Sleeve, now time.Time) error {
	owner := Actor{Kind: ActorWeb, UserID: 1, Session: SessionRef([]byte("demo session"))}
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
		r := HaltRequest{Actor: owner, To: h.to, Reason: h.reason, RecentLogin: true, Reconciled: true}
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
	// The two trading days before today, at made-up closes.
	unrealized := map[string][2]float64{"dca": {1_800, 2_900}, "cash": {600, 1_400}, "momentum": {2_500, 4_100}, "drift": {-900, 650}}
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
	evidence, err := json.Marshal(map[string]float64{"price": o.price})
	if err != nil {
		return err
	}
	signal, err := l.RecordSignal(ctx, Signal{Sleeve: o.sleeve, Strategy: s.Name(), Version: s.Version(), Mode: ModePaper,
		AsOf: at.Add(-2 * time.Second), Symbol: o.symbol, TargetKind: TargetQuantity, Target: o.qty, Evidence: evidence, CreatedAt: at})
	if err != nil {
		return err
	}
	passed := o.end != EventRejected
	verdict := RiskVerdict{Outcome: RiskPass, Quantity: o.qty,
		Sleeve:  RiskResult{Outcome: RiskPass, Quantity: o.qty, Checks: []RiskCheck{{Check: "order_amount", Value: o.qty * o.price, Limit: new(500_000.0), OK: true}}},
		Account: RiskResult{Outcome: RiskPass, Quantity: o.qty, Checks: []RiskCheck{{Check: "daily_orders", Value: 1, Limit: new(10.0), OK: true}}}}
	if passed {
		// A made-up book one tick wide, the ask at the order's price.
		book := CheckBook(Order{Symbol: o.symbol, Market: q.Market, Currency: q.Currency, Side: o.side, OrderType: OrderLimit,
			Quantity: o.qty, LimitPrice: o.price}, &Orderbook{At: at.Add(-time.Second), Bid: o.price - tickSize(q.Market, o.price, q.ETF),
			Ask: o.price, BidVolume: 1_200, AskVolume: 900}, q.ETF, at, Guard{}.withDefaults(), false)
		verdict.Book = &book
	} else {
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
	events := []OrderEvent{{Kind: EventSent}, {Kind: EventAccepted, BrokerOrderID: brokerID}}
	switch o.end {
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
