//go:build dev

package auth

import (
	"log"
	"net"
	"net/http"
	"strings"

	"stocks/internal/shared"
)

// This file exists only in a build made with -tags dev. A normal build does not compile it, so the
// routes below are not in a production binary at all; there is no setting that could turn them on.

// DevAccount is the address the test login signs in as; cmd/server sets it in a dev build. It must
// be on the allowlist like any other account.
var DevAccount string

func init() { devRoutes = registerDevRoutes }

func registerDevRoutes(s *Server, mux *http.ServeMux) {
	log.Print("DEV BUILD: test login without Google is enabled at /dev. Never deploy this binary.")
	mux.HandleFunc("GET /dev", devPage)
	mux.HandleFunc("POST /api/dev/login", s.devLogin)
}

// devPage is a form and nothing else: the response's content security policy allows no inline script.
func devPage(w http.ResponseWriter, r *http.Request) {
	if !directLocal(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Under the site's no-referrer policy a form post states its origin as "null", which Guard
	// refuses; this page alone lets the browser name its origin to the same origin.
	w.Header().Set("Referrer-Policy", "same-origin")
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><meta charset="utf-8"><title>stocks dev login</title>
<h1>stocks dev build</h1>
<p>Signs in as the dev account without Google. This page does not exist in a production build.</p>
<form method="post" action="/api/dev/login"><button type="submit">Sign in as the dev account</button></form>
</html>`))
}

// devLogin signs in as DevAccount without Google, for local testing. Even in a dev build it
// answers only a browser on the same machine talking to the server directly: a request relayed by
// a tunnel or proxy carries a forwarding header or a public Host and is refused.
func (s *Server) devLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !directLocal(r) {
		http.NotFound(w, r)
		return
	}
	email := strings.ToLower(strings.TrimSpace(DevAccount))
	if email == "" || !s.cfg.Allowed(email) {
		http.Error(w, "the dev account is not on the allowlist", http.StatusForbidden)
		return
	}
	previous := ""
	if old, err := r.Cookie(SessionCookie); err == nil {
		previous = old.Value
	}
	session, err := s.startSession(r.Context(), "dev:"+email, email, previous)
	if err != nil {
		shared.InternalError(w, "dev login", err)
		return
	}
	setCookie(w, SessionCookie, session, int(sessionTTL.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func directLocal(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !shared.IsLoopback(peer) {
		return false
	}
	for _, name := range []string{"CF-Connecting-IP", "CF-Ray", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP", "Forwarded", "Via"} {
		if r.Header.Get(name) != "" {
			return false
		}
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	return shared.IsLoopback(host)
}
