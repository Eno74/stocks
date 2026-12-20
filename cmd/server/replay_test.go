package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// replayDB writes a database with one decision record of a cash sleeve parking 1,250,000 won in a
// made-up ETF at 10,000 won, its order of 50 shares waiting behind another intent of the symbol; edit
// changes its output before it is written.
func replayDB(t *testing.T, edit func(*trading.DecisionOutput)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stocks.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 21, 10, 1, 0, 0, shared.Seoul)
	park := trading.Park{Symbol: "A000002"}
	cfg := trading.DecisionConfigOf(trading.Config{Sleeves: []trading.Sleeve{{ID: "cash", Weight: 0.25, PositionWeight: 1, Sweep: true,
		Strategy: park}}, Universe: map[string]bool{"A000002": true}}, trading.PaperDefaults)
	quote := trading.Quote{Market: "KR", Currency: "KRW", Price: 10_000, At: now.Add(-time.Second), ETF: true}
	snap := trading.DecisionSnapshot{Now: now, Quotes: map[string]trading.Quote{"A000002": quote}, QuotesAt: now,
		Capital: 1_250_000, PositionWeight: 1, Halt: trading.HaltActive}
	decision := park.Decide(trading.Snapshot{Now: now, Quotes: snap.Quotes, Holdings: map[string]float64{}, Cost: map[string]float64{},
		Capital: 1_250_000, PositionWeight: 1})
	out := trading.DecisionOutput{Decision: decision, Targets: []trading.TargetRecord{{Symbol: "A000002", Want: 125, Shares: 125,
		Order: &trading.Order{Symbol: "A000002", Market: "KR", Currency: "KRW", Side: trading.SideBuy, OrderType: trading.OrderLimit,
			Quantity: 50, LimitPrice: 10_000}, Skip: "busy"}}}
	if edit != nil {
		edit(&out)
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	output, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO trade_decision_configs (hash, config, env_hash, code, created_at) VALUES ('c1', ?, '', ?, ?)`,
			[]any{string(config), trading.DecisionCode, now.UnixMilli()}},
		{`INSERT INTO trade_decision_inputs (hash, inputs, bytes, created_at) VALUES ('i1', '{}', 2, ?)`, []any{now.UnixMilli()}},
		{`INSERT INTO trade_decisions (at, now, broker, mode, sleeve, strategy, version, config, inputs, multiplier, adjust_source,
				intents, snapshot, output, bytes)
			VALUES (?, ?, 'paper', 'paper', 'cash', 'park', 1, 'c1', 'i1', 1, '', 0, ?, ?, 0)`,
			[]any{now.UnixMilli(), now.UnixMilli(), string(snapshot), string(output)}},
	} {
		if _, err := db.Exec(q.query, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestReplayCommand(t *testing.T) {
	day := []string{"-from", "2026-12-21", "-to", "2026-12-21"}
	var out bytes.Buffer
	if err := runReplay(append([]string{"-db", replayDB(t, nil)}, day...), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "replay: 1 records of 1 checks") ||
		!strings.Contains(out.String(), "same as recorded: 1 · differ: 0 · could not run: 0") {
		t.Fatalf("output:\n%s", out.String())
	}

	// A record whose order is not what its inputs give fails the replay and is listed.
	path := replayDB(t, func(o *trading.DecisionOutput) { o.Targets[0].Order.Quantity = 40 })
	out.Reset()
	err := runReplay(append([]string{"-db", path}, day...), &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 1 records did not replay as recorded") ||
		!strings.Contains(out.String(), "#1 2026-12-21 10:01 cash: differs target A000002") ||
		!strings.Contains(out.String(), "A000002: recorded buy 40 busy → replayed buy 50 busy") {
		t.Fatalf("err %v, output:\n%s", err, out.String())
	}

	// A what-if replay with half the capital for the sleeve differs without failing.
	t.Setenv("STOCKS_TRADING_SLEEVES", "cash:0.5")
	t.Setenv("STOCKS_TRADING_CASH_SYMBOL", "A000002")
	t.Setenv("STOCKS_TRADING_SYMBOLS", "A000002")
	out.Reset()
	if err := runReplay(append([]string{"-db", replayDB(t, nil), "-whatif"}, day...), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "what-if configuration") || !strings.Contains(out.String(), "differs capital, decision, target A000002") {
		t.Fatalf("what-if output:\n%s", out.String())
	}

	out.Reset()
	if err := runReplay([]string{"-db", replayDB(t, nil), "-from", "2026-12-22", "-to", "2026-12-21"}, &out); err == nil {
		t.Fatal("a span that ends before it starts replayed")
	}
}
