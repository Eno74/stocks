package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"stocks/internal/auth"
	"stocks/internal/trading"
)

// testReviewKey is the made-up review key of these tests.
const testReviewKey = "test-review-key-0123456789-abcdefghijkl"

// newReviewServer is a test server whose auth takes key as the review key, with a rule selection of one
// week whose review of A000001 is open until an hour from now.
func newReviewServer(t *testing.T, key string) *server {
	t.Helper()
	s, db := newTestServer(t, "")
	access, err := auth.New(db, auth.Config{PublicURL: testOrigin, Login: testLogin, Account: "a@example.com",
		SummaryToken: testSummaryToken, ReviewKey: key})
	if err != nil {
		t.Fatal(err)
	}
	s.auth = access
	now := time.Now()
	week := now.In(time.UTC).Format("2006-01-02")
	if _, err := db.Exec(`INSERT INTO trading_universe_runs (week, created_at, rule, review_due) VALUES (?, ?, '{}', ?)`,
		week, now.UnixMilli(), now.Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO trading_universe_picks (week, symbol, market, rank, grade, score, price_krw, turnover_krw, picked, why)
		VALUES (?, 'A000001', 'KR', 1, 2, 0.9, 50000, 5e10, 1, '')`, week); err != nil {
		t.Fatal(err)
	}
	j := trading.Judgment{Max: 5, MinGrade: 1, VetoDays: 30, Pool: &trading.UniverseRule{Size: 1}}
	s.trading.Universe = trading.NewSelector(db, j, trading.PoolSource{}, nil, nil)
	s.trading.Questions = trading.NewQuestions(db, nil, nil)
	return s
}

func reviewPost(h http.Handler, path, body, authorization string, tunnel bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if tunnel {
		req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The reviewer's routes open with the review key alone on the tailnet socket, from a client that is no
// page; the local port does not serve them, and nothing else opens with the key.
func TestReviewRoutesNeedTheReviewKey(t *testing.T) {
	s := newReviewServer(t, testReviewKey)
	week := time.Now().In(time.UTC).Format("2006-01-02")
	body := `{"week":"` + week + `","reviews":[{"symbol":"A000001","verdict":"hold","reason":"이유 한 줄"}]}`
	h := s.routes()
	for name, authorization := range map[string]string{"no key": "", "wrong key": "Bearer " + strings.Repeat("x", 40),
		"summary token": "Bearer " + testSummaryToken, "login": "Bearer " + testLogin} {
		if rec := reviewPost(h, auth.ReviewPath, body, authorization, false); rec.Code != http.StatusUnauthorized ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d", name, rec.Code)
		}
	}
	if rec := reviewPost(h, auth.AnswerPath, `{"id":7,"answer":"x"}`, "Bearer "+testReviewKey, false); rec.Code != http.StatusBadRequest {
		t.Errorf("an answer to no question = %d %s", rec.Code, rec.Body.String())
	}
	for _, tunnel := range []bool{false, true} {
		if rec := reviewPost(s.localRoutes(), auth.ReviewPath, body, "Bearer "+testReviewKey, tunnel); rec.Code != http.StatusNotFound {
			t.Fatalf("on the local port (tunnel %v) = %d", tunnel, rec.Code)
		}
	}
	rec := reviewPost(h, auth.ReviewPath, body, "Bearer "+testReviewKey, false)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"recorded":1,"closed":true}` {
		t.Fatalf("review = %d %s", rec.Code, rec.Body.String())
	}
	if rec := reviewPost(s.routes(), auth.ReviewPath, body, "Bearer "+testReviewKey, false); rec.Code != http.StatusConflict {
		t.Fatalf("a review after the close = %d", rec.Code)
	}
	v, err := s.trading.Universe.View(context.Background())
	if err != nil || v.Holds["A000001"] != "이유 한 줄" {
		t.Fatalf("view = %+v (%v)", v, err)
	}
	for _, h := range []http.Handler{s.routes(), s.localRoutes()} {
		for _, tc := range tailnetRoutes {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set("Origin", testOrigin)
			req.Header.Set("Authorization", "Bearer "+testReviewKey)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
				t.Errorf("%s %s with the review key = %d", tc.method, tc.path, rec.Code)
			}
		}
	}
	// Without a usable key the routes are off.
	off := newReviewServer(t, strings.Repeat("k", 31))
	if rec := reviewPost(off.routes(), auth.ReviewPath, body, "Bearer "+strings.Repeat("k", 31), false); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a short key = %d", rec.Code)
	}
}
