package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// Only STOCKS_TRADING_MODE=paper with a Toss client runs the engine; off, unset and the modes this
// build does not have leave trading off.
func TestTradingEngineRunsOnlyInPaper(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	market := stocks.New(db, stocks.Brokers{})
	for _, tc := range []struct {
		mode   string
		client *toss.Client
		on     bool
	}{
		{"", client, false},
		{"off", client, false},
		{"mock", client, false},
		{"live", client, false},
		{"paper", nil, false},
		{"paper", client, true},
	} {
		t.Setenv("STOCKS_TRADING_MODE", tc.mode)
		engine, alerts := tradingEngine(db, tc.client, market, "")
		if got := engine != nil; got != tc.on || alerts != nil {
			t.Errorf("mode %q, client %v: on %v (alerts %v), want %v", tc.mode, tc.client != nil, got, alerts != nil, tc.on)
		}
	}
}

// The owner's halt is audited with the session it came from; a resume needs a sign-in within
// auth.RecentLogin, then an engine (none runs here).
func TestTradingHaltAndResumeCarryTheSession(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	token := session(t, db, "sub-a", "a@example.com")
	csrf := csrfOf(t, h, token)
	if err := trading.NewLedger(db).SetState(context.Background(), trading.State{Mode: trading.ModePaper, Halt: trading.HaltActive},
		trading.Actor{Kind: trading.ActorAuto}, trading.AuditMode, time.Now()); err != nil {
		t.Fatal(err)
	}

	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"check"}`, token, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"check"}`, token, csrf), http.StatusOK)
	var ref []byte
	if err := db.QueryRow(`SELECT session FROM trading_audit WHERE action = 'halt'`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(token))
	if string(ref) != string(trading.SessionRef(hash[:])) {
		t.Fatal("the halt's audit row does not hold the session's reference")
	}

	// A fresh sign-in may resume; without an engine there is nothing to resume.
	expect(t, do(h, "POST", "/api/trading/resume", `{}`, token, csrf), http.StatusServiceUnavailable)
	// Signed in 20 minutes ago: not recent.
	if _, err := db.Exec(`UPDATE sessions SET created_at = ?`, shared.NowMillis()-(20*time.Minute).Milliseconds()); err != nil {
		t.Fatal(err)
	}
	expect(t, do(h, "POST", "/api/trading/resume", `{}`, token, csrf), http.StatusForbidden)
}
