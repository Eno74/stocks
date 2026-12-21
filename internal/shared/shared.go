// Package shared holds the small helpers every server feature package uses:
// JSON and error responses, upstream base-URL overrides and the Seoul clock.
package shared

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DateLayout is the YYYY-MM-DD layout of calendar dates.
const DateLayout = "2006-01-02"

// Seoul is the Asia/Seoul location, or UTC when the zone database is missing.
var Seoul = loadSeoul()

func loadSeoul() *time.Location {
	loc, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		return time.UTC
	}
	return loc
}

// Sleep waits d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// NowMillis is the current time in Unix milliseconds.
func NowMillis() int64 { return time.Now().UnixMilli() }

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func InternalError(w http.ResponseWriter, what string, err error) {
	log.Printf("%s: %v", what, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// EnvOr reads an upstream base URL override. Only HTTPS, or plain HTTP to a loopback
// test server, is accepted: a stray value must not send secrets or tokens elsewhere.
func EnvOr(key, fallback string) string {
	v := strings.TrimRight(os.Getenv(key), "/")
	if v == "" {
		return fallback
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.User != nil || !(u.Scheme == "https" || u.Scheme == "http" && IsLoopback(u.Hostname())) {
		log.Printf("%s ignored: not an HTTPS URL", key)
		return fallback
	}
	return v
}

// StockLabel is how every screen and message names a stock: "삼성전자(005930)", or the symbol alone
// while its name is unknown. The web's stockLabel (web/src/lib/format.ts) writes the same.
func StockLabel(symbol, name string) string {
	if name = strings.TrimSpace(name); name == "" || name == symbol {
		return symbol
	}
	return name + "(" + symbol + ")"
}

func IsLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
