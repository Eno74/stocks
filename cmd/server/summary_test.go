package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"stocks/internal/auth"
	"stocks/internal/stocks"
)

// summary sends GET /api/summary with the given Authorization header ("" sends none), as the
// dashboard server does on the local port.
func summary(h http.Handler, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/summary", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSummaryNeedsItsTokenAndNothingElse(t *testing.T) {
	s, _ := newTestServer(t, "")
	h := s.summaryRoutes()
	for name, authorization := range map[string]string{
		"no header":      "",
		"empty token":    "Bearer ",
		"wrong token":    "Bearer " + strings.Repeat("x", len(testSummaryToken)),
		"token prefix":   "Bearer " + testSummaryToken[:len(testSummaryToken)-1],
		"token and more": "Bearer " + testSummaryToken + "x",
		"other scheme":   "Basic " + testSummaryToken,
		"token alone":    testSummaryToken,
		"login as auth":  "Bearer " + testLogin,
	} {
		rec := summary(h, authorization)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d (Cache-Control %q), want 401 no-store", name, rec.Code, rec.Header().Get("Cache-Control"))
		}
		if strings.Contains(rec.Body.String(), "items") {
			t.Errorf("%s answered a summary", name)
		}
	}
	// The token in the query is not a token.
	req := httptest.NewRequest(http.MethodGet, "/api/summary?token="+testSummaryToken+"&access_token="+testSummaryToken, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect(t, rec, http.StatusUnauthorized)

	// The token alone is enough: no tailnet login, no CSRF header.
	for _, scheme := range []string{"Bearer ", "bearer "} {
		rec = summary(h, scheme+testSummaryToken)
		expect(t, rec, http.StatusOK)
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("summary headers = %v", rec.Header())
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"asOf":null,"weather":null,"items":[]}` {
			t.Fatalf("summary = %s", got)
		}
	}
	// Read-only: no method writes through it.
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		req := httptest.NewRequest(method, "/api/summary", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+testSummaryToken)
		req.Header.Set("Origin", testOrigin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Errorf("%s /api/summary = %d", method, rec.Code)
		}
	}
}

func TestSummaryTokenOpensNoOtherRoute(t *testing.T) {
	s, _ := newTestServer(t, "")
	for _, h := range []http.Handler{s.routes(), s.summaryRoutes()} {
		for _, tc := range tailnetRoutes {
			for _, asLogin := range []bool{false, true} {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`[]`))
				req.Header.Set("Origin", testOrigin)
				req.Header.Set("Authorization", "Bearer "+testSummaryToken)
				if asLogin {
					req.Header.Set(auth.LoginHeader, testSummaryToken)
					req.Header.Set(auth.CSRFHeader, testSummaryToken)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
					t.Errorf("%s %s with the summary token (as login too: %v) = %d, want 403 or 404", tc.method, tc.path, asLogin, rec.Code)
				}
			}
		}
	}
	// The tailnet socket serves the summary too, for the dashboard server at the tailnet address: its
	// token opens it there without a login, and a login does not open it without the token.
	expect(t, summary(s.routes(), "Bearer "+testSummaryToken), http.StatusOK)
	expect(t, do(s.routes(), "GET", "/api/summary", "", testLogin, ""), http.StatusUnauthorized)
}

func TestSummaryIsOffWithoutAUsableToken(t *testing.T) {
	short := strings.Repeat("s", 31)
	for name, configured := range map[string]string{"unset": "", "blank": strings.Repeat(" ", 40), "31 characters": short, "padded short": short + "   "} {
		s, _ := newTestServerWithSummaryToken(t, "", configured)
		h := s.summaryRoutes()
		if s.auth.SummaryEnabled() {
			t.Fatalf("%s: summary enabled", name)
		}
		for _, authorization := range []string{"", "Bearer ", "Bearer " + configured, "Bearer " + strings.TrimSpace(configured), "Bearer " + testSummaryToken} {
			rec := summary(h, authorization)
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s, Authorization %q = %d (Cache-Control %q), want 503 no-store", name, authorization, rec.Code, rec.Header().Get("Cache-Control"))
			}
		}
	}
	// 32 characters is enough.
	exact := strings.Repeat("s", 32)
	s, _ := newTestServerWithSummaryToken(t, "", exact)
	expect(t, summary(s.summaryRoutes(), "Bearer "+exact), http.StatusOK)
}

func TestSummaryIsLimitedPerMinute(t *testing.T) {
	s, _ := newTestServer(t, "")
	h := s.summaryRoutes()
	// Wrong tokens count too: guessing is bounded by the same window.
	for i := range 60 {
		authorization, want := "Bearer "+testSummaryToken, http.StatusOK
		if i%2 == 1 {
			authorization, want = "Bearer wrong", http.StatusUnauthorized
		}
		if rec := summary(h, authorization); rec.Code != want {
			t.Fatalf("request %d = %d, want %d", i+1, rec.Code, want)
		}
	}
	rec := summary(h, "Bearer "+testSummaryToken)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("request 61 = %d %v", rec.Code, rec.Header())
	}
	// The limit is the summary's own: the page's routes still answer.
	expect(t, do(s.routes(), "GET", "/api/auth/me", "", testLogin, ""), http.StatusOK)
}

func TestSummaryIsTheOwnersListOnly(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.summaryRoutes()
	account(t, db, "sub-b", "b@example.com")
	account(t, db, "sub-a", "a@example.com")
	for sub, symbols := range map[string][]string{"sub-a": {"005930", "AAPL"}, "sub-b": {"TSLA", "000660"}} {
		for i, symbol := range symbols {
			if _, err := db.Exec(`INSERT INTO stock_watchlist (user_id, position, symbol)
				SELECT id, ?, ? FROM users WHERE google_sub = ?`, i, symbol, sub); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
		VALUES ('stock', '005930', '2026-11-27', 1, 1, 1, 100, 1), ('stock', 'TSLA', '2026-11-27', 1, 1, 1, 300, 1)`); err != nil {
		t.Fatal(err)
	}
	// Nothing in the request picks an account: a query, a header and another tailnet login change nothing.
	req := httptest.NewRequest(http.MethodGet, "/api/summary?user=2&email=b@example.com&uid=1", nil)
	req.Header.Set("Authorization", "Bearer "+testSummaryToken)
	req.Header.Set("X-User", "b@example.com")
	req.Header.Set(auth.LoginHeader, "b@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect(t, rec, http.StatusOK)
	var out stocks.Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Items[0].Symbol != "005930" || out.Items[1].Symbol != "AAPL" ||
		out.Items[0].Price == nil || *out.Items[0].Price != 100 || out.Items[1].Price != nil {
		t.Fatalf("summary = %s", rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "TSLA") || strings.Contains(body, "000660") || strings.Contains(body, "@") {
		t.Fatalf("summary carries another account's data: %s", body)
	}
	// Reading the summary stored nothing.
	var users, watch int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM stock_watchlist)`).Scan(&users, &watch); err != nil || users != 2 || watch != 4 {
		t.Fatalf("after the summary: %d accounts, %d watchlist rows (%v)", users, watch, err)
	}
}

func TestSummaryLogsNoToken(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, db := newTestServer(t, "")
	h := s.summaryRoutes()
	guess := "guessed-token-that-is-long-enough-000000"
	expect(t, summary(h, "Bearer "+testSummaryToken), http.StatusOK)
	expect(t, summary(h, "Bearer "+guess), http.StatusUnauthorized)
	// A failing read is logged without the request's credentials.
	_ = db.Close()
	expect(t, summary(h, "Bearer "+testSummaryToken), http.StatusInternalServerError)
	if out := logged.String(); !strings.Contains(out, "read summary") || strings.Contains(out, testSummaryToken) ||
		strings.Contains(out, guess) || strings.Contains(out, "Bearer") || strings.Contains(out, "Authorization") {
		t.Fatalf("log = %q", out)
	}
}
