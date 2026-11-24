package stocks

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"dashboard/internal/shared"
)

// KIS quotations behind the investor flows (stock_flows.go), domestic market data only (KRX, market
// code J). Each answers trading days newest first, ending at the date asked; days without a row
// (holidays) are skipped by KIS.
//   - 종목별 투자자매매동향(일별) (investor-trade-by-stock-daily): 30 days ending at FID_INPUT_DATE_1, with
//     the net buy value of individuals (prsn), foreigners (frgn) and institutions (orgn) in million
//     KRW and the traded value (acml_tr_pbmn) in KRW. Asked for today during the session it fails
//     (OPSQ2001), so the collector asks for days before today only. A code KIS does not list answers
//     rows with dates and empty prices.
//   - 국내주식 공매도 일별추이 (daily-short-sale): up to 100 days between FID_INPUT_DATE_1 and _2: volume
//     (acml_vol) and short-sold volume (ssts_cntg_qty). An unknown code answers empty objects.
//   - 종목별 일별 대차거래추이 (daily-loan-trans): up to 100 days between START_DATE and END_DATE: the
//     lending balance in shares (rmnd_stcn) and in million KRW (rmnd_amt). It lags the other two by
//     about a day.

const (
	kisInvestorFlowPath = "/uapi/domestic-stock/v1/quotations/investor-trade-by-stock-daily"
	kisInvestorFlowTR   = "FHPTJ04160001"
	kisShortSalePath    = "/uapi/domestic-stock/v1/quotations/daily-short-sale"
	kisShortSaleTR      = "FHPST04830000"
	kisLendingPath      = "/uapi/domestic-stock/v1/quotations/daily-loan-trans"
	kisLendingTR        = "HHPST074500C0"
	// kisInvestorFlowPage and kisFlowRangePage are the most rows one call answers.
	kisInvestorFlowPage = 30
	kisFlowRangePage    = 100
	// kisMillion converts the million-KRW amounts to KRW.
	kisMillion = 1e6
)

// kisFlowDate parses a KIS YYYYMMDD date; ok false for a blank or malformed one.
func kisFlowDate(s string) (string, bool) {
	d, err := time.Parse(kisDay, strings.TrimSpace(s))
	if err != nil {
		return "", false
	}
	return d.Format(shared.DateLayout), true
}

func scaled(v *float64, by float64) *float64 {
	if v == nil {
		return nil
	}
	return new(*v * by)
}

// investorFlows is the net buying by investor type of symbol over the kisInvestorFlowPage trading
// days ending at the Seoul date end (YYYY-MM-DD), newest first. Rows without a traded value (a code
// KIS does not list) are dropped.
func (c *kisClient) investorFlows(ctx context.Context, symbol, end string) ([]flowRow, error) {
	data, err := c.call(ctx, kisInvestorFlowPath, kisInvestorFlowTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol}, "FID_INPUT_DATE_1": {strings.ReplaceAll(end, "-", "")},
		"FID_ORG_ADJ_PRC": {""}, "FID_ETC_CLS_CODE": {""},
	})
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []struct {
			Date        string `json:"stck_bsop_date"`
			Close       string `json:"stck_clpr"`
			Traded      string `json:"acml_tr_pbmn"`
			Individual  string `json:"prsn_ntby_tr_pbmn"`
			Foreign     string `json:"frgn_ntby_tr_pbmn"`
			Institution string `json:"orgn_ntby_tr_pbmn"`
		} `json:"output2"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisInvestorFlowPath)
	}
	out := make([]flowRow, 0, len(body.Output))
	for _, o := range body.Output {
		date, ok := kisFlowDate(o.Date)
		if !ok || strings.TrimSpace(o.Close) == "" || strings.TrimSpace(o.Traded) == "" {
			continue
		}
		traded, err1 := kisNumber(o.Traded)
		ind, err2 := kisNumber(o.Individual)
		frgn, err3 := kisNumber(o.Foreign)
		inst, err4 := kisNumber(o.Institution)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || *traded < 0 || ind == nil || frgn == nil || inst == nil {
			return nil, badKis(kisInvestorFlowPath)
		}
		out = append(out, flowRow{date: date, traded: traded,
			individual: scaled(ind, kisMillion), foreign: scaled(frgn, kisMillion), institution: scaled(inst, kisMillion)})
	}
	return out, nil
}

// shortSales is the daily short selling of symbol between the Seoul dates from and to, newest first,
// at most kisFlowRangePage days.
func (c *kisClient) shortSales(ctx context.Context, symbol, from, to string) ([]flowRow, error) {
	data, err := c.call(ctx, kisShortSalePath, kisShortSaleTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol},
		"FID_INPUT_DATE_1": {strings.ReplaceAll(from, "-", "")}, "FID_INPUT_DATE_2": {strings.ReplaceAll(to, "-", "")},
	})
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []struct {
			Date   string `json:"stck_bsop_date"`
			Volume string `json:"acml_vol"`
			Short  string `json:"ssts_cntg_qty"`
		} `json:"output2"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisShortSalePath)
	}
	out := make([]flowRow, 0, len(body.Output))
	for _, o := range body.Output {
		date, ok := kisFlowDate(o.Date)
		if !ok {
			continue // an unknown code answers empty objects
		}
		vol, err1 := kisNumber(o.Volume)
		short, err2 := kisNumber(o.Short)
		if err1 != nil || err2 != nil || vol == nil || short == nil || *vol < 0 || *short < 0 {
			return nil, badKis(kisShortSalePath)
		}
		out = append(out, flowRow{date: date, volume: vol, short: short})
	}
	return out, nil
}

// lendingBalances is the daily lending balance of symbol between the Seoul dates from and to, newest
// first, at most kisFlowRangePage days.
func (c *kisClient) lendingBalances(ctx context.Context, symbol, from, to string) ([]flowRow, error) {
	data, err := c.call(ctx, kisLendingPath, kisLendingTR, url.Values{
		"MRKT_DIV_CLS_CODE": {"3"}, "MKSC_SHRN_ISCD": {symbol}, // 3: one stock
		"START_DATE": {strings.ReplaceAll(from, "-", "")}, "END_DATE": {strings.ReplaceAll(to, "-", "")}, "CTS": {""},
	})
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []struct {
			Date    string `json:"bsop_date"`
			Balance string `json:"rmnd_stcn"`
			Amount  string `json:"rmnd_amt"`
		} `json:"output1"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisLendingPath)
	}
	out := make([]flowRow, 0, len(body.Output))
	for _, o := range body.Output {
		date, ok := kisFlowDate(o.Date)
		if !ok {
			continue
		}
		bal, err1 := kisNumber(o.Balance)
		amt, err2 := kisNumber(o.Amount)
		if err1 != nil || err2 != nil || bal == nil || *bal < 0 || amt != nil && *amt < 0 {
			return nil, badKis(kisLendingPath)
		}
		out = append(out, flowRow{date: date, lending: bal, lendingValue: scaled(amt, kisMillion)})
	}
	return out, nil
}
