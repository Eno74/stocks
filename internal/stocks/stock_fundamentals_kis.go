package stocks

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// KIS quotations behind the fundamentals (stock_fundamentals.go), market data only:
//   - 주식현재가 시세 (inquire-price): domestic price, listed shares (lstn_stcn) and shares held by
//     foreigners (frgn_hldn_qty). Its hts_frgn_ehrt is the exhaustion of the foreign limit, which
//     equals ownership only for stocks without a limit, so ownership is computed from the holdings.
//   - 해외주식 현재가상세 (price-detail): US price, shares (shar), EPS (epsx) and BPS (bpsx). Funds
//     answer EPS and BPS 0. A symbol asked on the wrong exchange answers empty fields.
//   - 해외주식 기간별권리조회 (period-rights): US cash dividends by local record date, 100 rows a page;
//     the response header tr_cont F or M announces another page, asked for with tr_cont N and the
//     body's ctx_area_nk50/ctx_area_fk50.

const (
	kisDomesticPricePath  = "/uapi/domestic-stock/v1/quotations/inquire-price"
	kisDomesticPriceTR    = "FHKST01010100"
	kisOverseasDetailPath = "/uapi/overseas-price/v1/quotations/price-detail"
	kisOverseasDetailTR   = "HHDFS76200200"
	kisRightsPath         = "/uapi/overseas-price/v1/quotations/period-rights"
	kisRightsTR           = "CTRGT011R"
	// kisCashDividend is the rights type code of a cash dividend.
	kisCashDividend = "03"
	// kisRightsMaxPages caps the pages of one rights query; a year of dividends fits in one.
	kisRightsMaxPages = 3
)

// kisExchanges are the US exchanges tried in order, with the product type code the rights quotation
// takes for them.
var kisExchanges = []struct{ code, product string }{{"NAS", "512"}, {"NYS", "513"}, {"AMS", "529"}}

// kisOverseasSymbol is the KIS form of a Toss US symbol: class shares use a slash (BRK.B is BRK/B).
func kisOverseasSymbol(symbol string) string { return strings.ReplaceAll(symbol, ".", "/") }

// kisNumber parses a KIS number; blank is nil.
func kisNumber(s string) (*float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var p numParser
	v := p.num(s)
	return &v, p.err
}

// kisPositive parses a KIS number; blank, zero or negative is nil.
func kisPositive(s string) (*float64, error) {
	v, err := kisNumber(s)
	if err != nil || v == nil || *v <= 0 {
		return nil, err
	}
	return v, nil
}

// kisNonZero parses a KIS figure; blank or zero is nil: KIS fills figures it does not have with 0
// (fund EPS and BPS).
func kisNonZero(s string) (*float64, error) {
	v, err := kisNumber(s)
	if err != nil || v == nil || *v == 0 {
		return nil, err
	}
	return v, nil
}

// domesticFundamentals is the KIS quote of a domestic stock; ok false: KIS quotes no price for it.
func (c *kisClient) domesticFundamentals(ctx context.Context, symbol string) (fundamentalsQuote, bool, error) {
	data, err := c.call(ctx, kisDomesticPricePath, kisDomesticPriceTR,
		url.Values{"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol}})
	if err != nil {
		return fundamentalsQuote{}, false, err
	}
	var body struct {
		Output *struct {
			Price   string `json:"stck_prpr"`
			Shares  string `json:"lstn_stcn"`
			Foreign string `json:"frgn_hldn_qty"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil || body.Output == nil {
		return fundamentalsQuote{}, false, badKis(kisDomesticPricePath)
	}
	o := body.Output
	price, err1 := kisPositive(o.Price)
	shares, err2 := kisPositive(o.Shares)
	held, err3 := kisNumber(o.Foreign)
	if err1 != nil || err2 != nil || err3 != nil || held != nil && *held < 0 {
		return fundamentalsQuote{}, false, badKis(kisDomesticPricePath)
	}
	if price == nil {
		return fundamentalsQuote{}, false, nil
	}
	return fundamentalsQuote{price: *price, shares: shares, foreignHolder: held}, true, nil
}

// overseasFundamentals is the KIS quote of a US stock on exchange; ok false: not quoted there.
func (c *kisClient) overseasFundamentals(ctx context.Context, symbol, exchange string) (fundamentalsQuote, bool, error) {
	data, err := c.call(ctx, kisOverseasDetailPath, kisOverseasDetailTR,
		url.Values{"AUTH": {""}, "EXCD": {exchange}, "SYMB": {kisOverseasSymbol(symbol)}})
	if err != nil {
		return fundamentalsQuote{}, false, err
	}
	var body struct {
		Output *struct {
			Last   string `json:"last"`
			Shares string `json:"shar"`
			EPS    string `json:"epsx"`
			BPS    string `json:"bpsx"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil || body.Output == nil {
		return fundamentalsQuote{}, false, badKis(kisOverseasDetailPath)
	}
	o := body.Output
	price, err1 := kisPositive(o.Last)
	shares, err2 := kisPositive(o.Shares)
	eps, err3 := kisNonZero(o.EPS)
	bps, err4 := kisNonZero(o.BPS)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return fundamentalsQuote{}, false, badKis(kisOverseasDetailPath)
	}
	if price == nil {
		return fundamentalsQuote{}, false, nil
	}
	return fundamentalsQuote{price: *price, shares: shares, eps: eps, bps: bps}, true, nil
}

// trailingDividends sums the confirmed USD cash dividends of symbol whose local record date is within
// the last 365 days (New York dates); 0 for a stock that paid none.
func (c *kisClient) trailingDividends(ctx context.Context, symbol, exchange string, now time.Time) (float64, error) {
	product := ""
	for _, ex := range kisExchanges {
		if ex.code == exchange {
			product = ex.product
		}
	}
	if product == "" {
		return 0, errStockUpstream
	}
	today := now.In(newYork)
	q := url.Values{
		"RGHT_TYPE_CD": {kisCashDividend}, "INQR_DVSN_CD": {"02"}, // by local record date
		"INQR_STRT_DT": {today.AddDate(0, 0, -364).Format(kisDay)}, "INQR_END_DT": {today.Format(kisDay)},
		"PDNO": {kisOverseasSymbol(symbol)}, "PRDT_TYPE_CD": {product},
		"NK50": {""}, "CTX_AREA_NK50": {""}, "CTX_AREA_FK50": {""},
	}
	total := 0.0
	for page := range kisRightsMaxPages {
		data, more, err := c.callPage(ctx, kisRightsPath, kisRightsTR, q, page > 0)
		if err != nil {
			return 0, err
		}
		var body struct {
			Output []struct {
				Type      string `json:"rght_type_cd"`
				Amount    string `json:"alct_frcr_unpr"`
				Currency  string `json:"crcy_cd"`
				Confirmed string `json:"dfnt_yn"`
			} `json:"output"`
			NextKey  string `json:"ctx_area_nk50"`
			NextFKey string `json:"ctx_area_fk50"`
		}
		if json.Unmarshal(data, &body) != nil {
			return 0, badKis(kisRightsPath)
		}
		for _, r := range body.Output {
			if r.Type != kisCashDividend || r.Currency != "USD" || r.Confirmed != "Y" {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(r.Amount), 64)
			if err != nil || v < 0 || !finiteOrNil(&v) {
				return 0, badKis(kisRightsPath)
			}
			total += v
		}
		if !more {
			return total, nil
		}
		q.Set("CTX_AREA_NK50", body.NextKey)
		q.Set("CTX_AREA_FK50", body.NextFKey)
	}
	// More pages than a year of dividends can fill: a partial sum would understate the yield.
	return 0, badKis(kisRightsPath)
}
