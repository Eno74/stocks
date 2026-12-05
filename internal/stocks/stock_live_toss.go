package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Toss real-time trades over the WebSocket API, market data only: a declaration may carry nothing
// but the public trade topics of tossStreamTypes, so the orderbook, personal order and conditional
// order channels are never subscribed. The stream uses the REST client's access token; issuing a new
// one revokes it, Toss then sends auth-revoked and closes, and the hub reconnects with the new token.

const tossStreamDialTimeout = 10 * time.Second

// tossStreamTypes are the subscription types a declaration may carry.
var tossStreamTypes = map[string]bool{"trade:kr": true, "trade:us": true}

var (
	errTossStreamType  = errors.New("toss stream type is not a public trade topic")
	errTossAuthRevoked = errors.New("toss stream token revoked")
	errTossShutdown    = errors.New("toss stream server shutdown")
)

// tossStreamClient never follows redirects: the handshake carries the access token. It has no
// Timeout because the websocket package refuses one; tossStreamDialTimeout bounds the handshake.
var tossStreamClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type tossDeclareItem struct {
	Type  string   `json:"type"`
	Codes []string `json:"codes"`
}

// tradeItems is the declaration of the trade topics of kr (domestic) and us symbols.
func tradeItems(kr, us []string) []tossDeclareItem {
	var items []tossDeclareItem
	if len(kr) > 0 {
		items = append(items, tossDeclareItem{Type: "trade:kr", Codes: kr})
	}
	if len(us) > 0 {
		items = append(items, tossDeclareItem{Type: "trade:us", Codes: us})
	}
	return items
}

// tossDeclaration encodes a full subscription (Toss replaces the previous one; none is "[]"). Any
// type outside tossStreamTypes is refused before anything is sent.
func tossDeclaration(items []tossDeclareItem) ([]byte, error) {
	for _, it := range items {
		if !tossStreamTypes[it.Type] {
			return nil, errTossStreamType
		}
	}
	if items == nil {
		items = []tossDeclareItem{}
	}
	return json.Marshal(items)
}

// dialStream opens the trade stream with the client's current token and returns that token. A 401
// drops it so the next attempt issues a new one; errors carry the handshake status only.
func (c *tossClient) dialStream(ctx context.Context, wsURL string) (*websocket.Conn, string, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return nil, "", err
	}
	dctx, cancel := context.WithTimeout(ctx, tossStreamDialTimeout)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{
		HTTPClient: tossStreamClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		if status == http.StatusUnauthorized {
			c.dropToken(token)
		}
		hint := ""
		if status == http.StatusForbidden {
			hint = " (allowed IP?)"
		}
		return nil, "", fmt.Errorf("toss stream handshake: status %d%s", status, hint)
	}
	return conn, token, nil
}

// tossFrame is one frame from the stream: a trade ("message"), a declaration ack ("subscriptions"),
// an error or a pong.
type tossFrame struct {
	Type  string `json:"type"`
	Topic string `json:"topic"`
	Data  struct {
		Price     string `json:"price"`
		Volume    string `json:"volume"`
		Timestamp string `json:"timestamp"`
	} `json:"data"`
	Subscribed []string `json:"subscribed"`
	Rejected   []struct {
		Target string `json:"target"`
		Code   string `json:"code"`
	} `json:"rejected"`
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

// tossTopicSymbol splits a trade topic ("trade:us:AAPL") into its market ("US") and symbol.
func tossTopicSymbol(topic string) (market, symbol string, ok bool) {
	kind, rest, _ := strings.Cut(topic, ":")
	m, sym, found := strings.Cut(rest, ":")
	if kind != "trade" || !found || (m != "kr" && m != "us") || !stockSymbolRe.MatchString(sym) {
		return "", "", false
	}
	return strings.ToUpper(m), sym, true
}
