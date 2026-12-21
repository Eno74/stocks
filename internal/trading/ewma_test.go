package trading

import (
	"context"
	"math"
	"testing"
	"time"

	"stocks/internal/shared"
)

// swinging are weekday closes from first to last that move by swing up and down in turn (log returns)
// over a daily drift.
func swinging(t *testing.T, first, last string, base, swing, drift float64) []Close {
	t.Helper()
	d0, err := time.ParseInLocation(shared.DateLayout, first, shared.Seoul)
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := time.ParseInLocation(shared.DateLayout, last, shared.Seoul)
	var out []Close
	price, i := base, 0
	for d := d0; !d.After(d1); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		if i > 0 {
			move := swing
			if i%2 == 0 {
				move = -swing
			}
			price *= math.Exp(move + drift)
		}
		i++
		out = append(out, Close{Date: d.Format(shared.DateLayout), Close: price})
	}
	return out
}

// The forecast is the exponentially weighted volatility of the closes up to the month end only: a move
// of 1% a session is 15.87% a year, the closes after the month end do not count, and too few closes
// forecast nothing.
func TestEWMAVolatility(t *testing.T) {
	closes := swinging(t, "2026-06-01", "2026-12-18", 10_000, 0.01, 0)
	v, ok := ewmaVolatility(closes, "2026-11-30", 0.94, 60)
	if want := 0.01 * math.Sqrt(252); !ok || math.Abs(v-want) > 1e-9 {
		t.Fatalf("volatility = %v, %v, want %v", v, ok, want)
	}
	// A wild December changes nothing of November's forecast.
	wild := append([]Close{}, closes...)
	for i := range wild {
		if wild[i].Date > "2026-11-30" {
			wild[i].Close *= 1 + 0.2*float64(i%2)
		}
	}
	if w, _ := ewmaVolatility(wild, "2026-11-30", 0.94, 60); w != v {
		t.Fatalf("volatility with later closes = %v, want %v", w, v)
	}
	if now, _ := ewmaVolatility(wild, "2026-12-18", 0.94, 60); now <= v {
		t.Fatalf("volatility through the wild closes = %v, want above %v", now, v)
	}
	// The newest returns weigh most: a calm stretch after a rough one forecasts less than the reverse.
	rough := swinging(t, "2026-06-01", "2026-09-30", 10_000, 0.03, 0)
	calm := swinging(t, "2026-10-01", "2026-11-30", rough[len(rough)-1].Close, 0.005, 0)
	calmed, _ := ewmaVolatility(append(append([]Close{}, rough...), calm...), "2026-11-30", 0.94, 60)
	if calmed >= 0.03*math.Sqrt(252) || calmed <= 0.005*math.Sqrt(252) {
		t.Fatalf("volatility after calming = %v", calmed)
	}
	if _, ok := ewmaVolatility(closes[:40], "2026-11-30", 0.94, 60); ok {
		t.Fatal("a forecast from 39 returns")
	}
	if _, ok := ewmaVolatility(append([]Close{{Date: "2026-05-29", Close: 0}}, closes...), "2026-08-21", 0.94, 60); ok {
		t.Fatal("a forecast over a close of 0")
	}
}

// The cut is the target over the pick's forecast at the month end, in hundredths, never below a half
// and never above one; it holds for the month, and is none for another sleeve, without a pick or
// without the closes to forecast from.
func TestEWMAAdjuster(t *testing.T) {
	now := seoul(t, "2026-12-21 10:00:00")
	m := DualMomentum{Candidates: []string{"A000001"}, Cash: "A000002", Months: 12, Top: 1}
	sleeves := []Sleeve{{ID: "momentum", Weight: 0.15, Strategy: m}, {ID: "cash", Weight: 0.25, Strategy: Park{Symbol: "A000002"}}}
	snap := func(swing float64) Snapshot {
		return Snapshot{Now: now, Capital: 750_000, PositionWeight: 1, Holdings: map[string]float64{}, Cost: map[string]float64{},
			Quotes: map[string]Quote{"A000001": krQuote(10_000), "A000002": krQuote(100_000)},
			Daily: map[string][]Close{
				"A000001": swinging(t, "2025-11-03", "2026-12-18", 5_000, swing, 0.002),
				"A000002": swinging(t, "2025-11-03", "2026-12-18", 100_000, 0, 0.0001)}}
	}
	a := NewEWMAAdjuster(sleeves, 0.15, 0.94, 60)
	if a == nil || len(a.Sleeves) != 1 {
		t.Fatalf("adjuster = %+v", a)
	}
	if NewEWMAAdjuster(sleeves[1:], 0.15, 0.94, 60) != nil {
		t.Fatal("an adjuster without a momentum sleeve")
	}
	for _, c := range []struct {
		swing    float64
		lo, hi   float64
		atLeast1 bool
	}{{0.004, 1, 1, true}, {0.012, 0.7, 0.85, false}, {0.03, 0.5, 0.5, false}} {
		s := snap(c.swing)
		got := a.Adjust("momentum", s)
		v, ok := ewmaVolatility(s.Daily["A000001"], "2026-11-30", 0.94, 60)
		want := math.Min(1, math.Max(AdjustMin, math.Round(0.15/v*100)/100))
		if !ok || got.Multiplier != want || got.Multiplier < c.lo || got.Multiplier > c.hi || got.Key != "2026-11-30" ||
			got.Source != "ewma/1 target=0.15 lambda=0.94 days=60" {
			t.Errorf("swing %v: adjustment = %+v, want multiplier %v in %v..%v (volatility %v)", c.swing, got, want, c.lo, c.hi, v)
		}
		if rec := checkAdjustment(got); rec.Fallback != "" {
			t.Errorf("swing %v: the engine falls back: %+v", c.swing, rec)
		}
		// The month's later sessions do not move it.
		s.Now = seoul(t, "2026-12-30 10:00:00")
		s.Daily["A000001"] = append(s.Daily["A000001"], Close{Date: "2026-12-21", Close: 1})
		if later := a.Adjust("momentum", s); later != got {
			t.Errorf("swing %v: adjustment later in the month = %+v, want %+v", c.swing, later, got)
		}
	}
	rough := snap(0.03)
	if got := a.Adjust("cash", rough); got != (Adjustment{}) {
		t.Errorf("another sleeve's adjustment = %+v", got)
	}
	// The pick is held to its slot: nothing to buy, nothing to adjust.
	rough.Holdings["A000001"], rough.Cost["A000001"] = 75, 750_000
	if got := a.Adjust("momentum", rough); got != (Adjustment{}) {
		t.Errorf("adjustment with the slot full = %+v", got)
	}
	// Cash beats the candidate: the sleeve buys the cash symbol, uncut.
	falling := snap(0.03)
	falling.Daily["A000001"] = swinging(t, "2025-11-03", "2026-12-18", 20_000, 0.03, -0.002)
	if got := a.Adjust("momentum", falling); got != (Adjustment{}) {
		t.Errorf("adjustment without a pick = %+v", got)
	}
	short := snap(0.03)
	short.Daily["A000001"] = append(short.Daily["A000001"][:1], short.Daily["A000001"][len(short.Daily["A000001"])-40:]...)
	if got := a.Adjust("momentum", short); got != (Adjustment{}) {
		t.Errorf("adjustment without the closes to forecast from = %+v", got)
	}
}

// A backtest applies the adjuster as the engine does: the momentum sleeve's buys are cut under the
// keys it reports, the other sleeves' orders are the base run's, and nothing is sold for it.
func TestBacktestAdjusts(t *testing.T) {
	sleeves := func() []Sleeve { return mixSleeves(func(s Strategy) Strategy { return s })[:3] }
	// A candidate that swings 3% a session: far above the target.
	data := mixData(t)
	for i := range data.Daily["9B0003"] {
		if i%2 == 1 {
			data.Daily["9B0003"][i].Close *= 1.03
		}
	}
	base, err := Backtest(context.Background(), backtestLedger(t), mixConfig(sleeves()), data)
	if err != nil {
		t.Fatal(err)
	}
	if base.Adjust != nil {
		t.Fatalf("a run without an adjuster reports %+v", base.Adjust)
	}
	cfg := mixConfig(sleeves())
	cfg.Adjuster = NewEWMAAdjuster(cfg.Sleeves, 0.15, 0.94, 60)
	l := backtestLedger(t)
	adj, err := Backtest(context.Background(), l, cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	if adj.Adjust == nil || len(adj.Adjust.Signals) == 0 || adj.Adjust.Source != "ewma/1 target=0.15 lambda=0.94 days=60" {
		t.Fatalf("adjusted run reports %+v", adj.Adjust)
	}
	for _, s := range adj.Adjust.Signals {
		if s.Sleeve != "momentum" || s.Multiplier != AdjustMin {
			t.Errorf("signal = %+v, want the momentum sleeve at the floor", s)
		}
	}
	bought := func(l *Ledger, sleeve string) (shares float64) {
		if err := l.db.QueryRow(`SELECT coalesce(sum(quantity), 0) FROM trade_intents WHERE sleeve = ? AND symbol = '9B0003' AND side = 'buy'`,
			sleeve).Scan(&shares); err != nil {
			t.Fatal(err)
		}
		return shares
	}
	if n := bought(l, "momentum"); n == 0 {
		t.Fatal("the adjusted momentum sleeve bought nothing")
	}
	for i, s := range base.Sleeves {
		got := adj.Sleeves[i]
		if s.ID == "momentum" {
			if got.Value >= s.Value {
				t.Errorf("momentum holds %v won adjusted, %v won in the base run", got.Value, s.Value)
			}
			continue
		}
		if s.ID == "dca" && got.Orders != s.Orders {
			t.Errorf("sleeve %s: %d orders adjusted, %d in the base run", s.ID, got.Orders, s.Orders)
		}
	}
}
