package trading

import (
	"errors"
	"fmt"
)

// Risk limit keys (trading_limits.key, docs/trading.md 5). The capital is one won amount: dollar
// orders and holdings count in won at the USD/KRW rate. Fractions are of the capital of the account or
// the sleeve the limits are for.
const (
	LimitCapitalKRW     = "capital_krw"      // most the bot may have invested, won
	LimitOrderAmountKRW = "order_amount_krw" // most one order may be worth, won
	LimitPositionWeight = "position_weight"  // most one symbol may be of the capital, fraction
	LimitPriceBand      = "price_band"       // most a limit price may be off the last trade, fraction
	LimitDailyLoss      = "daily_loss"       // the trading day's loss (realized and unrealized) that reduces, fraction of capital
	LimitDrawdown       = "drawdown"         // loss from the peak that halts, fraction of capital
	LimitDailyOrders    = "daily_orders"     // most orders a trading day, count
	LimitCooldownMin    = "cooldown_min"     // least minutes between orders of one symbol
	LimitQuoteAgeSec    = "quote_age_sec"    // oldest a decision's quote may be, seconds
	LimitMarketOrders   = "market_orders"    // 1 allows market orders, 0 forbids them
	LimitWindowOpenMin  = "window_open_min"  // minutes after the session opens before orders start
	LimitWindowCloseMin = "window_close_min" // minutes before the session closes when orders stop
)

// limitKeys lists every limit key and whether a larger value tightens it (a wait or a window margin);
// for the others a smaller value does.
var limitKeys = map[string]bool{
	LimitCapitalKRW: false, LimitOrderAmountKRW: false, LimitPositionWeight: false, LimitPriceBand: false,
	LimitDailyLoss: false, LimitDrawdown: false, LimitDailyOrders: false, LimitCooldownMin: true,
	LimitQuoteAgeSec: false, LimitMarketOrders: false, LimitWindowOpenMin: true, LimitWindowCloseMin: true,
}

// PaperDefaults are the limits of the paper mode for the keys without a STOCKS_TRADING_MAX_* cap
// (docs/trading.md 5): the owner's paper capital of 5,000,000 won, one order at most 10% of it, and the
// values the auto-trading report proposed, except the position weight: 0.6 lets the accumulation
// sleeve (55%) hold its one ETF, and each sleeve sets its own (Sleeve.PositionWeight; 0.2 for the
// sleeve of single stocks). One window margin serves both markets, so its close is the larger of the
// proposals (15 minutes: KRX stops at 15:05, NYSE at 15:45).
var PaperDefaults = map[string]float64{
	LimitCapitalKRW: 5_000_000, LimitOrderAmountKRW: 500_000, LimitPositionWeight: 0.6, LimitPriceBand: 0.02,
	LimitDailyLoss: 0.02, LimitDrawdown: 0.08, LimitDailyOrders: 20, LimitCooldownMin: 30, LimitQuoteAgeSec: 10,
	LimitMarketOrders: 0, LimitWindowOpenMin: 5, LimitWindowCloseMin: 15,
}

// ErrLimit refuses a limit the web may not save: an unknown key, a key without a cap or default, or a
// value looser than the cap.
var ErrLimit = errors.New("trading: limit is unknown, unset or looser than its cap")

// Limits are the risk limits in force by key. A missing key is unset, and every check that needs it
// fails: without caps or defaults, no order passes.
type Limits map[string]float64

// ResolveLimits is the account's limits. A key with a cap (caps: the STOCKS_TRADING_MAX_* values; for a
// key a larger value tightens, the least value the web may save) takes the account's trading_limits row
// of it among saved only when the row is tighter. A key without a cap takes its row, or else its
// default (defaults: PaperDefaults in the paper mode, nil otherwise), in either direction. A key with
// neither stays unset whatever its row. Unknown keys and sleeve rows are dropped.
func ResolveLimits(caps, defaults map[string]float64, saved []Limit) Limits {
	lim := Limits{}
	for key, v := range defaults {
		if _, ok := limitKeys[key]; ok {
			lim[key] = v
		}
	}
	for _, row := range saved {
		if _, ok := lim[row.Key]; ok && row.Sleeve == "" {
			lim[row.Key] = row.Value
		}
	}
	for key, v := range caps {
		if _, ok := limitKeys[key]; ok {
			lim[key] = v
		}
	}
	for _, row := range saved {
		if bound, ok := caps[row.Key]; ok && row.Sleeve == "" && tighter(row.Key, row.Value, bound) {
			if _, known := limitKeys[row.Key]; known {
				lim[row.Key] = row.Value
			}
		}
	}
	return lim
}

// SleeveLimits are the limits of a sleeve's own check (docs/trading.md 5): the account's with the
// capital scaled by the sleeve's weight and, when positionWeight is above 0, the sleeve's own position
// weight in place of the account's (either way: the account's check still bounds the symbol across
// sleeves), each tightened by the sleeve's trading_limits row among saved. A row never loosens what
// the sleeve inherits, and a key the account lacks stays unset.
func SleeveLimits(account Limits, sleeve string, weight, positionWeight float64, saved []Limit) Limits {
	lim := make(Limits, len(account))
	for key, v := range account {
		lim[key] = v
	}
	if capital, ok := lim[LimitCapitalKRW]; ok {
		lim[LimitCapitalKRW] = capital * weight
	}
	if _, ok := lim[LimitPositionWeight]; ok && positionWeight > 0 {
		lim[LimitPositionWeight] = positionWeight
	}
	for _, row := range saved {
		if bound, ok := lim[row.Key]; ok && row.Sleeve == sleeve && tighter(row.Key, row.Value, bound) {
			lim[row.Key] = row.Value
		}
	}
	return lim
}

func tighter(key string, value, than float64) bool {
	if limitKeys[key] {
		return value > than
	}
	return value < than
}

// CheckLimit reports whether the web may save value for key as the account's limit (docs/trading.md
// 5): under a cap only a value no looser than it, without a cap any value when the key has a default.
// Wrapped ErrLimit otherwise.
func CheckLimit(key string, value float64, caps, defaults map[string]float64) error {
	if _, ok := limitKeys[key]; !ok {
		return fmt.Errorf("%w: unknown key %q", ErrLimit, key)
	}
	if value < 0 {
		return fmt.Errorf("%w: %s %v is negative", ErrLimit, key, value)
	}
	bound, ok := caps[key]
	if !ok {
		if _, ok := defaults[key]; !ok {
			return fmt.Errorf("%w: %s has no cap or default", ErrLimit, key)
		}
		return nil
	}
	if value != bound && !tighter(key, value, bound) {
		return fmt.Errorf("%w: %s %v against cap %v", ErrLimit, key, value, bound)
	}
	return nil
}
