package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"stocks/internal/shared"
)

// US fundamentals history from SEC EDGAR (keyless, official XBRL company concepts). The KIS quote gives
// only today's EPS and BPS, so a US stock's value and quality had no past to rank before its first
// collected snapshot. For every US trading day of the kept span before a stock's first stored
// snapshot, the collector rebuilds the snapshot from what was filed before that day:
//   - EPS: diluted (else basic) earnings per share of the newest annual report (10-K, a fiscal year
//     of 340 to 390 days) filed before the day, the same last-fiscal-year figure KIS gives;
//   - BPS: equity × EPS ÷ net income of that year, with equity the newest balance sheet (10-K or 10-Q)
//     filed before the day, so ROE = EPS ÷ BPS = net income ÷ equity;
//   - price: the stored close of the trading day before (only the API shows it).
//
// A snapshot dated d uses filings dated before d, as a 07:00 Seoul snapshot of d sees New York up to the
// evening of d−1. A stock whose EDGAR EPS is at least its share price (per-class EPS such as Berkshire's
// Class A, other units) or that has no SEC ticker or EPS is not rebuilt. KIS's own US EPS is the last
// fiscal year for some stocks and trailing twelve months for others, so the rebuilt history (always
// the last fiscal year) and the collected snapshots may differ for a stock; before the universe's first
// collected day nearly every stock of a day comes from EDGAR, so those days rank alike. A split between the newest annual report and
// a day leaves that day's EPS on the old share count (the candles are split-adjusted). Rows carry
// quote_source "edgar", are never written over a stored snapshot and are pruned like the others.

const (
	edgarQuoteSource = "edgar"
	// edgarMinYear and edgarMaxYear bound an annual report's period in days.
	edgarMinYear = 340
	edgarMaxYear = 390
)

// edgarFact is one reported value of a company concept.
type edgarFact struct {
	Start string  `json:"start"`
	End   string  `json:"end"`
	Val   float64 `json:"val"`
	Form  string  `json:"form"`
	Filed string  `json:"filed"`
}

// edgarAnnual is the value of the newest fiscal year in facts reported in an annual report filed before
// day, in its latest version filed before day, and that year's end date.
func edgarAnnual(facts []edgarFact, day string) (float64, string, bool) {
	var best edgarFact
	for _, f := range facts {
		if !strings.HasPrefix(f.Form, "10-K") || f.Start == "" || f.Filed >= day {
			continue
		}
		start, err1 := time.Parse(shared.DateLayout, f.Start)
		end, err2 := time.Parse(shared.DateLayout, f.End)
		if err1 != nil || err2 != nil {
			continue
		}
		if days := end.Sub(start).Hours() / 24; days < edgarMinYear || days > edgarMaxYear {
			continue
		}
		if f.End > best.End || f.End == best.End && f.Filed > best.Filed {
			best = f
		}
	}
	return best.Val, best.End, best.End != ""
}

// edgarInstant is the newest balance sheet value in facts (no start date) from a 10-K or 10-Q filed
// before day, in its latest version filed before day.
func edgarInstant(facts []edgarFact, day string) (float64, bool) {
	var best edgarFact
	for _, f := range facts {
		if f.Start != "" || !(strings.HasPrefix(f.Form, "10-K") || strings.HasPrefix(f.Form, "10-Q")) || f.Filed >= day {
			continue
		}
		if f.End > best.End || f.End == best.End && f.Filed > best.Filed {
			best = f
		}
	}
	return best.Val, best.End != ""
}

// edgarFacts are the three concepts the snapshots need.
type edgarFacts struct{ eps, income, equity []edgarFact }

// edgarSnapshot rebuilds the fundamentals of a US stock as of day (filings before it) at price.
func edgarSnapshot(facts edgarFacts, day string, price *float64) *FundamentalsSnapshot {
	snap := &FundamentalsSnapshot{Date: day, Currency: "USD", Price: price, QuoteSource: edgarQuoteSource,
		StatementSource: new(edgarQuoteSource), Missing: map[string]string{
			"shares": missingNoData, "dps": missingNoData, "foreignRate": missingNotApplicable}}
	if price == nil {
		snap.Missing["price"] = missingNoData
	}
	eps, end, ok := edgarAnnual(facts.eps, day)
	if !ok {
		snap.Missing["eps"], snap.Missing["bps"] = missingNoData, missingNoData
		return snap
	}
	snap.EPS, snap.Period = &eps, new(end[:4])
	income, incomeEnd, ok1 := edgarAnnual(facts.income, day)
	equity, ok2 := edgarInstant(facts.equity, day)
	if ok1 && ok2 && incomeEnd == end && income != 0 && eps != 0 {
		snap.BPS = new(equity * eps / income)
	} else {
		snap.Missing["bps"] = missingNoData
	}
	return snap
}

// edgarConcept reads one us-gaap concept of cik in unit; nil without one (404).
func (e *edgarSource) edgarConcept(ctx context.Context, cik int, name, unit string) ([]edgarFact, error) {
	if err := shared.Sleep(ctx, e.gap); err != nil {
		return nil, err
	}
	data, status, err := fetchStockEventResponse(ctx, stockEventsClient,
		fmt.Sprintf("%s/api/xbrl/companyconcept/CIK%010d/us-gaap/%s.json", e.data, cik, name), http.Header{"User-Agent": {e.agent}})
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", errStockEventUpstream, status)
	}
	var body struct {
		Units map[string][]edgarFact `json:"units"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("%w: malformed concept", errStockEventUpstream)
	}
	return body.Units[unit], nil
}

// edgarFactsOf reads the concepts of cik, each from its first name that has facts.
func (e *edgarSource) edgarFactsOf(ctx context.Context, cik int) (edgarFacts, error) {
	var out edgarFacts
	for _, c := range []struct {
		dst   *[]edgarFact
		unit  string
		names []string
	}{
		{&out.eps, "USD/shares", []string{"EarningsPerShareDiluted", "EarningsPerShareBasic"}},
		{&out.income, "USD", []string{"NetIncomeLoss", "ProfitLoss"}},
		{&out.equity, "USD", []string{"StockholdersEquity", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"}},
	} {
		for _, name := range c.names {
			facts, err := e.edgarConcept(ctx, cik, name, c.unit)
			if err != nil {
				return out, err
			}
			if len(facts) > 0 {
				*c.dst = facts
				break
			}
		}
	}
	return out, nil
}

// backfillEdgar rebuilds the snapshots of the US symbols of collected that need them (see the file
// comment) and returns how many rows it stored. A stock that cannot be rebuilt (no SEC ticker, no EPS,
// EPS far from KIS) is not asked again until restart; an upstream failure is retried next run.
func (c *fundamentalsCollector) backfillEdgar(ctx context.Context, collected []string, now time.Time) (int, error) {
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -fundamentalsKeepDays).Format(shared.DateLayout)
	written, rebuilt, skipped := 0, 0, 0
	defer func() {
		if rebuilt+skipped > 0 {
			log.Printf("fundamentals edgar: %d symbols rebuilt (%d rows), %d skipped", rebuilt, written, skipped)
		}
	}()
	for _, sym := range collected {
		if stockMarketOf(sym) != "US" || c.edgarTried[sym] {
			continue
		}
		var oldest string
		var withEdgar bool
		if err := c.s.db.QueryRowContext(ctx, `SELECT coalesce(min(date), ''), coalesce(max(quote_source = ?), 0)
			FROM stock_fundamentals WHERE symbol = ?`, edgarQuoteSource, sym).Scan(&oldest, &withEdgar); err != nil {
			return written, err
		}
		if oldest == "" || withEdgar || oldest <= shiftDate(keepFrom, fundamentalsFreshDays) {
			continue
		}
		if err := c.edgar.loadTickers(ctx, now); err != nil {
			return written, err
		}
		cik, ok := c.edgar.ciks[strings.ReplaceAll(sym, ".", "-")]
		candles, err := loadGradeCandles(ctx, c.s.db, sym, shiftDate(keepFrom, -7))
		if err != nil {
			return written, err
		}
		if !ok || len(candles) == 0 {
			c.edgarTried[sym] = true
			skipped++
			continue
		}
		facts, err := c.edgar.edgarFactsOf(ctx, cik)
		if err != nil {
			return written, err
		}
		c.edgarTried[sym] = true
		// EPS above the share price is another share class or unit (Berkshire reports per Class A share).
		eps, _, ok := edgarAnnual(facts.eps, now.In(newYork).Format(shared.DateLayout))
		if !ok || math.Abs(eps) >= candles[len(candles)-1].close {
			skipped++
			continue
		}
		n := 0
		for k, cd := range candles {
			if cd.date < keepFrom || cd.date >= oldest {
				continue
			}
			var price *float64
			if k > 0 {
				price = new(candles[k-1].close)
			}
			if err := storeFundamentals(ctx, c.s.db, sym, edgarSnapshot(facts, cd.date, price)); err != nil {
				return written, err
			}
			n++
		}
		written += n
		rebuilt++
	}
	return written, nil
}
