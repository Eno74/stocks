package stocks

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"dashboard/internal/testutil"
)

func enableStocks(t *testing.T, s *Server) {
	t.Setenv("DASHBOARD_STOCKS_EMAIL", "a@example.com")
	s.stocks = newStocksService()
	// Tests drive the event collector themselves; a request must not start a background run.
	s.events = newEventCollector(s)
	s.events.autoKick = false
	s.disclosures = newDisclosureService(s)
	s.disclosures.autoRefresh = false
}

func TestStocksGate(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusForbidden)

	enableStocks(t, s)
	other := testutil.AsUser(s.routes(), testutil.AddUser(t, s.db, "sub-b", "b@example.com"))
	testutil.Expect(t, testutil.Do(other, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusForbidden)

	if got := testutil.Body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != `[]` {
		t.Fatalf("empty watchlist = %s", got)
	}
}

func TestStockWatchlistRoundTrip(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	list := `["005930","AAPL","BRK.B"]`
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", list), http.StatusNoContent)
	if got := testutil.Body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != list {
		t.Fatalf("watchlist = %s", got)
	}

	many := make([]string, maxStockWatchlist+1)
	for i := range many {
		many[i] = `"S` + string(rune('A'+i/26)) + string(rune('A'+i%26)) + `"`
	}
	for _, in := range []string{`["aapl"]`, `["AAPL","AAPL"]`, "[" + strings.Join(many, ",") + "]", `null`, `{}`, `[] []`} {
		testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", in), http.StatusBadRequest)
	}
	if got := testutil.Body(t, h, http.MethodGet, "/api/stocks/watchlist", "", http.StatusOK); got != list {
		t.Fatalf("rejected write changed watchlist: %s", got)
	}
}
