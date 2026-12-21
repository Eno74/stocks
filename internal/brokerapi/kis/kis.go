// Package kis is the Korea Investment & Securities Open API client: the access token, call pacing,
// retries and the HTTP calls. Callers get capability objects, never the client's raw call: Market
// reads quotations only. The server key is not tied to an account, so no account, balance, fill or
// order endpoint is reachable and no account number is read.
package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"stocks/internal/brokerapi"
	"stocks/internal/shared"
)

// The quotation paths Market may reach.
const (
	IndexChartPath     = "/uapi/overseas-price/v1/quotations/inquire-daily-chartprice"
	IndexPricePath     = "/uapi/domestic-stock/v1/quotations/inquire-index-price"
	OptionListPath     = "/uapi/domestic-futureoption/v1/quotations/display-board-option-list"
	OptionBoardPath    = "/uapi/domestic-futureoption/v1/quotations/display-board-callput"
	OptionPricePath    = "/uapi/domestic-futureoption/v1/quotations/inquire-price"
	OpinionPath        = "/uapi/domestic-stock/v1/quotations/invest-opinion"
	EstimatePath       = "/uapi/domestic-stock/v1/quotations/estimate-perform"
	InvestorFlowPath   = "/uapi/domestic-stock/v1/quotations/investor-trade-by-stock-daily"
	ShortSalePath      = "/uapi/domestic-stock/v1/quotations/daily-short-sale"
	LendingPath        = "/uapi/domestic-stock/v1/quotations/daily-loan-trans"
	DomesticPricePath  = "/uapi/domestic-stock/v1/quotations/inquire-price"
	OverseasDetailPath = "/uapi/overseas-price/v1/quotations/price-detail"
	RightsPath         = "/uapi/overseas-price/v1/quotations/period-rights"
	NewsPath           = "/uapi/domestic-stock/v1/quotations/news-title"
	OverseasNewsPath   = "/uapi/overseas-price/v1/quotations/news-title"
	ETFPricePath       = "/uapi/etfetn/v1/quotations/inquire-price"
	ProgramTradePath   = "/uapi/domestic-stock/v1/quotations/comp-program-trade-daily"
	FuturesBoardPath   = "/uapi/domestic-futureoption/v1/quotations/display-board-futures"
)

// quotationPaths are the reads Market may reach. Anything else, such as an account, balance or order
// endpoint, is refused before a token is issued or a request is sent.
var quotationPaths = map[string]bool{
	IndexChartPath:     true,
	IndexPricePath:     true,
	OptionListPath:     true,
	OptionBoardPath:    true,
	OptionPricePath:    true,
	OpinionPath:        true,
	EstimatePath:       true,
	InvestorFlowPath:   true,
	ShortSalePath:      true,
	LendingPath:        true,
	DomesticPricePath:  true,
	OverseasDetailPath: true,
	RightsPath:         true,
	NewsPath:           true,
	OverseasNewsPath:   true,
	ETFPricePath:       true,
	ProgramTradePath:   true,
	FuturesBoardPath:   true,
}

const (
	// expiredToken is the msg_cd of an expired access token.
	expiredToken = "EGW00123"
	// tokenRetryGap: KIS issues one token per minute, so a failed issue is not retried sooner.
	tokenRetryGap = 61 * time.Second
	// CallGap spaces every quotation call of the key. KIS allows a new key 3 calls per second for its
	// first three days (notice of 2026-03-20) and refuses more with throttled.
	CallGap = 500 * time.Millisecond
	// throttled is the msg_cd of "calls per second exceeded", e.g. while another process uses the
	// same key. The call waits ThrottleWait and is sent again, at most twice.
	throttled = "EGW00201"
	// ThrottleWait is the default Client.ThrottleWait.
	ThrottleWait = 1500 * time.Millisecond
)

// ErrPathNotAllowed is a path outside the capability's allowlist.
var ErrPathNotAllowed = errors.New("kis path is not a quotation read")

// Client is one KIS app key: its access token and the pacing every call of the key shares.
type Client struct {
	base, key, secret string
	// Gap and ThrottleWait are CallGap and ThrottleWait; set them before the first call (tests and
	// the in-process demo upstream set 0).
	Gap, ThrottleWait time.Duration

	mu                sync.Mutex // guards the token fields
	token             string
	expires, failedAt time.Time

	paceMu   sync.Mutex
	nextCall time.Time // earliest start of the next call
}

// New returns a client of the API at base (no trailing slash).
func New(key, secret, base string) *Client {
	return &Client{base: base, key: key, secret: secret, Gap: CallGap, ThrottleWait: ThrottleWait}
}

// FromEnv is the client of KIS_APP_KEY and KIS_APP_SECRET at KIS_BASE_URL, nil when either key is
// empty.
func FromEnv() *Client {
	key, secret := os.Getenv("KIS_APP_KEY"), os.Getenv("KIS_APP_SECRET")
	if key == "" || secret == "" {
		return nil
	}
	return New(key, secret, shared.EnvOr("KIS_BASE_URL", "https://openapi.koreainvestment.com:9443"))
}

// Market is the quotation capability of the client: GETs of quotationPaths only.
type Market struct{ c *Client }

// Market returns the quotation capability of c.
func (c *Client) Market() *Market { return &Market{c: c} }

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	if !c.failedAt.IsZero() && time.Since(c.failedAt) < tokenRetryGap {
		return "", brokerapi.ErrUpstream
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
	data, status, _, err := brokerapi.Do(req)
	if err != nil {
		c.failedAt = time.Now()
		log.Printf("kis /oauth2/tokenP: %v", err)
		return "", brokerapi.ErrUpstream
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		ErrorCode   string `json:"error_code"`
	}
	if json.Unmarshal(data, &tok) != nil || status != http.StatusOK || tok.AccessToken == "" {
		c.failedAt = time.Now()
		log.Printf("kis /oauth2/tokenP: status %d %s", status, tok.ErrorCode)
		return "", brokerapi.ErrUpstream
	}
	c.token = tok.AccessToken
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	c.failedAt = time.Time{}
	return c.token, nil
}

func (c *Client) dropToken(used string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == used {
		c.token = ""
	}
}

// pace waits for this call's slot, Gap after the previous call of any caller.
func (c *Client) pace(ctx context.Context) error {
	c.paceMu.Lock()
	at := time.Now()
	if c.nextCall.After(at) {
		at = c.nextCall
	}
	c.nextCall = at.Add(c.Gap)
	c.paceMu.Unlock()
	return shared.Sleep(ctx, time.Until(at))
}

// holdOff delays every caller's next call until d from now.
func (c *Client) holdOff(d time.Duration) {
	c.paceMu.Lock()
	defer c.paceMu.Unlock()
	if at := time.Now().Add(d); at.After(c.nextCall) {
		c.nextCall = at
	}
}

// Get GETs one page of a quotationPaths path with transaction ID trID. next asks for the page after
// the one named by the continuation keys in q (request tr_cont N); more reports that KIS has another
// page (response tr_cont F or M). A path outside quotationPaths is ErrPathNotAllowed and every
// upstream failure brokerapi.ErrUpstream.
func (m *Market) Get(ctx context.Context, path, trID string, q url.Values, next bool) (data []byte, more bool, err error) {
	if !quotationPaths[path] {
		log.Printf("kis %s: refused, not a quotation read", path)
		return nil, false, ErrPathNotAllowed
	}
	c := m.c
	refreshed, throttledN := false, 0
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
		data, status, header, err := brokerapi.Do(req)
		if err != nil {
			log.Printf("kis %s: %v", path, err)
			return nil, false, brokerapi.ErrUpstream
		}
		var head struct {
			RtCd  string `json:"rt_cd"`
			MsgCd string `json:"msg_cd"`
		}
		_ = json.Unmarshal(data, &head)
		if status/100 != 2 || head.RtCd != "0" {
			if head.MsgCd == expiredToken && !refreshed {
				refreshed = true
				c.dropToken(token)
				continue
			}
			if head.MsgCd == throttled && throttledN < 2 {
				throttledN++
				c.holdOff(c.ThrottleWait)
				continue
			}
			log.Printf("kis %s: status %d %s", path, status, head.MsgCd)
			return nil, false, brokerapi.ErrUpstream
		}
		cont := header.Get("tr_cont")
		return data, cont == "F" || cont == "M", nil
	}
}
