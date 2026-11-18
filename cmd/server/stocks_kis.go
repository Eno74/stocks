package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Korea Investment & Securities Open API: holdings, fills and US indices. Order endpoints are never called.

const (
	kisDomesticBalancePath = "/uapi/domestic-stock/v1/trading/inquire-balance"
	kisOverseasBalancePath = "/uapi/overseas-stock/v1/trading/inquire-balance"
	kisDomesticFillsPath   = "/uapi/domestic-stock/v1/trading/inquire-daily-ccld"
	kisOverseasFillsPath   = "/uapi/overseas-stock/v1/trading/inquire-ccnl"
	kisIndexPath           = "/uapi/overseas-price/v1/quotations/inquire-daily-chartprice"
	// kisExpiredToken is the msg_cd of an expired access token.
	kisExpiredToken = "EGW00123"
	// kisTokenRetryGap: KIS issues one token per minute, so a failed issue is not retried sooner.
	kisTokenRetryGap = 61 * time.Second
	kisMaxPages      = 10
)

type kisClient struct {
	base, key, secret, cano, product string
	mu                               sync.Mutex
	token                            string
	expires, failedAt                time.Time
}

// newKisClient takes the account as 8-2 digits (CANO-ACNT_PRDT_CD).
func newKisClient(key, secret, account, base string) *kisClient {
	cano, product, _ := strings.Cut(account, "-")
	return &kisClient{base: base, key: key, secret: secret, cano: cano, product: product}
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

// call GETs one KIS page. next is "N" when the response says more pages follow.
func (c *kisClient) call(ctx context.Context, path, trID string, q url.Values, trCont string) ([]byte, string, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("authorization", "Bearer "+token)
		req.Header.Set("appkey", c.key)
		req.Header.Set("appsecret", c.secret)
		req.Header.Set("tr_id", trID)
		req.Header.Set("custtype", "P")
		req.Header.Set("tr_cont", trCont)
		data, status, header, err := readStockResponse(req)
		if err != nil {
			log.Printf("kis %s: %v", path, err)
			return nil, "", errStockUpstream
		}
		var head struct {
			RtCd  string `json:"rt_cd"`
			MsgCd string `json:"msg_cd"`
		}
		_ = json.Unmarshal(data, &head)
		if status/100 != 2 || head.RtCd != "0" {
			if head.MsgCd == kisExpiredToken && attempt == 0 {
				c.dropToken(token)
				continue
			}
			log.Printf("kis %s: status %d %s", path, status, head.MsgCd)
			return nil, "", errStockUpstream
		}
		next := ""
		if cont := header.Get("tr_cont"); cont == "F" || cont == "M" {
			next = "N"
		}
		return data, next, nil
	}
}

// kisArea is the continuation key pair KIS returns with a page.
type kisArea struct {
	FK100 string `json:"ctx_area_fk100"`
	NK100 string `json:"ctx_area_nk100"`
	FK200 string `json:"ctx_area_fk200"`
	NK200 string `json:"ctx_area_nk200"`
}

// pages calls path until KIS reports no further page, at most kisMaxPages times. area is "100"
// (domestic) or "200" (overseas): the suffix of the CTX_AREA_FK/NK pair carried to the next page.
func (c *kisClient) pages(ctx context.Context, path, trID string, q url.Values, area string, each func([]byte) error) error {
	q.Set("CTX_AREA_FK"+area, "")
	q.Set("CTX_AREA_NK"+area, "")
	trCont := ""
	for range kisMaxPages {
		body, next, err := c.call(ctx, path, trID, q, trCont)
		if err != nil {
			return err
		}
		if err := each(body); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		var a kisArea
		if err := json.Unmarshal(body, &a); err != nil {
			return badKis(path)
		}
		fk, nk := a.FK100, a.NK100
		if area == "200" {
			fk, nk = a.FK200, a.NK200
		}
		q.Set("CTX_AREA_FK"+area, fk)
		q.Set("CTX_AREA_NK"+area, nk)
		trCont = next
	}
	return nil
}

func badKis(path string) error {
	log.Printf("kis %s: malformed response", path)
	return errStockUpstream
}

func (c *kisClient) account() url.Values {
	return url.Values{"CANO": {c.cano}, "ACNT_PRDT_CD": {c.product}}
}

func (c *kisClient) domesticHoldings(ctx context.Context) ([]StockHolding, error) {
	q := c.account()
	for k, v := range map[string]string{"AFHR_FLPR_YN": "N", "OFL_YN": "", "INQR_DVSN": "02", "UNPR_DVSN": "01",
		"FUND_STTL_ICLD_YN": "N", "FNCG_AMT_AUTO_RDPT_YN": "N", "PRCS_DVSN": "00"} {
		q.Set(k, v)
	}
	out := []StockHolding{}
	err := c.pages(ctx, kisDomesticBalancePath, "TTTC8434R", q, "100", func(body []byte) error {
		var res struct {
			Output1 []struct {
				Symbol       string `json:"pdno"`
				Name         string `json:"prdt_name"`
				Quantity     string `json:"hldg_qty"`
				AveragePrice string `json:"pchs_avg_pric"`
				Price        string `json:"prpr"`
				MarketValue  string `json:"evlu_amt"`
				ProfitLoss   string `json:"evlu_pfls_amt"`
				ProfitRate   string `json:"evlu_pfls_rt"`
			} `json:"output1"`
		}
		if json.Unmarshal(body, &res) != nil {
			return badKis(kisDomesticBalancePath)
		}
		for _, r := range res.Output1 {
			var p numParser
			h := StockHolding{Symbol: strings.TrimSpace(r.Symbol), Currency: "KRW", Quantity: p.num(r.Quantity)}
			if p.err == nil && h.Quantity <= 0 {
				continue
			}
			h.Name = nameOr(r.Name, h.Symbol)
			h.AveragePrice = p.num(r.AveragePrice)
			h.Price, h.MarketValue = p.ptr(r.Price), p.ptr(r.MarketValue)
			h.ProfitLoss, h.ProfitRate = p.ptr(r.ProfitLoss), p.ptr(r.ProfitRate)
			if p.err != nil {
				return badKis(kisDomesticBalancePath)
			}
			out = append(out, h)
		}
		return nil
	})
	return out, err
}

func (c *kisClient) overseasHoldings(ctx context.Context) ([]StockHolding, error) {
	q := c.account()
	q.Set("OVRS_EXCG_CD", "NASD")
	q.Set("TR_CRCY_CD", "USD")
	out := []StockHolding{}
	err := c.pages(ctx, kisOverseasBalancePath, "TTTS3012R", q, "200", func(body []byte) error {
		var res struct {
			Output1 []struct {
				Symbol       string `json:"ovrs_pdno"`
				Name         string `json:"ovrs_item_name"`
				Quantity     string `json:"ovrs_cblc_qty"`
				AveragePrice string `json:"pchs_avg_pric"`
				Price        string `json:"now_pric2"`
				MarketValue  string `json:"ovrs_stck_evlu_amt"`
				ProfitLoss   string `json:"frcr_evlu_pfls_amt"`
				ProfitRate   string `json:"evlu_pfls_rt"`
			} `json:"output1"`
		}
		if json.Unmarshal(body, &res) != nil {
			return badKis(kisOverseasBalancePath)
		}
		for _, r := range res.Output1 {
			var p numParser
			h := StockHolding{Symbol: strings.TrimSpace(r.Symbol), Currency: "USD", Quantity: p.num(r.Quantity)}
			if p.err == nil && h.Quantity <= 0 {
				continue
			}
			h.Name = nameOr(r.Name, h.Symbol)
			h.AveragePrice = p.num(r.AveragePrice)
			h.Price, h.MarketValue = p.ptr(r.Price), p.ptr(r.MarketValue)
			h.ProfitLoss, h.ProfitRate = p.ptr(r.ProfitLoss), p.ptr(r.ProfitRate)
			if p.err != nil {
				return badKis(kisOverseasBalancePath)
			}
			out = append(out, h)
		}
		return nil
	})
	return out, err
}

// kisSide maps sll_buy_dvsn_cd: 01 sell, 02 buy.
func kisSide(code string) string {
	switch code {
	case "01":
		return "sell"
	case "02":
		return "buy"
	}
	return ""
}

// kisDate turns YYYYMMDD into YYYY-MM-DD.
func kisDate(s string) (string, bool) {
	d, err := time.Parse("20060102", s)
	if err != nil {
		return "", false
	}
	return d.Format(dateLayout), true
}

// domesticFills returns the filled domestic orders between from and to (YYYYMMDD, at most three months back).
func (c *kisClient) domesticFills(ctx context.Context, from, to string) ([]StockTrade, error) {
	q := c.account()
	for k, v := range map[string]string{"INQR_STRT_DT": from, "INQR_END_DT": to, "SLL_BUY_DVSN_CD": "00", "PDNO": "",
		"CCLD_DVSN": "01", "INQR_DVSN": "00", "INQR_DVSN_3": "00", "ORD_GNO_BRNO": "", "ODNO": "", "INQR_DVSN_1": ""} {
		q.Set(k, v)
	}
	out := []StockTrade{}
	err := c.pages(ctx, kisDomesticFillsPath, "TTTC0081R", q, "100", func(body []byte) error {
		var res struct {
			Output1 []struct {
				OrderDate string `json:"ord_dt"`
				OrderNo   string `json:"odno"`
				Side      string `json:"sll_buy_dvsn_cd"`
				Symbol    string `json:"pdno"`
				Name      string `json:"prdt_name"`
				Quantity  string `json:"tot_ccld_qty"`
				Price     string `json:"avg_prvs"`
				Amount    string `json:"tot_ccld_amt"`
			} `json:"output1"`
		}
		if json.Unmarshal(body, &res) != nil {
			return badKis(kisDomesticFillsPath)
		}
		for _, r := range res.Output1 {
			var p numParser
			qty := p.num(r.Quantity)
			side := kisSide(r.Side)
			if p.err == nil && (qty <= 0 || side == "") {
				continue
			}
			date, ok := kisDate(r.OrderDate)
			t := StockTrade{
				ID:        "kis:" + r.OrderDate + ":" + r.OrderNo,
				AccountID: "kis",
				Broker:    "kis",
				Date:      date,
				Symbol:    strings.TrimSpace(r.Symbol),
				Name:      strings.TrimSpace(r.Name),
				Side:      side,
				Quantity:  qty,
				Price:     p.ptr(r.Price),
				Amount:    p.ptr(r.Amount),
				Currency:  "KRW",
			}
			if p.err != nil || !ok {
				return badKis(kisDomesticFillsPath)
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

// overseasFills returns the filled USD orders between from and to (YYYYMMDD, New York dates).
func (c *kisClient) overseasFills(ctx context.Context, from, to string) ([]StockTrade, error) {
	q := c.account()
	for k, v := range map[string]string{"PDNO": "%", "ORD_STRT_DT": from, "ORD_END_DT": to, "SLL_BUY_DVSN": "00",
		"CCLD_NCCS_DVSN": "01", "OVRS_EXCG_CD": "%", "SORT_SQN": "DS", "ORD_DT": "", "ORD_GNO_BRNO": "", "ODNO": ""} {
		q.Set(k, v)
	}
	out := []StockTrade{}
	err := c.pages(ctx, kisOverseasFillsPath, "TTTS3035R", q, "200", func(body []byte) error {
		var res struct {
			Output []struct {
				OrderDate string `json:"ord_dt"`
				OrderNo   string `json:"odno"`
				Side      string `json:"sll_buy_dvsn_cd"`
				Symbol    string `json:"pdno"`
				Name      string `json:"prdt_name"`
				Quantity  string `json:"ft_ccld_qty"`
				Price     string `json:"ft_ccld_unpr3"`
				Amount    string `json:"ft_ccld_amt3"`
				Currency  string `json:"tr_crcy_cd"`
			} `json:"output"`
		}
		if json.Unmarshal(body, &res) != nil {
			return badKis(kisOverseasFillsPath)
		}
		for _, r := range res.Output {
			if r.Currency != "USD" {
				continue
			}
			var p numParser
			qty := p.num(r.Quantity)
			side := kisSide(r.Side)
			if p.err == nil && (qty <= 0 || side == "") {
				continue
			}
			date, ok := kisDate(r.OrderDate)
			t := StockTrade{
				ID:        "kis:us:" + r.OrderDate + ":" + r.OrderNo,
				AccountID: "kis",
				Broker:    "kis",
				Date:      date,
				Symbol:    strings.TrimSpace(r.Symbol),
				Name:      strings.TrimSpace(r.Name),
				Side:      side,
				Quantity:  qty,
				Price:     p.ptr(r.Price),
				Amount:    p.ptr(r.Amount),
				Currency:  "USD",
			}
			if p.err != nil || !ok {
				return badKis(kisOverseasFillsPath)
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

// overseasIndex returns the latest value, change and change rate (%) of a KIS overseas index code.
func (c *kisClient) overseasIndex(ctx context.Context, code string) (value, change, rate float64, err error) {
	today := time.Now().In(newYork)
	q := url.Values{
		"FID_COND_MRKT_DIV_CODE": {"N"},
		"FID_INPUT_ISCD":         {code},
		"FID_INPUT_DATE_1":       {today.AddDate(0, 0, -14).Format("20060102")},
		"FID_INPUT_DATE_2":       {today.Format("20060102")},
		"FID_PERIOD_DIV_CODE":    {"D"},
	}
	body, _, err := c.call(ctx, kisIndexPath, "FHKST03030100", q, "")
	if err != nil {
		return 0, 0, 0, err
	}
	var res struct {
		Output1 struct {
			Value  string `json:"ovrs_nmix_prpr"`
			Change string `json:"ovrs_nmix_prdy_vrss"`
			Sign   string `json:"prdy_vrss_sign"`
			Rate   string `json:"prdy_ctrt"`
		} `json:"output1"`
	}
	if json.Unmarshal(body, &res) != nil || strings.TrimSpace(res.Output1.Value) == "" {
		return 0, 0, 0, badKis(kisIndexPath)
	}
	var p numParser
	value, change, rate = p.num(res.Output1.Value), p.num(res.Output1.Change), p.num(res.Output1.Rate)
	if p.err != nil {
		return 0, 0, 0, badKis(kisIndexPath)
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
	return value, change, rate, nil
}
