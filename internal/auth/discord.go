package auth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"stocks/internal/ratelimit"
)

const (
	// DiscordPath is where Discord posts the slash commands of the stocks bot (the application's
	// Interactions Endpoint URL is the public URL plus this path).
	DiscordPath = "/api/discord/interactions"
	// discordSkew bounds how far an interaction's signed timestamp may be from now, so a captured
	// request cannot be replayed later.
	discordSkew    = 5 * time.Minute
	maxDiscordBody = 64 << 10
)

// discordKey reads the application's public key (64 hex digits); nil when unset or malformed.
func discordKey(value string) ed25519.PublicKey {
	key, err := hex.DecodeString(strings.TrimSpace(value))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil
	}
	return key
}

// DiscordEnabled reports whether a usable Discord public key is configured.
func (s *Server) DiscordEnabled() bool { return s.discord != nil }

// Discord guards the interactions endpoint, which Discord calls instead of a browser: no session,
// cookie or CSRF token, but the Ed25519 signature Discord puts on each request with the application's
// key (X-Signature-Ed25519 over X-Signature-Timestamp and the body), and a timestamp within
// discordSkew of now. Guard lets this one path skip its same-origin check. Without a usable key the
// route answers 503; otherwise each client gets limit requests per window (429 beyond, counted before
// the signature check) and 401 for a missing or wrong signature, which is also how Discord checks the
// endpoint when the owner saves it. h reads the checked body. Nothing of the request is logged.
func (s *Server) Discord(limit *ratelimit.Limiter, h http.HandlerFunc) http.HandlerFunc {
	checked := limit.Wrap(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDiscordBody))
		if err != nil {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		stamp := r.Header.Get("X-Signature-Timestamp")
		sig, err := hex.DecodeString(r.Header.Get("X-Signature-Ed25519"))
		if err != nil || len(sig) != ed25519.SignatureSize || !freshStamp(stamp, time.Now()) ||
			!ed25519.Verify(s.discord, append([]byte(stamp), body...), sig) {
			http.Error(w, "invalid request signature", http.StatusUnauthorized)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h(w, r)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.discord == nil {
			http.Error(w, "discord commands not configured", http.StatusServiceUnavailable)
			return
		}
		checked(w, r)
	}
}

// freshStamp reports whether stamp is Unix seconds within discordSkew of now.
func freshStamp(stamp string, now time.Time) bool {
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return false
	}
	d := now.Sub(time.Unix(sec, 0))
	return d <= discordSkew && d >= -discordSkew
}
