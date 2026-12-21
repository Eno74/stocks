package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterWindow(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(2, time.Minute)
	l.now = func() time.Time { return now }
	for i := range 2 {
		if ok, _ := l.allow("a"); !ok {
			t.Fatalf("request %d rejected", i)
		}
	}
	ok, wait := l.allow("a")
	if ok || wait != time.Minute {
		t.Fatalf("third request: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.allow("b"); !ok {
		t.Fatal("other client limited")
	}
	now = now.Add(time.Minute)
	if ok, _ := l.allow("a"); !ok {
		t.Fatal("not reset after window")
	}
}

func TestLimitedPerClient(t *testing.T) {
	h := New(20, time.Minute).Wrap(func(w http.ResponseWriter, r *http.Request) {})
	login := func(remote, cf string) int {
		req := httptest.NewRequest("GET", "/api/auth/login", nil)
		req.RemoteAddr = remote
		if cf != "" {
			req.Header.Set("CF-Connecting-IP", cf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for range 20 {
		if code := login("127.0.0.1:5000", "203.0.113.7"); code == 429 {
			t.Fatal("limited too early")
		}
	}
	if code := login("[::1]:5000", "203.0.113.7"); code != 429 {
		t.Fatalf("21st tunnel request from same client: %d", code)
	}
	// Another visitor behind the same tunnel has its own window.
	if code := login("127.0.0.1:5000", "203.0.113.8"); code == 429 {
		t.Fatal("other tunnel client limited")
	}
	// A direct peer cannot pick its key with a forged header.
	for range 20 {
		login("198.51.100.1:5000", "203.0.113.9")
	}
	if code := login("198.51.100.1:5000", "203.0.113.10"); code != 429 {
		t.Fatalf("forged header escaped the limit: %d", code)
	}
}
