package main

import (
	"context"
	"crypto/sha256"
	"errors"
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

// Only STOCKS_TRADING_MODE=paper with a Toss client runs the paper engine. Live needs the mode, a
// current acknowledgement, a build that has it and that build's account check, all of them; with any
// missing trading is off, not paper, and nothing asks for an order capability. A live engine that
// starts has not built one either: that waits for the owner on the web.
func TestTradingEngineRunsOnlyBehindItsLocks(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	market := stocks.New(db, stocks.Brokers{})
	today := time.Now().In(shared.Seoul)
	current, old, future := today.Format(shared.DateLayout), today.AddDate(0, 0, -40).Format(shared.DateLayout),
		today.AddDate(0, 0, 2).Format(shared.DateLayout)
	checked, armed := 0, 0
	arm := func(*toss.Client) (func() (trading.Adapter, error), error) {
		checked++
		return func() (trading.Adapter, error) { armed++; return nil, errors.New("made-up") }, nil
	}
	refuse := func(*toss.Client) (func() (trading.Adapter, error), error) {
		checked++
		return nil, errors.New("made-up account check")
	}
	for _, tc := range []struct {
		mode, ack string
		client    *toss.Client
		live      liveArmer
		want      trading.Mode // off: no engine
		checks    int          // calls of the build's account check
	}{
		{"", "", client, arm, trading.ModeOff, 0},
		{"off", current, client, arm, trading.ModeOff, 0},
		{"mock", current, client, arm, trading.ModeOff, 0},
		{"paper", "", nil, arm, trading.ModeOff, 0},
		{"paper", "", client, arm, trading.ModePaper, 0},
		{"paper", current, client, arm, trading.ModePaper, 0}, // the acknowledgement alone is not live
		{"live", "", client, arm, trading.ModeOff, 0},
		{"live", "yes", client, arm, trading.ModeOff, 0},
		{"live", old, client, arm, trading.ModeOff, 0},
		{"live", future, client, arm, trading.ModeOff, 0},
		{"live", current, nil, arm, trading.ModeOff, 0},
		{"live", current, client, nil, trading.ModeOff, 0}, // a build without live
		{"live", current, client, refuse, trading.ModeOff, 1},
		{"live", current, client, arm, trading.ModeLive, 1},
	} {
		t.Setenv("STOCKS_TRADING_MODE", tc.mode)
		t.Setenv("STOCKS_TRADING_LIVE_ACK", tc.ack)
		checked = 0
		engine, alerts := tradingEngine(db, tc.client, market, "", tc.live)
		got := trading.ModeOff
		if engine != nil {
			got = engine.Mode()
		}
		if got != tc.want || alerts != nil || checked != tc.checks || armed != 0 {
			t.Errorf("mode %q, ack %q, client %v, live %v: engine %q (alerts %v, %d account checks, armed %d), want %q and %d checks",
				tc.mode, tc.ack, tc.client != nil, tc.live != nil, got, alerts != nil, checked, armed, tc.want, tc.checks)
		}
	}
}

// A server that does not start in live mode withdraws a saved permission for live orders, so starting
// in live mode again asks the owner again; one that does keeps it.
func TestStartingWithoutLiveWithdrawsThePermission(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	market := stocks.New(db, stocks.Brokers{})
	ledger := trading.NewLedger(db)
	arm := func(*toss.Client) (func() (trading.Adapter, error), error) {
		return func() (trading.Adapter, error) { return nil, errors.New("made-up") }, nil
	}
	allow := func() {
		t.Helper()
		if err := ledger.SetState(ctx, trading.State{Mode: trading.ModeLive, Halt: trading.HaltActive}, trading.Actor{Kind: trading.ActorAuto},
			trading.AuditMode, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	saved := func() trading.State {
		t.Helper()
		st, err := ledger.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	t.Setenv("STOCKS_TRADING_LIVE_ACK", time.Now().In(shared.Seoul).Format(shared.DateLayout))

	allow()
	t.Setenv("STOCKS_TRADING_MODE", "live")
	if engine, _ := tradingEngine(db, client, market, "", arm); engine == nil || saved().Mode != trading.ModeLive {
		t.Fatalf("a live start: engine %v, saved %+v", engine != nil, saved())
	}
	for _, mode := range []string{"paper", "off", "", "live"} {
		allow()
		t.Setenv("STOCKS_TRADING_MODE", mode)
		live := arm
		if mode == "live" {
			live = nil // the mode without the build
		}
		tradingEngine(db, client, market, "", live)
		if st := saved(); st.Mode != trading.ModePaper || st.Halt != trading.HaltHalted {
			t.Fatalf("after a start in mode %q: saved %+v", mode, st)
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

	// A fresh sign-in may resume or allow live orders; without an engine there is nothing to do either to.
	expect(t, do(h, "POST", "/api/trading/resume", `{}`, token, csrf), http.StatusServiceUnavailable)
	expect(t, do(h, "POST", "/api/trading/live", `{}`, token, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/live", `{}`, token, csrf), http.StatusServiceUnavailable)
	// Signed in 20 minutes ago: not recent.
	if _, err := db.Exec(`UPDATE sessions SET created_at = ?`, shared.NowMillis()-(20*time.Minute).Milliseconds()); err != nil {
		t.Fatal(err)
	}
	expect(t, do(h, "POST", "/api/trading/resume", `{}`, token, csrf), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/live", `{}`, token, csrf), http.StatusForbidden)
	if st, err := trading.NewLedger(db).State(context.Background()); err != nil || st.Mode != trading.ModePaper {
		t.Fatalf("saved state = %+v, %v", st, err)
	}
}
