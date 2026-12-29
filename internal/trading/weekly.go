package trading

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"stocks/internal/shared"
)

// Week is one week of the ledger for the weekly review (docs/trading.md 8 '주간 회고'), which the stocks
// package assembles and sends: each sleeve's and the account's return and worst decline over the
// week's day-end snapshots, the account's S&P 500 exposure now, and the week's decisions counted by
// why. It holds rates and counts only, no won amount, holding or symbol. Nothing in this package reads
// a review back: the engine decides without it.
type Week struct {
	// Running: an engine runs in this process; Mode is the mode it started in (off without one).
	Running bool
	Mode    Mode
	// Sleeves in the status order (configured first), then the account's sum.
	Sleeves []WeekBook
	Account WeekBook
	// SP500 is the account's S&P 500 exposure at the engine's latest quotes (status sp500.weight); nil
	// without a capital or while a listing held has no quote.
	SP500 *float64
	// Benchmark is the return over the week of holding the performance screen's benchmark (the first
	// accumulating sleeve's ETF, benchmarkSymbol): its last close before the week to its last close in
	// it. Nil without an engine, that sleeve or both closes.
	Benchmark *float64
	// Orders are the intents that passed the risk check, by their state now.
	Orders []WeekCount
	// Held are the buys the quote book held to the end of their order window, by failed check.
	Held []WeekCount
	// Rejected are the risk check's rejections by failed check and the broker's by error code. A
	// standing rejection the engine writes again every retryRejected counts once a trading day per
	// sleeve, symbol and reason.
	Rejected []WeekCount
	// Halts are the server's own halts and buy stops (actor auto), by trigger.
	Halts []WeekCount
	// AB is book A against book B up to the end of the week (compare.go); nil without a book B or before
	// both closed a day since it started.
	AB *Comparison
}

// WeekBook is the week of one sleeve or the account on its equity curve (equityCurve, the performance
// screen's: capital, realized less fees and taxes, unrealized at each day-end snapshot): Return is the
// last point in the week over the last point before it, Drawdown the deepest fall from the high within
// the week, both as fractions. Nil without a snapshot in the week, or when it held fills before the
// week but has no snapshot before it.
type WeekBook struct {
	ID       string
	Return   *float64
	Drawdown *float64
}

// WeekCount is how many decisions had one reason.
type WeekCount struct {
	Reason string
	Count  int
}

// checkText names the risk and quote book checks (risk.go, spread.go) for the review.
var checkText = map[string]string{
	"order": "주문 형식", "halt": "정지 상태", "universe": "허용 종목 밖", "suspended": "거래 정지 종목",
	"buy_warning": "매수 유의 종목", "session": "주문 시간 밖", "market_orders": "시장가 금지", "price_band": "가격 범위",
	"quote_age": "시세 오래됨", "book_age": "호가 오래됨", "order_amount": "주문 금액 한도", "daily_orders": "일 주문 수 상한", "cooldown": "재주문 간격",
	"capital": "운용 자금 한도", "daily_loss": "일 손실 한도", "drawdown": "기간 손실 한도", "position_weight": "종목 비중 상한",
	"spread_bp": "호가 간격", "depth_ratio": "최우선 잔량",
}

// checkName is a check's Korean name, its code when it has none.
func checkName(check string) string {
	if t, ok := checkText[check]; ok {
		return t
	}
	return check
}

// Week reads the week of trading days from through to (YYYY-MM-DD, Monday to Sunday) from the ledger
// of the engine's broker and the status as it is now.
func (a *API) Week(ctx context.Context, from, to string) (Week, error) {
	first, err := time.ParseInLocation(shared.DateLayout, from, shared.Seoul)
	if err != nil {
		return Week{}, err
	}
	last, err := time.ParseInLocation(shared.DateLayout, to, shared.Seoul)
	if err != nil {
		return Week{}, err
	}
	start, end := first.Add(dayStartHour*time.Hour), last.AddDate(0, 0, 1).Add(dayStartHour*time.Hour)
	broker := a.broker()
	st, _, err := a.status(ctx)
	if err != nil {
		return Week{}, err
	}
	intents, err := a.ledger.Intents(ctx, start, end)
	if err != nil {
		return Week{}, fmt.Errorf("intents: %w", err)
	}
	audit, err := a.ledger.AuditBetween(ctx, start, end)
	if err != nil {
		return Week{}, fmt.Errorf("audit: %w", err)
	}

	w := Week{Running: st.Running, Mode: st.EngineMode, SP500: st.SP500.Weight, Account: WeekBook{}}
	if err := a.weekBooks(ctx, &w, st, broker, start, from, to); err != nil {
		return Week{}, err
	}
	if w.Benchmark, err = a.weekBenchmark(ctx, first, from, to); err != nil {
		return Week{}, err
	}
	if w.AB, err = a.Compare(ctx, to); err != nil {
		return Week{}, fmt.Errorf("compare the books: %w", err)
	}
	if err := a.weekCounts(ctx, &w, intents, broker); err != nil {
		return Week{}, err
	}
	halts := map[string]int{}
	for _, e := range audit {
		if e.Actor.Kind != ActorAuto || e.Action != AuditHalt && e.Action != AuditReduce {
			continue
		}
		var d struct {
			To stateDetail `json:"to"`
		}
		if json.Unmarshal(e.Detail, &d) != nil {
			continue
		}
		reason := d.To.Reason
		if t, ok := triggerText[reason]; ok {
			reason = t
		}
		halts[reason]++
	}
	w.Halts = sortedCounts(halts)
	return w, nil
}

// weekBooks measures each sleeve of st and the account on the equity curves of the performance screen
// (performance) of the week's trading days from through to: start is when the week began (Monday
// 07:00). Nothing is measured before the ledger started.
func (a *API) weekBooks(ctx context.Context, w *Week, st statusJSON, broker Broker, start time.Time, from, to string) error {
	for _, s := range st.Sleeves {
		w.Sleeves = append(w.Sleeves, WeekBook{ID: s.ID})
	}
	started, err := a.ledger.started(ctx)
	if err != nil || started.IsZero() {
		return err
	}
	begin := tradingDay(started)
	rows, err := a.ledger.PnL(ctx, broker, begin, to)
	if err != nil {
		return fmt.Errorf("daily profit: %w", err)
	}
	books, fills, err := a.ledger.books(ctx, broker)
	if err != nil {
		return err
	}
	before := map[string]bool{}
	for _, f := range fills {
		if f.at.Before(start) {
			before[f.sleeve] = true
		}
	}
	// equityCurve stops before its today: the day after the week.
	after := tradingDay(start.AddDate(0, 0, 7))
	// latest is each sleeve's newest row: its capital when the configuration has none.
	latest := map[string]DailyPnL{}
	for _, row := range rows {
		latest[row.Sleeve] = row
	}
	capitalOr := func(c *float64, row float64) float64 {
		if c != nil {
			return *c
		}
		return row
	}
	for i, s := range st.Sleeves {
		if capital := capitalOr(s.Capital, latest[s.ID].Capital); capital > 0 {
			mine := func(id string) bool { return id == s.ID }
			points := equityCurve(begin, after, capital, rows, mine, sleevesOf(books, s.ID), bookJSON{})
			w.Sleeves[i] = weekBook(s.ID, points, from, before[s.ID])
		}
	}
	sum := 0.0
	for _, row := range latest {
		sum += row.Capital
	}
	if capital := capitalOr(st.Account.Capital, sum); capital > 0 {
		all := func(string) bool { return true }
		points := equityCurve(begin, after, capital, rows, all, sleevesOf(books, allSleeves(books)...), bookJSON{})
		w.Account = weekBook("", points, from, len(before) > 0)
	}
	return nil
}

// weekBook is the week from its first trading day from on the equity points of one curve (its start,
// then each day-end snapshot): before is whether the curve's sleeves held fills before the week began,
// when the start of the ledger is no base.
func weekBook(id string, points []curvePointJSON, from string, before bool) WeekBook {
	out := WeekBook{ID: id}
	i := slices.IndexFunc(points, func(p curvePointJSON) bool { return p.Kind == pointClose && p.Date >= from })
	if i < 1 {
		return out
	}
	base := points[i-1]
	if base.Kind == pointStart && before || base.Equity <= 0 {
		return out
	}
	peak, drawdown := base.Equity, 0.0
	for _, p := range points[i:] {
		peak = max(peak, p.Equity)
		drawdown = max(drawdown, (peak-p.Equity)/peak)
	}
	out.Return = new(points[len(points)-1].Equity/base.Equity - 1)
	out.Drawdown = new(drawdown)
	return out
}

// weekBenchmark is the week's change of the performance screen's benchmark (benchmarkSymbol) from the
// engine's daily closes; nil without an engine or that symbol.
func (a *API) weekBenchmark(ctx context.Context, first time.Time, from, to string) (*float64, error) {
	if a.engine == nil || a.engine.cfg.Daily == nil {
		return nil, nil
	}
	symbol := benchmarkSymbol(a.engine.cfg.Sleeves)
	if symbol == "" {
		return nil, nil
	}
	closes, err := a.engine.cfg.Daily(ctx, []string{symbol}, first.AddDate(0, 0, -14).Format(shared.DateLayout))
	if err != nil {
		return nil, fmt.Errorf("benchmark closes: %w", err)
	}
	return weekChange(closes[symbol], from, to), nil
}

// weekChange is the change from the last of closes (oldest first) before from to the last on or before
// to; nil without both.
func weekChange(closes []Close, from, to string) *float64 {
	var base, end float64
	for _, c := range closes {
		switch {
		case c.Date < from:
			base = c.Close
		case c.Date <= to:
			end = c.Close
		}
	}
	if base <= 0 || end <= 0 {
		return nil
	}
	return new(end/base - 1)
}

// weekCounts counts intents, the week's intents at broker, into w's orders, holds and rejections.
func (a *API) weekCounts(ctx context.Context, w *Week, intents []Intent, broker Broker) error {
	orders, held, rejected := map[string]int{}, map[string]int{}, map[string]int{}
	// A standing rejection counts once a trading day per sleeve, symbol and reason.
	type key struct{ day, sleeve, symbol, reason string }
	seen := map[key]bool{}
	once := func(counts map[string]int, in Intent, reason string) {
		k := key{tradingDay(in.CreatedAt), in.Sleeve, in.Symbol, reason}
		if !seen[k] {
			seen[k] = true
			counts[reason]++
		}
	}
	for _, in := range intents {
		if in.Broker != broker {
			continue
		}
		if handSold(in) {
			continue
		}
		if in.RiskPassed {
			orders[stateText[in.State]]++
			if in.State == StateRejected {
				code, err := a.rejectCode(ctx, in.ID)
				if err != nil {
					return err
				}
				rejected["증권사 "+code]++
			}
			continue
		}
		var v RiskVerdict
		if json.Unmarshal(in.Risk, &v) != nil {
			once(rejected, in, "위험 검사")
			continue
		}
		if v.Book != nil && v.Book.Outcome == RiskReject {
			for _, c := range v.Book.Checks {
				if !c.OK {
					once(held, in, checkName(c.Check))
				}
			}
			continue
		}
		failed := false
		for _, c := range slices.Concat(v.Sleeve.Checks, v.Account.Checks) {
			if !c.OK {
				failed = true
				once(rejected, in, checkName(c.Check))
			}
		}
		if !failed {
			once(rejected, in, "위험 검사")
		}
	}
	w.Orders, w.Held, w.Rejected = sortedCounts(orders), sortedCounts(held), sortedCounts(rejected)
	return nil
}

// rejectCode is the broker's error code of a rejected intent, "코드 없음" without one.
func (a *API) rejectCode(ctx context.Context, id int64) (string, error) {
	events, err := a.ledger.Events(ctx, id)
	if err != nil {
		return "", err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if code := events[i].ErrorCode; code != "" {
			return code, nil
		}
	}
	return "코드 없음", nil
}

// sortedCounts lists counts, the most frequent reason first, then by name.
func sortedCounts(counts map[string]int) []WeekCount {
	out := make([]WeekCount, 0, len(counts))
	for reason, n := range counts {
		out = append(out, WeekCount{Reason: reason, Count: n})
	}
	slices.SortFunc(out, func(a, b WeekCount) int { return cmp.Or(b.Count-a.Count, cmp.Compare(a.Reason, b.Reason)) })
	return out
}
