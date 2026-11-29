//go:build dev

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDevLoginAnswersOnlyADirectLocalBrowser(t *testing.T) {
	_, h, _ := newTestServer(t)
	DevAccount = "a@example.com"
	t.Cleanup(func() { DevAccount = "" })
	login := func(remote, host string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/dev/login", nil)
		req.RemoteAddr, req.Host = remote, host
		req.Header.Set("Origin", testOrigin)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"remote peer":        login("203.0.113.9:4000", "localhost:8092", nil),
		"through the tunnel": login("127.0.0.1:4000", "localhost:8092", map[string]string{"CF-Connecting-IP": "203.0.113.9"}),
		"behind a proxy":     login("127.0.0.1:4000", "localhost:8092", map[string]string{"X-Forwarded-For": "203.0.113.9"}),
		"public host name":   login("127.0.0.1:4000", "stocks.test", nil),
	} {
		if rec.Code != http.StatusNotFound || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: dev login = %d with %d cookies", name, rec.Code, len(rec.Result().Cookies()))
		}
	}
	rec := login("127.0.0.1:4000", "localhost:8092", nil)
	expect(t, rec, http.StatusSeeOther)
	session := responseCookie(t, rec, SessionCookie)
	assertAuthCookie(t, session, int(sessionTTL.Seconds()))
	expect(t, do(h, request{method: "GET", target: "/api/data", session: session.Value}), http.StatusOK)

	// The dev account is held to the allowlist like any other.
	DevAccount = "z@example.com"
	expect(t, login("127.0.0.1:4000", "localhost:8092", nil), http.StatusForbidden)
}
