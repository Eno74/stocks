//go:build !dev

package main

import (
	"path/filepath"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// armLive needs TOSS_ACCOUNT_SEQ to be an account sequence number; what it returns builds the Toss
// adapter of that account. Nothing here reaches Toss.
func TestArmLiveNeedsTheAccount(t *testing.T) {
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	for _, account := range []string{"", "seven", "7; 8", "-7"} {
		t.Setenv("TOSS_ACCOUNT_SEQ", account)
		if arm, err := armLive(client); err == nil || arm != nil {
			t.Errorf("TOSS_ACCOUNT_SEQ=%q: an arm function, err %v", account, err)
		}
	}
	t.Setenv("TOSS_ACCOUNT_SEQ", " 7 ")
	arm, err := armLive(client)
	if err != nil {
		t.Fatal(err)
	}
	broker, err := arm()
	if err != nil || broker.Broker() != trading.BrokerToss {
		t.Fatalf("armed broker = %v, %v", broker, err)
	}
}

// The production build starts a live engine only with every lock of the environment set, and what it
// starts has built no order capability: its status says live, running, not reconciled.
func TestProductionBuildStartsLiveOnlyWithEveryLock(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	market := stocks.New(db, stocks.Brokers{})
	today := time.Now().In(shared.Seoul).Format(shared.DateLayout)
	for _, tc := range []struct {
		mode, ack, account string
		live               bool
	}{
		{"live", today, "", false},
		{"live", "", "7", false},
		{"paper", today, "7", false},
		{"live", today, "7", true},
	} {
		t.Setenv("STOCKS_TRADING_MODE", tc.mode)
		t.Setenv("STOCKS_TRADING_LIVE_ACK", tc.ack)
		t.Setenv("TOSS_ACCOUNT_SEQ", tc.account)
		engine, _, _, run := newTrading(db, client, market, "", nil)
		if got := engine != nil && engine.Mode() == trading.ModeLive; got != tc.live || run != (engine != nil) {
			t.Errorf("mode %q, ack %q, account %q: live %v, run %v", tc.mode, tc.ack, tc.account, got, run)
		}
		if tc.live && engine.Reconciled() {
			t.Error("a live engine that just started says it reconciled")
		}
	}
}
