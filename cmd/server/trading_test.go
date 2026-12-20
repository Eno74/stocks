package main

import (
	"path/filepath"
	"testing"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
	"stocks/internal/store"
)

// Only STOCKS_TRADING_MODE=paper with a Toss client runs the engine; off, unset and the modes this
// build does not have leave trading off.
func TestTradingJobRunsOnlyInPaper(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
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
		if got := tradingJob(db, tc.client, market) != nil; got != tc.on {
			t.Errorf("mode %q, client %v: on %v, want %v", tc.mode, tc.client != nil, got, tc.on)
		}
	}
}
