//go:build dev

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDevIdentityAnswersOnlyADirectLocalBrowser(t *testing.T) {
	s, h := newTestServer(t)
	local := s.DevIdentity(h)
	read := func(remote, host string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/data", nil)
		req.RemoteAddr, req.Host = remote, host
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		local.ServeHTTP(rec, req)
		return rec
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"remote peer":        read("203.0.113.9:4000", "localhost:8092", nil),
		"remote with login":  read("203.0.113.9:4000", "localhost:8092", map[string]string{LoginHeader: testLogin}),
		"through the tunnel": read("127.0.0.1:4000", "localhost:8092", map[string]string{"CF-Connecting-IP": "203.0.113.9", LoginHeader: testLogin}),
		"behind a proxy":     read("127.0.0.1:4000", "localhost:8092", map[string]string{"X-Forwarded-For": "203.0.113.9"}),
		"public host name":   read("127.0.0.1:4000", "stocks.test", nil),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: read = %d, want 403", name, rec.Code)
		}
	}
	expect(t, read("127.0.0.1:4000", "localhost:8092", nil), http.StatusOK)
	expect(t, read("[::1]:4000", "127.0.0.1:8092", map[string]string{LoginHeader: "b@example.com"}), http.StatusOK)
}
