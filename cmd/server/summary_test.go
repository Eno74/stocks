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

// summary sends GET /api/summary with the given Authorization header ("" sends none) and,
// when given, a session cookie.
func summary(h http.Handler, authorization, session string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/summary", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSummaryNeedsItsTokenAndNothingElse(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	owner := session(t, db, "sub-a", "a@example.com")
	for name, authorization := range map[string]string{
		"no header":       "",
		"empty token":     "Bearer ",
		"wrong token":     "Bearer " + strings.Repeat("x", len(testSummaryToken)),
		"token prefix":    "Bearer " + testSummaryToken[:len(testSummaryToken)-1],
		"token and more":  "Bearer " + testSummaryToken + "x",
		"other scheme":    "Basic " + testSummaryToken,
		"token alone":     testSummaryToken,
		"session as auth": "Bearer " + owner,
	} {
		// The owner's valid session does not open the route either.
		rec := summary(h, authorization, owner)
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

	// The token alone is enough: no cookie, no CSRF header.
	for _, scheme := range []string{"Bearer ", "bearer "} {
		rec = summary(h, scheme+testSummaryToken, "")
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
	h := s.routes()
	for _, tc := range sessionRoutes {
		for _, asCookie := range []bool{false, true} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`[]`))
			req.Header.Set("Origin", testOrigin)
			req.Header.Set("Authorization", "Bearer "+testSummaryToken)
			if asCookie {
				req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: testSummaryToken})
				req.Header.Set(auth.CSRFHeader, testSummaryToken)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with the summary token (as cookie too: %v) = %d, want 401", tc.method, tc.path, asCookie, rec.Code)
			}
		}
	}
}

func TestSummaryIsOffWithoutAUsableToken(t *testing.T) {
	short := strings.Repeat("s", 31)
	for name, configured := range map[string]string{"unset": "", "blank": strings.Repeat(" ", 40), "31 characters": short, "padded short": short + "   "} {
		s, _ := newTestServerWithSummaryToken(t, "", configured)
		h := s.routes()
		if s.auth.SummaryEnabled() {
			t.Fatalf("%s: summary enabled", name)
		}
		for _, authorization := range []string{"", "Bearer ", "Bearer " + configured, "Bearer " + strings.TrimSpace(configured), "Bearer " + testSummaryToken} {
			rec := summary(h, authorization, "")
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s, Authorization %q = %d (Cache-Control %q), want 503 no-store", name, authorization, rec.Code, rec.Header().Get("Cache-Control"))
			}
		}
	}
	// 32 characters is enough.
	exact := strings.Repeat("s", 32)
	s, _ := newTestServerWithSummaryToken(t, "", exact)
	expect(t, summary(s.routes(), "Bearer "+exact, ""), http.StatusOK)
}

func TestSummaryIsLimitedPerMinute(t *testing.T) {
	s, _ := newTestServer(t, "")
	h := s.routes()
	// Wrong tokens count too: guessing is bounded by the same window.
	for i := range 60 {
		authorization, want := "Bearer "+testSummaryToken, http.StatusOK
		if i%2 == 1 {
			authorization, want = "Bearer wrong", http.StatusUnauthorized
		}
		if rec := summary(h, authorization, ""); rec.Code != want {
			t.Fatalf("request %d = %d, want %d", i+1, rec.Code, want)
		}
	}
	rec := summary(h, "Bearer "+testSummaryToken, "")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("request 61 = %d %v", rec.Code, rec.Header())
	}
	// The limit is the summary's own: the page's routes still answer.
	expect(t, do(h, "GET", "/api/auth/me", "", "", ""), http.StatusUnauthorized)
}

func TestSummaryIsTheOwnersListOnly(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	session(t, db, "sub-b", "b@example.com")
	session(t, db, "sub-a", "a@example.com")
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
	// Nothing in the request picks an account: a query, a header and another account's session change nothing.
	req := httptest.NewRequest(http.MethodGet, "/api/summary?user=2&email=b@example.com&uid=1", nil)
	req.Header.Set("Authorization", "Bearer "+testSummaryToken)
	req.Header.Set("X-User", "b@example.com")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "session-of-sub-b"})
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
	var sessions, watch int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM stock_watchlist)`).Scan(&sessions, &watch); err != nil || sessions != 2 || watch != 4 {
		t.Fatalf("after the summary: %d sessions, %d watchlist rows (%v)", sessions, watch, err)
	}
}

func TestSummaryLogsNoToken(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, db := newTestServer(t, "")
	h := s.routes()
	guess := "guessed-token-that-is-long-enough-000000"
	expect(t, summary(h, "Bearer "+testSummaryToken, ""), http.StatusOK)
	expect(t, summary(h, "Bearer "+guess, ""), http.StatusUnauthorized)
	// A failing read is logged without the request's credentials.
	_ = db.Close()
	expect(t, summary(h, "Bearer "+testSummaryToken, ""), http.StatusInternalServerError)
	if out := logged.String(); !strings.Contains(out, "read summary") || strings.Contains(out, testSummaryToken) ||
		strings.Contains(out, guess) || strings.Contains(out, "Bearer") || strings.Contains(out, "Authorization") {
		t.Fatalf("log = %q", out)
	}
}
