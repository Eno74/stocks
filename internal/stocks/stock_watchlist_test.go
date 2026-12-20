package stocks

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"stocks/internal/testutil"
)

func enableStocks(t *testing.T, s *Server) {
	t.Setenv("STOCKS_OWNER_EMAIL", "a@example.com")
	s.stocks = newStocksService(envBrokers())
	// Tests drive the event collector themselves; a request must not start a background run.
	s.events = newEventCollector(s)
	s.events.autoKick = false
	s.disclosures = newDisclosureService(s)
	s.disclosures.autoRefresh = false
	s.insiders = newInsiderService(s)
	s.insiders.autoRefresh = false
	s.institutions = newInstitutionService(s)
	s.institutions.autoRefresh = false
	s.surprises = newSurpriseService(s)
	s.surprises.autoRefresh = false
	s.valuations = newValuationService(s)
	s.valuations.autoRefresh = false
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
