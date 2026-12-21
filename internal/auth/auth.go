// Package auth is the whole of who may use the service: the tailnet login `tailscale serve` puts on
// every request it proxies, checked against the one login allowed, the checks that keep other sites
// from acting through the owner's browser (same-origin requests, a CSRF token on writes), and the
// response security headers. There is no sign-in: cmd/server serves the routes behind Gate only on
// the Unix socket tailscale serve proxies to, and tailscale serve removes a caller's own identity
// headers and sets them to the tailnet user whose device made the request. docs/design.md explains
// the choices.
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
	"errors"
	"net/http"
	"net/url"
	"strings"

	"stocks/internal/shared"
)

const (
	// LoginHeader is the tailnet login tailscale serve sets on a request from a user's device; a
	// tagged device gets none.
	LoginHeader = "Tailscale-User-Login"

	// CSRFHeader carries the CSRF token (GET /api/auth/me) on every state-changing request.
	CSRFHeader = "X-CSRF-Token"

	// accountPrefix marks users.google_sub of an account made for the tailnet login. Accounts the
	// former Google sign-in made keep their Google subject there.
	accountPrefix = "tailnet:"

	refusal = "tailnet login not allowed"
)

// Config is what the identity check needs. Errors and logs name its fields' variables, never their
// values.
type Config struct {
	// PublicURL is the one origin browsers reach the service at (the tailscale serve address,
	// https://host.tailnet.ts.net:10000). The cross-site check comes from it; the request's Host
	// header is not trusted.
	PublicURL string
	// Login is the tailnet login that may use the service (STOCKS_TAILNET_LOGIN), compared without
	// case. Required.
	Login string
	// Account is the email of the account the login uses (STOCKS_OWNER_EMAIL), the owner's: found by
	// email, made on the first request when missing. Empty: every request is refused.
	Account string
	// SummaryToken is the bearer token of GET /api/summary, shared with the dashboard server.
	// Empty or shorter than summaryTokenMin: that route is off.
	SummaryToken string
	// ReviewKey is the bearer key of the outside reviewer's routes (ReviewPath, AnswerPath), which also
	// signs the review webhook's posts. Empty or shorter than summaryTokenMin: those routes are off.
	ReviewKey string
	// DiscordPublicKey is the public key (hex) of the stocks bot's Discord application, which signs the
	// slash commands posted to DiscordPath. Empty or malformed: that route is off (discord.go).
	DiscordPublicKey string
}

// Server resolves a request's tailnet login to its account.
type Server struct {
	db      *sql.DB
	login   string // lowercase
	account string // lowercase
	origin  string // scheme://host[:port] of PublicURL
	// csrfKey binds the CSRF token to this process: a page open across a restart fetches it again.
	csrfKey []byte
	// summary is the SHA-256 of the summary token; nil: the summary route is off (summary.go).
	summary []byte
	// review is the SHA-256 of the review key; nil: the reviewer's routes are off (review.go).
	review []byte
	// discord is the Discord application's public key; nil: the interactions route is off (discord.go).
	discord ed25519.PublicKey
}

// devIdentity is set by dev.go, which only a build with the "dev" tag contains. In every other
// build it is nil.
var devIdentity func(*Server, http.Handler) http.Handler

// New checks cfg and returns the server.
func New(db *sql.DB, cfg Config) (*Server, error) {
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("STOCKS_PUBLIC_URL must be an origin such as https://stocks.example.ts.net:10000")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && shared.IsLoopback(u.Hostname())) {
		return nil, errors.New("STOCKS_PUBLIC_URL must be https (http is accepted for localhost only)")
	}
	login := strings.ToLower(strings.TrimSpace(cfg.Login))
	if login == "" {
		return nil, errors.New("STOCKS_TAILNET_LOGIN is empty: nobody could open the page")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, errors.New("secure random source unavailable")
	}
	return &Server{
		db:      db,
		login:   login,
		account: strings.ToLower(strings.TrimSpace(cfg.Account)),
		origin:  u.Scheme + "://" + u.Host,
		csrfKey: key,
		// Only the hash of the summary token is kept.
		summary: summaryHash(cfg.SummaryToken),
		review:  summaryHash(cfg.ReviewKey),
		discord: discordKey(cfg.DiscordPublicKey),
	}, nil
}

// Register adds GET /api/auth/me.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/me", s.Authed(s.me))
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// loginOf is the request's tailnet login, lowercase, and whether it may use the service: exactly
// one header, equal to the configured login, with an account to use.
func (s *Server) loginOf(r *http.Request) (string, bool) {
	values := r.Header.Values(LoginHeader)
	if len(values) != 1 {
		return "", false
	}
	login := strings.ToLower(strings.TrimSpace(values[0]))
	return login, s.account != "" && subtle.ConstantTimeCompare([]byte(login), []byte(s.login)) == 1
}

// Gate answers 403 to every request, the page's files included, whose tailnet login is not allowed.
func (s *Server) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.loginOf(r); !ok {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, refusal, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfToken is bound to the login and this process. Another site cannot read it: the page fetches
// it from /api/auth/me, which Guard refuses to other sites, and CORS keeps the answer from them.
func (s *Server) csrfToken(login string) string {
	mac := hmac.New(sha256.New, s.csrfKey)
	mac.Write([]byte("stocks-csrf-v2\n" + login))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type loginKey struct{}

// LoginOf is the tailnet login Authed let through for r; "" for a request that did not pass Authed.
func LoginOf(r *http.Request) string {
	login, _ := r.Context().Value(loginKey{}).(string)
	return login
}

// Authed calls h with the account of the request's tailnet login, or answers 403. It demands the
// CSRF token on a state-changing request and marks every response no-store. h finds the login in
// its request (LoginOf).
func (s *Server) Authed(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		login, ok := s.loginOf(r)
		if !ok {
			http.Error(w, refusal, http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		default:
			if subtle.ConstantTimeCompare([]byte(r.Header.Get(CSRFHeader)), []byte(s.csrfToken(login))) != 1 {
				http.Error(w, "missing or wrong CSRF token", http.StatusForbidden)
				return
			}
		}
		uid, err := s.accountID(r.Context(), login)
		if err != nil {
			shared.InternalError(w, "read account", err)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), loginKey{}, login)), uid)
	}
}

// accountID is the account whose email is the configured account: the one the former Google
// sign-in made for that address, or one made now, on the login's first request.
func (s *Server) accountID(ctx context.Context, login string) (int64, error) {
	var uid int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE lower(email) = ? ORDER BY id LIMIT 1`, s.account).Scan(&uid)
	if !errors.Is(err, sql.ErrNoRows) {
		return uid, err
	}
	err = s.db.QueryRowContext(ctx, `INSERT INTO users (google_sub, email, created_at) VALUES (?, ?, ?)
		ON CONFLICT (google_sub) DO UPDATE SET email = excluded.email RETURNING id`,
		accountPrefix+login, s.account, shared.NowMillis()).Scan(&uid)
	return uid, err
}

// me answers the account and the CSRF token its page sends back on writes.
func (s *Server) me(w http.ResponseWriter, r *http.Request, uid int64) {
	var email string
	if err := s.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id = ?`, uid).Scan(&email); err != nil {
		shared.InternalError(w, "read account", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
		CSRF  string `json:"csrf"`
	}{uid, email, s.csrfToken(LoginOf(r))})
}

// DevIdentity is next as a dev build serves it on its local port: a direct request from the same
// machine gets the configured login, as tailscale serve would add it. In a production build it is
// nil and the local port serves no route that needs a login.
func (s *Server) DevIdentity(next http.Handler) http.Handler {
	if devIdentity == nil {
		return nil
	}
	return devIdentity(s, next)
}

// contentSecurityPolicy lets the page load only its own files and talk only to its own origin.
// Upstream text (news titles, filing names) is rendered as text; even if markup got through, no
// script from elsewhere runs and nothing is sent elsewhere.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Guard sets the response headers every answer carries and keeps other sites from using the service
// through the owner's browser. The tailnet login goes with every request from the owner's device,
// whatever page asked, so: a state-changing request must come from the service's own page, and an API
// read the browser marks as coming from another site is refused unless it is a navigation (a followed
// link), so no other page can load the API as an image, a script or a fetch. Discord's signed posts to
// DiscordPath are no page's and skip the same-origin check (the route checks Discord's signature).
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
		allowed := true
		switch {
		case r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions:
			site := r.Header.Get("Sec-Fetch-Site")
			allowed = !strings.HasPrefix(r.URL.Path, "/api/") || site == "" || site == "same-origin" || site == "none" ||
				r.Header.Get("Sec-Fetch-Mode") == "navigate"
		case r.Method == http.MethodPost && (r.URL.Path == DiscordPath || isReviewPath(r.URL.Path)):
		default:
			allowed = s.sameOrigin(r)
		}
		if !allowed {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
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
