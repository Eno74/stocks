//go:build dev

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/trading"
)

// A dev build has no live mode: with every lock of the environment set it runs no engine, where the
// same environment in paper mode does.
func TestDevBuildHasNoLiveMode(t *testing.T) {
	s, db := newTestServer(t, "")
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	t.Setenv("STOCKS_TRADING_LIVE_ACK", time.Now().In(shared.Seoul).Format(shared.DateLayout))
	t.Setenv("TOSS_ACCOUNT_SEQ", "7")
	client := toss.New("made-up-id", "made-up-secret", "http://127.0.0.1:9")
	t.Setenv("STOCKS_TRADING_MODE", "live")
	if engine, alerts, _, run := newTrading(db, client, s.stocks, "", nil); engine != nil || alerts != nil || run {
		t.Fatalf("live in a dev build: engine %v, run %v", engine != nil, run)
	}
	t.Setenv("STOCKS_TRADING_MODE", "paper")
	if engine, _, _, run := newTrading(db, client, s.stocks, "", nil); engine == nil || engine.Mode() != trading.ModePaper || !run {
		t.Fatalf("paper in a dev build: engine %v, run %v", engine != nil, run)
	}
}

// The demo's trading engine never runs, but the page reads made-up sleeves, holdings and orders from
// it and can halt and resume it.
func TestDemoTrading(t *testing.T) {
	t.Setenv("STOCKS_DEMO", "1")
	s, db := newTestServer(t, "")
	engine, alerts, selector, run := newTrading(db, nil, s.stocks, "", nil)
	if engine == nil || alerts != nil || selector == nil || run {
		t.Fatalf("demo trading: engine %v, alerts %v, selector %v, run %v", engine != nil, alerts != nil, selector != nil, run)
	}
	s.trading = trading.NewAPI(db, engine, nil, webIdentity)
	s.trading.Universe = selector
	h := s.routes()
	token := testLogin
	csrf := csrfOf(t, h)

	rec := do(h, "GET", "/api/trading/status", "", token, "")
	expect(t, rec, http.StatusOK)
	var st struct {
		Mode, Halt string
		Reconciled bool
		Sleeves    []struct {
			ID       string
			Holdings []struct{ Symbol string }
		}
		Account       struct{ Value *float64 }
		RecentIntents []struct{ State string }
		StuckIntents  []struct{ ID int64 }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "paper" || st.Halt != "active" || !st.Reconciled || len(st.Sleeves) != 5 || len(st.Sleeves[0].Holdings) != 1 ||
		st.Account.Value == nil || len(st.RecentIntents) != 13 || st.RecentIntents[0].State != "accepted" || len(st.StuckIntents) != 1 {
		t.Fatalf("demo status = %s", rec.Body.String())
	}
	for _, path := range []string{"/api/trading/intents", "/api/trading/signals", "/api/trading/pnl", "/api/trading/audit", "/api/trading/limits",
		"/api/trading/log"} {
		expect(t, do(h, "GET", path, "", token, ""), http.StatusOK)
	}
	// The chart marks the made-up fills of both books, each with its signal.
	rec = do(h, "GET", "/api/trading/fills?symbol=0DTF04", "", token, "")
	expect(t, rec, http.StatusOK)
	var fills struct {
		Fills []struct {
			Book   string
			Intent struct {
				Signal *struct{ Note json.RawMessage }
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &fills); err != nil {
		t.Fatal(err)
	}
	books := map[string]int{}
	for _, f := range fills.Fills {
		if f.Intent.Signal == nil || len(f.Intent.Signal.Note) == 0 || string(f.Intent.Signal.Note) == "null" {
			t.Fatalf("demo fill without a signal or note: %s", rec.Body.String())
		}
		books[f.Book]++
	}
	if books["A"] != 1 || books["B"] != 2 {
		t.Fatalf("demo fills of 0DTF04 = %s", rec.Body.String())
	}
	// The performance screen compares the made-up record with the made-up closes of the dca sleeve's symbol.
	rec = do(h, "GET", "/api/trading/performance", "", token, "")
	expect(t, rec, http.StatusOK)
	var perf struct {
		Account   *struct{ Points []struct{ Kind string } }
		Sleeves   []struct{ ID string }
		Benchmark *struct{ Symbol string }
		// Book B's second round compounds, compared with book A and the held benchmark.
		Comparison *struct{ Held *struct{ Symbol string } }
		Trial      *struct {
			Round             int
			Waiting, Compound bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &perf); err != nil {
		t.Fatal(err)
	}
	if perf.Account == nil || len(perf.Account.Points) != 4 || perf.Account.Points[3].Kind != "now" || len(perf.Sleeves) != 5 ||
		perf.Benchmark == nil || perf.Benchmark.Symbol != "0DTF01" || perf.Comparison == nil || perf.Comparison.Held == nil ||
		perf.Trial == nil || perf.Trial.Round != 2 || perf.Trial.Waiting || !perf.Trial.Compound {
		t.Fatalf("demo performance = %s", rec.Body.String())
	}
	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"demo"}`, token, csrf), http.StatusOK)
	expect(t, do(h, "POST", "/api/trading/resume", `{"reason":"demo","confirm":true}`, token, csrf), http.StatusOK)
	// The stuck order is released with what the paper broker filled, and with nothing else.
	release := func(outcome string) string {
		return fmt.Sprintf(`{"intentId":%d,%s,"reason":"demo","confirm":true}`, st.StuckIntents[0].ID, outcome)
	}
	expect(t, do(h, "POST", "/api/trading/release", release(`"filledQuantity":0`), token, csrf), http.StatusConflict)
	rec = do(h, "GET", fmt.Sprintf("/api/trading/release?intentId=%d", st.StuckIntents[0].ID), "", token, "")
	expect(t, rec, http.StatusOK)
	var near struct{ Orders []struct{ Maybe bool } }
	if err := json.Unmarshal(rec.Body.Bytes(), &near); err != nil || len(near.Orders) != 3 || !near.Orders[0].Maybe || !near.Orders[1].Maybe || near.Orders[2].Maybe {
		t.Fatalf("demo orders beside the stuck one = %s, %v", rec.Body.String(), err)
	}
	expect(t, do(h, "POST", "/api/trading/release", release(`"filledQuantity":4,"avgPrice":36850`), token, csrf), http.StatusOK)
	expect(t, do(h, "POST", "/api/trading/release", release(`"filledQuantity":4,"avgPrice":36850`), token, csrf), http.StatusConflict)
	// The shares sold in the app come off two sleeves, and the demo still resumes.
	rec = do(h, "GET", "/api/trading/hand-sales", "", token, "")
	expect(t, rec, http.StatusOK)
	var hands struct {
		Symbols []struct {
			Symbol             string
			Short, Unexplained float64
			Orders             []struct {
				ID      string
				Sleeves json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &hands); err != nil || len(hands.Symbols) != 1 || hands.Symbols[0].Short != 8 ||
		hands.Symbols[0].Unexplained != 0 || len(hands.Symbols[0].Orders) != 1 ||
		string(hands.Symbols[0].Orders[0].Sleeves) != `[{"sleeve":"cash","quantity":6},{"sleeve":"momentum","quantity":2}]` {
		t.Fatalf("demo sales in the app = %s, %v", rec.Body.String(), err)
	}
	sale := fmt.Sprintf(`{"symbol":%q,"orderId":%q,"sleeves":%s,"reason":"demo","confirm":true}`, hands.Symbols[0].Symbol, hands.Symbols[0].Orders[0].ID,
		hands.Symbols[0].Orders[0].Sleeves)
	expect(t, do(h, "POST", "/api/trading/hand-sales", sale, token, csrf), http.StatusOK)
	expect(t, do(h, "POST", "/api/trading/hand-sales", sale, token, csrf), http.StatusConflict)
	expect(t, do(h, "POST", "/api/trading/halt", `{"reason":"demo"}`, token, csrf), http.StatusOK)
	expect(t, do(h, "POST", "/api/trading/resume", `{"reason":"demo","confirm":true}`, token, csrf), http.StatusOK)
}
