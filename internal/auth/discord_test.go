package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"stocks/internal/ratelimit"
	"stocks/internal/store"
)

// discordRig is a server with a made-up Discord application key and its interactions route behind
// Guard, whose handler echoes the body it got; priv signs as Discord would.
func discordRig(t *testing.T, key string) (http.Handler, ed25519.PrivateKey, *int) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if key == "" {
		key = hex.EncodeToString(pub)
	} else if key == "-" {
		key = ""
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := New(db, Config{PublicURL: testOrigin, Allowed: func(string) bool { return true }, DiscordPublicKey: key})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+DiscordPath, s.Discord(ratelimit.New(1000, time.Minute), func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	mux.HandleFunc("POST /api/other", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return s.Guard(mux), priv, &calls
}

// signed posts body to path signed by priv at stamp, with no Origin: as Discord's servers send it.
func signed(h http.Handler, path string, priv ed25519.PrivateKey, stamp, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-Signature-Timestamp", stamp)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(stamp+body))))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDiscordRouteTakesOnlySignedRequests(t *testing.T) {
	h, priv, calls := discordRig(t, "")
	now := strconv.FormatInt(time.Now().Unix(), 10)
	const body = `{"type":1}`

	rec := signed(h, DiscordPath, priv, now, body)
	if rec.Code != http.StatusOK || rec.Body.String() != body || *calls != 1 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("signed = %d %q (calls %d)", rec.Code, rec.Body.String(), *calls)
	}

	_, other, _ := ed25519.GenerateKey(rand.Reader)
	stale := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	unsigned := httptest.NewRecorder()
	h.ServeHTTP(unsigned, httptest.NewRequest(http.MethodPost, DiscordPath, strings.NewReader(body)))
	changed := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, DiscordPath, strings.NewReader(`{"type":2}`))
	req.Header.Set("X-Signature-Timestamp", now)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(now+body))))
	h.ServeHTTP(changed, req)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another key":  signed(h, DiscordPath, other, now, body),
		"stale stamp":  signed(h, DiscordPath, priv, stale, body),
		"bad stamp":    signed(h, DiscordPath, priv, "soon", body),
		"no signature": unsigned,
		"changed body": changed,
	} {
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, rec.Code)
		}
	}
	if *calls != 1 {
		t.Fatalf("the handler ran %d times", *calls)
	}

	// Only that path skips the same-origin check: a signed post elsewhere is still cross-origin.
	if rec := signed(h, "/api/other", priv, now, body); rec.Code != http.StatusForbidden {
		t.Fatalf("a signed post to another path = %d, want 403", rec.Code)
	}
}

func TestDiscordRouteIsOffWithoutAKey(t *testing.T) {
	for _, key := range []string{"-", "not-hex", strings.Repeat("ab", 16)} {
		h, priv, calls := discordRig(t, key)
		rec := signed(h, DiscordPath, priv, strconv.FormatInt(time.Now().Unix(), 10), `{"type":1}`)
		if rec.Code != http.StatusServiceUnavailable || *calls != 0 {
			t.Errorf("key %q: %d (calls %d), want 503", key, rec.Code, *calls)
		}
	}
}
