package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stocks/internal/ratelimit"
	"stocks/internal/shared"
	"stocks/internal/store"
)

const testOrigin = "https://stocks.test"

// allowlist is the test's set of accounts; tests change it to take an account off.
type allowlist map[string]bool

func (a allowlist) permits(email string) bool { return a[email] }

// newTestServer returns a sign-in server on a fresh database that admits a@example.com, and its
// routes behind Guard as cmd/server mounts them. "GET /api/data" and "PUT /api/data" stand in for
// the routes of a feature package.
func newTestServer(t *testing.T) (*Server, http.Handler, allowlist) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	allowed := allowlist{"a@example.com": true}
	s, err := New(db, Config{PublicURL: testOrigin, ClientID: "cid", ClientSecret: "csecret", Allowed: allowed.permits})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux, ratelimit.New(1000, time.Minute))
	data := s.Authed(func(w http.ResponseWriter, _ *http.Request, uid int64) { shared.WriteJSON(w, http.StatusOK, uid) })
	mux.HandleFunc("GET /api/data", data)
	mux.HandleFunc("PUT /api/data", data)
	return s, s.Guard(mux), allowed
}

func signInForTest(t *testing.T, s *Server, sub, email string) string {
	t.Helper()
	token, err := s.startSession(context.Background(), sub, email, "")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// request describes one browser request; the zero values send nothing extra.
type request struct {
	method, target string
	session        string // session cookie value
	origin         string // Origin header
	fetchSite      string // Sec-Fetch-Site header
	csrf           string // X-CSRF-Token header
	cookies        []*http.Cookie
}

func do(h http.Handler, in request) *httptest.ResponseRecorder {
	req := httptest.NewRequest(in.method, in.target, nil)
	// The page's own origin is what the tunnel forwards; the server must not rely on it.
	req.Host = "internal.invalid"
	if in.session != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: in.session})
	}
	for _, c := range in.cookies {
		req.AddCookie(c)
	}
	for name, value := range map[string]string{"Origin": in.origin, "Sec-Fetch-Site": in.fetchSite, CSRFHeader: in.csrf} {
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

func responseCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("missing %s cookie", name)
	return nil
}

// assertAuthCookie checks the attributes of a session or OAuth state cookie.
func assertAuthCookie(t *testing.T, cookie *http.Cookie, maxAge int) {
	t.Helper()
	if !strings.HasPrefix(cookie.Name, "__Host-") || cookie.Path != "/" || !cookie.Secure || !cookie.HttpOnly ||
		cookie.SameSite != http.SameSiteLaxMode || cookie.Domain != "" || cookie.MaxAge != maxAge {
		t.Fatalf("incorrect attributes of cookie %s", cookie.Name)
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

// fakeGoogle stands in for Google's token and userinfo endpoints. It answers the account in user
// to a code exchange that carries the client credentials, the redirect address and a PKCE verifier.
type fakeGoogle struct {
	user      map[string]any
	exchanges atomic.Int32
	verifier  atomic.Value // code_verifier of the last exchange
}

func startFakeGoogle(t *testing.T, user map[string]any) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{user: user}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		g.exchanges.Add(1)
		if r.FormValue("client_id") != "cid" || r.FormValue("client_secret") != "csecret" || r.FormValue("code") != "good-code" ||
			r.FormValue("redirect_uri") != testOrigin+"/api/auth/callback" || r.FormValue("grant_type") != "authorization_code" {
			http.Error(w, "bad exchange", http.StatusBadRequest)
			return
		}
		g.verifier.Store(r.FormValue("code_verifier"))
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "expires_in": 3600})
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-1" {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(g.user)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("GOOGLE_AUTH_URL", "https://accounts.test/auth")
	t.Setenv("GOOGLE_TOKEN_URL", srv.URL+"/token")
	t.Setenv("GOOGLE_USERINFO_URL", srv.URL+"/userinfo")
	return g
}

// beginLogin starts a sign-in and returns the state cookie and the parameters sent to Google.
func beginLogin(t *testing.T, h http.Handler) (*http.Cookie, url.Values) {
	t.Helper()
	rec := do(h, request{method: "GET", target: "/api/auth/login"})
	expect(t, rec, http.StatusSeeOther)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("login must not be cached")
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || u.Scheme+"://"+u.Host+u.Path != "https://accounts.test/auth" {
		t.Fatalf("login redirect = %q", rec.Header().Get("Location"))
	}
	return responseCookie(t, rec, oauthCookie), u.Query()
}

func callback(h http.Handler, state *http.Cookie, query url.Values, session string) *httptest.ResponseRecorder {
	in := request{method: "GET", target: "/api/auth/callback?" + query.Encode(), session: session}
	if state != nil {
		in.cookies = []*http.Cookie{state}
	}
	return do(h, in)
}

func assertLoginResult(t *testing.T, rec *httptest.ResponseRecorder, result string) {
	t.Helper()
	expect(t, rec, http.StatusSeeOther)
	if got := rec.Header().Get("Location"); got != "/?login="+result {
		t.Fatalf("login result redirect = %q, want %q", got, result)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("callback must not be cached")
	}
	assertAuthCookie(t, responseCookie(t, rec, oauthCookie), -1)
}

func TestNewRequiresAnHTTPSOrigin(t *testing.T) {
	allowed := func(string) bool { return true }
	for publicURL, ok := range map[string]bool{
		"https://stocks.test":         true,
		"https://stocks.test/":        true,
		"http://localhost:8092":       true,
		"http://127.0.0.1:8092":       true,
		"":                            false,
		"http://stocks.test":          false,
		"https://stocks.test/app":     false,
		"https://user@stocks.test":    false,
		"https://stocks.test?x=1":     false,
		"stocks.test":                 false,
		"https://localhost.evil.test": true, // an HTTPS origin like any other
		"http://localhost.evil.test":  false,
	} {
		_, err := New(nil, Config{PublicURL: publicURL, Allowed: allowed})
		if (err == nil) != ok {
			t.Errorf("New(%q): err = %v, want ok %v", publicURL, err, ok)
		}
	}
	if _, err := New(nil, Config{PublicURL: testOrigin}); err == nil {
		t.Error("New accepted a config without an allowlist")
	}
}

func TestLoginSendsStateAndPKCE(t *testing.T) {
	_, h, _ := newTestServer(t)
	t.Setenv("GOOGLE_AUTH_URL", "https://accounts.test/auth")
	cookie, q := beginLogin(t, h)
	assertAuthCookie(t, cookie, 600)
	for key, want := range map[string]string{
		"client_id": "cid", "redirect_uri": testOrigin + "/api/auth/callback", "response_type": "code",
		"scope": "openid email", "prompt": "select_account", "code_challenge_method": "S256",
	} {
		if q.Get(key) != want {
			t.Errorf("login parameter %s = %q, want %q", key, q.Get(key), want)
		}
	}
	// No offline access is asked for: the service keeps no Google token.
	if q.Has("access_type") {
		t.Error("login asks for offline access")
	}
	state, verifier, ok := strings.Cut(cookie.Value, ".")
	if !ok || state != q.Get("state") {
		t.Fatal("OAuth state mismatch")
	}
	hash := sha256.Sum256([]byte(verifier))
	if q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(hash[:]) {
		t.Fatal("PKCE challenge mismatch")
	}
	for _, token := range []string{state, verifier} {
		if decoded, err := base64.RawURLEncoding.DecodeString(token); err != nil || len(decoded) != 32 {
			t.Fatal("OAuth randomness must be 32 bytes")
		}
	}
}

func TestLoginUnavailableWithoutAClient(t *testing.T) {
	s, h, _ := newTestServer(t)
	s.cfg.ClientSecret = ""
	expect(t, do(h, request{method: "GET", target: "/api/auth/login"}), http.StatusServiceUnavailable)
	assertLoginResult(t, callback(h, nil, url.Values{"code": {"good-code"}}, ""), "failed")
}

func TestCallbackSignsInAnAllowedAccount(t *testing.T) {
	s, h, _ := newTestServer(t)
	google := startFakeGoogle(t, map[string]any{"sub": "sub-a", "email": "A@Example.com", "email_verified": true})
	state, q := beginLogin(t, h)

	rec := callback(h, state, url.Values{"state": {q.Get("state")}, "code": {"good-code"}}, "")
	assertLoginResult(t, rec, "ok")
	session := responseCookie(t, rec, SessionCookie)
	assertAuthCookie(t, session, int(sessionTTL.Seconds()))
	if _, verifier, _ := strings.Cut(state.Value, "."); google.verifier.Load() != verifier {
		t.Fatal("the exchange did not carry the PKCE verifier of the state cookie")
	}

	// Only the SHA-256 of the cookie value is stored.
	sum := sha256.Sum256([]byte(session.Value))
	if n := count(t, s.db, `SELECT count(*) FROM sessions WHERE token_hash = ?`, sum[:]); n != 1 {
		t.Fatal("sessions must hold the SHA-256 of the cookie value")
	}

	me := do(h, request{method: "GET", target: "/api/auth/me", session: session.Value})
	expect(t, me, http.StatusOK)
	var account struct {
		ID    int64
		Email string
		CSRF  string
	}
	if err := json.Unmarshal(me.Body.Bytes(), &account); err != nil || account.ID != 1 || account.Email != "a@example.com" || account.CSRF != csrfToken(session.Value) {
		t.Fatalf("me = %s (%v)", me.Body.String(), err)
	}
	if me.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("account data must not be cached")
	}
}

func TestCallbackRejectsAForgedOrReplayedState(t *testing.T) {
	s, h, _ := newTestServer(t)
	google := startFakeGoogle(t, map[string]any{"sub": "sub-a", "email": "a@example.com", "email_verified": true})
	state, q := beginLogin(t, h)
	good := q.Get("state")
	other, _ := beginLogin(t, h)

	for name, tc := range map[string]struct {
		cookie *http.Cookie
		query  url.Values
	}{
		"no state cookie":          {nil, url.Values{"state": {good}, "code": {"good-code"}}},
		"state of another attempt": {other, url.Values{"state": {good}, "code": {"good-code"}}},
		"missing state parameter":  {state, url.Values{"code": {"good-code"}}},
		"missing code":             {state, url.Values{"state": {good}}},
		"malformed cookie":         {&http.Cookie{Name: oauthCookie, Value: good}, url.Values{"state": {good}, "code": {"good-code"}}},
	} {
		assertLoginResult(t, callback(h, tc.cookie, tc.query, ""), "failed")
		if google.exchanges.Load() != 0 {
			t.Fatalf("%s: the code was exchanged", name)
		}
	}
	assertLoginResult(t, callback(h, state, url.Values{"state": {good}, "error": {"access_denied"}}, ""), "denied")
	if n := count(t, s.db, `SELECT count(*) FROM sessions`); n != 0 {
		t.Fatalf("sessions after rejected callbacks = %d", n)
	}
}

func TestCallbackRejectsAccountsGoogleDoesNotVouchFor(t *testing.T) {
	for name, tc := range map[string]struct {
		user   map[string]any
		code   string
		result string
	}{
		"unverified email":       {map[string]any{"sub": "sub-a", "email": "a@example.com", "email_verified": false}, "good-code", "failed"},
		"no subject":             {map[string]any{"email": "a@example.com", "email_verified": true}, "good-code", "failed"},
		"refused code":           {map[string]any{"sub": "sub-a", "email": "a@example.com", "email_verified": true}, "bad-code", "failed"},
		"not on the list":        {map[string]any{"sub": "sub-z", "email": "z@example.com", "email_verified": true}, "good-code", "not_allowed"},
		"list entry as a prefix": {map[string]any{"sub": "sub-z", "email": "a@example.com.evil.test", "email_verified": true}, "good-code", "not_allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			s, h, _ := newTestServer(t)
			startFakeGoogle(t, tc.user)
			state, q := beginLogin(t, h)
			rec := callback(h, state, url.Values{"state": {q.Get("state")}, "code": {tc.code}}, "")
			assertLoginResult(t, rec, tc.result)
			for _, cookie := range rec.Result().Cookies() {
				if cookie.Name == SessionCookie {
					t.Fatal("a rejected sign-in set a session cookie")
				}
			}
			if n := count(t, s.db, `SELECT (SELECT count(*) FROM sessions) + (SELECT count(*) FROM users)`); n != 0 {
				t.Fatalf("a rejected sign-in stored %d rows", n)
			}
		})
	}
}

func TestSignInAgainEndsThePreviousSession(t *testing.T) {
	s, h, _ := newTestServer(t)
	startFakeGoogle(t, map[string]any{"sub": "sub-a", "email": "a@example.com", "email_verified": true})
	old := signInForTest(t, s, "sub-a", "a@example.com")
	state, q := beginLogin(t, h)
	rec := callback(h, state, url.Values{"state": {q.Get("state")}, "code": {"good-code"}}, old)
	assertLoginResult(t, rec, "ok")
	fresh := responseCookie(t, rec, SessionCookie).Value
	if fresh == old {
		t.Fatal("sign-in kept the session token")
	}
	expect(t, do(h, request{method: "GET", target: "/api/data", session: old}), http.StatusUnauthorized)
	expect(t, do(h, request{method: "GET", target: "/api/data", session: fresh}), http.StatusOK)
	if n := count(t, s.db, `SELECT count(*) FROM users`); n != 1 {
		t.Fatalf("users = %d, want the same account", n)
	}
}

func TestRoutesNeedALiveSession(t *testing.T) {
	s, h, _ := newTestServer(t)
	token := signInForTest(t, s, "sub-a", "a@example.com")

	expect(t, do(h, request{method: "GET", target: "/api/data"}), http.StatusUnauthorized)
	expect(t, do(h, request{method: "GET", target: "/api/data", session: "not-a-session"}), http.StatusUnauthorized)
	ok := do(h, request{method: "GET", target: "/api/data", session: token})
	expect(t, ok, http.StatusOK)
	if ok.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API answers must not be cached")
	}

	// An expired session is refused and removed.
	if _, err := s.db.Exec(`UPDATE sessions SET expires_at = ?`, shared.NowMillis()-1); err != nil {
		t.Fatal(err)
	}
	expired := do(h, request{method: "GET", target: "/api/data", session: token})
	expect(t, expired, http.StatusUnauthorized)
	assertAuthCookie(t, responseCookie(t, expired, SessionCookie), -1)
	if n := count(t, s.db, `SELECT count(*) FROM sessions`); n != 0 {
		t.Fatalf("expired sessions kept: %d", n)
	}
}

func TestLogoutEndsOnlyThisSession(t *testing.T) {
	s, h, _ := newTestServer(t)
	here := signInForTest(t, s, "sub-a", "a@example.com")
	elsewhere := signInForTest(t, s, "sub-a", "a@example.com")

	rec := do(h, request{method: "POST", target: "/api/auth/logout", session: here, origin: testOrigin})
	expect(t, rec, http.StatusNoContent)
	assertAuthCookie(t, responseCookie(t, rec, SessionCookie), -1)
	expect(t, do(h, request{method: "GET", target: "/api/data", session: here}), http.StatusUnauthorized)
	expect(t, do(h, request{method: "GET", target: "/api/data", session: elsewhere}), http.StatusOK)
}

func TestAccountOffTheAllowlistLosesAccessAtOnce(t *testing.T) {
	s, h, allowed := newTestServer(t)
	token := signInForTest(t, s, "sub-a", "a@example.com")
	expect(t, do(h, request{method: "GET", target: "/api/data", session: token}), http.StatusOK)

	delete(allowed, "a@example.com")
	rec := do(h, request{method: "GET", target: "/api/data", session: token})
	expect(t, rec, http.StatusUnauthorized)
	assertAuthCookie(t, responseCookie(t, rec, SessionCookie), -1)
	if n := count(t, s.db, `SELECT count(*) FROM sessions`); n != 0 {
		t.Fatal("the session of a removed account was kept")
	}
	// Back on the list, the old cookie is still worthless.
	allowed["a@example.com"] = true
	expect(t, do(h, request{method: "GET", target: "/api/data", session: token}), http.StatusUnauthorized)
}

func TestSessionRenewsInItsSecondHalfUpToTheMaximumAge(t *testing.T) {
	s, h, _ := newTestServer(t)
	token := signInForTest(t, s, "sub-a", "a@example.com")
	now := shared.NowMillis()
	read := func() (expires int64) {
		if err := s.db.QueryRow(`SELECT expires_at FROM sessions`).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		return expires
	}
	hasCookie := func(rec *httptest.ResponseRecorder) bool {
		for _, cookie := range rec.Result().Cookies() {
			if cookie.Name == SessionCookie {
				return true
			}
		}
		return false
	}

	// Fresh: not renewed.
	before := read()
	rec := do(h, request{method: "GET", target: "/api/data", session: token})
	if expect(t, rec, http.StatusOK); hasCookie(rec) || read() != before {
		t.Fatal("a fresh session was renewed")
	}
	// Ten days left: renewed to the full lifetime.
	if _, err := s.db.Exec(`UPDATE sessions SET expires_at = ?`, now+(10*24*time.Hour).Milliseconds()); err != nil {
		t.Fatal(err)
	}
	rec = do(h, request{method: "GET", target: "/api/data", session: token})
	expect(t, rec, http.StatusOK)
	assertAuthCookie(t, responseCookie(t, rec, SessionCookie), int(sessionTTL.Seconds()))
	if got := read() - now; got < (29 * 24 * time.Hour).Milliseconds() {
		t.Fatalf("renewed lifetime = %d ms", got)
	}
	// Signed in 89 days ago: renewal stops at day 90.
	created := now - (89 * 24 * time.Hour).Milliseconds()
	if _, err := s.db.Exec(`UPDATE sessions SET created_at = ?, expires_at = ?`, created, now+(12*time.Hour).Milliseconds()); err != nil {
		t.Fatal(err)
	}
	expect(t, do(h, request{method: "GET", target: "/api/data", session: token}), http.StatusOK)
	if got := read(); got != created+sessionMaxAge.Milliseconds() {
		t.Fatalf("expiry = %d, want sign-in + 90 days (%d)", got, created+sessionMaxAge.Milliseconds())
	}
}

// A route behind Authed finds its session, recent only within RecentLogin of signing in; a renewal
// does not make it recent again.
func TestAuthedHandsTheRouteItsSession(t *testing.T) {
	s, _, _ := newTestServer(t)
	var got Session
	var found bool
	h := s.Guard(s.Authed(func(_ http.ResponseWriter, r *http.Request, _ int64) { got, found = SessionOf(r) }))
	token := signInForTest(t, s, "sub-a", "a@example.com")
	expect(t, do(h, request{method: "GET", target: "/x", session: token}), http.StatusOK)
	hash := sha256.Sum256([]byte(token))
	if !found || got.UserID == 0 || string(got.TokenHash) != string(hash[:]) || !got.Recent(time.Now()) {
		t.Fatalf("fresh session = %+v (found %v)", got, found)
	}
	if got.Recent(got.SignedIn.Add(RecentLogin + time.Second)) {
		t.Fatal("a session past RecentLogin is recent")
	}
	// Signed in 20 minutes ago and renewed since: not recent.
	old := shared.NowMillis() - (20 * time.Minute).Milliseconds()
	if _, err := s.db.Exec(`UPDATE sessions SET created_at = ?, expires_at = ?`, old, shared.NowMillis()+time.Hour.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	expect(t, do(h, request{method: "GET", target: "/x", session: token}), http.StatusOK)
	if got.Recent(time.Now()) || got.SignedIn.UnixMilli() != old {
		t.Fatalf("old session = %+v", got)
	}
	if _, ok := SessionOf(httptest.NewRequest("GET", "/x", nil)); ok {
		t.Fatal("a request outside Authed has a session")
	}
}

func TestWritesNeedTheSessionsCSRFToken(t *testing.T) {
	s, h, _ := newTestServer(t)
	token := signInForTest(t, s, "sub-a", "a@example.com")
	other := signInForTest(t, s, "sub-a", "a@example.com")
	write := func(csrf string) int {
		return do(h, request{method: "PUT", target: "/api/data", session: token, origin: testOrigin, csrf: csrf}).Code
	}
	for name, csrf := range map[string]string{"no token": "", "the session value itself": token, "another session's token": csrfToken(other)} {
		if code := write(csrf); code != http.StatusForbidden {
			t.Errorf("%s: write = %d, want 403", name, code)
		}
	}
	if code := write(csrfToken(token)); code != http.StatusOK {
		t.Fatalf("write with the session's token = %d", code)
	}
	// Reads need no token.
	expect(t, do(h, request{method: "GET", target: "/api/data", session: token}), http.StatusOK)
}

func TestGuardRefusesWritesFromOtherOrigins(t *testing.T) {
	s, h, _ := newTestServer(t)
	token := signInForTest(t, s, "sub-a", "a@example.com")
	csrf := csrfToken(token)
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
		tc.in.method, tc.in.target, tc.in.session, tc.in.csrf = "PUT", "/api/data", token, csrf
		if code := do(h, tc.in).Code; code != tc.want {
			t.Errorf("%s: write = %d, want %d", name, code, tc.want)
		}
	}
	// A write without credentials is refused just the same: nothing but the page writes here.
	if code := do(h, request{method: "POST", target: "/api/auth/logout"}).Code; code != http.StatusForbidden {
		t.Errorf("logout without Origin = %d, want 403", code)
	}
	// Two Origin headers are never the page's own request.
	req := httptest.NewRequest("PUT", "/api/data", nil)
	req.Header.Add("Origin", testOrigin)
	req.Header.Add("Origin", "https://evil.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	expect(t, rec, http.StatusForbidden)
}

func TestGuardSetsSecurityHeadersOnEveryAnswer(t *testing.T) {
	_, h, _ := newTestServer(t)
	for _, in := range []request{
		{method: "GET", target: "/api/data"},                              // 401
		{method: "GET", target: "/api/nothing"},                           // 404
		{method: "PUT", target: "/api/data", origin: "https://evil.test"}, // 403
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
		if code := do(h, request{method: "GET", target: target}).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
	}
}
