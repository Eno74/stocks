package stocks

import (
	"context"
	"slices"
)

// Grade universe: the fixed comparison set of an account tracking fewer than gradeMinPeers symbols.
// Its tracked symbols are graded among the universe of their market (with the account's other symbols
// of that market) instead of each against its own past, so every factor with a cross-section (value,
// quality, revision and momentum) has a rank from the first day its inputs exist. The lists are the
// symbols of the grade backtest (#15): 122 domestic large caps and the S&P 100 (100), as listed in
// November 2026 (010620 and BK, which Toss no longer lists, are left out; later delistings stay until
// the list is edited). Sectors are not told apart. The candle, consensus and fundamentals collectors
// fetch them like tracked symbols; flows and events do not. The grades of accounts with gradeMinPeers
// or more symbols do not use it.

// gradeUniverseKR are the domestic large caps of the backtest.
var gradeUniverseKR = []string{
	"005930", "000660", "373220", "207940", "005380", "000270", "068270", "005490", "035420", "035720", "051910", "006400", "028260", "012330",
	"105560", "055550", "086790", "316140", "003670", "066570", "032830", "015760", "017670", "030200", "034730", "096770", "010950", "003550",
	"018260", "009150", "011200", "010130", "012450", "329180", "009540", "042660", "010140", "000810", "024110", "138040", "033780", "090430",
	"051900", "011170", "036570", "251270", "259960", "323410", "352820", "047050", "000100", "128940", "302440", "011070", "034020", "267250",
	"086280", "000720", "006800", "016360", "071050", "029780", "097950", "001040", "004020", "161390", "078930", "004990", "023530", "139480",
	"282330", "021240", "032640", "018880", "042700", "000880", "009830", "088350", "036460", "047810", "064350", "011780", "006260", "010120",
	"267260", "298040", "271560", "247540", "086520", "196170", "028300", "293490", "263750", "035900", "041510", "066970", "058470", "039030",
	"214150", "145020", "095340", "001450", "005830", "000150", "002790", "008770", "035250", "030000", "003490", "180640", "004170", "069960",
	"007070", "005940", "039490", "000120", "028050", "006360", "047040", "000210", "112610", "241560",
}

// gradeUniverseUS is the S&P 100 of the backtest.
var gradeUniverseUS = []string{
	"AAPL", "ABBV", "ABT", "ACN", "ADBE", "AIG", "AMD", "AMGN", "AMT", "AMZN", "AVGO", "AXP",
	"BA", "BAC", "BKNG", "BLK", "BMY", "BRK.B", "C", "CAT", "CHTR", "CL", "CMCSA", "COF",
	"COP", "COST", "CRM", "CSCO", "CVS", "CVX", "DE", "DHR", "DIS", "DUK", "EMR", "F",
	"FDX", "GD", "GE", "GILD", "GM", "GOOGL", "GS", "HD", "HON", "IBM", "INTC", "INTU",
	"ISRG", "JNJ", "JPM", "KHC", "KO", "LIN", "LLY", "LMT", "LOW", "MA", "MCD", "MDLZ",
	"MDT", "MET", "META", "MMM", "MO", "MRK", "MS", "MSFT", "NEE", "NFLX", "NKE", "NOW",
	"NVDA", "ORCL", "PEP", "PFE", "PG", "PM", "PYPL", "QCOM", "RTX", "SBUX", "SCHW", "SO",
	"SPG", "T", "TGT", "TMO", "TMUS", "TSLA", "TXN", "UNH", "UNP", "UPS", "USB", "V",
	"VZ", "WFC", "WMT", "XOM",
}

// gradeUniverses is the production universe by market; the server's universe is nil in tests.
var gradeUniverses = map[string][]string{"KR": gradeUniverseKR, "US": gradeUniverseUS}

// collectedSymbols is what the shared candle, consensus and fundamentals collectors fetch for market:
// every account's tracked symbols and the grade universe, sorted.
func (s *Server) collectedSymbols(ctx context.Context, market string) ([]string, error) {
	tracked, err := s.trackedSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	out := uniqueSymbols(append(tracked, s.universe[market]...))
	slices.Sort(out)
	return out, nil
}

// loadUniverse reads the stored series since from of the universe stocks of the markets of symbols
// (an account's tracked list), leaving out those symbols themselves; nil without a universe.
func (s *Server) loadUniverse(ctx context.Context, symbols []string, from string) ([]*gradeSeries, error) {
	markets := map[string]bool{}
	for _, sym := range symbols {
		markets[stockMarketOf(sym)] = true
	}
	var out []*gradeSeries
	for _, market := range []string{"KR", "US"} {
		if !markets[market] {
			continue
		}
		for _, sym := range s.universe[market] {
			if slices.Contains(symbols, sym) {
				continue
			}
			se, err := loadGradeSeries(ctx, s.db, sym, from)
			if err != nil {
				return nil, err
			}
			out = append(out, se)
		}
	}
	return out, nil
}

// gradeGroups are the sets scoreDay ranks together. Without universe series (gradeMinPeers or more
// tracked symbols, or no universe) it is the account's list, as before the universe; otherwise, per
// market, the account's symbols of that market with that market's universe, and inUniverse is true.
func gradeGroups(own, universe []*gradeSeries) (groups [][]*gradeSeries, inUniverse bool) {
	if len(universe) == 0 {
		return [][]*gradeSeries{own}, false
	}
	return marketGroups(own, universe), true
}

// marketGroups are own and universe split by market: each market's own series with that market's
// universe series; a market without own series has no group.
func marketGroups(own, universe []*gradeSeries) (groups [][]*gradeSeries) {
	for _, market := range []string{"KR", "US"} {
		var group []*gradeSeries
		for _, se := range own {
			if stockMarketOf(se.symbol) == market {
				group = append(group, se)
			}
		}
		if len(group) == 0 {
			continue
		}
		for _, se := range universe {
			if stockMarketOf(se.symbol) == market {
				group = append(group, se)
			}
		}
		groups = append(groups, group)
	}
	return groups
}

// scoreGroups scores day in every group and keeps the results of own, the account's (or a preview's)
// series. In a universe group a rank among the group is basis "universe" rather than "peers"; a group
// too small that day falls back to each symbol's own past ("history") as scoreDay does.
func scoreGroups(groups [][]*gradeSeries, inUniverse bool, own []*gradeSeries, day int) map[*gradeSeries]gradeResult {
	out := map[*gradeSeries]gradeResult{}
	for _, group := range groups {
		for se, r := range scoreDay(group, day) {
			if !slices.Contains(own, se) {
				continue
			}
			if inUniverse {
				r = asUniverse(r)
			}
			out[se] = r
		}
	}
	return out
}

// asUniverse relabels the peer ranks of a universe group's result.
func asUniverse(r gradeResult) gradeResult {
	if r.basis == "peers" {
		r.basis = "universe"
	}
	for k, f := range r.factors {
		if f.Basis != nil && *f.Basis == "peers" {
			r.factors[k].Basis = new("universe")
		}
	}
	return r
}
