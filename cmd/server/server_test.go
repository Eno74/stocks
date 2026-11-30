package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"stocks/internal/auth"
	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
)

const testOrigin = "https://stocks.test"

// newTestServer assembles the server as run does, with a@example.com as the stocks owner and
// b@example.com as a member, on a fresh database. No upstream key is set, so nothing is fetched.
func newTestServer(t *testing.T, webDir string) (*server, *sql.DB) {
	t.Helper()
	return newTestServerWithSummaryToken(t, webDir, testSummaryToken)
}

// testSummaryToken is the made-up summary token of the test servers.
const testSummaryToken = "test-summary-token-0123456789-abcdefghij"

func newTestServerWithSummaryToken(t *testing.T, webDir, summaryToken string) (*server, *sql.DB) {
	t.Helper()
	t.Setenv("STOCKS_OWNER_EMAIL", "a@example.com")
	t.Setenv("STOCKS_MEMBER_EMAILS", "b@example.com")
	for _, key := range []string{"TOSS_CLIENT_ID", "KIS_APP_KEY", "DART_API_KEY", "FRED_API_KEY", "ECOS_API_KEY", "ALPHAVANTAGE_API_KEY", "DATA_GO_KR_API_KEY"} {
		t.Setenv(key, "")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	market := stocks.New(db)
	signIn, err := auth.New(db, auth.Config{PublicURL: testOrigin, ClientID: "cid", ClientSecret: "csecret", Allowed: market.Allowed, SummaryToken: summaryToken})
	if err != nil {
		t.Fatal(err)
	}
	return &server{webDir: webDir, auth: signIn, stocks: market}, db
}

// session stores an account and a session of it the way a sign-in does and returns the cookie value.
func session(t *testing.T, db *sql.DB, sub, email string) string {
	t.Helper()
	var uid int64
	if err := db.QueryRow(`INSERT INTO users (google_sub, email, created_at) VALUES (?, ?, 0) RETURNING id`, sub, email).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	token := "session-of-" + sub
	hash := sha256.Sum256([]byte(token))
	now := shared.NowMillis()
	if _, err := db.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		hash[:], uid, now+time.Hour.Milliseconds(), now); err != nil {
		t.Fatal(err)
	}
	return token
}

// do sends one request as the service's own page would: its Origin on writes, and the session
// cookie and CSRF token when given.
func do(h http.Handler, method, target, body, token, csrf string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", testOrigin)
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
	}
	if csrf != "" {
		req.Header.Set(auth.CSRFHeader, csrf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func expect(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, status, rec.Body.String())
	}
}

// sessionRoutes is every API route that needs a session.
var sessionRoutes = []struct{ method, path string }{
	{"GET", "/api/auth/me"},
	{"GET", "/api/stocks/watchlist"}, {"PUT", "/api/stocks/watchlist"}, {"GET", "/api/stocks/search?q=a"},
	{"GET", "/api/stocks/quotes?symbols=005930"}, {"GET", "/api/stocks/candles?symbol=005930"},
	{"GET", "/api/stocks/live?symbols=005930"}, {"GET", "/api/stocks/indices"}, {"GET", "/api/stocks/fx"},
	{"GET", "/api/stocks/events"}, {"GET", "/api/stocks/consensus?symbol=005930"}, {"GET", "/api/stocks/grades"},
	{"GET", "/api/stocks/grades/history?symbol=005930"}, {"GET", "/api/stocks/grades/symbol?symbol=005930"},
	{"GET", "/api/stocks/grades/backtest"}, {"GET", "/api/stocks/returns"},
	{"GET", "/api/stocks/fundamentals?symbol=005930"}, {"GET", "/api/stocks/flows?symbol=005930"},
	{"GET", "/api/stocks/market-weather"}, {"GET", "/api/stocks/sentiment"}, {"GET", "/api/stocks/news"},
	{"GET", "/api/stocks/disclosures?symbol=005930"},
	{"GET", "/api/stocks/theses"}, {"POST", "/api/stocks/theses"}, {"PATCH", "/api/stocks/theses/1"},
	{"POST", "/api/stocks/theses/1/cancel"},
	{"GET", "/api/economy/indicators"}, {"GET", "/api/economy/usdkrw"},
}

func TestEveryAPIRouteNeedsASession(t *testing.T) {
	s, _ := newTestServer(t, "")
	h := s.routes()
	for _, tc := range sessionRoutes {
		rec := do(h, tc.method, tc.path, `[]`, "", "")
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s without a session = %d (Cache-Control %q), want 401 no-store", tc.method, tc.path, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	expect(t, do(h, "GET", "/api/nothing", "", "", ""), http.StatusNotFound)
}

func TestOwnerAndMemberKeepSeparateWatchlists(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	owner, member := session(t, db, "sub-a", "a@example.com"), session(t, db, "sub-b", "b@example.com")

	csrfOf := func(token string) string {
		rec := do(h, "GET", "/api/auth/me", "", token, "")
		expect(t, rec, http.StatusOK)
		var me struct{ CSRF string }
		if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.CSRF == "" {
			t.Fatalf("me = %s", rec.Body.String())
		}
		return me.CSRF
	}
	ownerCSRF := csrfOf(owner)

	// A write needs the CSRF token of its own session.
	expect(t, do(h, "PUT", "/api/stocks/watchlist", `["005930"]`, owner, ""), http.StatusForbidden)
	expect(t, do(h, "PUT", "/api/stocks/watchlist", `["005930"]`, member, ownerCSRF), http.StatusForbidden)
	expect(t, do(h, "PUT", "/api/stocks/watchlist", `["005930","AAPL"]`, owner, ownerCSRF), http.StatusNoContent)
	expect(t, do(h, "PUT", "/api/stocks/watchlist", `["TSLA"]`, member, csrfOf(member)), http.StatusNoContent)

	for token, want := range map[string]string{owner: `["005930","AAPL"]`, member: `["TSLA"]`} {
		rec := do(h, "GET", "/api/stocks/watchlist", "", token, "")
		expect(t, rec, http.StatusOK)
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("watchlist = %s, want %s", got, want)
		}
	}
}

func TestThesisWritesNeedTheirOwnSessionAndAccount(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	owner, member := session(t, db, "sub-a", "a@example.com"), session(t, db, "sub-b", "b@example.com")
	csrfOf := func(token string) string {
		var me struct{ CSRF string }
		rec := do(h, "GET", "/api/auth/me", "", token, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.CSRF == "" {
			t.Fatalf("me = %s", rec.Body.String())
		}
		return me.CSRF
	}
	ownerCSRF, memberCSRF := csrfOf(owner), csrfOf(member)
	// The owner's thesis, stored as a write would (writing one needs a Toss quote, which this server lacks).
	var id int64
	if err := db.QueryRow(`INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price, start_date, start_at,
		target_price, deadline, note, created_at, updated_at, status)
		SELECT id, '005930', 'Example', 'KRW', 'up', 100, '2026-11-18', 0, 120, '2026-12-31', 'mine', 0, 0, 'open'
		FROM users WHERE google_sub = 'sub-a' RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := "/api/stocks/theses/" + strconv.FormatInt(id, 10)

	expect(t, do(h, "PATCH", path, `{"note":"x"}`, owner, ""), http.StatusForbidden)
	expect(t, do(h, "PATCH", path, `{"note":"x"}`, owner, memberCSRF), http.StatusForbidden)
	expect(t, do(h, "POST", path+"/cancel", "", owner, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/stocks/theses", `{}`, owner, ""), http.StatusForbidden)
	// Another account's thesis does not exist for the member, with its own valid token.
	expect(t, do(h, "PATCH", path, `{"note":"x"}`, member, memberCSRF), http.StatusNotFound)
	expect(t, do(h, "POST", path+"/cancel", "", member, memberCSRF), http.StatusNotFound)
	if rec := do(h, "GET", "/api/stocks/theses", "", member, ""); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("member's theses = %d %s", rec.Code, rec.Body.String())
	}

	expect(t, do(h, "PATCH", path, `{"note":"edited"}`, owner, ownerCSRF), http.StatusOK)
	rec := do(h, "GET", "/api/stocks/theses", "", owner, "")
	var list []stocks.StockThesis
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].Note != "edited" || list[0].Status != "open" {
		t.Fatalf("owner's theses = %s", rec.Body.String())
	}
}

func TestAccountOutsideTheOwnerAndMembersIsRefused(t *testing.T) {
	s, db := newTestServer(t, "")
	stranger := session(t, db, "sub-z", "z@example.com")
	for _, path := range []string{"/api/auth/me", "/api/stocks/watchlist", "/api/economy/indicators"} {
		expect(t, do(s.routes(), "GET", path, "", stranger, ""), http.StatusUnauthorized)
	}
}

// newWebDir builds a directory with the layout of a Vite build plus a secret file beside it.
func newWebDir(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	web := filepath.Join(parent, "dist")
	for name, content := range map[string]string{
		"index.html":      "<!doctype html><title>home</title>",
		"assets/app.js":   "console.log(1)",
		"assets/app.css":  "body{}",
		"assets/logo.svg": "<svg/>",
		".env":            "SECRET",
	} {
		p := filepath.Join(web, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	return web
}

func TestStaticServesThePageAndItsFiles(t *testing.T) {
	s, _ := newTestServer(t, newWebDir(t))
	h := s.routes()
	for _, tc := range []struct{ target, typ, body string }{
		{"/", "text/html; charset=utf-8", "<title>home</title>"},
		{"/index.html", "text/html; charset=utf-8", "<title>home</title>"},
		{"/assets/app.js", "text/javascript; charset=utf-8", "console.log"},
		{"/assets/app.css", "text/css; charset=utf-8", "body{}"},
		{"/assets/logo.svg", "image/svg+xml", "<svg/>"},
	} {
		rec := do(h, "GET", tc.target, "", "", "")
		expect(t, rec, http.StatusOK)
		if got := rec.Header().Get("Content-Type"); got != tc.typ {
			t.Errorf("%s content-type = %q, want %q", tc.target, got, tc.typ)
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") || rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s lacks the security headers", tc.target)
		}
		if !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%s body = %q", tc.target, rec.Body.String())
		}
	}
	head := do(h, "HEAD", "/", "", "", "")
	expect(t, head, http.StatusOK)
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD returned a body: %q", head.Body.String())
	}
	expect(t, do(h, "POST", "/", "{}", "", ""), http.StatusMethodNotAllowed)
}

func TestStaticMissingAndUnsafePathsAre404(t *testing.T) {
	s, _ := newTestServer(t, newWebDir(t))
	h := s.routes()
	for _, target := range []string{
		"/missing.js", "/assets", "/assets/", "/.env", "/%2e%2eenv", "/../secret.txt", "/..%2fsecret.txt",
		"/%2e%2e/secret.txt", "/assets/..%2f..%2fsecret.txt", "/assets/%2e%2e/%2e%2e/secret.txt",
		"/assets%5c..%5c..%5csecret.txt", "/index.html%00",
		// Unknown API paths are never the page, for every spelling.
		"/api", "/api/", "/api/nothing", "/api/../index.html",
	} {
		rec := do(h, "GET", target, "", "", "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (body %q)", target, rec.Code, rec.Body.String())
		}
		if body := rec.Body.String(); strings.Contains(body, "OUTSIDE") || strings.Contains(body, "SECRET") || strings.Contains(body, "<title>") {
			t.Errorf("GET %s leaked a file", target)
		}
	}
}

func TestAbsentWebDirKeepsTheAPIWorking(t *testing.T) {
	s, db := newTestServer(t, filepath.Join(t.TempDir(), "does-not-exist"))
	expect(t, do(s.routes(), "GET", "/", "", "", ""), http.StatusNotFound)
	expect(t, do(s.routes(), "GET", "/api/stocks/watchlist", "", session(t, db, "sub-a", "a@example.com"), ""), http.StatusOK)
}

func TestBackupKeepsNewestFive(t *testing.T) {
	_, db := newTestServer(t, "")
	session(t, db, "sub-a", "a@example.com")
	dir := filepath.Join(t.TempDir(), "backups")
	day := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	for i := range 7 {
		if err := backupDB(db, dir, day.AddDate(0, 0, i)); err != nil {
			t.Fatal(err)
		}
	}
	// A second run on the same day leaves that day's backup alone.
	if err := backupDB(db, dir, day.AddDate(0, 0, 6)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"stocks-20261103.db", "stocks-20261104.db", "stocks-20261105.db", "stocks-20261106.db", "stocks-20261107.db"}
	if !slices.Equal(names, want) {
		t.Fatalf("backups = %v", names)
	}
	copyDB, err := store.Open(filepath.Join(dir, want[4]))
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var email string
	if err := copyDB.QueryRow(`SELECT email FROM users`).Scan(&email); err != nil || email != "a@example.com" {
		t.Fatalf("backup content: %q %v", email, err)
	}
}
