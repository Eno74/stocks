package auth

import (
	"net/http"

	"stocks/internal/ratelimit"
)

const (
	// ReviewPath is where the outside reviewer posts its verdicts on a week's candidates of the
	// auto-trading stocks sleeve, AnswerPath its answers to the owner's Discord questions
	// (docs/trading.md 9 '평가 거부권').
	ReviewPath        = "/api/trading/universe/reviews"
	AnswerPath        = "/api/trading/answers"
	ReviewRequestPath = "/api/trading/review-request"
)

// ReviewEnabled reports whether a usable review key is configured.
func (s *Server) ReviewEnabled() bool { return s.review != nil }

// Reviewer guards the outside reviewer's lookup and reply routes with the review key instead of
// a tailnet login, as Summary guards the summary with its token: `Authorization: Bearer <key>`,
// compared by SHA-256 in constant time, 503 without a usable key (shorter than summaryTokenMin or
// unset), limit requests per window (429 beyond, counted before the key check) and 401 for a missing or
// wrong key. Guard lets these POSTs skip its same-origin check: a browser has no key to send. The key
// opens nothing else: no order, halt, resume, limit or override goes through it. Nothing of the request
// is logged.
func (s *Server) Reviewer(limit *ratelimit.Limiter, h http.HandlerFunc) http.HandlerFunc {
	return bearer(limit, s.review, "review key required", "review not configured", h)
}

// isReviewPath reports whether path is one of the outside reviewer's routes.
func isReviewPath(path string) bool {
	return path == ReviewPath || path == AnswerPath || path == ReviewRequestPath
}
