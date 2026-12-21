package auth

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"stocks/internal/shared"
	"stocks/internal/store"
)

const (
	testOrigin = "https://stocks.test"
	// testLogin is the allowed tailnet login, testAccount the owner account it uses (made-up).
	testLogin   = "owner@example.com"
	testAccount = "a@example.com"
)

// newTestServer returns a server on a fresh database that admits testLogin as testAccount, and its
// routes behind Guard and Gate as cmd/server mounts them on the tailnet socket. "GET /api/data" and
// "PUT /api/data" stand in for the routes of a feature package.
func newTestServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := New(db, Config{PublicURL: testOrigin, Login: testLogin, Account: testAccount})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	data := s.Authed(func(w http.ResponseWriter, _ *http.Request, uid int64) { shared.WriteJSON(w, http.StatusOK, uid) })
	mux.HandleFunc("GET /api/data", data)
	mux.HandleFunc("PUT /api/data", data)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("page")) })
	return s, s.Guard(s.Gate(mux))
}

// request describes one browser request; the zero values send nothing extra.
type request struct {
	method, target string
	login          string // Tailscale-User-Login header
	origin         string // Origin header
	fetchSite      string // Sec-Fetch-Site header
	fetchMode      string // Sec-Fetch-Mode header
	csrf           string // X-CSRF-Token header
}

func do(h http.Handler, in request) *httptest.ResponseRecorder {
	req := httptest.NewRequest(in.method, in.target, nil)
	// The page's own origin is what tailscale serve forwards; the server must not rely on it.
	req.Host = "internal.invalid"
	for name, value := range map[string]string{"Origin": in.origin, "Sec-Fetch-Site": in.fetchSite, "Sec-Fetch-Mode": in.fetchMode,
		CSRFHeader: in.csrf, LoginHeader: in.login} {
		if value != "" {
			req.Header.Set(name, value)
		}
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

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// csrfOf is the token /api/auth/me hands the login.
func csrfOf(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := do(h, request{method: "GET", target: "/api/auth/me", login: testLogin})
	expect(t, rec, http.StatusOK)
	var me struct {
		ID    int64
		Email string
		CSRF  string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.CSRF == "" || me.Email != testAccount {
		t.Fatalf("me = %s", rec.Body.String())
	}
	return me.CSRF
}

func TestNewRequiresAnHTTPSOriginAndALogin(t *testing.T) {
	for publicURL, ok := range map[string]bool{
		"https://stocks.test":             true,
		"https://stocks.test/":            true,
		"https://host.tail0.ts.net:10000": true,
		"http://localhost:8092":           true,
		"http://127.0.0.1:8092":           true,
		"":                                false,
		"http://stocks.test":              false,
		"https://stocks.test/app":         false,
		"https://user@stocks.test":        false,
		"https://stocks.test?x=1":         false,
		"stocks.test":                     false,
		"https://localhost.evil.test":     true, // an HTTPS origin like any other
		"http://localhost.evil.test":      false,
	} {
		_, err := New(nil, Config{PublicURL: publicURL, Login: testLogin})
		if (err == nil) != ok {
			t.Errorf("New(%q): err = %v, want ok %v", publicURL, err, ok)
		}
	}
	if _, err := New(nil, Config{PublicURL: testOrigin, Login: " "}); err == nil || !strings.Contains(err.Error(), "STOCKS_TAILNET_LOGIN") {
		t.Errorf("New without a login: %v", err)
	}
}

// Every path, the page's files included, is refused without the allowed login: no header, another
// login, a tagged device (no header), two headers.
func TestGateLetsOnlyTheAllowedLoginIn(t *testing.T) {
	s, h := newTestServer(t)
	for name, login := range map[string]string{"no login": "", "another login": "b@example.com", "a prefix": "owner@example"} {
		for _, target := range []string{"/", "/index.html", "/api/auth/me", "/api/data"} {
			rec := do(h, request{method: "GET", target: target, login: login})
			if rec.Code != http.StatusForbidden || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "page") {
				t.Errorf("%s: GET %s = %d %q", name, target, rec.Code, rec.Body.String())
			}
		}
	}
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Add(LoginHeader, testLogin)
	req.Header.Add(LoginHeader, "b@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect(t, rec, http.StatusForbidden)
	if n := count(t, s.db, `SELECT count(*) FROM users`); n != 0 {
		t.Fatalf("refused requests made %d accounts", n)
	}
	// The login is compared without case.
	expect(t, do(h, request{method: "GET", target: "/", login: "Owner@Example.com"}), http.StatusOK)
}

// The login uses the owner account: the one the former Google sign-in made for its email (whatever
// its case), or one made on the first request and kept.
func TestLoginUsesTheOwnerAccount(t *testing.T) {
	s, h := newTestServer(t)
	if _, err := s.db.Exec(`INSERT INTO users (id, google_sub, email, created_at) VALUES (3, 'google-sub-b', 'b@example.com', 0),
		(5, 'google-sub-a', 'A@example.com', 0)`); err != nil {
		t.Fatal(err)
	}
	rec := do(h, request{method: "GET", target: "/api/data", login: testLogin})
	if expect(t, rec, http.StatusOK); strings.TrimSpace(rec.Body.String()) != "5" {
		t.Fatalf("account = %s, want the owner's 5", rec.Body.String())
	}

	_, fresh := newTestServer(t)
	first := do(fresh, request{method: "GET", target: "/api/data", login: testLogin})
	second := do(fresh, request{method: "GET", target: "/api/data", login: testLogin})
	expect(t, first, http.StatusOK)
	if first.Body.String() != second.Body.String() {
		t.Fatalf("two requests, two accounts: %s %s", first.Body.String(), second.Body.String())
	}

	// Without an owner account nobody is let in.
	db := s.db
	noOwner, err := New(db, Config{PublicURL: testOrigin, Login: testLogin})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, do(noOwner.Gate(http.NotFoundHandler()), request{method: "GET", target: "/", login: testLogin}), http.StatusForbidden)
}

func TestWritesNeedTheCSRFToken(t *testing.T) {
	s, h := newTestServer(t)
	csrf := csrfOf(t, h)
	other, err := New(s.db, Config{PublicURL: testOrigin, Login: testLogin, Account: testAccount})
	if err != nil {
		t.Fatal(err)
	}
	write := func(csrf string) int {
		return do(h, request{method: "PUT", target: "/api/data", login: testLogin, origin: testOrigin, csrf: csrf}).Code
	}
	for name, token := range map[string]string{"no token": "", "the login": testLogin, "another process's token": other.csrfToken(testLogin)} {
		if code := write(token); code != http.StatusForbidden {
			t.Errorf("%s: write = %d, want 403", name, code)
		}
	}
	if code := write(csrf); code != http.StatusOK {
		t.Fatalf("write with the token = %d", code)
	}
	// Reads need no token.
	expect(t, do(h, request{method: "GET", target: "/api/data", login: testLogin}), http.StatusOK)
}

func TestAuthedHandsTheRouteItsLogin(t *testing.T) {
	s, _ := newTestServer(t)
	var got string
	h := s.Authed(func(_ http.ResponseWriter, r *http.Request, _ int64) { got = LoginOf(r) })
	expect(t, do(h, request{method: "GET", target: "/x", login: "OWNER@example.com"}), http.StatusOK)
	if got != testLogin {
		t.Fatalf("LoginOf = %q", got)
	}
	if LoginOf(httptest.NewRequest("GET", "/x", nil)) != "" {
		t.Fatal("a request outside Authed has a login")
	}
}

func TestGuardRefusesWritesFromOtherOrigins(t *testing.T) {
	_, h := newTestServer(t)
	csrf := csrfOf(t, h)
	for name, tc := range map[string]struct {
		in   request
		want int
	}{
		"own origin":                    {request{origin: testOrigin}, http.StatusOK},
		"own origin by fetch metadata":  {request{fetchSite: "same-origin"}, http.StatusOK},
		"sibling site":                  {request{origin: "https://dash.stocks.test"}, http.StatusForbidden},
		"other scheme":                  {request{origin: "http://stocks.test"}, http.StatusForbidden},
		"the Host the proxy forwarded":  {request{origin: "https://internal.invalid"}, http.StatusForbidden},
		"opaque origin":                 {request{origin: "null"}, http.StatusForbidden},
		"same-site is not same-origin":  {request{fetchSite: "same-site"}, http.StatusForbidden},
		"cross-site form":               {request{fetchSite: "cross-site"}, http.StatusForbidden},
		"neither header":                {request{}, http.StatusForbidden},
		"foreign origin, good metadata": {request{origin: "https://evil.test", fetchSite: "same-origin"}, http.StatusForbidden},
	} {
		tc.in.method, tc.in.target, tc.in.login, tc.in.csrf = "PUT", "/api/data", testLogin, csrf
		if code := do(h, tc.in).Code; code != tc.want {
			t.Errorf("%s: write = %d, want %d", name, code, tc.want)
		}
	}
	// Two Origin headers are never the page's own request.
	req := httptest.NewRequest("PUT", "/api/data", nil)
	req.Header.Set(LoginHeader, testLogin)
	req.Header.Set(CSRFHeader, csrf)
	req.Header.Add("Origin", testOrigin)
	req.Header.Add("Origin", "https://evil.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect(t, rec, http.StatusForbidden)
}

// Another site cannot load the API through the owner's browser, which carries the tailnet login to
// any request; it may still link to the page.
func TestGuardRefusesAPIReadsFromOtherSites(t *testing.T) {
	_, h := newTestServer(t)
	for name, tc := range map[string]struct {
		in   request
		want int
	}{
		"the page's fetch":        {request{target: "/api/data", fetchSite: "same-origin"}, http.StatusOK},
		"typed address":           {request{target: "/api/data", fetchSite: "none"}, http.StatusOK},
		"no fetch metadata":       {request{target: "/api/data"}, http.StatusOK},
		"another site's fetch":    {request{target: "/api/data", fetchSite: "cross-site", fetchMode: "cors"}, http.StatusForbidden},
		"another site's image":    {request{target: "/api/data", fetchSite: "cross-site", fetchMode: "no-cors"}, http.StatusForbidden},
		"a sibling site's script": {request{target: "/api/data", fetchSite: "same-site", fetchMode: "no-cors"}, http.StatusForbidden},
		"a link from another":     {request{target: "/api/data", fetchSite: "cross-site", fetchMode: "navigate"}, http.StatusOK},
		"the page from a link":    {request{target: "/", fetchSite: "cross-site", fetchMode: "navigate"}, http.StatusOK},
		"the page's own file":     {request{target: "/app.js", fetchSite: "cross-site", fetchMode: "no-cors"}, http.StatusOK},
	} {
		tc.in.method, tc.in.login = "GET", testLogin
		if code := do(h, tc.in).Code; code != tc.want {
			t.Errorf("%s: read = %d, want %d", name, code, tc.want)
		}
	}
}

func TestGuardSetsSecurityHeadersOnEveryAnswer(t *testing.T) {
	_, h := newTestServer(t)
	for _, in := range []request{
		{method: "GET", target: "/api/data"},                                                // 403
		{method: "GET", target: "/api/nothing", login: testLogin},                           // 404
		{method: "PUT", target: "/api/data", login: testLogin, origin: "https://evil.test"}, // 403
	} {
		header := do(h, in).Header()
		csp := header.Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'self'", "frame-ancestors 'none'", "object-src 'none'", "base-uri 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, directive) {
				t.Errorf("%s %s: CSP %q lacks %q", in.method, in.target, csp, directive)
			}
		}
		if strings.Contains(csp, "unsafe") {
			t.Errorf("CSP allows inline or eval: %q", csp)
		}
		for name, want := range map[string]string{
			"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin", "Strict-Transport-Security": "max-age=31536000",
		} {
			if header.Get(name) != want {
				t.Errorf("%s %s: %s = %q, want %q", in.method, in.target, name, header.Get(name), want)
			}
		}
	}
	for _, target := range []string{"/api", "/api/../x", "/a%5cb", "/./x"} {
		if code := do(h, request{method: "GET", target: target, login: testLogin}).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
	}
}
