package main

import (
	"context"
	"io"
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
	j := trading.Stocks{Max: 5, MinGrade: 1, VetoDays: 30, Pool: &trading.UniverseRule{Size: 1}}
	if _, err := db.Exec(`INSERT INTO trading_review_requests (week, candidates, due)
		SELECT week, '[{"symbol":"A000001"}]', review_due FROM trading_universe_runs`); err != nil {
		t.Fatal(err)
	}
	hook := &trading.ReviewHook{URL: "https://example.com", Key: key}
	s.trading.Universe = trading.NewSelector(db, j, trading.PoolSource{}, hook, nil)
	s.trading.Questions = trading.NewQuestions(db, hook, nil)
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

func TestReviewHookProtocol(t *testing.T) {
	t.Setenv("STOCKS_TRADING_REVIEW_KEY", testReviewKey)
	const target = "https://example.com/notify"
	for _, prefix := range []string{"", "lookup+"} {
		t.Setenv("STOCKS_TRADING_REVIEW_WEBHOOK", prefix+target)
		hook := reviewHook(testOrigin)
		if hook == nil || hook.URL != target || hook.Lookup != (prefix != "") {
			t.Fatalf("wrong protocol for prefix %q", prefix)
		}
	}
	for _, bad := range []string{"lookup+http://example.com", "invalid+" + target, "lookup+"} {
		t.Setenv("STOCKS_TRADING_REVIEW_WEBHOOK", bad)
		if reviewHook(testOrigin) != nil {
			t.Fatal("invalid setting fell back to inline")
		}
	}
}

func TestReviewLookupBearer(t *testing.T) {
	s, db := newTestServer(t, "")
	var err error
	s.auth, err = auth.New(db, auth.Config{PublicURL: testOrigin, Login: testLogin, Account: "a@example.com",
		SummaryToken: testSummaryToken, ReviewKey: testReviewKey})
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 1)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent <- string(body)
	}))
	defer webhook.Close()
	hook := &trading.ReviewHook{URL: webhook.URL, Key: testReviewKey, Lookup: true}
	s.trading.Questions = trading.NewQuestions(db, hook, nil)
	if got := s.trading.Questions.Ask(context.Background(), "ABC first question"); !strings.Contains(got, "거래 채널") {
		t.Fatal(got)
	}
	notice := <-sent
	h := s.routes()
	for _, key := range []string{"", "Bearer " + testSummaryToken} {
		expect(t, reviewPost(h, auth.ReviewRequestPath, notice, key, false), 401)
	}
	expect(t, do(h, "POST", auth.ReviewRequestPath, notice, testLogin, csrfOf(t, h)), 401)
	token := "Bearer " + testReviewKey
	got := reviewPost(h, auth.ReviewRequestPath, notice, token, false)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || !strings.Contains(got.Body.String(), `"question":"first question"`) {
		t.Fatalf("lookup: %d %s", got.Code, got.Body)
	}
	answer := strings.TrimSuffix(notice, "}") + `,"id":1,"answer":"ok"}`
	expect(t, reviewPost(h, auth.AnswerPath, answer, "", false), 401)
	expect(t, reviewPost(h, auth.AnswerPath, answer, token, false), 204)
	expect(t, reviewPost(h, auth.ReviewRequestPath, notice, token, false), 404)
	expect(t, reviewPost(h, auth.AnswerPath, answer, token, false), 409)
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
		for _, path := range []string{auth.ReviewRequestPath, auth.ReviewPath, auth.AnswerPath} {
			if rec := reviewPost(h, path, body, authorization, false); rec.Code != http.StatusUnauthorized ||
				rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s %s = %d", name, path, rec.Code)
			}
		}
	}
	if rec := reviewPost(h, auth.AnswerPath, `{"id":7,"answer":"x"}`, "Bearer "+testReviewKey, false); rec.Code != http.StatusBadRequest {
		t.Errorf("an answer to no question = %d %s", rec.Code, rec.Body.String())
	}
	for _, tunnel := range []bool{false, true} {
		for _, path := range []string{auth.ReviewRequestPath, auth.ReviewPath, auth.AnswerPath} {
			if rec := reviewPost(s.localRoutes(), path, body, "Bearer "+testReviewKey, tunnel); rec.Code != http.StatusNotFound {
				t.Fatalf("%s on the local port (tunnel %v) = %d", path, tunnel, rec.Code)
			}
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
