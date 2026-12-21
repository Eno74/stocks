package auth

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"stocks/internal/ratelimit"
)

// summaryTokenMin is the shortest summary token accepted. A shorter one (or none) leaves the
// summary route off: it never opens on a default or a guessable value.
const summaryTokenMin = 32

// summaryHash is the SHA-256 of the configured summary token, or nil when the token is unset or
// shorter than summaryTokenMin. Only the hash is kept.
func summaryHash(token string) []byte {
	if token = strings.TrimSpace(token); len(token) < summaryTokenMin {
		return nil
	}
	return hashToken(token)
}

// SummaryEnabled reports whether a usable summary token is configured.
func (s *Server) SummaryEnabled() bool { return s.summary != nil }

// Summary guards the one route another server reads (the dashboard's summary card, on the local
// port) with the summary token instead of a tailnet login: `Authorization: Bearer <token>`, compared
// by SHA-256 in constant time. The login and CSRF headers are not looked at, and no other route
// accepts the token. Every answer is no-store. Without a usable token the route answers 503; otherwise each
// client gets limit requests per window (429 beyond, counted before the token check so guesses
// are bounded too) and 401 for a missing or wrong token. Nothing of the request is logged.
func (s *Server) Summary(limit *ratelimit.Limiter, h http.HandlerFunc) http.HandlerFunc {
	return bearer(limit, s.summary, "summary token required", "summary not configured", h)
}

// bearer guards h with the token whose SHA-256 is want (nil: the route is off, 503 with off):
// `Authorization: Bearer <token>` compared by hash in constant time, limit requests per window counted
// before the check, 401 with required for a missing or wrong token, and every answer no-store.
func bearer(limit *ratelimit.Limiter, want []byte, required, off string, h http.HandlerFunc) http.HandlerFunc {
	checked := limit.Wrap(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(hashToken(token), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, required, http.StatusUnauthorized)
			return
		}
		h(w, r)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if want == nil {
			http.Error(w, off, http.StatusServiceUnavailable)
			return
		}
		checked(w, r)
	}
}
