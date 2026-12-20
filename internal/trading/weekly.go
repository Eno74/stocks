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
}

// WeekBook is the week of one sleeve or the account: Return is the change of its equity over the
// week against its capital plus the equity before the week; Drawdown the deepest fall of that sum
// from its high within the week, both as fractions over the day-end snapshots (trade_pnl_daily). Nil
// without a snapshot in the week, or when it held fills before the week but has no snapshot before it.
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
	"quote_age": "시세 오래됨", "order_amount": "주문 금액 한도", "daily_orders": "일 주문 수 상한", "cooldown": "재주문 간격",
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
	fills, err := a.ledger.fills(ctx, broker)
	if err != nil {
		return Week{}, fmt.Errorf("fills: %w", err)
	}
	rows, err := a.ledger.PnL(ctx, broker, "", to)
	if err != nil {
		return Week{}, fmt.Errorf("daily profit: %w", err)
	}
	intents, err := a.ledger.Intents(ctx, start, end)
	if err != nil {
		return Week{}, fmt.Errorf("intents: %w", err)
	}
	audit, err := a.ledger.AuditBetween(ctx, start, end)
	if err != nil {
		return Week{}, fmt.Errorf("audit: %w", err)
	}

	w := Week{Running: st.Running, Mode: st.EngineMode, SP500: st.SP500.Weight}
	books := replay(fills)
	before := map[string]bool{}
	for _, f := range fills {
		if f.at.Before(start) {
			before[f.sleeve] = true
		}
	}
	ids := make([]string, 0, len(st.Sleeves))
	for _, s := range st.Sleeves {
		ids = append(ids, s.ID)
		var sleeveRows []DailyPnL
		for _, r := range rows {
			if r.Sleeve == s.ID {
				sleeveRows = append(sleeveRows, r)
			}
		}
		w.Sleeves = append(w.Sleeves, weekBook(s.ID, sleeveRows, sleevesOf(books, s.ID), before[s.ID], from))
	}
	w.Account = weekBook("", rows, sleevesOf(books, allSleeves(books)...), len(before) > 0, from)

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

// weekBook is the week of the sleeves ps from their daily rows up to the week's end: from is the
// week's first trading day, before whether they held fills before the week began.
func weekBook(id string, rows []DailyPnL, ps []*positions, before bool, from string) WeekBook {
	type day struct {
		date                string
		unrealized, capital float64
	}
	var days []day
	for _, r := range rows {
		if n := len(days); n > 0 && days[n-1].date == r.Date {
			days[n-1].unrealized += r.Unrealized
			days[n-1].capital += r.Capital
			continue
		}
		days = append(days, day{r.Date, r.Unrealized, r.Capital})
	}
	out := WeekBook{ID: id}
	i := slices.IndexFunc(days, func(d day) bool { return d.date >= from })
	if i < 0 {
		return out
	}
	week := days[i:]
	capital := week[len(week)-1].capital
	if capital <= 0 {
		return out
	}
	equity := func(d day) float64 {
		sum := d.unrealized
		for _, p := range ps {
			for date, v := range p.realized {
				if date <= d.date {
					sum += v
				}
			}
		}
		return sum
	}
	base := 0.0
	switch {
	case i > 0:
		base = equity(days[i-1])
	case before:
		return out
	}
	peak, drawdown := capital+base, 0.0
	if peak <= 0 {
		return out
	}
	for _, d := range week {
		v := capital + equity(d)
		peak = max(peak, v)
		drawdown = max(drawdown, (peak-v)/peak)
	}
	out.Return = new((capital+equity(week[len(week)-1]))/(capital+base) - 1)
	out.Drawdown = new(drawdown)
	return out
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
