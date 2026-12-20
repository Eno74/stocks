// Package toss is the Toss Securities Open API client: the one access token of a client, retries and
// the HTTP calls. Callers get capability objects, never the client's raw call: Market reads market
// data only (prices, candles, indices, FX, listings, the trade stream).
package toss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"stocks/internal/brokerapi"
	"stocks/internal/shared"
)

// Client holds the one valid access token of a Toss client; issuing a new token revokes the old one,
// so every capability of the client shares it.
type Client struct {
	base, id, secret string
	mu               sync.Mutex
	token            string
	expires          time.Time
}

// New returns a client of the API at base (no trailing slash).
func New(id, secret, base string) *Client {
	return &Client{base: base, id: id, secret: secret}
}

// FromEnv is the client of TOSS_CLIENT_ID and TOSS_CLIENT_SECRET at TOSS_BASE_URL, nil when either
// key is empty.
func FromEnv() *Client {
	id, secret := os.Getenv("TOSS_CLIENT_ID"), os.Getenv("TOSS_CLIENT_SECRET")
	if id == "" || secret == "" {
		return nil
	}
	return New(id, secret, shared.EnvOr("TOSS_BASE_URL", "https://openapi.tossinvest.com"))
}

// Market is the market-data capability of the client: GETs of marketPaths and the public trade
// stream. Account, holding, order and conditional-order endpoints are out of its reach.
//
// The order capability (Trader, with its own method and path allowlist and the only account header)
// is not built yet; docs/trading.md 3 describes it.
type Market struct{ c *Client }

// Market returns the market-data capability of c.
func (c *Client) Market() *Market { return &Market{c: c} }

// errorCode extracts error.code (API errors) or the OAuth2 error string for logs.
func errorCode(data []byte) string {
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &env) != nil || len(env.Error) == 0 {
		return ""
	}
	var code string
	if json.Unmarshal(env.Error, &code) == nil {
		return code
	}
	var api struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(env.Error, &api)
	return api.Code
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.id}, "client_secret": {c.secret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	data, status, _, err := brokerapi.Do(req)
	if err != nil {
		log.Printf("toss /oauth2/token: %v", err)
		return "", brokerapi.ErrUpstream
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if status != http.StatusOK || json.Unmarshal(data, &tok) != nil || tok.AccessToken == "" {
		log.Printf("toss /oauth2/token: status %d %s", status, errorCode(data))
		return "", brokerapi.ErrUpstream
	}
	c.token = tok.AccessToken
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// dropToken forgets a rejected token unless another request already replaced it.
func (c *Client) dropToken(used string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == used {
		c.token = ""
	}
}

// marketPaths are the market-data reads Market may reach. Anything else, such as an account or
// order endpoint, is refused before a token is issued or a request is sent.
var marketPaths = map[string]bool{
	"/api/v1/stocks":                   true,
	"/api/v1/stocks/all":               true,
	"/api/v1/prices":                   true,
	"/api/v1/candles":                  true,
	"/api/v1/market-indicators/prices": true,
	"/api/v1/exchange-rate":            true,
}

var indicatorCandlesRe = regexp.MustCompile(`^/api/v1/market-indicators/[0-9A-Za-z][0-9A-Za-z.\-]*/candles$`)

// ErrPathNotAllowed is a path outside the capability's allowlist.
var ErrPathNotAllowed = errors.New("toss path is not a market-data read")

func marketPath(path string) bool {
	return marketPaths[path] || indicatorCandlesRe.MatchString(path)
}

// Get GETs a marketPaths path and decodes result into out. A 401 drops the token and retries once, a
// 429 waits Retry-After (at most retryWait) and retries twice; a 404 is brokerapi.ErrNotFound, a path
// outside marketPaths ErrPathNotAllowed and every other failure brokerapi.ErrUpstream.
func (m *Market) Get(ctx context.Context, path string, q url.Values, out any) error {
	if !marketPath(path) {
		log.Printf("toss %s: refused, not a market-data read", path)
		return ErrPathNotAllowed
	}
	c := m.c
	throttled := 0
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return err
		}
		target := c.base + path
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		data, status, header, err := brokerapi.Do(req)
		if err != nil {
			log.Printf("toss %s: %v", path, err)
			return brokerapi.ErrUpstream
		}
		switch {
		case status == http.StatusUnauthorized && attempt == 0:
			c.dropToken(token)
			continue
		case status == http.StatusTooManyRequests && throttled < 2:
			throttled++
			if err := shared.Sleep(ctx, retryAfter(header.Get("Retry-After"), retryWait)); err != nil {
				return err
			}
			continue
		case status == http.StatusNotFound:
			return brokerapi.ErrNotFound
		case status/100 != 2:
			hint := ""
			if status == http.StatusForbidden {
				hint = " (allowed IP?)"
			}
			log.Printf("toss %s: status %d %s%s", path, status, errorCode(data), hint)
			return brokerapi.ErrUpstream
		}
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(data, &env) != nil || len(env.Result) == 0 || json.Unmarshal(env.Result, out) != nil {
			log.Printf("toss %s: malformed response", path)
			return brokerapi.ErrUpstream
		}
		return nil
	}
}

// retryWait caps the wait for a 429 answer.
const retryWait = 3 * time.Second

// retryAfter reads a Retry-After seconds value; missing or unreadable is one second, and at most limit.
func retryAfter(v string, limit time.Duration) time.Duration {
	d := time.Second
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		d = time.Duration(n) * time.Second
	}
	return min(d, limit)
}

// streamDialTimeout bounds the stream handshake.
const streamDialTimeout = 10 * time.Second

// streamClient never follows redirects: the handshake carries the access token. It has no Timeout
// because the websocket package refuses one; streamDialTimeout bounds the handshake.
var streamClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// DialStream opens the real-time stream at wsURL with the client's current token and returns that
// token for DropToken. A 401 drops it so the next attempt issues a new one; errors carry the
// handshake status only. What the connection subscribes to is the caller's declaration.
func (m *Market) DialStream(ctx context.Context, wsURL string) (*websocket.Conn, string, error) {
	token, err := m.c.accessToken(ctx)
	if err != nil {
		return nil, "", err
	}
	dctx, cancel := context.WithTimeout(ctx, streamDialTimeout)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{
		HTTPClient: streamClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		if status == http.StatusUnauthorized {
			m.c.dropToken(token)
		}
		hint := ""
		if status == http.StatusForbidden {
			hint = " (allowed IP?)"
		}
		return nil, "", fmt.Errorf("toss stream handshake: status %d%s", status, hint)
	}
	return conn, token, nil
}

// DropToken forgets a token Toss revoked on the stream (auth-revoked) unless another request already
// replaced it.
func (m *Market) DropToken(token string) { m.c.dropToken(token) }
