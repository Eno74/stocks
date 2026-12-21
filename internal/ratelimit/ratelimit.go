// Package ratelimit limits public endpoints per client.
package ratelimit

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"stocks/internal/shared"
)

// rateLimiterMaxKeys bounds memory; when reached, expired windows are dropped first.
const rateLimiterMaxKeys = 10000

// Limiter allows at most limit requests per client per fixed window.
type Limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	hits   map[string]rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

func New(limit int, window time.Duration) *Limiter {
	return &Limiter{limit: limit, window: window, now: time.Now, hits: map[string]rateWindow{}}
}

// allow records one request for key and reports whether it is within the limit,
// and if not, how long until the window resets.
func (l *Limiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) >= l.window {
		if !ok && len(l.hits) >= rateLimiterMaxKeys {
			for k, old := range l.hits {
				if now.Sub(old.start) >= l.window {
					delete(l.hits, k)
				}
			}
			if len(l.hits) >= rateLimiterMaxKeys {
				// Every slot is live: treat unknown clients as one shared bucket rather than grow.
				key = ""
				if w, ok = l.hits[key]; ok && now.Sub(w.start) < l.window {
					return l.count(key, w, now)
				}
			}
		}
		w = rateWindow{start: now}
	}
	return l.count(key, w, now)
}

func (l *Limiter) count(key string, w rateWindow, now time.Time) (bool, time.Duration) {
	if w.n >= l.limit {
		return false, w.start.Add(l.window).Sub(now)
	}
	w.n++
	l.hits[key] = w
	return true, 0
}

// Wrap answers 429 with Retry-After once the client's window is used up, else calls h.
func (l *Limiter) Wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := l.allow(clientIP(r)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		h(w, r)
	}
}

// clientIP is the address requests are limited by. The server listens on loopback behind a
// tunnel (cloudflared) on the same host, so the tunnel's CF-Connecting-IP is trusted only on
// connections from loopback; any other peer is identified by its socket address.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if cf := r.Header.Get("CF-Connecting-IP"); cf != "" && shared.IsLoopback(host) {
		if ip := net.ParseIP(cf); ip != nil {
			return ip.String()
		}
	}
	return host
}
