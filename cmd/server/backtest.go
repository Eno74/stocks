package main

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// strategyBacktest reports whether the backtest arguments ask for the strategies' backtest
// (-strategy) rather than the grade backtest.
func strategyBacktest(args []string) bool {
	for _, a := range args {
		name := strings.TrimLeft(a, "-")
		if strings.HasPrefix(a, "-") && (name == "strategy" || strings.HasPrefix(name, "strategy=")) {
			return true
		}
	}
	return false
}

// runStrategyBacktest is `server backtest -strategy ...` (docs/trading.md 11): it replays the sleeves'
// strategies over the stored daily bars of a database file opened read-only, writes the run's ledger to
// a new database file and prints a summary. It serves nothing and calls no upstream.
func runStrategyBacktest(args []string, out io.Writer) error {
	f := flag.NewFlagSet("backtest", flag.ContinueOnError)
	f.SetOutput(out)
	path := f.String("db", envOr("STOCKS_DB", store.DefaultPath), "database file to read, opened read-only")
	ledgerPath := f.String("out", "", "new database file for the run's ledger; it must not exist")
	strategy := f.String("strategy", "all", "all (the configured sleeve mix), dca, cash, momentum, drift or stocks")
	from := f.String("from", "", "first Seoul date, YYYY-MM-DD")
	to := f.String("to", time.Now().In(shared.Seoul).Format(shared.DateLayout), "last Seoul date, YYYY-MM-DD")
	capital := f.Float64("capital", trading.PaperDefaults[trading.LimitCapitalKRW], "trading capital in won")
	usdkrw := f.Float64("usdkrw", 0, "fixed won per dollar for dollar symbols (no USD/KRW history is stored)")
	feeKR := f.Float64("fee-kr", 0.00015, "commission of a KRX fill's value")
	feeUS := f.Float64("fee-us", 0.001, "commission of a US fill's value")
	sellTax := f.Float64("sell-tax", 0.002, "transaction tax of a KRX sale of a stock (ETFs pay none)")
	dividendTax := f.Float64("dividend-tax", 0.154, "tax withheld from a distribution")
	etfs := f.String("etf", "", "KRX symbols free of the transaction tax (default: the symbols of the ETF sleeves)")
	benchmark := f.String("benchmark", "", "symbol bought with the whole capital and held, to compare (default: the dca sleeve's; - for none)")
	spreadCSV := f.String("hy-spread", "", "FRED CSV of "+stocks.HighYieldSeries+" (observation_date,value) adding readings older than the stored ones")
	adjust := f.String("adjust", "", "ewma: run again with the EWMA cut of the momentum sleeve's new buys (ledger in <out>.adjust) and compare")
	synthetic := f.String("synthetic", "", "CSV of `server synthetic`: stand-in histories read in place of the stored ones before them")
	rebalance := f.String("rebalance", envOr("STOCKS_TRADING_REBALANCE", "off"),
		"reset of the sleeves' capitals to their weights of the equity: off, monthly, grow, abs:<points> or rel:<fraction> "+
			"(the engine runs none of these), or yearly, book B's STOCKS_TRADING_B_REINVEST")
	book := f.String("book", string(trading.BookA), "the paper book whose settings of this environment to run: A or B")
	gainsTax := f.Float64("gains-tax", 0, "tax of a sale's gain of the -gains-taxed symbols")
	gainsTaxed := f.String("gains-taxed", "", "KRX symbols whose sales pay -gains-tax on their gain (domestic listings of foreign indices or bonds)")
	stop := f.Float64("stop", 0, "broker stop: sell a holding whole once it trades this fraction below its average price (0: none)")
	stopReentry := f.Int("stop-reentry", 30, "days a symbol a -stop sold is not bought again")
	universePath := f.String("universe", "", "point-in-time universe file (JSON, .gz for gzip): the grade universe of each date, "+
		"the bars of stocks the store lacks and the delistings, instead of today's universe")
	asJSON := f.Bool("json", false, "print JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *from == "" || *ledgerPath == "" {
		return errors.New("-from and -out are required")
	}
	if _, err := os.Stat(*ledgerPath); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("-out %s: the ledger must go to a new file", *ledgerPath)
	}
	adjustedPath := *ledgerPath + ".adjust"
	switch *adjust {
	case "":
	case "ewma":
		if _, err := os.Stat(adjustedPath); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("-out %s: the adjusted run's ledger must go to a new file", adjustedPath)
		}
	default:
		return fmt.Errorf("-adjust %q: want ewma", *adjust)
	}
	if b := trading.BookID(*book); b != trading.BookA && b != trading.BookB {
		return fmt.Errorf("-book %q: want A or B", *book)
	}
	reset, err := trading.ParseRebalance(*rebalance)
	if err != nil {
		return err
	}
	for name, v := range map[string]float64{"fee-kr": *feeKR, "fee-us": *feeUS, "sell-tax": *sellTax, "dividend-tax": *dividendTax,
		"gains-tax": *gainsTax, "stop": *stop} {
		if !(v >= 0 && v < 1) {
			return fmt.Errorf("-%s %v: want a fraction from 0 to below 1", name, v)
		}
	}
	if *stopReentry < 0 {
		return fmt.Errorf("-stop-reentry %d: want 0 or more days", *stopReentry)
	}
	var pit *pointInTime
	if *universePath != "" {
		var err error
		if pit, err = readPointInTime(*universePath); err != nil {
			return fmt.Errorf("-universe %s: %w", *universePath, err)
		}
	}
	ctx := context.Background()
	src, err := sql.Open("sqlite", "file:"+*path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer src.Close()
	market := stocks.New(src, stocks.Brokers{})
	watch, err := market.StoredWatchlist(ctx)
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}
	sleeves, problems, err := trading.BacktestSleeves(trading.BookID(*book), *strategy, watch)
	guard, more := trading.GuardFromEnv()
	for _, p := range append(problems, more...) {
		fmt.Fprintln(out, "warning:", p)
	}
	if err != nil {
		return err
	}
	trading.PricePools(sleeves, *capital)
	var pool []string
	if _, ok := trading.PoolStocks(sleeves); ok {
		if pit != nil {
			pool = pit.symbols()
		} else {
			pool = market.Pool(watch)
		}
	}
	cfg := trading.BacktestConfig{Sleeves: sleeves, Capital: *capital, From: *from, To: *to, USDKRW: *usdkrw,
		Benchmark: *benchmark, Guard: guard, Rebalance: reset, Stop: trading.StopRule{Width: *stop, Reentry: *stopReentry},
		Costs: trading.Costs{FeeKR: *feeKR, FeeUS: *feeUS, SellTaxKR: *sellTax, DividendTax: *dividendTax, TaxFree: map[string]bool{},
			GainsTax: *gainsTax, GainsTaxed: map[string]bool{}}}
	for _, s := range strings.FieldsFunc(*gainsTaxed, func(r rune) bool { return r == ',' || r == ' ' }) {
		cfg.Costs.GainsTaxed[s] = true
	}
	switch cfg.Benchmark {
	case "-":
		cfg.Benchmark = ""
	case "":
		if dca, _, err := trading.BacktestSleeves(trading.BookID(*book), "dca", nil); err == nil {
			cfg.Benchmark = dca[0].Strategy.Symbols()[0]
		}
	}
	free := trading.ETFSymbols(sleeves)
	if *etfs != "" {
		free = strings.FieldsFunc(*etfs, func(r rune) bool { return r == ',' || r == ' ' })
	}
	for _, s := range free {
		cfg.Costs.TaxFree[s] = true
	}

	symbols := trading.SleeveSymbols(sleeves)
	if cfg.Benchmark != "" {
		symbols = append(symbols, cfg.Benchmark)
	}
	judged := trading.FilingSymbols(sleeves)
	data, err := backtestData(ctx, market, symbols, judged, pool, *to, pit)
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}
	if pit != nil {
		unpriced := 0
		for _, s := range pit.symbols() {
			if len(data.Prices[s].Bars) == 0 {
				unpriced++
			}
		}
		if unpriced > 0 {
			fmt.Fprintf(out, "warning: %d members of the universe file have no daily bars up to %s: no grade, no pick, out of "+
				"every day's ranking\n", unpriced, *to)
		}
	}
	if *spreadCSV != "" {
		more, err := readFredCSV(*spreadCSV)
		if err != nil {
			return fmt.Errorf("-hy-spread %s: %w", *spreadCSV, err)
		}
		data.HighYield = mergeReadings(data.HighYield, more)
	}
	if *synthetic != "" {
		if data.Synthetic, err = readSynthetic(*synthetic); err != nil {
			return fmt.Errorf("-synthetic %s: %w", *synthetic, err)
		}
	}
	// A watchlist stock listed after the run, or never collected, is no candidate of it.
	if n := trading.KeepCandidates(sleeves, func(s string) bool { return len(data.Prices[s].Bars) > 0 }); n > 0 {
		fmt.Fprintf(out, "warning: %d candidates of the stocks sleeve have no stored daily bars up to %s and are left out\n", n, *to)
	}

	run := func(path string, cfg trading.BacktestConfig) (trading.BacktestResult, error) {
		db, err := store.Open(path)
		if err != nil {
			return trading.BacktestResult{}, err
		}
		defer db.Close()
		// The ledger file is scratch: a crash loses the run, not data.
		if _, err := db.Exec(`PRAGMA synchronous = OFF`); err != nil {
			return trading.BacktestResult{}, err
		}
		return trading.Backtest(ctx, trading.NewLedger(db), cfg, data)
	}
	res, err := run(*ledgerPath, cfg)
	if err != nil {
		return err
	}
	var adjusted *trading.BacktestResult
	if *adjust != "" {
		adjuster, problems := trading.EWMAFromEnv(sleeves)
		for _, p := range problems {
			fmt.Fprintln(out, "warning:", p)
		}
		if adjuster == nil {
			return errors.New("-adjust ewma: the run has no momentum sleeve")
		}
		with := cfg
		with.Adjuster = adjuster
		r, err := run(adjustedPath, with)
		if err != nil {
			return err
		}
		adjusted = &r
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if adjusted == nil {
			return enc.Encode(res)
		}
		return enc.Encode(struct {
			Base     trading.BacktestResult `json:"base"`
			Adjusted trading.BacktestResult `json:"adjusted"`
			Verdict  trading.BarVerdict     `json:"verdict"`
		}{res, *adjusted, ownerBar().Judge(res.Metrics(), adjusted.Metrics())})
	}
	printStrategyBacktest(out, *strategy, *ledgerPath, cfg, res)
	if adjusted != nil {
		printAdjusted(out, adjustedPath, res, *adjusted)
	}
	among := "among today's grade universe"
	if pit != nil {
		among = "among the members of each day in " + *universePath
	}
	if len(judged) > 0 {
		fmt.Fprintln(out, "\nstocks: ranked by the price-only grade (momentum as of each day, "+among+"), not by "+
			"the stored composite grade; its candidates are today's watchlist (survivorship bias); only filings dated before a day "+
			"veto on it, and no announced earnings date")
	}
	switch {
	case len(pool) > 0 && pit != nil:
		fmt.Fprintln(out, "\nstocks pool: the rule picks each week from that week's members in "+*universePath+" with bars, by the "+
			"price-only grade; a delisted holding is sold at its last close before the delisting; a stock without stored filings "+
			"counts as a company that filed nothing adverse")
	case len(pool) > 0:
		fmt.Fprintln(out, "\nstocks pool: the rule picks each week from today's watchlist and grade universe (survivorship bias), by "+
			"the price-only grade; a stock without stored filings counts as a company that filed nothing adverse")
	}
	return nil
}

// pointInTime is a point-in-time universe file (docs/trading.md 11 '시점별 종목 범위'), built outside
// the repository from the sources the document names: by market ("KR", "US"), each member stock with
// the market-local dates it was a member ([from, to) spans, to "" still one); the daily bars of stocks
// the store may lack, each [date, open, close, volume] adjusted for splits, oldest first; and the first
// day each delisted stock was no longer listed.
type pointInTime struct {
	Members  map[string]map[string][]trading.Span `json:"members"`
	Bars     map[string][]pitBar                  `json:"bars"`
	Delisted map[string]string                    `json:"delisted"`
	market   map[string]string                    // symbol → market
}

// pitBar is one [date, open, close, volume] row of a universe file.
type pitBar struct {
	Date                string
	Open, Close, Volume float64
}

func (b *pitBar) UnmarshalJSON(data []byte) error {
	var row []any
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	if len(row) != 4 {
		return fmt.Errorf("bar %s: want [date, open, close, volume]", data)
	}
	date, ok := row[0].(string)
	if !ok {
		return fmt.Errorf("bar %s: date is not a string", data)
	}
	b.Date = date
	for i, v := range []*float64{&b.Open, &b.Close, &b.Volume} {
		n, ok := row[i+1].(float64)
		if !ok {
			return fmt.Errorf("bar %s: want numbers after the date", data)
		}
		*v = n
	}
	return nil
}

// readPointInTime reads and checks a universe file: known markets, symbols of their market's form,
// dated spans in order, bars of members only with dated rows in order and positive prices, and
// delistings of members.
func readPointInTime(path string) (*pointInTime, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		r = z
	}
	var p pointInTime
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	date := func(s string) bool {
		_, err := time.Parse(shared.DateLayout, s)
		return err == nil
	}
	p.market = map[string]string{}
	for market, members := range p.Members {
		if market != "KR" && market != "US" {
			return nil, fmt.Errorf("market %q: want KR or US", market)
		}
		for symbol, spans := range members {
			if m, ok := stocks.SymbolMarket(symbol); !ok || m != market {
				return nil, fmt.Errorf("%s %q: not a symbol of that market", market, symbol)
			}
			if _, ok := p.market[symbol]; ok {
				return nil, fmt.Errorf("%s: a member of two markets", symbol)
			}
			p.market[symbol] = market
			for i, s := range spans {
				if !date(s.From) || s.To != "" && (!date(s.To) || s.To <= s.From) || i > 0 && (spans[i-1].To == "" || s.From < spans[i-1].To) {
					return nil, fmt.Errorf("%s: spans must be dated, each [from, to) after the one before", symbol)
				}
			}
		}
	}
	for symbol, bars := range p.Bars {
		if _, ok := p.market[symbol]; !ok {
			return nil, fmt.Errorf("bars of %s, which is no member", symbol)
		}
		for i, b := range bars {
			if !date(b.Date) || i > 0 && b.Date <= bars[i-1].Date || !(b.Open > 0) || !(b.Close > 0) || b.Volume < 0 {
				return nil, fmt.Errorf("bars of %s: want dated rows in order with prices above 0 (row %d)", symbol, i+1)
			}
		}
	}
	for symbol, d := range p.Delisted {
		if _, ok := p.market[symbol]; !ok || !date(d) {
			return nil, fmt.Errorf("delisting of %s: want a member and a date", symbol)
		}
	}
	return &p, nil
}

// symbols are every member of either market, sorted.
func (p *pointInTime) symbols() []string {
	out := make([]string, 0, len(p.market))
	for s := range p.market {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// spans are every member's spans by symbol.
func (p *pointInTime) spans() map[string][]trading.Span {
	out := make(map[string][]trading.Span, len(p.market))
	for _, members := range p.Members {
		for symbol, spans := range members {
			out[symbol] = spans
		}
	}
	return out
}

// universe is the file as the grades read it.
func (p *pointInTime) universe() stocks.PointInTimeUniverse {
	spans := p.spans()
	bars := make(map[string][]stocks.PriceBar, len(p.Bars))
	for symbol, rows := range p.Bars {
		for _, b := range rows {
			bars[symbol] = append(bars[symbol], stocks.PriceBar{Date: b.Date, Open: b.Open, Close: b.Close, Volume: b.Volume})
		}
	}
	return stocks.PointInTimeUniverse{Symbols: p.symbols(), Bars: bars,
		Member: func(symbol, date string) bool { return trading.MemberOn(spans[symbol], date) }}
}

// history is symbol's bars in the file up to the date to (inclusive), as a backtest reads them; false
// without any.
func (p *pointInTime) history(symbol, to string) (trading.PriceHistory, bool) {
	ph := trading.PriceHistory{Market: p.market[symbol], Currency: "KRW"}
	if ph.Market == "US" {
		ph.Currency = "USD"
	}
	for _, b := range p.Bars[symbol] {
		if b.Date <= to {
			ph.Bars = append(ph.Bars, trading.Bar{Date: b.Date, Open: b.Open, Close: b.Close, Volume: b.Volume})
		}
	}
	return ph, len(ph.Bars) > 0
}

// backtestData reads what a backtest of symbols replays up to the Seoul date to from market's store;
// for judged, the stocks sleeve's candidates, also the grades made from the stored candles alone
// (the stored grades are not what was stored on a past day) and the notices of the stored filings. A
// rule-picked stocks sleeve's pool adds its stocks' bars, grades and notices; a pool stock without
// stored filings is taken for a company whose filings reach back to its first bar and hold nothing
// adverse (stored filings cover the watchlist's and the recent picks' only). With a point-in-time
// universe file (pit), a stock the store has no bars of takes the file's, the grades rank among each
// day's members of the file, and the pool's members and the delistings come from it.
func backtestData(ctx context.Context, market *stocks.Server, symbols, judged, pool []string, to string, pit *pointInTime) (trading.BacktestData, error) {
	var data trading.BacktestData
	data.Pool = pool
	prices, err := market.TradingPrices(ctx, append(slices.Clone(symbols), pool...), to)
	if err != nil {
		return data, err
	}
	data.Prices = make(map[string]trading.PriceHistory, len(prices))
	for symbol, h := range prices {
		ph := trading.PriceHistory{Market: h.Market, Currency: h.Currency, Bars: make([]trading.Bar, len(h.Bars))}
		for i, b := range h.Bars {
			ph.Bars[i] = trading.Bar{Date: b.Date, Open: b.Open, Close: b.Close, Volume: b.Volume, Low: b.Low}
		}
		data.Prices[symbol] = ph
	}
	grades := tradingGrades(market.PriceGrades)
	if pit != nil {
		for _, symbol := range append(slices.Clone(symbols), pool...) {
			if _, ok := data.Prices[symbol]; ok {
				continue
			}
			if ph, ok := pit.history(symbol, to); ok {
				data.Prices[symbol] = ph
			}
		}
		data.Members, data.Delisted = pit.spans(), pit.Delisted
		u := pit.universe()
		grades = tradingGrades(func(ctx context.Context, symbols []string, _ string) (map[string][]stocks.TradingGrade, error) {
			return market.PointInTimeGrades(ctx, symbols, u)
		})
	}
	if data.Daily, err = tradingDaily(market)(ctx, symbols, ""); err != nil {
		return data, err
	}
	dividends, err := market.TradingDividends(ctx, symbols, "", to)
	if err != nil {
		return data, err
	}
	for _, d := range dividends {
		data.Dividends = append(data.Dividends, trading.Dividend{Symbol: d.Symbol, Date: d.Date, Amount: d.Amount})
	}
	if data.Earnings, err = tradingEarnings(market)(ctx, symbols); err != nil {
		return data, err
	}
	indices, err := market.TradingIndexBars(ctx, to)
	if err != nil {
		return data, err
	}
	spread, err := tradingHighYield(market)(ctx)
	if err != nil {
		return data, err
	}
	data.HighYield = spread
	data.Indices = make(map[string][]trading.Bar, len(indices))
	for name, bars := range indices {
		for _, b := range bars {
			data.Indices[name] = append(data.Indices[name], trading.Bar{Date: b.Date, Open: b.Open, Close: b.Close})
		}
	}
	graded := append(slices.Clone(judged), pool...)
	if len(graded) == 0 {
		return data, nil
	}
	if data.Grades, err = grades(ctx, graded, ""); err != nil {
		return data, err
	}
	if data.Notices, data.Filings, err = tradingNotices(market)(ctx, graded, ""); err != nil {
		return data, err
	}
	for _, symbol := range pool {
		if _, ok := data.Filings[symbol]; !ok && len(data.Prices[symbol].Bars) > 0 {
			data.Filings[symbol] = trading.FilingCover{From: data.Prices[symbol].Bars[0].Date, Company: true}
		}
	}
	return data, nil
}

// readFredCSV reads a FRED download (fredgraph.csv: a header, then date,value rows, '.' or empty for a
// day without a value), oldest first.
func readFredCSV(path string) ([]trading.Observation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("empty file")
	}
	var out []trading.Observation
	for i, row := range rows[1:] {
		if len(row) != 2 {
			return nil, fmt.Errorf("row %d: want date,value", i+2)
		}
		if _, err := time.Parse(shared.DateLayout, row[0]); err != nil {
			return nil, fmt.Errorf("row %d: date %q is not YYYY-MM-DD", i+2, row[0])
		}
		if row[1] == "." || row[1] == "" {
			continue
		}
		v, err := strconv.ParseFloat(row[1], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("row %d: value %q is not a number", i+2, row[1])
		}
		out = append(out, trading.Observation{Date: row[0], Value: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

// mergeReadings is stored with the readings of more on dates stored lacks, oldest first.
func mergeReadings(stored, more []trading.Observation) []trading.Observation {
	have := make(map[string]bool, len(stored))
	for _, o := range stored {
		have[o.Date] = true
	}
	out := slices.Clone(stored)
	for _, o := range more {
		if !have[o.Date] {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// printAdjusted prints the run with the adjustment of new buys beside the base run, and the owner's bar
// (docs/trading.md 11) on the two.
func printAdjusted(out io.Writer, ledgerPath string, base, adj trading.BacktestResult) {
	pct := func(v float64) string { return fmt.Sprintf("%+.2f%%", v*100) }
	fmt.Fprintf(out, "\nadjusted run (%s): ledger in %s\n", adj.Adjust.Source, ledgerPath)
	cut := 0
	lowest := 1.0
	for _, s := range adj.Adjust.Signals {
		if s.Multiplier < 1 {
			cut++
			lowest = math.Min(lowest, s.Multiplier)
		}
	}
	fmt.Fprintf(out, "signals %d, cut %d (lowest multiplier %.2f)\n", len(adj.Adjust.Signals), cut, lowest)
	for _, s := range adj.Adjust.Signals {
		if s.Multiplier < 1 {
			fmt.Fprintf(out, "  %s %s x%.2f\n", s.Key, s.Sleeve, s.Multiplier)
		}
	}
	fmt.Fprintf(out, "\n%-9s %14s %9s %9s %9s %9s %7s %7s %7s %9s %7s\n", "run", "equity", "return", "CAGR", "max DD", "vol", "Sharpe",
		"Sortino", "Calmar", "turnover", "orders")
	for _, r := range []struct {
		name string
		r    trading.BacktestResult
	}{{"base", base}, {"adjusted", adj}} {
		fmt.Fprintf(out, "%-9s %14s %9s %9s %8.2f%% %8.2f%% %7.2f %7.2f %7.2f %9.2f %7d\n", r.name, won(r.r.Equity), pct(r.r.Return),
			pct(r.r.CAGR), r.r.MaxDrawdown*100, r.r.Volatility*100, r.r.Sharpe, r.r.Sortino, r.r.Calmar, r.r.Turnover, r.r.Orders)
	}
	v := ownerBar().Judge(base.Metrics(), adj.Metrics())
	verdict := "FAIL"
	if v.Pass {
		verdict = "PASS"
	}
	fmt.Fprintf(out, "bar (higher CAGR, higher Sharpe, max drawdown at most %.3g points deeper): CAGR %+.2f points, Sharpe %+.2f, "+
		"max drawdown %+.2f points: %s\n", v.DrawdownLimit*100, v.ReturnGain*100, v.SharpeGain, v.DrawdownRise*100, verdict)
}

// won formats a won amount with thousands separators.
func won(v float64) string {
	s := fmt.Sprintf("%.0f", math.Abs(v))
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if math.Round(v) < 0 {
		return "-" + s
	}
	return s
}

func printStrategyBacktest(out io.Writer, strategy, ledgerPath string, cfg trading.BacktestConfig, r trading.BacktestResult) {
	pct := func(v float64) string { return fmt.Sprintf("%+.2f%%", v*100) }
	fmt.Fprintf(out, "strategy backtest: %s, %s..%s (%d trading days), capital %s won; ledger in %s\n",
		strategy, r.From, r.To, r.Days, won(r.Capital), ledgerPath)
	free := make([]string, 0, len(cfg.Costs.TaxFree))
	for s := range cfg.Costs.TaxFree {
		free = append(free, s)
	}
	sort.Strings(free)
	fmt.Fprintf(out, "costs: commission KR %.3f%% US %.3f%%, KRX sell tax %.2f%% (none on %s), distribution tax %.1f%%, "+
		"fills 0.1%% off the open\n", cfg.Costs.FeeKR*100, cfg.Costs.FeeUS*100, cfg.Costs.SellTaxKR*100, strings.Join(free, ","),
		cfg.Costs.DividendTax*100)
	if cfg.Costs.GainsTax > 0 {
		taxed := slices.Sorted(maps.Keys(cfg.Costs.GainsTaxed))
		fmt.Fprintf(out, "gains tax %.1f%% of each sale's gain of %s\n", cfg.Costs.GainsTax*100, strings.Join(taxed, ","))
	}
	if r.Rebalance != "off" {
		fmt.Fprintf(out, "rebalance %s: the sleeves' capitals reset to their weights of the equity on %d trading days\n",
			r.Rebalance, len(r.Rebalances))
	}
	fmt.Fprintf(out, "\nequity %s won (%s), CAGR %s, max drawdown %.2f%%, volatility %.2f%%, turnover %.2f a year\n",
		won(r.Equity), pct(r.Return), pct(r.CAGR), r.MaxDrawdown*100, r.Volatility*100, r.Turnover)
	fmt.Fprintf(out, "Sharpe %.2f, Sortino %.2f, Calmar %.2f (daily returns, no risk-free return)\n", r.Sharpe, r.Sortino, r.Calmar)
	fmt.Fprintf(out, "orders %d, commissions %s won, taxes %s won (gains %s won), distributions %s won\n",
		r.Orders, won(r.Fees), won(r.Taxes), won(r.GainsTaxes), won(r.Distributions))
	if b := r.Benchmark; b != nil {
		fmt.Fprintf(out, "benchmark: %s bought at the first session and held: equity %s won (%s), CAGR %s, max drawdown %.2f%%, "+
			"volatility %.2f%%, Sharpe %.2f, Sortino %.2f, Calmar %.2f\n", b.Symbol, won(b.Equity), pct(b.Return), pct(b.CAGR),
			b.MaxDrawdown*100, b.Volatility*100, b.Sharpe, b.Sortino, b.Calmar)
	}
	if len(r.Synthetic) > 0 {
		fmt.Fprintln(out, "STAND-IN PRICES (made up from other series, not the symbols' market data):")
		for _, s := range r.Synthetic {
			fmt.Fprintf(out, "  %s %s..%s, %d of the run's %d trading days, %d stored bars given way: %s\n", s.Symbol, s.From, s.To,
				s.Days, r.Days, s.Replaced, s.Source)
		}
	}
	if u := r.Universe; u != nil {
		type count struct {
			symbol string
			weeks  int
		}
		var counts []count
		for s, n := range u.Picked {
			counts = append(counts, count{s, n})
		}
		sort.Slice(counts, func(i, j int) bool {
			return counts[i].weeks > counts[j].weeks || counts[i].weeks == counts[j].weeks && counts[i].symbol < counts[j].symbol
		})
		fmt.Fprintf(out, "stocks pool: %d weekly picks, %.1f stocks a week out of %.1f with bars, %d stocks picked at least once:",
			u.Weeks, u.MeanPicks, u.MeanPool, len(counts))
		for _, c := range counts {
			fmt.Fprintf(out, " %s(%d)", c.symbol, c.weeks)
		}
		fmt.Fprintln(out)
	}
	if len(r.Delisted) > 0 {
		fmt.Fprintf(out, "delisted holdings sold at the last close before the delisting (0: written off): %d\n", len(r.Delisted))
		for _, d := range r.Delisted {
			fmt.Fprintf(out, "  %s %s %s %g shares at %g\n", d.Date, d.Sleeve, d.Symbol, d.Shares, d.Price)
		}
	}
	if c := r.Credit; c != nil {
		span := "none"
		if c.FirstReading != "" {
			span = c.FirstReading + ".." + c.LastReading
		}
		fmt.Fprintf(out, "credit rule: momentum picks buy %g of their slot when the high-yield spread read before a month end is "+
			"above %g%% or rose %g points in 30 days; readings %s\n", 1-c.Cut, c.Level, c.Rise, span)
		for _, l := range []struct {
			what  string
			dates []string
		}{{"under stress", c.Stressed}, {"without a reading (no cut)", c.Unread}} {
			fmt.Fprintf(out, "  month ends %s: %d", l.what, len(l.dates))
			for _, d := range l.dates {
				fmt.Fprint(out, " ", d)
			}
			fmt.Fprintln(out)
		}
	}
	if cfg.Stop.Width > 0 {
		gaps, bySymbol := 0, map[string]int{}
		for _, s := range r.Stops {
			bySymbol[s.Symbol]++
			if s.Gap {
				gaps++
			}
		}
		fmt.Fprintf(out, "broker stop %.4g%% under a holding's average price, no re-entry for %d days: %d holdings sold (%d at an open "+
			"under the trigger):", cfg.Stop.Width*100, cfg.Stop.Reentry, len(r.Stops), gaps)
		for _, symbol := range slices.Sorted(maps.Keys(bySymbol)) {
			fmt.Fprintf(out, " %s(%d)", symbol, bySymbol[symbol])
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "market checks on the stored indices' opening gaps: %d\n", len(r.MarketActions))
	for _, a := range r.MarketActions {
		what := "sidecar: buys held"
		if a.Action == "circuit_breaker" {
			what = fmt.Sprintf("circuit breaker level %d: no order that trading day", a.Level)
		}
		fmt.Fprintf(out, "  %s %s %s (%s %s at the open)\n", a.Date, a.Market, what, a.Reference, pct(a.Move))
	}
	fmt.Fprintf(out, "\n%-10s %-15s %12s %12s %9s %9s %12s %6s  %s\n", "sleeve", "strategy", "capital", "profit", "contrib",
		"return", "value", "orders", "rests at the end")
	for _, s := range r.Sleeves {
		fmt.Fprintf(out, "%-10s %-15s %12s %12s %9s %9s %12s %6d  %s\n", s.ID, s.Strategy, won(s.Capital), won(s.Profit),
			pct(s.Contribution), pct(s.Return), won(s.Value), s.Orders, s.Rest)
	}
	fmt.Fprintf(out, "\n%-8s %-23s %-23s\n", "symbol", "bars", "total-return closes")
	for _, c := range r.Coverage {
		span := func(a, b string) string {
			if a == "" {
				return "none"
			}
			return a + ".." + b
		}
		note := ""
		if c.Short {
			note = "  starts after the run needs it"
		}
		fmt.Fprintf(out, "%-8s %-23s %-23s%s\n", c.Symbol, span(c.FirstBar, c.LastBar), span(c.FirstClose, c.LastClose), note)
	}
}
