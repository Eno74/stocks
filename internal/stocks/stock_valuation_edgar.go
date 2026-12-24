package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// US statements of the valuation bands (stock_valuation.go) from SEC EDGAR XBRL company facts: one call per
// company (api/xbrl/companyfacts), us-gaap facts of 10-K and 10-Q filings only. Companies tag one figure
// with different concepts over the years (SalesRevenueNet, then RevenueFromContractWithCustomer…), so each
// figure reads a list of concepts and takes, per period, the concept that reported it first (the earlier
// in the list on the same day).
//   - Flows over the trailing twelve months: a fiscal year as its 10-K reports it; for another quarter,
//     the year-to-date figure plus the fiscal year before less the same span a year earlier (a 10-Q
//     reports both). Revenue; operating income; depreciation and amortization (else depreciation plus
//     amortization of intangibles); net income attributable to the parent; diluted (else basic) EPS.
//   - At the quarter end: stockholders' equity of the parent; cash and cash equivalents; debt: long-term
//     debt with its current part (else the noncurrent and current parts), plus short-term borrowings and
//     commercial paper, or current debt as one figure when no current long-term debt is tagged.
//   - Shares: the diluted (else basic) weighted average of the shortest period ending at the quarter end;
//     without it, trailing net income over trailing EPS.
//
// Figures are as first reported: a quarter counts as public from the first filing that reported it, and
// every part of it is the version known on that day, so later restatements (a business sold and moved to
// discontinued operations) do not reach back. Per-share values are put on the share basis of the fetch
// with the stored splits after their version's filing (a filing restates the periods it shows for the
// splits before it). Companies filing 20-F or 40-F (foreign issuers) have no such facts and get no quarters.

// edgarValuationConcepts are the us-gaap concepts each figure reads, in order of preference, and their unit.
var edgarValuationConcepts = map[string]struct {
	unit  string
	names []string
}{
	"revenue": {"USD", []string{"Revenues", "RevenuesNetOfInterestExpense", "RevenueFromContractWithCustomerExcludingAssessedTax",
		"RevenueFromContractWithCustomerIncludingAssessedTax", "SalesRevenueNet"}},
	"operating": {"USD", []string{"OperatingIncomeLoss"}},
	"da": {"USD", []string{"DepreciationDepletionAndAmortization", "DepreciationAmortizationAndAccretionNet",
		"DepreciationAndAmortization"}},
	"depreciation": {"USD", []string{"Depreciation"}},
	"amortization": {"USD", []string{"AmortizationOfIntangibleAssets"}},
	"netIncome":    {"USD", []string{"NetIncomeLoss", "ProfitLoss"}},
	"eps":          {"USD/shares", []string{"EarningsPerShareDiluted", "EarningsPerShareBasicAndDiluted", "EarningsPerShareBasic"}},
	"shares": {"shares", []string{"WeightedAverageNumberOfDilutedSharesOutstanding",
		"WeightedAverageNumberOfShareOutstandingBasicAndDiluted", "WeightedAverageNumberOfSharesOutstandingBasic"}},
	"equity": {"USD", []string{"StockholdersEquity", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"}},
	"cash": {"USD", []string{"CashAndCashEquivalentsAtCarryingValue",
		"CashCashEquivalentsRestrictedCashAndRestrictedCashEquivalents"}},
	"debtTotal":      {"USD", []string{"LongTermDebt", "LongTermDebtAndCapitalLeaseObligationsIncludingCurrentMaturities"}},
	"debtNoncurrent": {"USD", []string{"LongTermDebtNoncurrent", "LongTermDebtAndCapitalLeaseObligations"}},
	"debtCurrent":    {"USD", []string{"LongTermDebtCurrent", "LongTermDebtAndCapitalLeaseObligationsCurrent"}},
	"debtShort":      {"USD", []string{"ShortTermBorrowings"}},
	"paper":          {"USD", []string{"CommercialPaper"}},
	"currentDebt":    {"USD", []string{"DebtCurrent"}},
}

// edgarVersion is one filing's value of a period (on the fetch's share basis for EPS and shares).
type edgarVersion struct {
	val   float64
	filed string
}

// edgarSpan is one period of a figure with every filed version, oldest filing first. An instant (balance
// sheet) has no start.
type edgarSpan struct {
	start, end string
	versions   []edgarVersion
}

func (s edgarSpan) days() int {
	if s.start == "" {
		return -1
	}
	return dayDiff(s.start, s.end)
}

func (s edgarSpan) fiscalYear() bool { return s.days() >= edgarMinYear && s.days() <= edgarMaxYear }

// yearToDate reports a span of one to three quarters. They need not be of 13 weeks: some companies'
// quarters have 12, and one that moves its fiscal year reports other spans.
func (s edgarSpan) yearToDate() bool { return s.days() >= 80 && s.days() <= 290 }

// first is the value as first reported and the date of that filing.
func (s edgarSpan) first() (float64, string) { return s.versions[0].val, s.versions[0].filed }

// asOf is the latest version filed on or before date, else the first one (a period the company tagged
// only in a later filing).
func (s edgarSpan) asOf(date string) float64 {
	v := s.versions[0].val
	for _, x := range s.versions[1:] {
		if x.filed <= date {
			v = x.val
		}
	}
	return v
}

// edgarSeries is one figure's spans by end date.
type edgarSeries map[string][]edgarSpan

// edgarMerge reads the facts of names (concept name -> facts in the figure's unit) as one series: per
// period the name that reported it first, the earlier in names on the same day, with scale applied to
// each version.
func edgarMerge(facts map[string][]edgarFact, names []string, scale func(val float64, filed string) float64) edgarSeries {
	type period struct{ start, end string }
	spans := map[period]edgarSpan{}
	for _, name := range names {
		own := map[period]edgarSpan{}
		for _, f := range facts[name] {
			if !strings.HasPrefix(f.Form, "10-K") && !strings.HasPrefix(f.Form, "10-Q") || f.End == "" || f.Filed == "" {
				continue
			}
			k := period{f.Start, f.End}
			s := own[k]
			s.start, s.end = f.Start, f.End
			v := f.Val
			if scale != nil {
				v = scale(v, f.Filed)
			}
			s.versions = append(s.versions, edgarVersion{v, f.Filed})
			own[k] = s
		}
		for k, s := range own {
			slices.SortStableFunc(s.versions, func(a, b edgarVersion) int { return strings.Compare(a.filed, b.filed) })
			if old, ok := spans[k]; !ok || s.versions[0].filed < old.versions[0].filed {
				spans[k] = s
			}
		}
	}
	out := edgarSeries{}
	for _, s := range spans {
		out[s.end] = append(out[s.end], s)
	}
	return out
}

// ttm is the trailing twelve months ending at end as first reported, and the date of that filing.
func (es edgarSeries) ttm(end string) (float64, string, bool) {
	var ytd []edgarSpan
	for _, s := range es[end] {
		if s.fiscalYear() {
			v, filed := s.first()
			return v, filed, true
		}
		if s.yearToDate() {
			ytd = append(ytd, s)
		}
	}
	slices.SortFunc(ytd, func(a, b edgarSpan) int { return b.days() - a.days() })
	for _, y := range ytd {
		val, filed := y.first()
		// The fiscal year that ended the day before y started (52/53-week years end on a weekday).
		var fy *edgarSpan
		for e := addDate(y.start, -4); e < y.start; e = addDate(e, 1) {
			for _, s := range es[e] {
				if s.fiscalYear() {
					fy = new(s)
				}
			}
		}
		if fy == nil {
			continue
		}
		year := fy.asOf(filed)
		// The same span a year earlier: it starts with that fiscal year.
		back := addYears(end, -1)
		for d := -7; d <= 7; d++ {
			for _, s := range es[addDate(back, d)] {
				if s.start == "" || abs(dayDiff(s.start, fy.start)) > 4 || abs(s.days()-y.days()) > 7 {
					continue
				}
				return val + year - s.asOf(filed), filed, true
			}
		}
	}
	return 0, "", false
}

// at is the instant value at end as first reported, and the date of that filing.
func (es edgarSeries) at(end string) (float64, string, bool) {
	for _, s := range es[end] {
		if s.start == "" {
			v, filed := s.first()
			return v, filed, true
		}
	}
	return 0, "", false
}

// shortest is the value as first reported of the shortest span of at least a quarter ending at end.
func (es edgarSeries) shortest(end string) (float64, string, bool) {
	var best *edgarSpan
	for _, s := range es[end] {
		if s.days() >= 80 && (best == nil || s.days() < best.days()) {
			best = new(s)
		}
	}
	if best == nil {
		return 0, "", false
	}
	v, filed := best.first()
	return v, filed, true
}

// edgarValuationPeriods builds the quarters ending from cutoff on out of facts (figure -> concept name ->
// facts in the figure's unit), per-share figures on the share basis of basis.
func edgarValuationPeriods(facts map[string]map[string][]edgarFact, splits []stockSplit, basis, cutoff string) []valuationPeriod {
	series := map[string]edgarSeries{}
	for figure, c := range edgarValuationConcepts {
		var scale func(float64, string) float64
		switch figure {
		case "eps":
			scale = func(v float64, filed string) float64 { return v * splitRatio(splits, basis, filed) }
		case "shares":
			scale = func(v float64, filed string) float64 { return v / splitRatio(splits, basis, filed) }
		}
		series[figure] = edgarMerge(facts[figure], c.names, scale)
	}
	ends := map[string]bool{}
	for _, figure := range []string{"revenue", "netIncome"} {
		for end, spans := range series[figure] {
			for _, s := range spans {
				if end >= cutoff && (s.fiscalYear() || s.yearToDate()) {
					ends[end] = true
				}
			}
		}
	}
	var out []valuationPeriod
	for end := range ends {
		p := valuationPeriod{end: end, basis: basis}
		filed := ""
		note := func(first string) {
			if filed == "" || first < filed {
				filed = first
			}
		}
		flow := func(i int, figure string) {
			if v, first, ok := series[figure].ttm(end); ok {
				p.flows[i] = new(v)
				note(first)
			}
		}
		instant := func(figure string) *float64 {
			v, first, ok := series[figure].at(end)
			if !ok {
				return nil
			}
			note(first)
			return new(v)
		}
		flow(flowRevenue, "revenue")
		flow(flowOperating, "operating")
		flow(flowDepreciation, "da")
		flow(flowNetIncome, "netIncome")
		flow(flowEPS, "eps")
		if p.flows[flowDepreciation] == nil {
			if dep, _, ok := series["depreciation"].ttm(end); ok {
				amort, _, _ := series["amortization"].ttm(end)
				p.flows[flowDepreciation] = new(dep + amort)
			}
		}
		p.equity, p.cash = instant("equity"), instant("cash")
		p.debt = edgarDebt(series, end)
		if v, _, ok := series["shares"].shortest(end); ok && v > 0 {
			p.shares = new(v)
		} else if ni, eps := p.flows[flowNetIncome], p.flows[flowEPS]; ni != nil && eps != nil && *eps != 0 && *ni / *eps > 0 {
			p.shares = new(*ni / *eps)
		}
		// A quarter seen only as a comparative before the first fiscal year has nothing to value with.
		if filed == "" || p.flows == (flowSet{}) && p.equity == nil {
			continue
		}
		p.filed = filed
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b valuationPeriod) int { return strings.Compare(a.end, b.end) })
	return out
}

// edgarDebt is the interest-bearing debt at end (see the file comment); nil when none of it is tagged.
func edgarDebt(series map[string]edgarSeries, end string) *float64 {
	var total float64
	found := false
	add := func(figure string) bool {
		v, _, ok := series[figure].at(end)
		if ok {
			total += v
			found = true
		}
		return ok
	}
	current := false
	if !add("debtTotal") {
		add("debtNoncurrent")
		current = add("debtCurrent")
	} else {
		current = true
	}
	short := add("debtShort")
	short = add("paper") || short
	if !current && !short {
		add("currentDebt")
	}
	if !found {
		return nil
	}
	return &total
}

// companyFacts reads the facts of cik that edgarValuationConcepts names: figure -> concept name -> facts in
// the figure's unit. A company EDGAR does not know (404) has none.
func (e *edgarSource) companyFacts(ctx context.Context, cik int) (map[string]map[string][]edgarFact, error) {
	if err := shared.Sleep(ctx, e.gap); err != nil {
		return nil, err
	}
	data, status, err := fetchStockEventResponse(ctx, stockEventsClient,
		fmt.Sprintf("%s/api/xbrl/companyfacts/CIK%010d.json", e.data, cik), http.Header{"User-Agent": {e.agent}})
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
		Facts struct {
			USGAAP map[string]json.RawMessage `json:"us-gaap"`
		} `json:"facts"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("%w: malformed company facts", errStockEventUpstream)
	}
	out := map[string]map[string][]edgarFact{}
	for figure, c := range edgarValuationConcepts {
		out[figure] = map[string][]edgarFact{}
		for _, name := range c.names {
			raw, ok := body.Facts.USGAAP[name]
			if !ok {
				continue
			}
			var concept struct {
				Units map[string][]edgarFact `json:"units"`
			}
			if json.Unmarshal(raw, &concept) != nil {
				return nil, fmt.Errorf("%w: malformed company facts", errStockEventUpstream)
			}
			out[figure][name] = concept.Units[c.unit]
		}
	}
	return out, nil
}

// fetchEdgar reads symbol's quarters from EDGAR; a symbol without a CIK or facts has none.
func (v *valuationService) fetchEdgar(ctx context.Context, symbol string, splits []stockSplit, now time.Time) ([]valuationPeriod, error) {
	if err := v.edgar.loadTickers(ctx, now); err != nil {
		return nil, err
	}
	cik, ok := v.edgar.ciks[strings.ReplaceAll(symbol, ".", "-")]
	if !ok {
		return nil, nil
	}
	facts, err := v.edgar.companyFacts(ctx, cik)
	if err != nil || facts == nil {
		return nil, err
	}
	today := marketToday(symbol, now)
	return edgarValuationPeriods(facts, splits, today, addYears(today, -valuationYears-1)), nil
}
