package trading

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

func TestModeFromEnv(t *testing.T) {
	for _, tc := range []struct {
		value string
		mode  Mode
		ok    bool
	}{
		{"", ModeOff, true},
		{"off", ModeOff, true},
		{" paper ", ModePaper, true},
		{"Paper", ModeOff, false},
		{"mock", ModeOff, false},
		{"live", ModeLive, true},
		{"LIVE", ModeOff, false},
		{"live!", ModeOff, false},
	} {
		t.Setenv("STOCKS_TRADING_MODE", tc.value)
		mode, err := ModeFromEnv()
		if mode != tc.mode || (err == nil) != tc.ok {
			t.Errorf("%q: %q, %v", tc.value, mode, err)
		}
	}
}

// The live acknowledgement is a Seoul date that is neither in the future nor older than liveAckDays.
func TestLiveAckFromEnv(t *testing.T) {
	now := time.Date(2026, 12, 21, 0, 30, 0, 0, shared.Seoul) // still 2026-12-20 in UTC
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"", false},
		{"yes", false},
		{"1", false},
		{"2026-12-21T00:00:00", false},
		{"2026-13-01", false},
		{"2026-12-22", false}, // tomorrow
		{"2026-12-21", true},
		{" 2026-12-20 ", true},
		{"2026-11-21", true},  // 30 days ago
		{"2026-11-20", false}, // 31 days ago
		{"2025-12-21", false},
	} {
		t.Setenv("STOCKS_TRADING_LIVE_ACK", tc.value)
		if err := LiveAckFromEnv(now); (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.value, err)
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	for key := range limitKeys {
		t.Setenv(capEnv(key), "")
	}
	t.Setenv("STOCKS_TRADING_MAX_CAPITAL_KRW", " 3000000 ")
	t.Setenv("STOCKS_TRADING_MAX_DAILY_LOSS", "two percent")
	t.Setenv("STOCKS_TRADING_MAX_ORDER_AMOUNT_KRW", "-1")
	t.Setenv("STOCKS_TRADING_MAX_COOLDOWN_MIN", "45")
	t.Setenv("STOCKS_TRADING_SYMBOLS", "A000001, ZZZZ,,bad!symbol BRK.B")
	clearSleeveEnv(t)
	t.Setenv("STOCKS_TRADING_SLEEVES", withJudgment)
	cfg, problems := ConfigFromEnv([]string{"ZZZZ", "A000009", "BRK.B", "XXXX"})
	if want := map[string]float64{LimitCapitalKRW: 3_000_000, LimitCooldownMin: 45}; !reflect.DeepEqual(cfg.Caps, want) {
		t.Fatalf("caps = %v, want %v", cfg.Caps, want)
	}
	if want := map[string]bool{"A000001": true, "ZZZZ": true, "BRK.B": true}; !reflect.DeepEqual(cfg.Universe, want) {
		t.Fatalf("universe = %v", cfg.Universe)
	}
	want := []string{
		"STOCKS_TRADING_MAX_DAILY_LOSS is not a non-negative number: that limit is unset",
		"STOCKS_TRADING_MAX_ORDER_AMOUNT_KRW is not a non-negative number: that limit is unset",
		"STOCKS_TRADING_SYMBOLS: 1 entries are not symbols and are skipped",
		"STOCKS_TRADING_SYMBOLS lacks 2 candidates of the judgment sleeve: they are left out",
		"STOCKS_TRADING_SYMBOLS lacks 4 symbols the sleeves read: their orders are refused",
	}
	if !reflect.DeepEqual(problems, want) {
		t.Fatalf("problems = %q", problems)
	}
	// The judgment sleeve decides only on the watchlist symbols the bot may trade.
	if j := cfg.Sleeves[4].Strategy.(Judgment); !reflect.DeepEqual(j.Candidates, []string{"ZZZZ", "BRK.B"}) {
		t.Fatalf("judgment candidates = %v", j.Candidates)
	}
}

// The decision ledger keeps 90 days within 256 MB unless the owner says otherwise; 0 days keeps none.
func TestDecisionRetentionFromEnv(t *testing.T) {
	for _, tc := range []struct {
		days, mb string
		want     DecisionRetention
		problems int
	}{
		{"", "", DecisionRetention{Days: 90, MaxBytes: 256 << 20}, 0},
		{"30", "64", DecisionRetention{Days: 30, MaxBytes: 64 << 20}, 0},
		{"0", "", DecisionRetention{Off: true, MaxBytes: 256 << 20}, 0},
		{"-1", "0", DecisionRetention{}, 2},
		{"a year", "1.5", DecisionRetention{}, 2},
	} {
		t.Setenv("STOCKS_TRADING_DECISIONS_DAYS", tc.days)
		t.Setenv("STOCKS_TRADING_DECISIONS_MB", tc.mb)
		got, problems := DecisionRetentionFromEnv()
		if got != tc.want || len(problems) != tc.problems {
			t.Errorf("%q %q: %+v %v", tc.days, tc.mb, got, problems)
		}
	}
}

// The environment hash names the decision settings: not their order, empty values or the live
// acknowledgement's date.
func TestEnvHash(t *testing.T) {
	base := envHash([]string{"STOCKS_TRADING_SLEEVES=dca:1", "STOCKS_TRADING_MODE=paper", "PATH=/bin"})
	for _, same := range [][]string{
		{"STOCKS_TRADING_MODE=paper", "STOCKS_TRADING_SLEEVES=dca:1"},
		{"STOCKS_TRADING_SLEEVES=dca:1", "STOCKS_TRADING_MODE=paper", "STOCKS_TRADING_LIVE_ACK=2026-12-21", "STOCKS_TRADING_DCA_DAY="},
	} {
		if got := envHash(same); got != base {
			t.Errorf("%v: %s, want %s", same, got, base)
		}
	}
	if got := envHash([]string{"STOCKS_TRADING_SLEEVES=dca:1", "STOCKS_TRADING_MODE=paper", "STOCKS_TRADING_DCA_DAY=2"}); got == base {
		t.Error("a decision setting does not change the hash")
	}
}

// TossQuotes reads a symbol's last trade and listing state, and leaves out what it cannot quote.
func TestTossQuotes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
		case "/api/v1/prices":
			fmt.Fprint(w, `{"result":[
				{"symbol":"A000001","timestamp":"2026-12-21T10:00:01+09:00","lastPrice":"72000","currency":"KRW"},
				{"symbol":"ZZZZ","timestamp":null,"lastPrice":"600.5","currency":"USD"},
				{"symbol":"A000002","timestamp":null,"lastPrice":"1000","currency":"KRW"},
				{"symbol":"YYYY","timestamp":null,"lastPrice":"10","currency":"JPY"},
				{"symbol":"GONE","timestamp":null,"lastPrice":"5","currency":"KRW"}]}`)
		case "/api/v1/stocks":
			fmt.Fprint(w, `{"result":[
				{"symbol":"A000001","status":"ACTIVE","koreanMarketDetail":{"liquidationTrading":false,"krxTradingSuspended":true}},
				{"symbol":"ZZZZ","status":"ACTIVE","koreanMarketDetail":null},
				{"symbol":"A000002","status":"ACTIVE","securityType":"ETF","koreanMarketDetail":{"liquidationTrading":true,"krxTradingSuspended":false}},
				{"symbol":"YYYY","status":"ACTIVE"}]}`)
		case "/api/v1/exchange-rate":
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","midRate":"1392.5"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	m := toss.New("made-up-id", "made-up-secret", srv.URL).Market()
	got, err := TossQuotes(m)(context.Background(), []string{"A000001", "ZZZZ", "A000002", "YYYY", "GONE"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 21, 1, 0, 1, 0, time.UTC)
	want := map[string]Quote{
		"A000001": {Market: "KR", Currency: "KRW", Price: 72_000, Suspended: true},
		"ZZZZ":    {Market: "US", Currency: "USD", Price: 600.5},
		"A000002": {Market: "KR", Currency: "KRW", Price: 1_000, BuyWarning: true, ETF: true},
	}
	if len(got) != len(want) || !got["A000001"].At.Equal(at) {
		t.Fatalf("quotes = %+v", got)
	}
	for symbol, q := range want {
		g := got[symbol]
		g.At = time.Time{}
		if g != q {
			t.Errorf("%s = %+v, want %+v", symbol, got[symbol], q)
		}
	}
	if rate, err := TossUSDKRW(m)(context.Background()); err != nil || rate != 1392.5 {
		t.Fatalf("USD/KRW = %v, %v", rate, err)
	}
}
