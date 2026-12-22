package trading

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Rebalance is how a backtest resets the sleeves' capitals to their weights of the account's equity
// (docs/trading.md 11). Off (the zero value) keeps each sleeve's capital at its weight of the starting
// capital, as the engine does: realized profit then rests in won and a price move never trades.
//
// When a reset is due, every sleeve's capital becomes its weight of the account's equity at that tick
// (its holdings at the tick's prices plus the won it rests in), and the cost its strategy budgets
// against becomes the market value of its holdings. Monthly resets at the first trading day of each
// month after the first, and a sleeve holding more than its new capital sells each holding down in
// proportion. Grow resets as monthly but never sells: a sleeve holding more counts its holdings at its
// new capital. Abs and Rel reset (as monthly, selling) on the first trading day a sleeve's share of
// the equity is more than Band off its weight: Band in points of the equity for Abs, a fraction of the
// weight for Rel.
//
// Yearly is not one of these resets but the compounding book as the engine runs it (compound.go): each
// sleeve reinvests what it realizes, and the first trading day of a year moves won between the sleeves
// to their weights of the equity.
type Rebalance struct {
	Mode string // "" (off), RebalanceMonthly, RebalanceGrow, RebalanceAbs, RebalanceRel or RebalanceYearly
	Band float64
}

const (
	RebalanceMonthly = "monthly"
	RebalanceGrow    = "grow"
	RebalanceAbs     = "abs"
	RebalanceRel     = "rel"
	RebalanceYearly  = "yearly"
)

// ParseRebalance reads off (or ""), monthly, grow, yearly, abs:<points of the equity, 0 to 1> or
// rel:<fraction of the weight, 0 to 1>.
func ParseRebalance(v string) (Rebalance, error) {
	v = strings.TrimSpace(v)
	switch v {
	case "", "off":
		return Rebalance{}, nil
	case RebalanceMonthly, RebalanceGrow, RebalanceYearly:
		return Rebalance{Mode: v}, nil
	}
	mode, band, ok := strings.Cut(v, ":")
	if ok && (mode == RebalanceAbs || mode == RebalanceRel) {
		if f, err := strconv.ParseFloat(band, 64); err == nil && f > 0 && f < 1 {
			return Rebalance{Mode: mode, Band: f}, nil
		}
	}
	return Rebalance{}, fmt.Errorf("rebalance %q: want off, monthly, grow, yearly, abs:<0..1> or rel:<0..1>", v)
}

func (r Rebalance) String() string {
	switch r.Mode {
	case "":
		return "off"
	case RebalanceAbs, RebalanceRel:
		return r.Mode + ":" + strconv.FormatFloat(r.Band, 'f', -1, 64)
	}
	return r.Mode
}

// due reports whether the sleeves' shares of the equity (nav over equity) call for a reset under a
// band rule, and whether a new month does under the monthly ones.
func (r Rebalance) due(newMonth bool, weights, navs []float64, equity float64) bool {
	switch r.Mode {
	case RebalanceMonthly, RebalanceGrow:
		return newMonth
	case RebalanceAbs, RebalanceRel:
		if !(equity > 0) {
			return false
		}
		for i, w := range weights {
			band := r.Band
			if r.Mode == RebalanceRel {
				band *= w
			}
			if math.Abs(navs[i]/equity-w) > band {
				return true
			}
		}
	}
	return false
}
