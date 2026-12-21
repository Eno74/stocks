package trading

import "math"

// The adjustment of new buys (docs/trading.md 13 '보정 훅'): an outside correction, later an AI score
// or an EWMA volatility forecast, may give a sleeve's decision a multiplier of the shares it buys new.
// It cannot raise a buy, sell, or touch a limit, the halt state or the market checks: an adjusted order
// goes through the same risk and quote book checks as any other. None is set by default (multiplier 1).

// The range of a multiplier: an answer outside it falls back to the strategy's rule.
const (
	AdjustMin = 0.5
	AdjustMax = 1.0
)

// Adjuster gives a sleeve's decision its adjustment of new buys. Adjust reads only s, the snapshot the
// sleeve's strategy decided on (it must not change it), and what the adjuster stored before: the engine
// calls it within its check and waits on nothing. The zero Adjustment adjusts nothing.
type Adjuster interface {
	Adjust(sleeve string, s Snapshot) Adjustment
}

// Adjustment is an adjuster's answer for one sleeve's decision: Multiplier of the shares its buy
// targets add (AdjustMin to AdjustMax), Source naming the adjuster and its version, and Key the signal
// the multiplier holds for (a month end, a forecast's date). The engine pins, per symbol, what the
// sleeve held when it first saw a key and multiplier, and applies the multiplier to the shares a target
// adds over that base until the key or the multiplier changes: split orders, fills and restarts then
// keep the adjusted target instead of creeping back to the strategy's.
type Adjustment struct {
	Multiplier float64
	Source     string
	Key        string
}

// AdjustRecord is the adjustment a decision record keeps: the multiplier applied (1 when the answer
// fell back to the rule), its source and key, the multiplier asked and why it fell back (no source, no
// key, not a number, out of range), and the base holding pinned for each symbol under the key.
type AdjustRecord struct {
	Multiplier float64            `json:"multiplier"`
	Source     string             `json:"source"`
	Key        string             `json:"key,omitempty"`
	Asked      float64            `json:"asked,omitempty"`
	Fallback   string             `json:"fallback,omitempty"`
	Pins       map[string]float64 `json:"pins,omitempty"`
}

// checkAdjustment is what the engine makes of an adjuster's answer a.
func checkAdjustment(a Adjustment) AdjustRecord {
	rec := AdjustRecord{Multiplier: 1, Source: a.Source, Key: a.Key}
	finite := !math.IsNaN(a.Multiplier) && !math.IsInf(a.Multiplier, 0)
	switch {
	case a.Source == "":
		rec.Fallback = "no_source"
	case a.Key == "":
		rec.Fallback = "no_key"
	case !finite:
		rec.Fallback = "not_a_number"
	case a.Multiplier < AdjustMin || a.Multiplier > AdjustMax:
		rec.Fallback = "out_of_range"
	default:
		rec.Multiplier = a.Multiplier
		return rec
	}
	if finite {
		rec.Asked = a.Multiplier
	}
	return rec
}

// cuts reports whether a applies a multiplier below 1.
func (a *AdjustRecord) cuts() bool { return a != nil && a.Fallback == "" && a.Multiplier < 1 }

// adjustPin is the base holding of a sleeve's symbol under an adjustment's key and multiplier.
type adjustPin struct {
	key        string
	multiplier float64
	base       float64
}

// adjustPinned is the shares a buy target of want shares of sleeve's symbol keeps under a, with held
// shares now: a's multiplier of the shares it adds over the base pinned in pins, which is held when a's
// key or multiplier is new to the symbol. A target that buys nothing, or an a that does not cut, is want.
func adjustPinned(pins map[sleeveSymbol]adjustPin, a *AdjustRecord, sleeve, symbol string, want, held float64) float64 {
	if !a.cuts() || want <= held {
		return want
	}
	key := sleeveSymbol{sleeve, symbol}
	pin, ok := pins[key]
	if !ok || pin.key != a.Key || pin.multiplier != a.Multiplier {
		pin = adjustPin{key: a.Key, multiplier: a.Multiplier, base: held}
		pins[key] = pin
	}
	return adjustShares(want, held, a.Multiplier, pin.base)
}

// adjustShares is the whole shares a buy target of want shares keeps under multiplier m of the shares
// it adds over base: never below held (the adjustment sells nothing) and never above want. A target
// that buys nothing (want at most held) is want.
func adjustShares(want, held, m, base float64) float64 {
	if want <= held || m >= 1 {
		return want
	}
	return math.Max(held, math.Min(want, base+math.Floor((want-base)*m)))
}
