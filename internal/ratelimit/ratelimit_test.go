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
	get := func(remote, cf string) int {
		req := httptest.NewRequest("GET", "/api/summary", nil)
		req.RemoteAddr = remote
		if cf != "" {
			req.Header.Set("CF-Connecting-IP", cf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for range 20 {
		if code := get("127.0.0.1:5000", ""); code == 429 {
			t.Fatal("limited too early")
		}
	}
	if code := get("127.0.0.1:5001", ""); code != 429 {
		t.Fatalf("21st request from the same address: %d", code)
	}
	// Another address has its own window.
	if code := get("198.51.100.1:5000", ""); code == 429 {
		t.Fatal("other client limited")
	}
	// No client picks its key with a header, from loopback either.
	if code := get("127.0.0.1:5000", "203.0.113.9"); code != 429 {
		t.Fatalf("a forwarding header escaped the limit: %d", code)
	}
}
