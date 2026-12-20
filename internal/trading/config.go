package trading

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ModeFromEnv reads STOCKS_TRADING_MODE: off (or empty) and paper are the modes this build runs. Any
// other value, mock and live among them, is an error, and the caller keeps trading off.
func ModeFromEnv() (Mode, error) {
	switch v := strings.TrimSpace(os.Getenv("STOCKS_TRADING_MODE")); v {
	case "", string(ModeOff):
		return ModeOff, nil
	case string(ModePaper):
		return ModePaper, nil
	}
	return ModeOff, errors.New("STOCKS_TRADING_MODE must be off or paper")
}

// capEnv is the variable of a limit key's cap: STOCKS_TRADING_MAX_ and the key in upper case.
func capEnv(key string) string { return "STOCKS_TRADING_MAX_" + strings.ToUpper(key) }

var symbolRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.\-]{0,11}$`)

// ConfigFromEnv reads the caps of the risk limits (capEnv of each key, docs/trading.md 5) and the
// symbols the bot may trade (STOCKS_TRADING_SYMBOLS, split by commas or spaces). An empty cap is unset;
// one that is not a non-negative number stays unset too, and an entry that is not a symbol is skipped.
// Either is a problem, named by variable only. Quotes, the USD/KRW rate and the sleeves are the
// caller's.
func ConfigFromEnv() (Config, []string) {
	cfg := Config{Caps: map[string]float64{}, Universe: map[string]bool{}}
	var problems []string
	keys := make([]string, 0, len(limitKeys))
	for key := range limitKeys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		raw := strings.TrimSpace(os.Getenv(capEnv(key)))
		if raw == "" {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(v >= 0) || math.IsInf(v, 0) {
			problems = append(problems, capEnv(key)+" is not a non-negative number: that limit is unset")
			continue
		}
		cfg.Caps[key] = v
	}
	skipped := 0
	for _, s := range strings.FieldsFunc(os.Getenv("STOCKS_TRADING_SYMBOLS"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if symbolRe.MatchString(s) {
			cfg.Universe[s] = true
		} else {
			skipped++
		}
	}
	if skipped > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS: %d entries are not symbols and are skipped", skipped))
	}
	return cfg, problems
}
