package stocks

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Domestic statements of the valuation bands (stock_valuation.go) from OpenDART, per company and periodic
// report (1분기·반기·3분기·사업보고서):
//   - fnlttSinglAcntAll (단일회사 전체 재무제표), the consolidated statements, or the separate ones for a
//     company without subsidiaries: revenue (ifrs-full_Revenue), operating income
//     (dart_OperatingIncomeLoss), net income attributable to the owners of the parent (else net income),
//     basic EPS, depreciation and amortization from the cash flow statement (the adjustments tagged as
//     such, or lines named 감가상각비·상각비), equity of the owners of the parent (else total equity), cash
//     and cash equivalents, and borrowings and bonds (tagged, or lines named …차입금·…사채·유동성장기부채).
//     Lines without a standard account id are matched by name only.
//   - stockTotqySttus (주식의 총수 현황): outstanding shares of all classes at the period end, as the
//     fundamentals' BPS uses them.
//
// Reports give the year to date and the same span a year before, so a quarter's trailing twelve months
// are its year to date plus the fiscal year before less that span; a business report's are its year.
// Quarters are dated as in a December fiscal year (03-31, 06-30, 09-30, 12-31) and count as public on
// the receipt date of the report (rcept_no). Many companies show no depreciation line in the cash flow
// statement itself (only in the notes); they get no EV/EBITDA. DART serves these statements from 2015.

// dartReports are the periodic reports of a fiscal year in filing order, with the month and day their
// quarter ends in a December year.
var dartReports = []struct{ code, monthDay string }{
	{"11013", "03-31"}, {"11012", "06-30"}, {"11014", "09-30"}, {dartAnnualReport, "12-31"},
}

// dartAccount is one line of fnlttSinglAcntAll. Income statement lines of a quarterly report give the
// quarter (thstrm_amount) and the year to date (thstrm_add_amount), with the same a year before;
// cash flow lines give the year to date as thstrm_amount and frmtrm_amount.
type dartAccount struct {
	Receipt      string `json:"rcept_no"`
	Statement    string `json:"sj_div"`
	ID           string `json:"account_id"`
	Name         string `json:"account_nm"`
	Current      string `json:"thstrm_amount"`
	CurrentYTD   string `json:"thstrm_add_amount"`
	Prior        string `json:"frmtrm_amount"`
	PriorQuarter string `json:"frmtrm_q_amount"`
	PriorYTD     string `json:"frmtrm_add_amount"`
}

// dartFigure is how one figure is found: the standard account ids in order of preference, and the names
// (without spaces) of lines that carry no standard id.
type dartFigure struct {
	statements []string
	ids        []string
	names      []string
	match      func(name string) bool // a name rule for summed figures
}

var (
	dartIncome    = []string{"IS", "CIS"}
	dartRevenue   = dartFigure{statements: dartIncome, ids: []string{"ifrs-full_Revenue"}, names: []string{"매출액", "수익(매출액)", "영업수익", "매출"}}
	dartOperate   = dartFigure{statements: dartIncome, ids: []string{"dart_OperatingIncomeLoss"}, names: []string{"영업이익", "영업이익(손실)"}}
	dartNetIncome = dartFigure{statements: dartIncome, ids: []string{"ifrs-full_ProfitLossAttributableToOwnersOfParent", "ifrs-full_ProfitLoss"},
		names: []string{"당기순이익", "당기순이익(손실)"}}
	dartEPS = dartFigure{statements: dartIncome, ids: []string{"ifrs-full_BasicEarningsLossPerShare"},
		names: []string{"기본주당이익", "기본주당이익(손실)", "기본주당순이익", "기본주당순이익(손실)"}}
	dartEquity = dartFigure{statements: []string{"BS"}, ids: []string{dartParentEquity, dartTotalEquity}}
	dartCash   = dartFigure{statements: []string{"BS"}, ids: []string{"ifrs-full_CashAndCashEquivalents"}, names: []string{"현금및현금성자산"}}
	dartDA     = dartFigure{statements: []string{"CF"}, ids: []string{"ifrs-full_AdjustmentsForDepreciationExpense",
		"ifrs-full_AdjustmentsForAmortisationExpense", "ifrs-full_AdjustmentsForDepreciationAndAmortisationExpense"},
		match: func(name string) bool {
			return (strings.Contains(name, "감가상각비") || strings.HasSuffix(name, "상각비")) &&
				!strings.Contains(name, "환입") && !strings.Contains(name, "처분")
		}}
	dartDebt = dartFigure{statements: []string{"BS"}, ids: []string{"ifrs-full_ShortTermBorrowings",
		"ifrs-full_CurrentPortionOfLongtermBorrowings", "ifrs-full_LongtermBorrowings", "ifrs-full_BondsIssued",
		"ifrs-full_CurrentBondsIssuedAndCurrentPortionOfNoncurrentBondsIssued", "ifrs-full_NoncurrentPortionOfNoncurrentBondsIssued"},
		match: func(name string) bool {
			return (strings.HasSuffix(name, "차입금") || strings.HasSuffix(name, "사채") || name == "유동성장기부채") &&
				!strings.Contains(name, "할인") && !strings.Contains(name, "할증")
		}}
)

// dartStandard reports an account id from the IFRS or DART taxonomy; others ("-표준계정코드 미사용-",
// company extensions) are matched by name.
func dartStandard(id string) bool {
	return strings.HasPrefix(id, "ifrs") || strings.HasPrefix(id, "dart_")
}

func dartName(a dartAccount) string { return strings.ReplaceAll(strings.TrimSpace(a.Name), " ", "") }

// one is the line of a single-valued figure: the first id of the list found in the first statement that
// has it, else the first nonstandard line with one of the names.
func (f dartFigure) one(rows []dartAccount) *dartAccount {
	for _, id := range f.ids {
		for _, st := range f.statements {
			for i := range rows {
				if rows[i].Statement == st && rows[i].ID == id {
					return &rows[i]
				}
			}
		}
	}
	for _, st := range f.statements {
		for i := range rows {
			if rows[i].Statement == st && !dartStandard(rows[i].ID) && slices.Contains(f.names, dartName(rows[i])) {
				return &rows[i]
			}
		}
	}
	return nil
}

// all are the lines of a summed figure: those with one of the ids, and nonstandard ones match accepts.
func (f dartFigure) all(rows []dartAccount) []dartAccount {
	var out []dartAccount
	for _, r := range rows {
		if !slices.Contains(f.statements, r.Statement) {
			continue
		}
		if slices.Contains(f.ids, r.ID) || !dartStandard(r.ID) && f.match(dartName(r)) {
			out = append(out, r)
		}
	}
	return out
}

// dartSpan is a line's year to date (ytd) and the same span a year before (prior); a business report
// needs no prior. Nil when the report leaves the figure blank.
func dartSpan(a dartAccount, report string) (ytd, prior *float64, err error) {
	pick := func(list ...string) (*float64, error) {
		for _, s := range list {
			if v, err := dartAmount(s); err != nil || v != nil {
				return v, err
			}
		}
		return nil, nil
	}
	switch {
	case report == dartAnnualReport:
		ytd, err = pick(a.Current)
		return ytd, nil, err
	case a.Statement == "CF":
		ytd, err = pick(a.Current)
		if err == nil {
			prior, err = pick(a.Prior)
		}
	case report == dartReports[0].code:
		ytd, err = pick(a.CurrentYTD, a.Current)
		if err == nil {
			prior, err = pick(a.PriorYTD, a.PriorQuarter)
		}
	default:
		ytd, err = pick(a.CurrentYTD)
		if err == nil {
			prior, err = pick(a.PriorYTD)
		}
	}
	return ytd, prior, err
}

// dartReceiptDate is the date of a DART receipt number (YYYYMMDD and a serial).
func dartReceiptDate(receipt string) (string, bool) {
	if len(receipt) < 8 {
		return "", false
	}
	t, err := time.Parse("20060102", receipt[:8])
	if err != nil {
		return "", false
	}
	return t.Format(shared.DateLayout), true
}

// dartStatements reads the full statements of one report: the consolidated ones, else the separate ones
// of a company without subsidiaries. found is false when DART has neither.
func (d *dartSource) dartStatements(ctx context.Context, corp string, year int, report string) ([]dartAccount, bool, error) {
	for _, kind := range []string{"CFS", "OFS"} {
		var body struct {
			List []dartAccount `json:"list"`
		}
		found, err := d.dartAnnual(ctx, "/api/fnlttSinglAcntAll.json", url.Values{"corp_code": {corp}, "bsns_year": {strconv.Itoa(year)},
			"reprt_code": {report}, "fs_div": {kind}}, &body)
		if err != nil {
			return nil, false, err
		}
		if found && len(body.List) > 0 {
			return body.List, true, nil
		}
	}
	return nil, false, nil
}

// dartReport is one report's quarter: the year to date and the same span a year before per flow (EPS on
// the report's share basis), the instants at the period end, and the receipt date.
type dartReport struct {
	end, filed         string
	ytd, prior         flowSet
	equity, cash, debt *float64
}

func dartReportOf(rows []dartAccount, report, end string) (dartReport, error) {
	q := dartReport{end: end}
	filed, ok := dartReceiptDate(rows[0].Receipt)
	if !ok {
		return q, fmt.Errorf("%w: malformed receipt number", errStockEventUpstream)
	}
	q.filed = filed
	for i, f := range map[int]dartFigure{flowRevenue: dartRevenue, flowOperating: dartOperate, flowNetIncome: dartNetIncome, flowEPS: dartEPS} {
		a := f.one(rows)
		if a == nil {
			continue
		}
		ytd, prior, err := dartSpan(*a, report)
		if err != nil {
			return q, err
		}
		q.ytd[i], q.prior[i] = ytd, prior
	}
	if lines := dartDA.all(rows); len(lines) > 0 {
		var ytd, prior float64
		ytdOK, priorOK := false, true
		for _, a := range lines {
			y, p, err := dartSpan(a, report)
			if err != nil {
				return q, err
			}
			if y != nil {
				ytd += *y
				ytdOK = true
			}
			if p != nil {
				prior += *p
			} else {
				priorOK = false
			}
		}
		// Adjustments are added back as positive amounts; a sign flipped by the filer does not change them.
		if ytdOK {
			q.ytd[flowDepreciation] = new(abs64(ytd))
		}
		if ytdOK && priorOK && report != dartAnnualReport {
			q.prior[flowDepreciation] = new(abs64(prior))
		}
	}
	instant := func(f dartFigure) (*float64, error) {
		if a := f.one(rows); a != nil {
			return dartAmount(a.Current)
		}
		return nil, nil
	}
	var err error
	if q.equity, err = instant(dartEquity); err != nil {
		return q, err
	}
	if q.cash, err = instant(dartCash); err != nil {
		return q, err
	}
	if lines := dartDebt.all(rows); len(lines) > 0 {
		var total float64
		for _, a := range lines {
			v, err := dartAmount(a.Current)
			if err != nil {
				return q, err
			}
			if v != nil {
				total += *v
			}
		}
		q.debt = &total
	}
	return q, nil
}

func abs64(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// fetchDart reads symbol's quarters from DART and returns them with the stored ones it did not read again.
// A first fetch reads every report of the last valuationYears + 1 years; later ones only the quarters
// that ended within valuationRecentDays. A company without a DART corp code (funds, preferred shares)
// has none.
func (v *valuationService) fetchDart(ctx context.Context, symbol string, splits []stockSplit, now time.Time) ([]valuationPeriod, error) {
	corp, ok, err := v.dart.corpCode(ctx, symbol, now)
	if err != nil || !ok {
		return nil, err
	}
	stored, err := v.loadPeriods(ctx, symbol)
	if err != nil {
		return nil, err
	}
	at, err := v.fetchedAt(ctx, symbol)
	if err != nil {
		return nil, err
	}
	first := at == nil
	today := marketToday(symbol, now)
	periods := map[string]valuationPeriod{}
	// The fiscal years a quarter's trailing twelve months add, EPS on today's basis.
	years := map[int]flowSet{}
	for _, p := range stored {
		periods[p.end] = p
		if strings.HasSuffix(p.end, "-12-31") {
			fy := p.flows
			if fy[flowEPS] != nil {
				fy[flowEPS] = new(*fy[flowEPS] * splitRatio(splits, today, p.basis))
			}
			years[atoiYear(p.end)] = fy
		}
	}
	recent := addDate(today, -valuationRecentDays)
	year := now.In(shared.Seoul).Year()
	for y := year - valuationYears - 1; y <= year; y++ {
		for _, rep := range dartReports {
			end := fmt.Sprintf("%d-%s", y, rep.monthDay)
			if end >= today || !first && end < recent {
				continue
			}
			rows, found, err := v.dart.dartStatements(ctx, corp, y, rep.code)
			if err != nil {
				return nil, err
			}
			if !found {
				continue
			}
			q, err := dartReportOf(rows, rep.code, end)
			if err != nil {
				return nil, err
			}
			shares, err := v.dart.outstandingShares(ctx, url.Values{"corp_code": {corp}, "bsns_year": {strconv.Itoa(y)}, "reprt_code": {rep.code}})
			if err != nil {
				return nil, err
			}
			p := dartPeriod(q, rep.code, years[y-1], shares, splits, today)
			if rep.code == dartAnnualReport {
				years[y] = p.flows
			}
			periods[end] = p
		}
	}
	out := make([]valuationPeriod, 0, len(periods))
	for _, p := range periods {
		out = append(out, p)
	}
	return out, nil
}

// dartPeriod is q's quarter on the share basis of today: a business report's flows as reported, another
// report's year to date plus fy (the fiscal year before, on today's basis) less the same span a year before.
func dartPeriod(q dartReport, report string, fy flowSet, shares *float64, splits []stockSplit, today string) valuationPeriod {
	p := valuationPeriod{end: q.end, filed: q.filed, basis: today, equity: q.equity, cash: q.cash, debt: q.debt}
	// EPS is restated for the splits before the filing (K-IFRS 1033); the share count is the period end's.
	epsScale := splitRatio(splits, today, q.filed)
	for i := range flowCount {
		ytd, prior := q.ytd[i], q.prior[i]
		if i == flowEPS {
			if ytd != nil {
				ytd = new(*ytd * epsScale)
			}
			if prior != nil {
				prior = new(*prior * epsScale)
			}
		}
		switch {
		case report == dartAnnualReport:
			p.flows[i] = ytd
		case ytd != nil && prior != nil && fy[i] != nil:
			p.flows[i] = new(*ytd + *fy[i] - *prior)
		}
	}
	if shares != nil {
		p.shares = new(*shares / splitRatio(splits, today, q.end))
	}
	return p
}

func atoiYear(date string) int {
	y, _ := strconv.Atoi(date[:4])
	return y
}
