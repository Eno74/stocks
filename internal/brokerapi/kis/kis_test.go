package kis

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
)

type sent struct {
	method, path string
	header       http.Header
	query        url.Values
}

// fakeKIS records every request and answers a token or an empty quotation.
func fakeKIS(t *testing.T) (*Client, func() []sent) {
	t.Helper()
	var mu sync.Mutex
	var reqs []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, sent{r.Method, r.URL.Path, r.Header.Clone(), r.URL.Query()})
		mu.Unlock()
		if r.URL.Path == "/oauth2/tokenP" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
			return
		}
		fmt.Fprint(w, `{"rt_cd":"0","msg_cd":"MCA00000","output":{}}`)
	}))
	t.Cleanup(srv.Close)
	c := New("k", "s", srv.URL)
	c.Gap, c.ThrottleWait = 0, 0
	return c, func() []sent {
		mu.Lock()
		defer mu.Unlock()
		return append([]sent(nil), reqs...)
	}
}

// Market reaches only quotation reads: an account, balance or order path is refused before any token
// or request.
func TestMarketRefusesNonQuotationPaths(t *testing.T) {
	c, reqs := fakeKIS(t)
	m := c.Market()
	for _, path := range []string{
		"/uapi/domestic-stock/v1/trading/order-cash",
		"/uapi/domestic-stock/v1/trading/inquire-balance",
		"/uapi/overseas-stock/v1/trading/order",
		"/uapi/domestic-stock/v1/quotations/../trading/order-cash",
		DomesticPricePath + "/",
	} {
		if _, _, err := m.Get(context.Background(), path, "TTTC0802U", nil, false); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Get %s err = %v, want ErrPathNotAllowed", path, err)
		}
	}
	if got := reqs(); len(got) != 0 {
		t.Fatalf("refused calls sent %d requests", len(got))
	}
}

// TestMarketOnlyReadsWithoutAccount sends every allowed path and checks that nothing but the token
// request is anything other than a GET, and that no request names an account.
func TestMarketOnlyReadsWithoutAccount(t *testing.T) {
	c, reqs := fakeKIS(t)
	m := c.Market()
	for path := range quotationPaths {
		if _, _, err := m.Get(context.Background(), path, "FHKST01010100", url.Values{"FID_INPUT_ISCD": {"005930"}}, true); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	got := reqs()
	if want := len(quotationPaths) + 1; len(got) != want {
		t.Fatalf("%d requests, want %d (one token)", len(got), want)
	}
	for _, r := range got {
		token := r.path == "/oauth2/tokenP"
		if token && r.method != http.MethodPost || !token && r.method != http.MethodGet {
			t.Errorf("%s %s: only a token POST and quotation GETs are allowed", r.method, r.path)
		}
		for name := range r.header {
			if n := strings.ToLower(name); strings.Contains(n, "account") || n == "personalseckey" {
				t.Errorf("%s sent account header %s", r.path, name)
			}
		}
		for name := range r.query {
			if n := strings.ToUpper(name); n == "CANO" || n == "ACNT_PRDT_CD" || strings.Contains(n, "ACCOUNT") {
				t.Errorf("%s sent account parameter %s", r.path, name)
			}
		}
	}
}
