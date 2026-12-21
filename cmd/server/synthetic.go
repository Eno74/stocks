package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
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

// `server synthetic` (docs/trading.md 11 '가상 가격') writes stand-in histories for the time a symbol's
// stored history lacks, to a CSV file a strategy backtest reads with -synthetic: a KOSPI 200 tracker's
// from the KOSPI 200's month ends and the KOSPI's daily moves (Yahoo) with the symbol's stored
// distributions, a cash ETF's from the Bank of Korea's policy rate. It reads the database file
// read-only and never writes a price to it, so the engine, which reads the store only, never sees one.
// The file holds made-up prices drawn from market data: it stays beside the database copy and goes with
// it, never into the repository.

const (
	// syntheticGap is the longest gap in days between two stored closes of one stretch: after a longer
	// one the stored history starts again (069500's Yahoo closes lack 2007-02 to 2009-04).
	syntheticGap = 30
	// kospiChart and kospi200Chart are Yahoo's KOSPI (daily) and KOSPI 200 (monthly only) charts.
	kospiChart    = "^KS11"
	kospi200Chart = "^KS200"
	// baseRatesRead is the date baseRates was read: a later change may be missing.
	baseRatesRead = "2026-12-21"
)

// baseRates are the Bank of Korea's policy rate changes in percent, each from its date on: the call rate
// target before 2008-03-07 and the base rate since (it started at the same 5.00%), as the bank lists
// them (한국은행 기준금리 추이, bok.or.kr).
var baseRates = []struct {
	date string
	rate float64
}{
	{"2000-02-10", 5.00}, {"2000-10-05", 5.25}, {"2001-02-08", 5.00}, {"2001-07-05", 4.75}, {"2001-08-09", 4.50},
	{"2001-09-19", 4.00}, {"2002-05-07", 4.25}, {"2003-05-13", 4.00}, {"2003-07-10", 3.75}, {"2004-08-12", 3.50},
	{"2004-11-11", 3.25}, {"2005-10-11", 3.50}, {"2005-12-08", 3.75}, {"2006-02-09", 4.00}, {"2006-06-08", 4.25},
	{"2006-08-10", 4.50}, {"2007-07-12", 4.75}, {"2007-08-09", 5.00}, {"2008-08-07", 5.25}, {"2008-10-09", 5.00},
	{"2008-10-27", 4.25}, {"2008-11-07", 4.00}, {"2008-12-11", 3.00}, {"2009-01-09", 2.50}, {"2009-02-12", 2.00},
	{"2010-07-09", 2.25}, {"2010-11-16", 2.50}, {"2011-01-13", 2.75}, {"2011-03-10", 3.00}, {"2011-06-10", 3.25},
	{"2012-07-12", 3.00}, {"2012-10-11", 2.75}, {"2013-05-09", 2.50}, {"2014-08-14", 2.25}, {"2014-10-15", 2.00},
	{"2015-03-12", 1.75}, {"2015-06-11", 1.50}, {"2016-06-09", 1.25}, {"2017-11-30", 1.50}, {"2018-11-30", 1.75},
	{"2019-07-18", 1.50}, {"2019-10-16", 1.25}, {"2020-03-17", 0.75}, {"2020-05-28", 0.50}, {"2021-08-26", 0.75},
	{"2021-11-25", 1.00}, {"2022-01-14", 1.25}, {"2022-04-14", 1.50}, {"2022-05-26", 1.75}, {"2022-07-13", 2.25},
	{"2022-08-25", 2.50}, {"2022-10-12", 3.00}, {"2022-11-24", 3.25}, {"2023-01-13", 3.50}, {"2024-10-11", 3.25},
	{"2024-11-28", 3.00}, {"2025-02-25", 2.75}, {"2025-05-29", 2.50}, {"2026-07-16", 2.75}, {"2026-08-27", 3.00},
	{"2026-11-26", 3.25},
}

// standIn is one session of a stand-in history: the open and close a trade sees and the total-return
// close.
type standIn struct {
	date             string
	open, close, adj float64
}

// runSynthetic is `server synthetic ...`: for each symbol, the stand-in history from -from up to the
// session before its cutover (the start of its stored closes' last stretch, or -cutover), on the
// KOSPI's sessions and joined to the stored bar and close of the cutover.
func runSynthetic(args []string, out io.Writer) error {
	f := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	f.SetOutput(out)
	path := f.String("db", envOr("STOCKS_DB", store.DefaultPath), "database file to read, opened read-only")
	outPath := f.String("out", "", "new CSV file for the stand-in histories; it must not exist")
	from := f.String("from", "2005-01-01", "first Seoul date, YYYY-MM-DD")
	trackers := f.String("kospi200", "069500", "KRX symbols tracking the KOSPI 200, comma-separated")
	cash := f.String("rate", "153130", "KRX cash ETFs, comma-separated, stood in for by the policy rate")
	cutover := f.String("cutover", "", "first date taken from the store for every symbol (default: the start of "+
		"its stored closes' last stretch without a gap of over 30 days)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *outPath == "" {
		return errors.New("-out is required")
	}
	if _, err := os.Stat(*outPath); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("-out %s: the stand-ins must go to a new file", *outPath)
	}
	start, err := time.ParseInLocation(shared.DateLayout, *from, shared.Seoul)
	if err != nil {
		return fmt.Errorf("-from %q is not YYYY-MM-DD", *from)
	}
	if *cutover != "" {
		if _, err := time.Parse(shared.DateLayout, *cutover); err != nil {
			return fmt.Errorf("-cutover %q is not YYYY-MM-DD", *cutover)
		}
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	indexed, rated := split(*trackers), split(*cash)
	symbols := append(slices.Clone(indexed), rated...)
	if len(symbols) == 0 {
		return errors.New("no symbol: give -kospi200 or -rate")
	}

	ctx := context.Background()
	src, err := sql.Open("sqlite", "file:"+*path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer src.Close()
	market := stocks.New(src, stocks.Brokers{})
	closes, err := market.TotalReturnCloses(ctx, symbols, "")
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}
	prices, err := market.TradingPrices(ctx, symbols, "9999-12-31")
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}
	dividends, err := market.TradingDividends(ctx, symbols, "", "")
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}

	// Each symbol's cutover: the stored bar and close it joins.
	type join struct {
		date       string
		close, adj float64
		before     int // stored bars before it, which a backtest replaces
	}
	joins := map[string]join{}
	last := ""
	for _, symbol := range symbols {
		cs := closes[symbol]
		if len(cs) == 0 {
			return fmt.Errorf("%s has no stored total-return closes", symbol)
		}
		j := join{date: *cutover}
		if j.date == "" {
			j.date = cs[0].Date
			for i := 1; i < len(cs); i++ {
				if days(cs[i-1].Date, cs[i].Date) > syntheticGap {
					j.date = cs[i].Date
				}
			}
		}
		i, ok := slices.BinarySearchFunc(cs, j.date, func(c stocks.DailyClose, d string) int { return strings.Compare(c.Date, d) })
		if !ok {
			return fmt.Errorf("%s has no stored total-return close on its cutover %s", symbol, j.date)
		}
		j.adj = cs[i].Close
		bars := prices[symbol].Bars
		k, ok := slices.BinarySearchFunc(bars, j.date, func(b stocks.PriceBar, d string) int { return strings.Compare(b.Date, d) })
		if !ok {
			return fmt.Errorf("%s has no stored bar on its cutover %s", symbol, j.date)
		}
		j.close, j.before = bars[k].Close, k
		if j.date <= *from {
			return fmt.Errorf("%s: its cutover %s is not after -from %s", symbol, j.date, *from)
		}
		joins[symbol] = j
		last = max(last, j.date)
	}

	// The KOSPI from a month before -from (the first month's KOSPI 200 move starts at the month end
	// before it) to the last cutover, and the KOSPI 200's month ends over the same time.
	end, _ := time.ParseInLocation(shared.DateLayout, last, shared.Seoul)
	kospi, err := stocks.YahooChart(ctx, kospiChart, "1d", start.AddDate(0, -1, -7), end.AddDate(0, 0, 1), shared.Seoul)
	if err != nil {
		return fmt.Errorf("yahoo %s: %w", kospiChart, err)
	}
	var months []stocks.ChartBar
	if len(indexed) > 0 {
		if months, err = stocks.YahooChart(ctx, kospi200Chart, "1mo", start.AddDate(0, -2, 0), end.AddDate(0, 0, 1), shared.Seoul); err != nil {
			return fmt.Errorf("yahoo %s: %w", kospi200Chart, err)
		}
	}

	file, err := os.OpenFile(*outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	w := csv.NewWriter(file)
	_ = w.Write([]string{"symbol", "date", "open", "close", "adj_close", "source"})
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', 6, 64) }
	fmt.Fprintln(out, "stand-in histories (made up from other series, not market data; keep the file beside the copy, never commit it):")
	for _, symbol := range symbols {
		j := joins[symbol]
		sessions := kospi[:sessionsThrough(kospi, j.date)]
		if len(sessions) == 0 || sessions[len(sessions)-1].Date != j.date {
			return fmt.Errorf("yahoo %s has no session on %s's cutover %s", kospiChart, symbol, j.date)
		}
		var rows []standIn
		var source string
		var dists []trading.Dividend
		for _, d := range dividends {
			if d.Symbol == symbol && d.Date <= j.date {
				dists = append(dists, trading.Dividend{Symbol: d.Symbol, Date: d.Date, Amount: d.Amount})
			}
		}
		if slices.Contains(indexed, symbol) {
			rows = withDistributions(kospi200Path(sessions, months), dists, j.close, j.adj)
			source = fmt.Sprintf("KOSPI 200 month ends (Yahoo %s) on the KOSPI's daily moves (Yahoo %s) with the stored "+
				"distributions, joined to the stored %s", kospi200Chart, kospiChart, j.date)
		} else {
			if j.date > baseRatesRead {
				return fmt.Errorf("%s: the policy rates are listed up to %s only, before its cutover %s", symbol, baseRatesRead, j.date)
			}
			first := max(*from, sessions[0].Date)
			for _, d := range dists {
				if d.Date > first {
					return fmt.Errorf("%s: a stored distribution on %s, inside its policy-rate stand-in", symbol, d.Date)
				}
			}
			if rows, err = ratePath(sessions, j.close, j.adj); err != nil {
				return fmt.Errorf("%s: %w", symbol, err)
			}
			source = "Bank of Korea policy rate (the call rate target before 2008-03-07), accrued daily, joined to the stored " + j.date
		}
		n := 0
		for _, r := range rows {
			if r.date < *from || r.date >= j.date {
				continue
			}
			_ = w.Write([]string{symbol, r.date, num(r.open), num(r.close), num(r.adj), source})
			n++
		}
		if n == 0 {
			return fmt.Errorf("%s: no session from %s to before its cutover %s", symbol, *from, j.date)
		}
		fmt.Fprintf(out, "  %s %d sessions to the day before %s (%d stored bars before it give way in a backtest): %s\n",
			symbol, n, j.date, j.before, source)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// days is the number of days from a to b (YYYY-MM-DD).
func days(a, b string) int {
	ta, _ := time.Parse(shared.DateLayout, a)
	tb, _ := time.Parse(shared.DateLayout, b)
	return int(tb.Sub(ta).Hours() / 24)
}

// sessionsThrough is the count of bars dated up to date.
func sessionsThrough(bars []stocks.ChartBar, date string) int {
	n, _ := slices.BinarySearchFunc(bars, date, func(b stocks.ChartBar, d string) int {
		if b.Date <= d {
			return -1
		}
		return 1
	})
	return n
}

// kospi200Path is a KOSPI 200 price path on the KOSPI's sessions, relative to the first: the KOSPI's
// daily moves shifted evenly within a month so the month moves as the KOSPI 200 did from the month end
// before (Yahoo has the KOSPI 200 by month only); the first month, a month without both month ends and
// the last month (unfinished at the cutover) keep the KOSPI's moves. An open moves from the path's
// previous close as the KOSPI's did. adj is left 0.
func kospi200Path(kospi, months []stocks.ChartBar) []standIn {
	ends := map[string]float64{} // month → its last close
	for _, m := range months {
		if _, ok := ends[m.Date[:7]]; !ok { // a running month's bar comes after its first day's
			ends[m.Date[:7]] = m.Close
		}
	}
	out := make([]standIn, 0, len(kospi))
	out = append(out, standIn{date: kospi[0].Date, open: kospi[0].Open / kospi[0].Close, close: 1})
	lastMonth := kospi[len(kospi)-1].Date[:7]
	for i := 1; i < len(kospi); {
		month := kospi[i].Date[:7]
		k := i
		moved := 0.0
		for ; k < len(kospi) && kospi[k].Date[:7] == month; k++ {
			moved += math.Log(kospi[k].Close / kospi[k-1].Close)
		}
		shift := 0.0
		before := kospi[i-1].Date[:7]
		end, ok := ends[month]
		prev, okPrev := ends[before]
		if ok && okPrev && month != lastMonth && before == previousMonth(month) {
			shift = (math.Log(end/prev) - moved) / float64(k-i)
		}
		for ; i < k; i++ {
			p := out[len(out)-1].close
			open := p * kospi[i].Open / kospi[i-1].Close
			out = append(out, standIn{date: kospi[i].Date, open: open, close: p * math.Exp(math.Log(kospi[i].Close/kospi[i-1].Close)+shift)})
		}
	}
	return out
}

// previousMonth is the month (YYYY-MM) before month.
func previousMonth(month string) string {
	t, _ := time.Parse("2006-01", month)
	return t.AddDate(0, -1, 0).Format("2006-01")
}

// withDistributions scales path so its last close is close (the stored bar of the cutover) and gives each
// session its total-return close, the last one adj (the stored one): back from the cutover, a session's
// total return is its close plus the distributions with an ex-date after the session before and up to it.
func withDistributions(path []standIn, dists []trading.Dividend, close, adj float64) []standIn {
	n := len(path)
	scale := close / path[n-1].close
	out := make([]standIn, n)
	for i, p := range path {
		out[i] = standIn{date: p.date, open: p.open * scale, close: p.close * scale}
	}
	out[n-1].adj = adj
	for i := n - 1; i > 0; i-- {
		paid := 0.0
		for _, d := range dists {
			if d.Date > out[i-1].date && d.Date <= out[i].date {
				paid += d.Amount
			}
		}
		out[i-1].adj = out[i].adj * out[i-1].close / (out[i].close + paid)
	}
	return out
}

// ratePath is a cash ETF on the sessions: its value accrues the policy rate of each calendar day (act/365)
// and is scaled to close, its total return to adj, on the last session; the open is the close.
func ratePath(sessions []stocks.ChartBar, close, adj float64) ([]standIn, error) {
	value := make([]float64, len(sessions))
	value[0] = 1
	for i := 1; i < len(sessions); i++ {
		v := value[i-1]
		d, _ := time.Parse(shared.DateLayout, sessions[i-1].Date)
		to, _ := time.Parse(shared.DateLayout, sessions[i].Date)
		for d.Before(to) {
			d = d.AddDate(0, 0, 1)
			r, ok := policyRate(d.Format(shared.DateLayout))
			if !ok {
				return nil, fmt.Errorf("no policy rate listed on %s", d.Format(shared.DateLayout))
			}
			v *= 1 + r/100/365
		}
		value[i] = v
	}
	n := len(sessions)
	out := make([]standIn, n)
	for i, s := range sessions {
		c := close * value[i] / value[n-1]
		out[i] = standIn{date: s.Date, open: c, close: c, adj: adj * value[i] / value[n-1]}
	}
	return out, nil
}

// policyRate is the policy rate in force on date.
func policyRate(date string) (float64, bool) {
	i := sort.Search(len(baseRates), func(i int) bool { return baseRates[i].date > date })
	if i == 0 {
		return 0, false
	}
	return baseRates[i-1].rate, true
}

// readSynthetic reads a `server synthetic` file (symbol,date,open,close,adj_close,source) into the
// backtest's stand-in histories, oldest first.
func readSynthetic(path string) (map[string]trading.Synthetic, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || strings.Join(rows[0], ",") != "symbol,date,open,close,adj_close,source" {
		return nil, errors.New("want the header symbol,date,open,close,adj_close,source")
	}
	out := map[string]trading.Synthetic{}
	for i, row := range rows[1:] {
		if len(row) != 6 {
			return nil, fmt.Errorf("row %d: want 6 fields", i+2)
		}
		if _, err := time.Parse(shared.DateLayout, row[1]); err != nil {
			return nil, fmt.Errorf("row %d: date %q is not YYYY-MM-DD", i+2, row[1])
		}
		var v [3]float64
		for k := range v {
			x, err := strconv.ParseFloat(row[2+k], 64)
			if err != nil || !(x > 0) || math.IsInf(x, 0) {
				return nil, fmt.Errorf("row %d: %q is not a price above 0", i+2, row[2+k])
			}
			v[k] = x
		}
		s, ok := out[row[0]]
		switch {
		case !ok:
			// The command makes stand-ins of KRX symbols only.
			s.Source, s.Market, s.Currency = row[5], "KR", "KRW"
		case s.Source != row[5]:
			return nil, fmt.Errorf("row %d: %s has a second source", i+2, row[0])
		case row[1] <= s.Bars[len(s.Bars)-1].Date:
			return nil, fmt.Errorf("row %d: %s's dates do not ascend", i+2, row[0])
		}
		s.Bars = append(s.Bars, trading.Bar{Date: row[1], Open: v[0], Close: v[1]})
		s.Closes = append(s.Closes, trading.Close{Date: row[1], Close: v[2]})
		out[row[0]] = s
	}
	return out, nil
}
