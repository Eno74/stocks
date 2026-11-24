package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dashboard/internal/shared"
)

// OpenDART business reports (사업보고서) behind the domestic fundamentals (stock_fundamentals.go), three
// periodic-report APIs per company and fiscal year:
//   - alotMatter (배당에 관한 사항): EPS (주당순이익, consolidated when filed) and the cash dividend per
//     common share (주당 현금배당금, "-" when none was paid).
//   - stockTotqySttus (주식의 총수 현황): outstanding shares (유통주식수) of all classes.
//   - fnlttSinglAcntAll (단일회사 전체 재무제표): equity attributable to owners of the parent from the
//     consolidated statements, or total equity from the separate ones for companies without subsidiaries.
//
// BPS is that equity over the outstanding shares of all classes, as KRX computes it. The newest
// fiscal year is the last calendar year once its report is filed (by the end of March), else the one
// before. Preferred shares, funds and SPACs have no DART corp code and are not covered.

const (
	dartAnnualReport = "11011" // 사업보고서
	dartParentEquity = "ifrs-full_EquityAttributableToOwnersOfParent"
	dartTotalEquity  = "ifrs-full_Equity"
	dartNoData       = "013" // status: nothing for the query
)

// dartAnnual GETs one periodic-report API into out; found false: DART has nothing for the query.
func (d *dartSource) dartAnnual(ctx context.Context, path string, q url.Values, out any) (bool, error) {
	data, err := d.get(ctx, path, q)
	if err != nil {
		return false, err
	}
	var head struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(data, &head) != nil {
		return false, fmt.Errorf("%w: malformed %s", errStockEventUpstream, path)
	}
	switch head.Status {
	case "000":
	case dartNoData:
		return false, nil
	default:
		return false, fmt.Errorf("%w: %s status %s", errStockEventUpstream, path, head.Status)
	}
	if json.Unmarshal(data, out) != nil {
		return false, fmt.Errorf("%w: malformed %s", errStockEventUpstream, path)
	}
	return true, nil
}

// dartAmount parses a DART figure such as "1,668" or "-1,234"; "-" and blank are nil.
func dartAmount(s string) (*float64, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" || s == "-" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !finiteOrNil(&v) {
		return nil, fmt.Errorf("%w: malformed figure", errStockEventUpstream)
	}
	return &v, nil
}

type dartAlotRow struct {
	Item  string `json:"se"`
	Kind  string `json:"stock_knd"`
	Value string `json:"thstrm"`
}

// dartDividendFigures picks EPS (consolidated first) and the cash dividend per common share from the
// alotMatter rows. A report without a dividend row paid none.
func dartDividendFigures(rows []dartAlotRow) (eps *float64, dps float64, err error) {
	epsRank := 0
	for _, r := range rows {
		item := strings.ReplaceAll(r.Item, " ", "")
		switch {
		case strings.Contains(item, "주당순이익") && (r.Kind == "-" || r.Kind == "" || r.Kind == "보통주"):
			rank := 1
			if strings.HasPrefix(item, "(연결)") {
				rank = 2
			}
			if rank <= epsRank {
				continue
			}
			v, err := dartAmount(r.Value)
			if err != nil {
				return nil, 0, err
			}
			if v != nil {
				eps, epsRank = v, rank
			}
		case item == "주당현금배당금(원)" && r.Kind == "보통주":
			v, err := dartAmount(r.Value)
			if err != nil {
				return nil, 0, err
			}
			if v != nil {
				dps = *v
			}
		}
	}
	return eps, dps, nil
}

// annualStatements reads EPS, BPS and the dividend per share of symbol from its newest business report.
func (d *dartSource) annualStatements(ctx context.Context, symbol string, now time.Time) (fundamentalsStatements, error) {
	corp, ok, err := d.corpCode(ctx, symbol, now)
	if err != nil {
		return fundamentalsStatements{}, err
	}
	if !ok {
		return fundamentalsStatements{missing: missingAll(statementFields["KR"], missingNotCovered)}, nil
	}
	last := now.In(shared.Seoul).Year() - 1
	for _, year := range []int{last, last - 1} {
		q := func() url.Values {
			return url.Values{"corp_code": {corp}, "bsns_year": {strconv.Itoa(year)}, "reprt_code": {dartAnnualReport}}
		}
		var alot struct {
			List []dartAlotRow `json:"list"`
		}
		found, err := d.dartAnnual(ctx, "/api/alotMatter.json", q(), &alot)
		if err != nil {
			return fundamentalsStatements{}, err
		}
		if !found {
			continue
		}
		st := fundamentalsStatements{period: new(strconv.Itoa(year)), missing: map[string]string{}}
		eps, dps, err := dartDividendFigures(alot.List)
		if err != nil {
			return fundamentalsStatements{}, err
		}
		st.eps, st.dps = eps, &dps
		if eps == nil {
			st.missing["eps"] = missingNoData
		}
		shares, err := d.outstandingShares(ctx, q())
		if err != nil {
			return fundamentalsStatements{}, err
		}
		equity, err := d.parentEquity(ctx, q())
		if err != nil {
			return fundamentalsStatements{}, err
		}
		if shares != nil && equity != nil {
			st.bps = new(*equity / *shares)
		} else {
			st.missing["bps"] = missingNoData
		}
		return st, nil
	}
	return fundamentalsStatements{missing: missingAll(statementFields["KR"], missingNoData)}, nil
}

// outstandingShares is the 합계 (all classes) outstanding share count of the report, or nil.
func (d *dartSource) outstandingShares(ctx context.Context, q url.Values) (*float64, error) {
	var body struct {
		List []struct {
			Item        string `json:"se"`
			Outstanding string `json:"distb_stock_co"`
		} `json:"list"`
	}
	found, err := d.dartAnnual(ctx, "/api/stockTotqySttus.json", q, &body)
	if err != nil || !found {
		return nil, err
	}
	for _, r := range body.List {
		if strings.TrimSpace(r.Item) != "합계" {
			continue
		}
		v, err := dartAmount(r.Outstanding)
		if err != nil || v == nil || *v <= 0 {
			return nil, err
		}
		return v, nil
	}
	return nil, nil
}

// parentEquity is the year-end equity attributable to owners of the parent from the consolidated
// statements, or total equity from the separate ones when the company files no consolidated
// statements; nil when neither is filed.
func (d *dartSource) parentEquity(ctx context.Context, q url.Values) (*float64, error) {
	for _, fs := range []string{"CFS", "OFS"} {
		q.Set("fs_div", fs)
		var body struct {
			List []struct {
				Statement string `json:"sj_div"`
				Account   string `json:"account_id"`
				Amount    string `json:"thstrm_amount"`
			} `json:"list"`
		}
		found, err := d.dartAnnual(ctx, "/api/fnlttSinglAcntAll.json", q, &body)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		var parent, total *float64
		for _, r := range body.List {
			if r.Statement != "BS" || r.Account != dartParentEquity && r.Account != dartTotalEquity {
				continue
			}
			v, err := dartAmount(r.Amount)
			if err != nil {
				return nil, err
			}
			if r.Account == dartParentEquity {
				parent = v
			} else {
				total = v
			}
		}
		if parent != nil {
			return parent, nil
		}
		return total, nil
	}
	return nil, nil
}
