package trading

import "time"

// Strategy turns a snapshot into targets (docs/trading.md 2). Targets must be a pure function of the
// snapshot: the same function over stored data is a backtest, over live quotes paper or live trading.
// The engine quotes Symbols every tick, moves each target's symbol to its target through orders, and
// leaves the symbols no target names alone.
type Strategy interface {
	Name() string
	// Version goes up whenever the rules change, so signals of different rules stay apart.
	Version() int
	Symbols() []string
	Targets(s Snapshot) []Target
}

// Snapshot is what a strategy judges: the time, the quotes of its symbols the engine could read, and
// the bot's holdings by symbol in shares.
type Snapshot struct {
	Now      time.Time
	Quotes   map[string]Quote
	Holdings map[string]float64
}

// Target is where a strategy wants one symbol: Value shares (TargetQuantity, whole shares count) or a
// fraction 0..1 of the trading capital in the symbol's currency (TargetWeight). Evidence holds the
// indicator values it used, kept with the signal.
type Target struct {
	Symbol   string
	Kind     TargetKind
	Value    float64
	Evidence map[string]float64
}
