package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Korea Investment & Securities Open API, market data only: US index quotes and daily candles, and
// domestic broker opinions and estimates (stock_consensus_kis.go). The server key is not tied to any
// dashboard user's account, so no account, balance, fill or order endpoint is called and no account
// number is read: callPage, the only request path besides the token, GETs nothing but the
// kisQuotationPaths.

const (
	kisIndexPath = "/uapi/overseas-price/v1/quotations/inquire-daily-chartprice"
	// kisIndexTR is the overseas index daily chart quotation.
	kisIndexTR = "FHKST03030100"
	// kisIndexPageSize is the most daily bars one chart call returns, newest first, ending at its end date.
	kisIndexPageSize = 100
	// kisExpiredToken is the msg_cd of an expired access token.
	kisExpiredToken = "EGW00123"
	// kisTokenRetryGap: KIS issues one token per minute, so a failed issue is not retried sooner.
	kisTokenRetryGap = 61 * time.Second
	// kisCallGap spaces every quotation call of the key. KIS allows a new key 3 calls per second for
	// its first three days (notice of 2026-03-20) and refuses more with kisThrottled.
	kisCallGap = 500 * time.Millisecond
	// kisThrottled is the msg_cd of "calls per second exceeded", e.g. while another process uses the
	// same key. The call waits kisThrottleWait and is sent again, at most twice.
	kisThrottled    = "EGW00201"
	kisThrottleWait = 1500 * time.Millisecond
	kisDay          = "20060102"
)

type kisClient struct {
	base, key, secret string
	gap, throttleWait time.Duration // kisCallGap and kisThrottleWait; tests set 0

	mu                sync.Mutex // guards the token fields
	token             string
	expires, failedAt time.Time

	paceMu   sync.Mutex
	nextCall time.Time // earliest start of the next quotation call
}

// kisQuotationPaths are the quotation reads callPage may reach. Anything else, such as an account,
// balance or order endpoint, is refused before a token is issued or a request is sent.
var kisQuotationPaths = map[string]bool{
	kisIndexPath:          true,
	kisIndexPricePath:     true,
	kisOptionListPath:     true,
	kisOptionBoardPath:    true,
	kisOptionPricePath:    true,
	kisOpinionPath:        true,
	kisEstimatePath:       true,
	kisInvestorFlowPath:   true,
	kisShortSalePath:      true,
	kisLendingPath:        true,
	kisDomesticPricePath:  true,
	kisOverseasDetailPath: true,
	kisRightsPath:         true,
	kisNewsPath:           true,
	kisOverseasNewsPath:   true,
}

var errKisPathNotAllowed = errors.New("kis path is not a quotation read")

func newKisClient(key, secret, base string) *kisClient {
	return &kisClient{base: base, key: key, secret: secret, gap: kisCallGap, throttleWait: kisThrottleWait}
}

func (c *kisClient) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	if !c.failedAt.IsZero() && time.Since(c.failedAt) < kisTokenRetryGap {
		return "", errStockUpstream
	}
	payload, err := json.Marshal(map[string]string{"grant_type": "client_credentials", "appkey": c.key, "appsecret": c.secret})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/oauth2/tokenP", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	data, status, _, err := readStockResponse(req)
	if err != nil {
		c.failedAt = time.Now()
		log.Printf("kis /oauth2/tokenP: %v", err)
		return "", errStockUpstream
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		ErrorCode   string `json:"error_code"`
	}
	if json.Unmarshal(data, &tok) != nil || status != http.StatusOK || tok.AccessToken == "" {
		c.failedAt = time.Now()
		log.Printf("kis /oauth2/tokenP: status %d %s", status, tok.ErrorCode)
		return "", errStockUpstream
	}
	c.token = tok.AccessToken
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	c.failedAt = time.Time{}
	return c.token, nil
}

func (c *kisClient) dropToken(used string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == used {
		c.token = ""
	}
}

// pace waits for this call's slot, gap after the previous call of any caller.
func (c *kisClient) pace(ctx context.Context) error {
	c.paceMu.Lock()
	at := time.Now()
	if c.nextCall.After(at) {
		at = c.nextCall
	}
	c.nextCall = at.Add(c.gap)
	c.paceMu.Unlock()
	return sleepCtx(ctx, time.Until(at))
}

// holdOff delays every caller's next call until d from now.
func (c *kisClient) holdOff(d time.Duration) {
	c.paceMu.Lock()
	defer c.paceMu.Unlock()
	if at := time.Now().Add(d); at.After(c.nextCall) {
		c.nextCall = at
	}
}

// call GETs one KIS quotation.
func (c *kisClient) call(ctx context.Context, path, trID string, q url.Values) ([]byte, error) {
	data, _, err := c.callPage(ctx, path, trID, q, false)
	return data, err
}

// callPage GETs one page of a kisQuotationPaths path. next asks for the page after the one named by
// the continuation keys in q (request tr_cont N); more reports that KIS has another page (response
// tr_cont F or M). A path outside kisQuotationPaths is errKisPathNotAllowed.
func (c *kisClient) callPage(ctx context.Context, path, trID string, q url.Values, next bool) ([]byte, bool, error) {
	if !kisQuotationPaths[path] {
		log.Printf("kis %s: refused, not a quotation read", path)
		return nil, false, errKisPathNotAllowed
	}
	refreshed, throttled := false, 0
	for {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, false, err
		}
		if err := c.pace(ctx); err != nil {
			return nil, false, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
		if err != nil {
			return nil, false, err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("authorization", "Bearer "+token)
		req.Header.Set("appkey", c.key)
		req.Header.Set("appsecret", c.secret)
		req.Header.Set("tr_id", trID)
		req.Header.Set("custtype", "P")
		if next {
			req.Header.Set("tr_cont", "N")
		}
		data, status, header, err := readStockResponse(req)
		if err != nil {
			log.Printf("kis %s: %v", path, err)
			return nil, false, errStockUpstream
		}
		var head struct {
			RtCd  string `json:"rt_cd"`
			MsgCd string `json:"msg_cd"`
		}
		_ = json.Unmarshal(data, &head)
		if status/100 != 2 || head.RtCd != "0" {
			if head.MsgCd == kisExpiredToken && !refreshed {
				refreshed = true
				c.dropToken(token)
				continue
			}
			if head.MsgCd == kisThrottled && throttled < 2 {
				throttled++
				c.holdOff(c.throttleWait)
				continue
			}
			log.Printf("kis %s: status %d %s", path, status, head.MsgCd)
			return nil, false, errStockUpstream
		}
		cont := header.Get("tr_cont")
		return data, cont == "F" || cont == "M", nil
	}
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
	body, err := c.call(ctx, kisIndexPath, kisIndexTR, q)
	if err != nil {
		return res, err
	}
	if json.Unmarshal(body, &res) != nil {
		return res, badKis(kisIndexPath)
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
		return 0, 0, 0, "", badKis(kisIndexPath)
	}
	var p numParser
	value, change, rate = p.num(res.Output1.Value), p.num(res.Output1.Change), p.num(res.Output1.Rate)
	if p.err != nil {
		return 0, 0, 0, "", badKis(kisIndexPath)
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
			return nil, "", badKis(kisIndexPath)
		}
		out = append(out, k)
	}
	next := ""
	if len(out) == kisIndexPageSize {
		next = out[len(out)-1].At.AddDate(0, 0, -1).Format(kisDay)
	}
	return out, next, nil
}
