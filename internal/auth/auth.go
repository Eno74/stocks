// Package auth is the whole of who may use the service: Google sign-in for the accounts on the
// allowlist, the server-side session every API route is checked with, and the checks that keep
// other sites from acting for a signed-in browser (same-origin writes, a session-bound CSRF token,
// response security headers). docs/design.md explains the choices.
package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"stocks/internal/ratelimit"
	"stocks/internal/shared"
)

const (
	// The __Host- prefix makes the browser accept the cookie only with Secure, Path=/ and no
	// Domain, so no sibling site of the domain can set or read it.
	SessionCookie = "__Host-stocks_session"
	oauthCookie   = "__Host-stocks_oauth"

	sessionTTL        = 30 * 24 * time.Hour
	sessionRenewBelow = 15 * 24 * time.Hour
	// sessionMaxAge bounds renewal, so a stolen or forgotten session cannot live forever.
	sessionMaxAge = 90 * 24 * time.Hour
	// oauthTTL bounds how long a started consent may take.
	oauthTTL = 10 * time.Minute

	// CSRFHeader carries the session's CSRF token on every state-changing request.
	CSRFHeader = "X-CSRF-Token"

	// RecentLogin is how long after signing in a session counts as a recent login, which resuming
	// auto-trading asks for (docs/trading.md 6). A renewal does not make a session recent again.
	RecentLogin = 15 * time.Minute

	// maxUpstreamBody bounds a token or userinfo response.
	maxUpstreamBody = 64 << 10

	defaultGoogleAuthURL     = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL    = "https://oauth2.googleapis.com/token"
	defaultGoogleUserinfoURL = "https://openidconnect.googleapis.com/v1/userinfo"
)

// Config is what sign-in needs. Errors and logs name its fields, never their values.
type Config struct {
	// PublicURL is the one origin browsers reach the service at (https://stocks.example.org).
	// The cross-site check and the OAuth redirect address come from it; the request's Host
	// header is not trusted.
	PublicURL string
	// ClientID and ClientSecret are this service's own Google OAuth client ("web application",
	// redirect URI PublicURL + /api/auth/callback).
	ClientID, ClientSecret string
	// Allowed reports whether the account with this (lowercase) email may use the service.
	Allowed func(email string) bool
	// SummaryToken is the bearer token of GET /api/summary, shared with the dashboard server.
	// Empty or shorter than summaryTokenMin: that route is off.
	SummaryToken string
	// DiscordPublicKey is the public key (hex) of the stocks bot's Discord application, which signs the
	// slash commands posted to DiscordPath. Empty or malformed: that route is off (discord.go).
	DiscordPublicKey string
}

// Server signs accounts in and resolves sessions.
type Server struct {
	db     *sql.DB
	cfg    Config
	origin string // scheme://host[:port] of PublicURL
	google *http.Client
	// summary is the SHA-256 of the summary token; nil: the summary route is off (summary.go).
	summary []byte
	// discord is the Discord application's public key; nil: the interactions route is off (discord.go).
	discord ed25519.PublicKey
}

// devRoutes is set by dev.go, which only a build with the "dev" tag contains. In every other
// build it is nil and the routes it would add do not exist.
var devRoutes func(*Server, *http.ServeMux)

// New checks cfg and returns the server.
func New(db *sql.DB, cfg Config) (*Server, error) {
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the public URL must be an origin such as https://stocks.example.org")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && shared.IsLoopback(u.Hostname())) {
		return nil, errors.New("the public URL must be https (http is accepted for localhost only)")
	}
	if cfg.Allowed == nil {
		return nil, errors.New("no allowlist")
	}
	// Only the hash of the summary token is kept.
	summary := summaryHash(cfg.SummaryToken)
	cfg.SummaryToken = ""
	return &Server{
		db:      db,
		cfg:     cfg,
		summary: summary,
		discord: discordKey(cfg.DiscordPublicKey),
		origin:  u.Scheme + "://" + u.Host,
		// No redirects: the token request carries the client secret.
		google: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// Configured reports whether Google sign-in can work.
func (s *Server) Configured() bool { return s.cfg.ClientID != "" && s.cfg.ClientSecret != "" }

// Register adds /api/auth/*; login and callback count against signInLimit.
func (s *Server) Register(mux *http.ServeMux, signInLimit *ratelimit.Limiter) {
	mux.HandleFunc("GET /api/auth/login", signInLimit.Wrap(s.login))
	mux.HandleFunc("GET /api/auth/callback", signInLimit.Wrap(s.callback))
	mux.HandleFunc("GET /api/auth/me", s.Authed(s.me))
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	if devRoutes != nil {
		devRoutes(s, mux)
	}
}

func (s *Server) redirectURL() string { return s.origin + "/api/auth/callback" }

// setCookie sets a host-only, Secure, HttpOnly, SameSite=Lax cookie for the whole site; maxAge -1
// deletes it. Lax, not Strict: the callback arrives by a navigation from Google and must carry the
// state cookie, and a link into the service from another site should find the session.
func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

// randomToken is 256 random bits, base64url without padding (43 characters).
func randomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("auth: secure random source unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// login sends the browser to Google with a state value and a PKCE challenge, both remembered in a
// short-lived cookie. Only the address is asked for; no Google token is kept after the callback.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.Configured() {
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	u, err := url.Parse(shared.EnvOr("GOOGLE_AUTH_URL", defaultGoogleAuthURL))
	if err != nil {
		http.Error(w, "login unavailable", http.StatusInternalServerError)
		return
	}
	state, verifier := randomToken(), randomToken()
	challenge := sha256.Sum256([]byte(verifier))
	q := u.Query()
	for key, value := range map[string]string{
		"client_id": s.cfg.ClientID, "redirect_uri": s.redirectURL(),
		"response_type": "code", "scope": "openid email", "prompt": "select_account", "state": state,
		"code_challenge": base64.RawURLEncoding.EncodeToString(challenge[:]), "code_challenge_method": "S256",
	} {
		q.Set(key, value)
	}
	u.RawQuery = q.Encode()
	setCookie(w, oauthCookie, state+"."+verifier, int(oauthTTL.Seconds()))
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// callback finishes the sign-in. Every failure goes back to the page with a reason code and
// nothing else; logs name the failed step without account data.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	setCookie(w, oauthCookie, "", -1)
	back := func(result string) { http.Redirect(w, r, "/?login="+result, http.StatusSeeOther) }
	if !s.Configured() {
		back("failed")
		return
	}
	q := r.URL.Query()
	if reason := q.Get("error"); reason != "" {
		if reason == "access_denied" {
			back("denied")
		} else {
			back("failed")
		}
		return
	}
	cookie, err := r.Cookie(oauthCookie)
	if err != nil {
		back("failed")
		return
	}
	state, verifier, ok := strings.Cut(cookie.Value, ".")
	if !ok || len(state) != 43 || len(verifier) != 43 || subtle.ConstantTimeCompare([]byte(state), []byte(q.Get("state"))) != 1 || q.Get("code") == "" {
		back("failed")
		return
	}
	email, subject, err := s.googleAccount(r.Context(), q.Get("code"), verifier)
	if err != nil {
		log.Printf("google sign-in: %v", err)
		back("failed")
		return
	}
	if !s.cfg.Allowed(email) {
		log.Print("google sign-in: account not on the allowlist")
		back("not_allowed")
		return
	}
	previous := ""
	if old, err := r.Cookie(SessionCookie); err == nil {
		previous = old.Value
	}
	session, err := s.startSession(r.Context(), subject, email, previous)
	if err != nil {
		log.Print("google sign-in: database failure")
		back("failed")
		return
	}
	setCookie(w, SessionCookie, session, int(sessionTTL.Seconds()))
	back("ok")
}

// googleAccount exchanges the authorization code and returns the verified, lowercase email and
// the subject of the account. Its errors name the step only.
func (s *Server) googleAccount(ctx context.Context, code, verifier string) (email, subject string, err error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {s.cfg.ClientID}, "client_secret": {s.cfg.ClientSecret}, "redirect_uri": {s.redirectURL()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, shared.EnvOr("GOOGLE_TOKEN_URL", defaultGoogleTokenURL), strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", errors.New("token request could not be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := s.googleJSON(req, &token); err != nil || token.AccessToken == "" {
		return "", "", errors.New("token exchange failed")
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, shared.EnvOr("GOOGLE_USERINFO_URL", defaultGoogleUserinfoURL), nil)
	if err != nil {
		return "", "", errors.New("userinfo request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var user struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := s.googleJSON(req, &user); err != nil || user.Sub == "" || user.Email == "" || !user.EmailVerified {
		return "", "", errors.New("userinfo missing or email not verified")
	}
	return strings.ToLower(user.Email), user.Sub, nil
}

func (s *Server) googleJSON(req *http.Request, v any) error {
	resp, err := s.google.Do(req)
	if err != nil {
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("unexpected status")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxUpstreamBody)).Decode(v)
}

// startSession stores the account (subject is its identity; the email follows Google), ends the
// session the browser had and every expired one, and returns the token of a new session.
func (s *Server) startSession(ctx context.Context, subject, email, previous string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := shared.NowMillis()
	var uid int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO users (google_sub, email, created_at) VALUES (?, ?, ?)
		ON CONFLICT (google_sub) DO UPDATE SET email = excluded.email RETURNING id`, subject, email, now).Scan(&uid); err != nil {
		return "", err
	}
	if previous != "" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(previous)); err != nil {
			return "", err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now); err != nil {
		return "", err
	}
	session := randomToken()
	if _, err = tx.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		hashToken(session), uid, now+sessionTTL.Milliseconds(), now); err != nil {
		return "", err
	}
	return session, tx.Commit()
}

// csrfToken is bound to the session without being stored: only a holder of the session cookie
// value can compute it, and page script cannot read that cookie.
func csrfToken(session string) string {
	mac := hmac.New(sha256.New, []byte(session))
	mac.Write([]byte("stocks-csrf-v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Session is the signed-in session of a request that passed Authed.
type Session struct {
	UserID    int64
	TokenHash []byte    // the session's sessions.token_hash
	SignedIn  time.Time // when its account signed in (sessions.created_at); renewals keep it
}

// Recent reports whether the session signed in at most RecentLogin before now.
func (s Session) Recent(now time.Time) bool {
	d := now.Sub(s.SignedIn)
	return d >= 0 && d <= RecentLogin
}

type sessionKey struct{}

// SessionOf is the session Authed resolved for r; false for a request that did not pass Authed.
func SessionOf(r *http.Request) (Session, bool) {
	s, ok := r.Context().Value(sessionKey{}).(Session)
	return s, ok
}

func (s *Server) endSession(ctx context.Context, w http.ResponseWriter, token string) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	setCookie(w, SessionCookie, "", -1)
}

// Authed resolves the session cookie and calls h with its account, or answers 401. It re-checks
// the allowlist on every request, demands the session's CSRF token on a state-changing one, marks
// every response no-store, and renews a session in its second half up to sessionMaxAge after sign-in.
// h finds the session in its request (SessionOf).
func (s *Server) Authed(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		cookie, err := r.Cookie(SessionCookie)
		if err != nil {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		var uid, expires, created int64
		var email string
		err = s.db.QueryRowContext(r.Context(), `SELECT s.user_id, s.expires_at, s.created_at, u.email
			FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, hashToken(cookie.Value)).Scan(&uid, &expires, &created, &email)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			shared.InternalError(w, "read session", err)
			return
		}
		now := shared.NowMillis()
		// An account taken off the allowlist loses access at once, not when its session runs out.
		if err != nil || expires <= now || !s.cfg.Allowed(strings.ToLower(email)) {
			if err == nil {
				s.endSession(r.Context(), w, cookie.Value)
			}
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		default:
			if subtle.ConstantTimeCompare([]byte(r.Header.Get(CSRFHeader)), []byte(csrfToken(cookie.Value))) != 1 {
				http.Error(w, "missing or wrong CSRF token", http.StatusForbidden)
				return
			}
		}
		renewed := min(now+sessionTTL.Milliseconds(), created+sessionMaxAge.Milliseconds())
		if expires-now < sessionRenewBelow.Milliseconds() && renewed > expires {
			if _, err = s.db.ExecContext(r.Context(), `UPDATE sessions SET expires_at = ? WHERE token_hash = ?`, renewed, hashToken(cookie.Value)); err != nil {
				shared.InternalError(w, "renew session", err)
				return
			}
			setCookie(w, SessionCookie, cookie.Value, int((renewed-now)/1000))
		}
		session := Session{UserID: uid, TokenHash: hashToken(cookie.Value), SignedIn: time.UnixMilli(created)}
		h(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)), uid)
	}
}

// me answers the signed-in account and the CSRF token its page sends back on writes.
func (s *Server) me(w http.ResponseWriter, r *http.Request, uid int64) {
	var email string
	if err := s.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id = ?`, uid).Scan(&email); err != nil {
		shared.InternalError(w, "read account", err)
		return
	}
	cookie, _ := r.Cookie(SessionCookie)
	shared.WriteJSON(w, http.StatusOK, struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
		CSRF  string `json:"csrf"`
	}{uid, email, csrfToken(cookie.Value)})
}

// logout ends the browser's session. It needs no CSRF token: the worst a forged call does is sign
// the user out, and Guard already refuses other sites.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if cookie, err := r.Cookie(SessionCookie); err == nil {
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash = ?`, hashToken(cookie.Value)); err != nil {
			shared.InternalError(w, "delete session", err)
			return
		}
	}
	setCookie(w, SessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// contentSecurityPolicy lets the page load only its own files and talk only to its own origin.
// Upstream text (news titles, filing names) is rendered as text; even if markup got through, no
// script from elsewhere runs and nothing is sent elsewhere.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Guard sets the response headers every answer carries and refuses a state-changing request
// that does not come from the service's own page, except Discord's signed posts to DiscordPath.
func (s *Server) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if strings.HasPrefix(s.origin, "https://") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.URL.Path == "/api" || strings.ContainsAny(r.URL.Path, "\\\x00") {
			http.NotFound(w, r)
			return
		}
		for _, part := range strings.Split(r.URL.Path, "/") {
			if part == "." || part == ".." {
				http.NotFound(w, r)
				return
			}
		}
		switch {
		case r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions:
		// Discord's servers post here, not a page; the route checks Discord's signature instead (Discord).
		case r.Method == http.MethodPost && r.URL.Path == DiscordPath:
		default:
			if !s.sameOrigin(r) {
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin reports whether a request was made by a page of this service. A browser states the
// origin of every state-changing request in Origin, and current ones add Sec-Fetch-Site; neither
// can be set by page script. A request with neither is refused: nothing but the page writes here.
func (s *Server) sameOrigin(r *http.Request) bool {
	switch origins := r.Header.Values("Origin"); len(origins) {
	case 0:
		return r.Header.Get("Sec-Fetch-Site") == "same-origin"
	case 1:
		return origins[0] == s.origin
	}
	return false
}
