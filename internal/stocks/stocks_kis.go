package stocks

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strings"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// Korea Investment & Securities market data: US index quotes and daily candles, and domestic broker
// opinions and estimates (stock_consensus_kis.go), through the quotation capability of
// internal/brokerapi/kis, which holds the token, paces the key's calls and refuses every other path.

const (
	// kisIndexTR is the overseas index daily chart quotation.
	kisIndexTR = "FHKST03030100"
	// kisIndexPageSize is the most daily bars one chart call returns, newest first, ending at its end date.
	kisIndexPageSize = 100
	kisDay           = "20060102"
)

// kisClient decodes the KIS quotations this package reads.
type kisClient struct{ market *kisapi.Market }

// call GETs one KIS quotation.
func (c *kisClient) call(ctx context.Context, path, trID string, q url.Values) ([]byte, error) {
	data, _, err := c.callPage(ctx, path, trID, q, false)
	return data, err
}

// callPage GETs one page of a quotation; next and more are kisapi.Market.Get's. Errors are the stock
// errors.
func (c *kisClient) callPage(ctx context.Context, path, trID string, q url.Values, next bool) ([]byte, bool, error) {
	data, more, err := c.market.Get(ctx, path, trID, q, next)
	return data, more, brokerErr(err)
}

func badKis(path string) error {
	log.Printf("kis %s: malformed response", path)
	return errStockUpstream
}

// kisIndexChart is one daily chart page of an overseas index: the latest quote and up to
// kisIndexPageSize daily bars, newest first.
type kisIndexChart struct {
	Output1 struct {
		Value  string `json:"ovrs_nmix_prpr"`
		Change string `json:"ovrs_nmix_prdy_vrss"`
		Sign   string `json:"prdy_vrss_sign"`
		Rate   string `json:"prdy_ctrt"`
	} `json:"output1"`
	Output2 []struct {
		Date   string `json:"stck_bsop_date"`
		Open   string `json:"ovrs_nmix_oprc"`
		High   string `json:"ovrs_nmix_hgpr"`
		Low    string `json:"ovrs_nmix_lwpr"`
		Close  string `json:"ovrs_nmix_prpr"`
		Volume string `json:"acml_vol"`
	} `json:"output2"`
}

// indexChart fetches the daily chart of a KIS index code between the New York dates from and to.
func (c *kisClient) indexChart(ctx context.Context, code string, from, to time.Time) (kisIndexChart, error) {
	q := url.Values{
		"FID_COND_MRKT_DIV_CODE": {"N"},
		"FID_INPUT_ISCD":         {code},
		"FID_INPUT_DATE_1":       {from.Format(kisDay)},
		"FID_INPUT_DATE_2":       {to.Format(kisDay)},
		"FID_PERIOD_DIV_CODE":    {"D"},
	}
	var res kisIndexChart
	body, err := c.call(ctx, kisapi.IndexChartPath, kisIndexTR, q)
	if err != nil {
		return res, err
	}
	if json.Unmarshal(body, &res) != nil {
		return res, badKis(kisapi.IndexChartPath)
	}
	return res, nil
}

// overseasIndex returns the latest value, change and change rate (%) of a KIS index code, and the
// New York trading date (YYYY-MM-DD) of its newest daily bar ("" when the chart has none).
func (c *kisClient) overseasIndex(ctx context.Context, code string) (value, change, rate float64, date string, err error) {
	today := time.Now().In(newYork)
	res, err := c.indexChart(ctx, code, today.AddDate(0, 0, -14), today)
	if err != nil {
		return 0, 0, 0, "", err
	}
	if strings.TrimSpace(res.Output1.Value) == "" {
		return 0, 0, 0, "", badKis(kisapi.IndexChartPath)
	}
	var p numParser
	value, change, rate = p.num(res.Output1.Value), p.num(res.Output1.Change), p.num(res.Output1.Rate)
	if p.err != nil {
		return 0, 0, 0, "", badKis(kisapi.IndexChartPath)
	}
	// Sign 4 (lower limit) and 5 (down) mark a fall that KIS may send as a positive magnitude.
	if s := res.Output1.Sign; s == "4" || s == "5" {
		if change > 0 {
			change = -change
		}
		if rate > 0 {
			rate = -rate
		}
	}
	for _, r := range res.Output2 {
		if d, err := time.Parse(kisDay, r.Date); err == nil {
			date = d.Format(shared.DateLayout)
			break
		}
	}
	return value, change, rate, date, nil
}

// indexDailyCandles returns up to kisIndexPageSize daily bars of a KIS index code, newest first, at
// or before the New York date before (YYYYMMDD; "" is today), and the cursor for older ones ("" when
// the page was the last). Bars are stamped at New York midnight like Toss daily candles.
func (c *kisClient) indexDailyCandles(ctx context.Context, code, before string) ([]tossCandle, string, error) {
	to := time.Now().In(newYork)
	if before != "" {
		d, err := time.ParseInLocation(kisDay, before, newYork)
		if err != nil {
			return nil, "", err
		}
		to = d
	}
	// The chart answers the newest kisIndexPageSize bars of the range, so the range starts at 1970.
	res, err := c.indexChart(ctx, code, time.Date(1970, 1, 1, 0, 0, 0, 0, newYork), to)
	if err != nil {
		return nil, "", err
	}
	out := make([]tossCandle, 0, len(res.Output2))
	for _, r := range res.Output2 {
		if strings.TrimSpace(r.Date) == "" {
			continue // a row without a date carries no bar
		}
		at, err := time.ParseInLocation(kisDay, r.Date, newYork)
		var p numParser
		k := tossCandle{At: at, Open: p.num(r.Open), High: p.num(r.High), Low: p.num(r.Low), Close: p.num(r.Close), Volume: p.num(r.Volume)}
		if err != nil || p.err != nil {
			return nil, "", badKis(kisapi.IndexChartPath)
		}
		out = append(out, k)
	}
	next := ""
	if len(out) == kisIndexPageSize {
		next = out[len(out)-1].At.AddDate(0, 0, -1).Format(kisDay)
	}
	return out, next, nil
}
