package toss

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type sent struct {
	method, path string
	header       http.Header
	query        url.Values
}

// fakeToss records every request and answers a token or an empty result.
func fakeToss(t *testing.T) (*httptest.Server, func() []sent) {
	t.Helper()
	var mu sync.Mutex
	var reqs []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, sent{r.Method, r.URL.Path, r.Header.Clone(), r.URL.Query()})
		mu.Unlock()
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
			return
		}
		fmt.Fprint(w, `{"result":{}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []sent {
		mu.Lock()
		defer mu.Unlock()
		return append([]sent(nil), reqs...)
	}
}

// Market reaches only market-data reads: an account or order path is refused before any token or request.
func TestMarketRefusesNonMarketPaths(t *testing.T) {
	srv, reqs := fakeToss(t)
	m := New("tid", "tsecret", srv.URL).Market()
	var out any
	for _, path := range []string{"/api/v1/orders", "/api/v1/accounts", "/api/v1/holdings", "/api/v1/stocks/005930/orders", "/api/v1/market-indicators/KOSPI/orders", "/api/v1/market-indicators/../orders/candles", "/api/v1/stocks/../orders/warnings", "/api/v1/stocks/005930/warnings/x",
		"/api/v1/market-indicators/KR_BOND_2Y/investor-trading", "/api/v1/stocks/../orders/credit-trades", "/api/v1/stocks/005930/credit-trades/x"} {
		if err := m.Get(context.Background(), path, nil, &out); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Get %s err = %v, want ErrPathNotAllowed", path, err)
		}
	}
	if got := reqs(); len(got) != 0 {
		t.Fatalf("refused calls sent %d requests", len(got))
	}
	if err := m.Get(context.Background(), "/api/v1/market-indicators/KOSPI/candles", url.Values{"interval": {"1d"}}, &out); err != nil {
		t.Fatalf("market-data read: %v", err)
	}
}

// TestMarketOnlyReadsWithoutAccount sends every allowed path and checks that nothing but the token
// request is anything other than a GET, and that no request names an account.
func TestMarketOnlyReadsWithoutAccount(t *testing.T) {
	srv, reqs := fakeToss(t)
	m := New("tid", "tsecret", srv.URL).Market()
	ctx := context.Background()
	var out any
	for path := range marketPaths {
		if err := m.Get(ctx, path, url.Values{"symbols": {"005930"}}, &out); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	if err := m.Get(ctx, "/api/v1/market-indicators/KOSPI/candles", nil, &out); err != nil {
		t.Errorf("indicator candles: %v", err)
	}
	if err := m.Get(ctx, "/api/v1/stocks/005930/warnings", nil, &out); err != nil {
		t.Errorf("stock warnings: %v", err)
	}
	if err := m.Get(ctx, "/api/v1/market-indicators/KOSDAQ/investor-trading", nil, &out); err != nil {
		t.Errorf("market investors: %v", err)
	}
	if err := m.Get(ctx, "/api/v1/stocks/005930/credit-trades", nil, &out); err != nil {
		t.Errorf("credit trades: %v", err)
	}
	got := reqs()
	if want := len(marketPaths) + 4 + 1; len(got) != want {
		t.Fatalf("%d requests, want %d (one token)", len(got), want)
	}
	for _, r := range got {
		token := r.path == "/oauth2/token"
		if token && r.method != http.MethodPost || !token && r.method != http.MethodGet {
			t.Errorf("%s %s: only a token POST and market-data GETs are allowed", r.method, r.path)
		}
		for name := range r.header {
			if strings.Contains(strings.ToLower(name), "account") {
				t.Errorf("%s sent account header %s", r.path, name)
			}
		}
		for name := range r.query {
			if strings.Contains(strings.ToUpper(name), "ACCOUNT") {
				t.Errorf("%s sent account parameter %s", r.path, name)
			}
		}
	}
}

func TestRetryAfter(t *testing.T) {
	if got := retryAfter("", time.Minute); got != time.Second {
		t.Fatalf("missing Retry-After waits %v", got)
	}
	if got := retryAfter("30", retryWait); got != retryWait {
		t.Fatalf("Retry-After 30 waits %v", got)
	}
}
