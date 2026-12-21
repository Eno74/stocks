package trading

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// ModeFromEnv reads STOCKS_TRADING_MODE: off (or empty), paper and live. Any other value, mock among
// them, is an error, and the caller keeps trading off. Live is only the first lock of the live mode:
// LiveAckFromEnv is the second and the owner's AllowLive on the web the third (docs/trading.md 5).
func ModeFromEnv() (Mode, error) {
	switch v := strings.TrimSpace(os.Getenv("STOCKS_TRADING_MODE")); v {
	case "", string(ModeOff):
		return ModeOff, nil
	case string(ModePaper):
		return ModePaper, nil
	case string(ModeLive):
		return ModeLive, nil
	}
	return ModeOff, errors.New("STOCKS_TRADING_MODE must be off, paper or live")
}

// liveAckDays is how many days after its date a live acknowledgement lets the server start in live mode.
const liveAckDays = 30

// LiveAckFromEnv checks the second lock of the live mode: STOCKS_TRADING_LIVE_ACK holds the Seoul date
// (YYYY-MM-DD) on which the owner acknowledged that the server places real orders. The date must not be
// after now's and not more than liveAckDays before it: a server that starts later, from an old
// environment file on another machine for one, does not start in live mode until the owner writes a
// new date.
func LiveAckFromEnv(now time.Time) error {
	ack, err := time.ParseInLocation(shared.DateLayout, strings.TrimSpace(os.Getenv("STOCKS_TRADING_LIVE_ACK")), shared.Seoul)
	if err != nil {
		return errors.New("STOCKS_TRADING_LIVE_ACK is not a date (YYYY-MM-DD)")
	}
	y, m, d := now.In(shared.Seoul).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, shared.Seoul)
	if ack.After(today) || ack.Before(today.AddDate(0, 0, -liveAckDays)) {
		return fmt.Errorf("STOCKS_TRADING_LIVE_ACK is in the future or more than %d days old", liveAckDays)
	}
	return nil
}

// capEnv is the variable of a limit key's cap: STOCKS_TRADING_MAX_ and the key in upper case.
func capEnv(key string) string { return "STOCKS_TRADING_MAX_" + strings.ToUpper(key) }

var symbolRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.\-]{0,11}$`)

// The first sleeve mix (docs/trading.md 9), the owner's choice of 2026-12-20, and its defaults: each
// sleeve kind's symbols, the accumulation's day and installments, the stocks sleeve's rules, and each
// kind's position weight within its sleeve (one ETF may fill a sleeve; one stock at most 0.2 of the
// drift sleeve; in the stocks sleeve one share of a stock may cost up to what is left of the sleeve, so
// its strategy's own share of a pick is the cap, the owner's choice of 2026-12-21). The stocks sleeve
// joined the default mix with 0.10 out of the cash sleeve's weight (the owner's choice of 2026-12-21,
// after its backtest met the owner's bar).
const (
	defaultSleeves         = "dca:0.55,cash:0.15,momentum:0.15,drift:0.05,stocks:0.10"
	defaultDCASymbol       = "360750"        // TIGER 미국S&P500
	defaultCashSymbol      = "153130"        // KODEX 단기채권
	defaultMomentumSymbols = "069500,379800" // KODEX 200, KODEX 미국S&P500 (the wider list is an option, docs/trading.md 9)
	defaultDCADay          = 1
	defaultDCAMonths       = 12
	momentumMonths         = 12
	momentumTop            = 1
	driftHold              = 20
	driftEntry             = 2
	// The stocks sleeve: at most five stocks graded +1 or better, no entry for 30 days after an
	// adverse filing, from 7 days before a results release to 3 days after it.
	defaultStocksMax      = 5
	defaultStocksMinGrade = 1
	defaultStocksVetoDays = 30
	defaultStocksBefore   = 7
	defaultStocksAfter    = 3
	// The dual momentum's credit rule (docs/trading.md 9), off unless the owner sets the cut (0.5 stops
	// a pick's new buying at half its slot): its backtest did not meet the owner's bar. Stress is the
	// market weather's line (a high-yield spread above 5%) or a rise of a percentage point within a month.
	defaultCreditCut   = 0
	defaultCreditLevel = 5
	defaultCreditRise  = 1
	// The dual momentum's trend test (docs/trading.md 9), off unless the owner names it: a pick against
	// its 10-month moving average (Faber's), at most 12 months as the engine reads about 14 months of
	// closes (dailySpan).
	defaultMomentumMAMonths = 10
	maxMomentumMAMonths     = 12
)

// sp500Listings are the KRX listings among the sleeves' default and optional symbols whose index is the
// S&P 500 or lies mostly within it, by index (docs/trading.md 9): the account's S&P 500 exposure adds
// them up for the screen and the chat. No risk check reads it.
var sp500Listings = map[string]string{
	"360750": "S&P 500",    // TIGER 미국S&P500, the dca sleeve's
	"379800": "S&P 500",    // KODEX 미국S&P500, a momentum candidate
	"133690": "NASDAQ-100", // TIGER 미국나스닥100, a candidate of the wider momentum list
}

// Fund types of an ETF listing for the account tax comparison (docs/account-tax.md): a KRX equity
// fund's trading gain is not taxed, every other fund's is taxed as a dividend like its distributions.
const (
	fundDomesticEquity = "domestic_equity"
	fundForeignEquity  = "foreign_equity"
	fundBond           = "bond"
	fundCommodity      = "commodity"
)

// fundTypes are the fund types of the sleeves' default and optional symbols (docs/trading.md 9).
var fundTypes = map[string]string{
	"069500": fundDomesticEquity, // KODEX 200
	"396500": fundDomesticEquity, // TIGER 반도체TOP10
	"360750": fundForeignEquity,  // TIGER 미국S&P500
	"379800": fundForeignEquity,  // KODEX 미국S&P500
	"133690": fundForeignEquity,  // TIGER 미국나스닥100
	"195980": fundForeignEquity,  // PLUS 신흥국MSCI(합성 H)
	"153130": fundBond,           // KODEX 단기채권
	"453850": fundBond,           // ACE 미국30년국채액티브(H)
	"411060": fundCommodity,      // ACE KRX금현물
}

// overseasListings are the KRX ETFs among the sleeves' default and optional symbols whose holdings
// trade abroad (docs/trading.md 9): their premium alert takes the overseas limit (premium.go). An ETF
// not listed here takes the domestic one.
var overseasListings = map[string]bool{
	"360750": true, // TIGER 미국S&P500
	"379800": true, // KODEX 미국S&P500
	"133690": true, // TIGER 미국나스닥100
	"195980": true, // PLUS 신흥국MSCI(합성 H)
	"453850": true, // ACE 미국30년국채액티브(H)
}

var sleevePositionWeight = map[string]float64{"dca": 1, "cash": 1, "momentum": 1, "drift": 0.2, "stocks": 1}

// etfKinds are the sleeve kinds that hold ETFs (docs/trading.md 9): a KRX sale of theirs pays no
// transaction tax.
var etfKinds = map[string]bool{"dca": true, "cash": true, "momentum": true}

// splitList splits a variable's value by commas or spaces.
func splitList(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
}

// bookBPrefix starts the variables of book B's own settings (docs/trading.md 14).
const bookBPrefix = "STOCKS_TRADING_B_"

// bookBEnv reads a STOCKS_TRADING_* variable for book B: its STOCKS_TRADING_B_* twin when that is not
// empty, the variable itself otherwise, so book B differs from book A only where the owner says so.
func bookBEnv(name string) string {
	if v := os.Getenv(bookBPrefix + strings.TrimPrefix(name, "STOCKS_TRADING_")); strings.TrimSpace(v) != "" {
		return v
	}
	return os.Getenv(name)
}

// symbolsOf reads a symbol list from get's name, fallback when it is empty; ok is false when an entry
// is not a symbol.
func symbolsOf(get func(string) string, name, fallback string) ([]string, bool) {
	v := strings.TrimSpace(get(name))
	if v == "" {
		v = fallback
	}
	out := splitList(v)
	for _, s := range out {
		if !symbolRe.MatchString(s) {
			return nil, false
		}
	}
	return out, true
}

// floatOf reads a number in lo..hi from get's name, fallback when it is empty.
func floatOf(get func(string) string, name string, fallback, lo, hi float64) (float64, bool) {
	v := strings.TrimSpace(get(name))
	if v == "" {
		return fallback, true
	}
	f, err := strconv.ParseFloat(v, 64)
	return f, err == nil && f >= lo && f <= hi
}

// intOf reads a whole number in lo..hi from get's name, fallback when it is empty.
func intOf(get func(string) string, name string, fallback, lo, hi int) (int, bool) {
	v := strings.TrimSpace(get(name))
	if v == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(v)
	return n, err == nil && n >= lo && n <= hi
}

// envFloat and envInt read the environment as floatOf and intOf do.
func envFloat(name string, fallback, lo, hi float64) (float64, bool) {
	return floatOf(os.Getenv, name, fallback, lo, hi)
}

func envInt(name string, fallback, lo, hi int) (int, bool) {
	return intOf(os.Getenv, name, fallback, lo, hi)
}

// sleevesFromEnv reads the sleeve mix: STOCKS_TRADING_SLEEVES lists kind:weight[:position_weight]
// (kinds dca, cash, momentum, drift, stocks; default defaultSleeves), and each kind's own variables.
// watch are the owner's watchlist symbols, the stocks sleeve's candidates unless
// STOCKS_TRADING_STOCKS_SYMBOLS names them. A list that does not read runs no sleeve; a kind whose
// variables do not read is left out. Either is a problem named by variable.
func sleevesFromEnv(watch []string) ([]Sleeve, []string) {
	return sleevesFrom(os.Getenv("STOCKS_TRADING_SLEEVES"), watch, os.Getenv)
}

// sleevesFrom reads the sleeve mix raw (kind:weight[:position_weight] entries, empty: defaultSleeves)
// as sleevesFromEnv does, each kind's variables through get.
func sleevesFrom(raw string, watch []string, get func(string) string) ([]Sleeve, []string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = defaultSleeves
	}
	var sleeves []Sleeve
	var problems []string
	for _, entry := range splitList(raw) {
		parts := strings.Split(entry, ":")
		pw, known := sleevePositionWeight[parts[0]]
		if !known || len(parts) < 2 || len(parts) > 3 {
			return nil, []string{"STOCKS_TRADING_SLEEVES is not a list of kind:weight[:position_weight]: no sleeve runs"}
		}
		weight, err := strconv.ParseFloat(parts[1], 64)
		if err == nil && len(parts) == 3 {
			pw, err = strconv.ParseFloat(parts[2], 64)
		}
		if err != nil || !(pw > 0) {
			return nil, []string{"STOCKS_TRADING_SLEEVES is not a list of kind:weight[:position_weight]: no sleeve runs"}
		}
		s := Sleeve{ID: parts[0], Weight: weight, PositionWeight: pw}
		var ok bool
		var symbols []string
		switch s.ID {
		case "dca":
			a := Accumulate{}
			if symbols, ok = symbolsOf(get, "STOCKS_TRADING_DCA_SYMBOL", defaultDCASymbol); !ok || len(symbols) != 1 {
				problems = append(problems, "STOCKS_TRADING_DCA_SYMBOL is not one symbol: the dca sleeve is left out")
				continue
			}
			a.Symbol = symbols[0]
			if a.Day, ok = intOf(get, "STOCKS_TRADING_DCA_DAY", defaultDCADay, 1, 31); !ok {
				problems = append(problems, "STOCKS_TRADING_DCA_DAY is not a day 1 to 31: the dca sleeve is left out")
				continue
			}
			if a.Months, ok = intOf(get, "STOCKS_TRADING_DCA_MONTHS", defaultDCAMonths, 1, 120); !ok {
				problems = append(problems, "STOCKS_TRADING_DCA_MONTHS is not 1 to 120: the dca sleeve is left out")
				continue
			}
			if v := get("STOCKS_TRADING_DCA_START"); strings.TrimSpace(v) != "" {
				if a.Start, err = parseYearMonth(v); err != nil {
					problems = append(problems, "STOCKS_TRADING_DCA_START is not YYYY-MM: the dca sleeve is left out")
					continue
				}
			}
			s.Strategy = a
		case "cash":
			if symbols, ok = symbolsOf(get, "STOCKS_TRADING_CASH_SYMBOL", defaultCashSymbol); !ok || len(symbols) != 1 {
				problems = append(problems, "STOCKS_TRADING_CASH_SYMBOL is not one symbol: the cash sleeve is left out")
				continue
			}
			s.Strategy, s.Sweep = Park{Symbol: symbols[0]}, true
		case "momentum":
			if symbols, ok = symbolsOf(get, "STOCKS_TRADING_MOMENTUM_SYMBOLS", defaultMomentumSymbols); !ok || len(symbols) == 0 {
				problems = append(problems, "STOCKS_TRADING_MOMENTUM_SYMBOLS is not a symbol list: the momentum sleeve is left out")
				continue
			}
			cash, ok := symbolsOf(get, "STOCKS_TRADING_CASH_SYMBOL", defaultCashSymbol)
			if !ok || len(cash) != 1 {
				problems = append(problems, "STOCKS_TRADING_CASH_SYMBOL is not one symbol: the momentum sleeve is left out")
				continue
			}
			if slices.Contains(symbols, cash[0]) {
				problems = append(problems, "STOCKS_TRADING_MOMENTUM_SYMBOLS names the cash symbol: the momentum sleeve is left out")
				continue
			}
			top, ok := intOf(get, "STOCKS_TRADING_MOMENTUM_TOP", min(momentumTop, len(symbols)), 1, len(symbols))
			if !ok {
				problems = append(problems, "STOCKS_TRADING_MOMENTUM_TOP is not 1 to the number of candidates: the momentum sleeve is left out")
				continue
			}
			m := DualMomentum{Candidates: symbols, Cash: cash[0], Months: momentumMonths, Top: top}
			for _, v := range []struct {
				name             string
				to               *float64
				fallback, lo, hi float64
			}{
				{"STOCKS_TRADING_MOMENTUM_CREDIT_CUT", &m.Credit.Cut, defaultCreditCut, 0, 1},
				{"STOCKS_TRADING_MOMENTUM_CREDIT_LEVEL", &m.Credit.Level, defaultCreditLevel, 0, 100},
				{"STOCKS_TRADING_MOMENTUM_CREDIT_RISE", &m.Credit.Rise, defaultCreditRise, 0, 100},
			} {
				if *v.to, ok = floatOf(get, v.name, v.fallback, v.lo, v.hi); !ok {
					problems = append(problems, fmt.Sprintf("%s is not %g to %g: the momentum sleeve is left out", v.name, v.lo, v.hi))
					break
				}
			}
			if !ok {
				continue
			}
			switch filter := strings.TrimSpace(get("STOCKS_TRADING_MOMENTUM_FILTER")); filter {
			case "", "cash":
			case "ma", "both":
				m.Trend.Both = filter == "both"
				if m.Trend.Months, ok = intOf(get, "STOCKS_TRADING_MOMENTUM_MA_MONTHS", defaultMomentumMAMonths, 2, maxMomentumMAMonths); !ok {
					problems = append(problems, fmt.Sprintf("STOCKS_TRADING_MOMENTUM_MA_MONTHS is not 2 to %d: the momentum sleeve is left out",
						maxMomentumMAMonths))
					continue
				}
			default:
				problems = append(problems, "STOCKS_TRADING_MOMENTUM_FILTER is not cash, ma or both: the momentum sleeve is left out")
				continue
			}
			s.Strategy = m
		case "drift":
			if symbols, ok = symbolsOf(get, "STOCKS_TRADING_DRIFT_SYMBOLS", ""); !ok {
				problems = append(problems, "STOCKS_TRADING_DRIFT_SYMBOLS is not a symbol list: the drift sleeve is left out")
				continue
			}
			s.Strategy = EarningsDrift{Candidates: symbols, Hold: driftHold, Entry: driftEntry}
		case "stocks":
			if symbols, ok = symbolsOf(get, "STOCKS_TRADING_STOCKS_SYMBOLS", ""); !ok {
				problems = append(problems, "STOCKS_TRADING_STOCKS_SYMBOLS is not a symbol list: the stocks sleeve is left out")
				continue
			}
			j := Stocks{}
			switch source := strings.TrimSpace(get("STOCKS_TRADING_STOCKS_UNIVERSE")); source {
			case "watchlist":
				if len(symbols) == 0 {
					symbols = watch
				}
				j.Candidates = symbols
			case "", "rule":
				rule := &UniverseRule{}
				if rule.Size, ok = intOf(get, "STOCKS_TRADING_STOCKS_UNIVERSE_SIZE", defaultUniverseSize, 1, 50); !ok {
					problems = append(problems, "STOCKS_TRADING_STOCKS_UNIVERSE_SIZE is not 1 to 50: the stocks sleeve is left out")
					continue
				}
				if rule.MinTurnover, ok = floatOf(get, "STOCKS_TRADING_STOCKS_MIN_TURNOVER", defaultUniverseTurnover, 0, 1e15); !ok {
					problems = append(problems, "STOCKS_TRADING_STOCKS_MIN_TURNOVER is not a won amount: the stocks sleeve is left out")
					continue
				}
				switch review := strings.TrimSpace(get("STOCKS_TRADING_STOCKS_REVIEW")); review {
				case "", "on":
					rule.Review = true
				case "off":
				default:
					problems = append(problems, "STOCKS_TRADING_STOCKS_REVIEW is not on or off: the stocks sleeve is left out")
					continue
				}
				if len(symbols) > 0 {
					problems = append(problems, "STOCKS_TRADING_STOCKS_SYMBOLS is not read while STOCKS_TRADING_STOCKS_UNIVERSE is rule")
				}
				j.Pool = rule
			default:
				problems = append(problems, "STOCKS_TRADING_STOCKS_UNIVERSE is not watchlist or rule: the stocks sleeve is left out")
				continue
			}
			for _, v := range []struct {
				name             string
				to               *int
				fallback, lo, hi int
			}{
				{"STOCKS_TRADING_STOCKS_MAX", &j.Max, defaultStocksMax, 1, 20},
				{"STOCKS_TRADING_STOCKS_MIN_GRADE", &j.MinGrade, defaultStocksMinGrade, -2, 2},
				{"STOCKS_TRADING_STOCKS_VETO_DAYS", &j.VetoDays, defaultStocksVetoDays, 0, 365},
				{"STOCKS_TRADING_STOCKS_EARNINGS_BEFORE", &j.Before, defaultStocksBefore, 0, 30},
				{"STOCKS_TRADING_STOCKS_EARNINGS_AFTER", &j.After, defaultStocksAfter, 0, 30},
			} {
				if *v.to, ok = intOf(get, v.name, v.fallback, v.lo, v.hi); !ok {
					problems = append(problems, fmt.Sprintf("%s is not %d to %d: the stocks sleeve is left out", v.name, v.lo, v.hi))
					break
				}
			}
			if !ok {
				continue
			}
			s.Strategy = j
		}
		sleeves = append(sleeves, s)
	}
	if err := checkSleeves(sleeves); err != nil {
		return nil, []string{"STOCKS_TRADING_SLEEVES does not give unique kinds with weights 0 to 1 adding up to at most 1 " +
			"and position weights 0 to 1: no sleeve runs"}
	}
	return sleeves, problems
}

// BacktestSleeves are the sleeves a backtest of strategy runs (docs/trading.md 11): "all" is the mix
// STOCKS_TRADING_SLEEVES configures (or the default), a kind (dca, cash, momentum, drift, stocks)
// that sleeve alone with the whole capital. Each kind reads its own variables as the server does, watch
// being the watchlist the stocks sleeve's candidates default to; problems are named by variable.
func BacktestSleeves(strategy string, watch []string) ([]Sleeve, []string, error) {
	var sleeves []Sleeve
	var problems []string
	switch _, kind := sleevePositionWeight[strategy]; {
	case strategy == "all":
		sleeves, problems = sleevesFromEnv(watch)
	case kind:
		sleeves, problems = sleevesFrom(strategy+":1", watch, os.Getenv)
	default:
		return nil, nil, fmt.Errorf("%w: strategy %q is not all, dca, cash, momentum, drift or stocks", ErrBacktest, strategy)
	}
	if len(sleeves) == 0 {
		return nil, problems, fmt.Errorf("%w: no sleeve runs", ErrBacktest)
	}
	return sleeves, problems, nil
}

// PricePools sets the share price limit of each stocks sleeve whose candidates a rule picks: the most
// one stock may be of the sleeve at capital won of trading capital (the sleeve's weight of it, times its
// position weight), so a picked stock is one whose share the sleeve can buy when enough of it is left
// (the strategy checks what is left at each buy; the pick is shared by the books).
func PricePools(sleeves []Sleeve, capital float64) {
	for i, s := range sleeves {
		j, ok := s.Strategy.(Stocks)
		if !ok || j.Pool == nil {
			continue
		}
		rule := *j.Pool
		rule.MaxPrice = math.Floor(capital * s.Weight * s.PositionWeight)
		j.Pool = &rule
		sleeves[i].Strategy = j
	}
}

// poolCapital is the trading capital a rule's share price limit is measured on: the capital cap, else
// the paper default.
func poolCapital(caps map[string]float64) float64 {
	if c, ok := caps[LimitCapitalKRW]; ok {
		return c
	}
	return PaperDefaults[LimitCapitalKRW]
}

// ETFSymbols are the symbols of the sleeves of ETF kinds: a backtest charges no KRX transaction tax on
// their sales.
func ETFSymbols(sleeves []Sleeve) []string {
	var out []string
	for _, s := range sleeves {
		if etfKinds[s.ID] && s.Strategy != nil {
			out = append(out, s.Strategy.Symbols()...)
		}
	}
	return out
}

// KeepCandidates leaves the stocks sleeve of sleeves only the candidates keep accepts, and reports
// how many it left out.
func KeepCandidates(sleeves []Sleeve, keep func(symbol string) bool) int {
	left := 0
	for i, s := range sleeves {
		j, ok := s.Strategy.(Stocks)
		if !ok {
			continue
		}
		var kept []string
		for _, c := range j.Candidates {
			if keep(c) {
				kept = append(kept, c)
			}
		}
		left += len(j.Candidates) - len(kept)
		j.Candidates = kept
		sleeves[i].Strategy = j
	}
	return left
}

// FilingSymbols are the symbols whose stored filings the strategies of sleeves veto entries on (the
// stocks sleeve's candidates), sorted: what the filings collection must keep fresh for them.
func FilingSymbols(sleeves []Sleeve) []string {
	var out []string
	for _, s := range sleeves {
		if j, ok := s.Strategy.(Stocks); ok {
			out = append(out, j.Candidates...)
		}
	}
	sort.Strings(out)
	return out
}

// EarningsSymbols are the candidates of the earnings drift sleeves, sorted: the symbols whose estimates
// the server stores before each release and whose reports it fetches after it.
func EarningsSymbols(sleeves []Sleeve) []string {
	var out []string
	for _, s := range sleeves {
		if d, ok := s.Strategy.(EarningsDrift); ok {
			out = append(out, d.Candidates...)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// OverseasListings are the symbols of overseasListings among symbols, in their order: the page follows
// their listed shares as a fund flow (stocks WatchETFFlows). No check reads it.
func OverseasListings(symbols []string) []string {
	var out []string
	for _, s := range symbols {
		if overseasListings[s] {
			out = append(out, s)
		}
	}
	return out
}

// SleeveSymbols are the symbols the strategies of sleeves read, sorted: what the daily collection must
// cover for them.
func SleeveSymbols(sleeves []Sleeve) []string {
	set := map[string]bool{}
	for _, s := range sleeves {
		if s.Strategy != nil {
			for _, symbol := range s.Strategy.Symbols() {
				set[symbol] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// ConfigFromEnv reads the caps of the risk limits (capEnv of each key, docs/trading.md 5), the symbols
// the bot may trade (STOCKS_TRADING_SYMBOLS, split by commas or spaces) and the sleeve mix
// (sleevesFromEnv, with the owner's watchlist watch). An empty cap is unset; one that is not a
// non-negative number stays unset too, and an entry that is not a symbol is skipped. Each is a problem,
// named by variable only, as is a symbol the sleeves read that the bot may not trade; the stocks
// sleeve leaves such candidates out instead of deciding on them. The thresholds of the data and market
// checks are GuardFromEnv's, the retention of the decision ledger DecisionRetentionFromEnv's, and
// EnvHash the hash of the STOCKS_TRADING_* environment its records name. Quotes, the USD/KRW rate, the
// daily closes, the earnings, the grades, the notices and the readers of the market checks are the
// caller's.
func ConfigFromEnv(watch []string) (Config, []string) {
	cfg := Config{Caps: map[string]float64{}, Universe: map[string]bool{}, SP500: sp500Listings, Funds: fundTypes,
		EnvHash: envHash(os.Environ())}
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
	for _, s := range splitList(os.Getenv("STOCKS_TRADING_SYMBOLS")) {
		if symbolRe.MatchString(s) {
			cfg.Universe[s] = true
		} else {
			skipped++
		}
	}
	if skipped > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS: %d entries are not symbols and are skipped", skipped))
	}
	sleeves, more := sleevesFromEnv(watch)
	cfg.Sleeves, problems = sleeves, append(problems, more...)
	guard, more := GuardFromEnv()
	cfg.Guard, problems = guard, append(problems, more...)
	retention, more := DecisionRetentionFromEnv()
	cfg.Decisions, problems = retention, append(problems, more...)
	stop, more := BrokerStopFromEnv()
	cfg.Stop, problems = stop, append(problems, more...)
	cash, more := DollarCashFromEnv()
	cfg.Dollars, problems = cash, append(problems, more...)
	if n := KeepCandidates(sleeves, func(c string) bool { return cfg.Universe[c] }); n > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS lacks %d candidates of the stocks sleeve: they are left out", n))
	}
	PricePools(sleeves, poolCapital(cfg.Caps))
	outside := 0
	for _, s := range SleeveSymbols(sleeves) {
		if !cfg.Universe[s] {
			outside++
		}
	}
	if outside > 0 {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_SYMBOLS lacks %d symbols the sleeves read: their orders are refused", outside))
	}
	return cfg, problems
}
