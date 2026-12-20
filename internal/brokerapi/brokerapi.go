// Package brokerapi holds what the broker clients share: the HTTP client, response reading and the
// errors callers see. The clients live in brokerapi/toss and brokerapi/kis; each hands out
// capability objects with their own path allowlist (docs/trading.md 3).
package brokerapi

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// maxBody caps one upstream response.
const maxBody = 8 << 20

var (
	// ErrUpstream is every failed call: transport error, refused token, unexpected status or
	// malformed answer. The cause is logged without keys, tokens or response bodies.
	ErrUpstream = errors.New("broker upstream failed")
	// ErrNotFound is an upstream 404 for the requested resource.
	ErrNotFound = errors.New("broker resource not found")
)

// client never follows redirects: KIS keys travel in plain headers and token bodies carry secrets,
// which Go would forward to the redirect target. A 3xx is treated as an upstream failure.
var client = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Do sends req and reads at most maxBody bytes. Transport errors drop the URL, so logs never carry
// query values.
func Do(req *http.Request) ([]byte, int, http.Header, error) {
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, 0, nil, err
	}
	if len(data) > maxBody {
		return nil, 0, nil, errors.New("response too large")
	}
	return data, resp.StatusCode, resp.Header, nil
}
