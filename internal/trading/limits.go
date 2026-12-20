package trading

import (
	"errors"
	"fmt"
)

// Risk limit keys (trading_limits.key, docs/trading.md 5). Amounts are in the currency the key names;
// fractions are of the capital in the order's currency (LimitCapitalKRW or LimitCapitalUSD).
const (
	LimitCapitalKRW     = "capital_krw"      // most the bot may have invested, KRW
	LimitCapitalUSD     = "capital_usd"      // the same in USD
	LimitOrderAmountKRW = "order_amount_krw" // most one order may be worth, KRW
	LimitOrderAmountUSD = "order_amount_usd" // the same in USD
	LimitPositionWeight = "position_weight"  // most one symbol may be of the capital, fraction
	LimitPriceBand      = "price_band"       // most a limit price may be off the last trade, fraction
	LimitDailyLoss      = "daily_loss"       // today's loss (realized and unrealized) that reduces, fraction of capital
	LimitDrawdown       = "drawdown"         // loss from the peak that halts, fraction of capital
	LimitDailyOrders    = "daily_orders"     // most orders a day, count
	LimitCooldownMin    = "cooldown_min"     // least minutes between orders of one symbol
	LimitQuoteAgeSec    = "quote_age_sec"    // oldest a decision's quote may be, seconds
	LimitMarketOrders   = "market_orders"    // 1 allows market orders, 0 forbids them
	LimitWindowOpenMin  = "window_open_min"  // minutes after the session opens before orders start
	LimitWindowCloseMin = "window_close_min" // minutes before the session closes when orders stop
)

// limitKeys lists every limit key and whether a larger value tightens it (a wait or a window margin);
// for the others a smaller value does.
var limitKeys = map[string]bool{
	LimitCapitalKRW: false, LimitCapitalUSD: false, LimitOrderAmountKRW: false, LimitOrderAmountUSD: false,
	LimitPositionWeight: false, LimitPriceBand: false, LimitDailyLoss: false, LimitDrawdown: false,
	LimitDailyOrders: false, LimitCooldownMin: true, LimitQuoteAgeSec: false, LimitMarketOrders: false,
	LimitWindowOpenMin: true, LimitWindowCloseMin: true,
}

// ErrLimit refuses a limit the web may not save: an unknown key, a key without a cap, or a value
// looser than the cap.
var ErrLimit = errors.New("trading: limit is unknown, uncapped or looser than its cap")

// Limits are the risk limits in force by key. A missing key is unset, and every check that needs it
// fails: until the owner sets the caps, no order passes.
type Limits map[string]float64

// ResolveLimits combines caps, the STOCKS_TRADING_MAX_* values by key (for a key a larger value
// tightens, the least value the web may save), with saved, the trading_limits rows. A key without a
// cap stays unset whatever its row; a row replaces its cap only when it is tighter. Unknown keys are
// dropped.
func ResolveLimits(caps map[string]float64, saved []Limit) Limits {
	lim := Limits{}
	for key, v := range caps {
		if _, ok := limitKeys[key]; ok {
			lim[key] = v
		}
	}
	for _, row := range saved {
		if bound, ok := lim[row.Key]; ok && tighter(row.Key, row.Value, bound) {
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

// CheckLimit reports whether the web may save value for key under caps (docs/trading.md 5: the web
// only tightens): a known key with a cap and a value no looser than it. Wrapped ErrLimit otherwise.
func CheckLimit(key string, value float64, caps map[string]float64) error {
	if _, ok := limitKeys[key]; !ok {
		return fmt.Errorf("%w: unknown key %q", ErrLimit, key)
	}
	bound, ok := caps[key]
	if !ok {
		return fmt.Errorf("%w: %s has no cap", ErrLimit, key)
	}
	if value < 0 || value != bound && !tighter(key, value, bound) {
		return fmt.Errorf("%w: %s %v against cap %v", ErrLimit, key, value, bound)
	}
	return nil
}

func capitalKey(currency string) string {
	if currency == "USD" {
		return LimitCapitalUSD
	}
	return LimitCapitalKRW
}

func orderAmountKey(currency string) string {
	if currency == "USD" {
		return LimitOrderAmountUSD
	}
	return LimitOrderAmountKRW
}
