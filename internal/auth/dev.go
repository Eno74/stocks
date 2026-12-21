//go:build dev

package auth

import (
	"log"
	"net"
	"net/http"

	"stocks/internal/shared"
)

// This file exists only in a build made with -tags dev. A normal build does not compile it, so a
// production binary has no way to take a login from anything but tailscale serve; there is no
// setting that could turn this on.

func init() { devIdentity = localIdentity }

// localIdentity lets a browser on the same machine use the page through next as the configured
// tailnet login, for local testing. Even in a dev build only a direct request gets it: a request
// relayed by a tunnel or proxy carries a forwarding header or a public Host and keeps no login
// (its own Tailscale-User-Login is removed), so it is refused.
func localIdentity(s *Server, next http.Handler) http.Handler {
	log.Print("DEV BUILD: a browser on this machine uses the page as STOCKS_TAILNET_LOGIN. Never deploy this binary.")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(LoginHeader)
		if directLocal(r) {
			r.Header.Set(LoginHeader, s.login)
		}
		next.ServeHTTP(w, r)
	})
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
