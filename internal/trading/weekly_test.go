package trading

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"stocks/internal/shared"
)

func TestWeekMeasuresTheWeekAndCountsItsDecisions(t *testing.T) {
	ctx := context.Background()
	l, db := newLedger(t)
	when := func(s string) time.Time { return at(t, shared.Seoul, s) }
	n := 0
	// order records an intent of sleeve at s: filled at price (side buy or sell), or rejected by the
	// broker with code when price is 0.
	order := func(sleeve, symbol, side string, qty, price float64, s, code string) {
		n++
		in := intent(strconv.Itoa(n), symbol)
		in.Sleeve, in.Side, in.Quantity, in.CreatedAt = sleeve, side, qty, when(s)
		id := mustRecord(t, l, in)
		mustEvent(t, l, OrderEvent{IntentID: id, At: in.CreatedAt, Kind: EventSent})
		if code != "" {
			mustEvent(t, l, OrderEvent{IntentID: id, At: in.CreatedAt, Kind: EventRejected, ErrorCode: code})
			return
		}
		mustEvent(t, l, OrderEvent{IntentID: id, At: in.CreatedAt, Kind: EventAccepted, BrokerOrderID: "p" + strconv.Itoa(n)})
		mustEvent(t, l, OrderEvent{IntentID: id, At: in.CreatedAt.Add(time.Minute), Kind: EventFilled, FilledQuantity: qty,
			AvgPrice: price, FX: 1, BrokerOrderID: "p" + strconv.Itoa(n)})
	}
	// refuse records an intent the risk check rejected at s: a failed check of the sleeve, or of the
	// quote book when book is set.
	refuse := func(sleeve, symbol, s, check string, book bool) {
		n++
		v := RiskVerdict{Outcome: RiskReject, Sleeve: RiskResult{Outcome: RiskReject, Checks: []RiskCheck{{Check: check}}}}
		if book {
			v = RiskVerdict{Outcome: RiskReject, Sleeve: RiskResult{Outcome: RiskPass, Checks: []RiskCheck{{Check: "order_amount", OK: true}}},
				Book: &BookCheck{Outcome: RiskReject, Checks: []RiskCheck{{Check: "spread_bp"}, {Check: "depth_ratio", OK: true}}}}
		}
		risk, _ := json.Marshal(v)
		in := intent(strconv.Itoa(n), symbol)
		in.Sleeve, in.RiskPassed, in.Risk, in.State, in.CreatedAt = sleeve, false, risk, StateRejected, when(s)
		mustRecord(t, l, in)
	}
	row := func(date, sleeve string, unrealized, capital float64) {
		if err := l.RecordPnL(ctx, DailyPnL{Date: date, Broker: BrokerPaper, Sleeve: sleeve, Unrealized: unrealized, Capital: capital}); err != nil {
			t.Fatal(err)
		}
	}

	// The ledger starts (its first mode row); before the week core holds 10, gap holds 1 but has no
	// snapshot before the week.
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltHalted, Reason: "STOCKS_TRADING_MODE"}, Actor{Kind: ActorAuto}, AuditMode,
		when("2026-11-30 08:00:00")); err != nil {
		t.Fatal(err)
	}
	order("core", "A000001", SideBuy, 10, 1000, "2026-12-10 10:00:00", "")
	order("gap", "A000003", SideBuy, 1, 100, "2026-12-01 10:00:00", "")
	row("2026-12-11", "core", 500, 100_000)
	// The week of 12-14 to 12-20: new starts, core sells half at a gain of 1,500 on 12-17.
	order("new", "A000002", SideBuy, 5, 2000, "2026-12-15 10:00:00", "")
	order("core", "A000001", SideSell, 5, 1300, "2026-12-17 10:00:00", "")
	order("new", "A000004", SideBuy, 1, 500, "2026-12-18 10:00:00", "insufficient-buying-power")
	for _, d := range []struct {
		date           string
		core, new, gap float64
	}{{"2026-12-15", 2000, 100, 0}, {"2026-12-16", -1000, 200, 0}, {"2026-12-18", 1500, 300, 0}} {
		row(d.date, "core", d.core, 100_000)
		row(d.date, "new", d.new, 50_000)
		row(d.date, "gap", d.gap, 10_000)
	}
	// A standing rejection written twice a day counts once a day.
	refuse("core", "A000005", "2026-12-15 10:00:00", "capital", false)
	refuse("core", "A000005", "2026-12-15 10:30:00", "capital", false)
	refuse("core", "A000005", "2026-12-16 10:00:00", "capital", false)
	refuse("new", "A000006", "2026-12-16 10:00:00", "price_band", false)
	refuse("new", "A000007", "2026-12-17 10:00:00", "", true)
	// After the week and before it: not counted.
	refuse("core", "A000005", "2026-12-21 07:00:00", "capital", false)
	refuse("core", "A000005", "2026-12-14 06:59:00", "capital", false)
	for _, h := range []struct {
		at, reason string
		actor      ActorKind
		halt       Halt
	}{
		{"2026-12-13 10:00:00", string(TriggerQuoteStall), ActorAuto, HaltHalted},
		{"2026-12-16 11:00:00", string(TriggerQuoteStall), ActorAuto, HaltHalted},
		{"2026-12-16 12:00:00", "점검", ActorWeb, HaltHalted},
		{"2026-12-17 11:00:00", string(TriggerDailyLoss), ActorAuto, HaltReducing},
	} {
		action := AuditHalt
		if h.halt == HaltReducing {
			action = AuditReduce
		}
		actor := Actor{Kind: h.actor}
		if h.actor == ActorWeb {
			actor.UserID, actor.Session = 7, SessionRef([]byte("made-up token hash"))
		}
		if err := l.SetState(ctx, State{Mode: ModePaper, Halt: h.halt, Reason: h.reason}, actor, action, when(h.at)); err != nil {
			t.Fatal(err)
		}
	}

	a := NewAPI(db, nil, nil, nil)
	a.now = func() time.Time { return when("2026-12-20 20:00:00") }
	w, err := a.Week(ctx, "2026-12-14", "2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	near := func(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-12 }
	books := map[string]WeekBook{}
	for _, b := range w.Sleeves {
		books[b.ID] = b
	}
	// core: equity 500 before, then 2,000, −1,000 and 1,500 + 1,500 realized on 100,000.
	if b := books["core"]; !near(b.Return, 103_000.0/100_500-1) || !near(b.Drawdown, 3_000.0/102_000) {
		t.Errorf("core %+v", b)
	}
	// new: no fill before the week, so it starts from nothing.
	if b := books["new"]; !near(b.Return, 0.006) || !near(b.Drawdown, 0) {
		t.Errorf("new %+v", b)
	}
	if b := books["gap"]; b.Return != nil || b.Drawdown != nil {
		t.Errorf("gap held before the week without a snapshot: %+v", b)
	}
	if !near(w.Account.Return, 163_300.0/160_500-1) || !near(w.Account.Drawdown, 2_900.0/162_100) {
		t.Errorf("account %+v", w.Account)
	}
	if w.Running || w.Mode != ModeOff || w.Benchmark != nil {
		t.Errorf("running %v, mode %s, benchmark %v without an engine", w.Running, w.Mode, w.Benchmark)
	}
	for name, c := range map[string]struct{ got, want []WeekCount }{
		"orders":   {w.Orders, []WeekCount{{"체결", 2}, {"거절", 1}}},
		"held":     {w.Held, []WeekCount{{"호가 간격", 1}}},
		"rejected": {w.Rejected, []WeekCount{{"운용 자금 한도", 2}, {"가격 범위", 1}, {"증권사 insufficient-buying-power", 1}}},
		"halts":    {w.Halts, []WeekCount{{"시세 멈춤", 1}, {"일 손실 한도", 1}}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s = %+v, want %+v", name, c.got, c.want)
		}
	}
}

func TestWeekChangeOfTheBenchmark(t *testing.T) {
	closes := []Close{{"2026-12-10", 99}, {"2026-12-11", 100}, {"2026-12-17", 101}, {"2026-12-18", 102.5}, {"2026-12-21", 110}}
	if got := weekChange(closes, "2026-12-14", "2026-12-20"); got == nil || math.Abs(*got-0.025) > 1e-12 {
		t.Errorf("week %v, want +2.5%% from the last close before it to its last", got)
	}
	// No close before the week, or none in it: nothing to compare.
	if got := weekChange(closes[2:], "2026-12-14", "2026-12-20"); got != nil {
		t.Errorf("without a base: %v", *got)
	}
	if got := weekChange(closes[:2], "2026-12-14", "2026-12-20"); got != nil {
		t.Errorf("without a close in the week: %v", *got)
	}
}
