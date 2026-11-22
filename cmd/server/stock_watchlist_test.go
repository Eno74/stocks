package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func enableStocks(t *testing.T, s *server) {
	t.Setenv("DASHBOARD_STOCKS_EMAIL", "a@example.com")
	s.stocks = newStocksService(s.db)
	// Tests drive the event collector themselves; a request must not start a background run.
	s.events = newEventCollector(s)
	s.events.autoKick = false
}

func TestStocksGate(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	expect(t, do(h, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusForbidden)

	enableStocks(t, s)
	other := withSession(s.routes(), signInForTest(t, s, "sub-b", "b@example.com"))
	expect(t, do(other, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusForbidden)

	if got := body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != `[]` {
		t.Fatalf("empty watchlist = %s", got)
	}
}

func TestStockWatchlistRoundTrip(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	list := `["005930","AAPL","BRK.B"]`
	expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", list), http.StatusNoContent)
	if got := body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != list {
		t.Fatalf("watchlist = %s", got)
	}

	many := make([]string, maxStockWatchlist+1)
	for i := range many {
		many[i] = `"S` + string(rune('A'+i/26)) + string(rune('A'+i%26)) + `"`
	}
	for _, in := range []string{`["aapl"]`, `["AAPL","AAPL"]`, "[" + strings.Join(many, ",") + "]", `null`, `{}`, `[] []`} {
		expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", in), http.StatusBadRequest)
	}
	if got := body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != list {
		t.Fatalf("rejected write changed watchlist: %s", got)
	}
}
