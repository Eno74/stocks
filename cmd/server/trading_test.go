package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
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
		engine, alerts, _ := tradingEngine(db, tc.client, market, "", tc.live, nil)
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
	if engine, _, _ := tradingEngine(db, client, market, "", arm, nil); engine == nil || saved().Mode != trading.ModeLive {
		t.Fatalf("a live start: engine %v, saved %+v", engine != nil, saved())
	}
	for _, mode := range []string{"paper", "off", "", "live"} {
		allow()
		t.Setenv("STOCKS_TRADING_MODE", mode)
		live := arm
		if mode == "live" {
			live = nil // the mode without the build
		}
		tradingEngine(db, client, market, "", live, nil)
		if st := saved(); st.Mode != trading.ModePaper || st.Halt != trading.HaltHalted {
			t.Fatalf("after a start in mode %q: saved %+v", mode, st)
		}
	}
}

// The owner's halt is audited with the tailnet login it came from; a resume or an allowing of live
// orders needs the owner's confirmation with a reason and the CSRF token, then an engine (none runs here).
func TestTradingHaltAndResumeCarryTheLogin(t *testing.T) {
	s, db := newTestServer(t, "")
	h := s.routes()
	csrf := csrfOf(t, h)
	if err := trading.NewLedger(db).SetState(context.Background(), trading.State{Mode: trading.ModePaper, Halt: trading.HaltActive},
		trading.Actor{Kind: trading.ActorAuto}, trading.AuditMode, time.Now()); err != nil {
		t.Fatal(err)
	}

	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"check"}`, testLogin, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"check"}`, testLogin, csrf), http.StatusOK)
	var ref []byte
	if err := db.QueryRow(`SELECT session FROM trading_audit WHERE action = 'halt'`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	if string(ref) != string(trading.IdentityRef(testLogin)) {
		t.Fatal("the halt's audit row does not hold the login's reference")
	}

	confirmed := `{"reason":"checked the books","confirm":true}`
	for _, path := range []string{"/api/trading/resume", "/api/trading/live"} {
		expect(t, do(h, "POST", path, confirmed, testLogin, ""), http.StatusForbidden)
		expect(t, do(h, "POST", path, `{"reason":"checked the books"}`, testLogin, csrf), http.StatusBadRequest)
		expect(t, do(h, "POST", path, `{"confirm":true}`, testLogin, csrf), http.StatusBadRequest)
		// Confirmed: without an engine there is nothing to do either to.
		expect(t, do(h, "POST", path, confirmed, testLogin, csrf), http.StatusServiceUnavailable)
	}
	// The release of a stuck order stands behind the same.
	release := `{"intentId":1,"filledQuantity":0,"reason":"checked the books","confirm":true}`
	expect(t, do(h, "POST", "/api/trading/release", release, testLogin, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/release", release, "b@example.com", csrf), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/release", `{"intentId":1,"filledQuantity":0,"reason":"checked the books"}`, testLogin, csrf), http.StatusBadRequest)
	expect(t, do(h, "POST", "/api/trading/release", `{"intentId":1,"filledQuantity":0,"confirm":true}`, testLogin, csrf), http.StatusBadRequest)
	expect(t, do(h, "POST", "/api/trading/release", release, testLogin, csrf), http.StatusServiceUnavailable)
	expect(t, do(h, "GET", "/api/trading/release?intentId=x", "", testLogin, ""), http.StatusBadRequest)
	expect(t, do(h, "GET", "/api/trading/release?intentId=1", "", testLogin, ""), http.StatusServiceUnavailable)
	// So does the booking of a sale made in the app.
	sale := `{"symbol":"A000001","orderId":"x-1","sleeves":[{"sleeve":"core","quantity":1}],"reason":"checked the books","confirm":true}`
	expect(t, do(h, "GET", "/api/trading/hand-sales", "", "b@example.com", ""), http.StatusForbidden)
	expect(t, do(h, "GET", "/api/trading/hand-sales", "", testLogin, ""), http.StatusServiceUnavailable)
	expect(t, do(h, "POST", "/api/trading/hand-sales", sale, testLogin, ""), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/hand-sales", sale, "b@example.com", csrf), http.StatusForbidden)
	expect(t, do(h, "POST", "/api/trading/hand-sales", strings.Replace(sale, "true", "false", 1), testLogin, csrf), http.StatusBadRequest)
	expect(t, do(h, "POST", "/api/trading/hand-sales", strings.Replace(sale, "checked the books", " ", 1), testLogin, csrf), http.StatusBadRequest)
	expect(t, do(h, "POST", "/api/trading/hand-sales", sale, testLogin, csrf), http.StatusServiceUnavailable)
	if st, err := trading.NewLedger(db).State(context.Background()); err != nil || st.Mode != trading.ModePaper || st.Halt != trading.HaltHalted {
		t.Fatalf("saved state = %+v, %v", st, err)
	}
}
