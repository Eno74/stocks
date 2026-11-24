package stocks

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"dashboard/internal/testutil"
)

func TestStockAccountsCRUD(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	if got := testutil.Body(t, h, http.MethodPost, "/api/stocks/accounts", `{"name":"미래에셋증권"}`, http.StatusCreated); got != `{"id":1,"name":"미래에셋증권"}` {
		t.Fatalf("create = %s", got)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"  "}`), http.StatusBadRequest)
	if got := testutil.Body(t, h, http.MethodPatch, "/api/stocks/accounts/1", `{"name":"미래에셋"}`, http.StatusOK); got != `{"id":1,"name":"미래에셋"}` {
		t.Fatalf("rename = %s", got)
	}
	if got := testutil.Body(t, h, http.MethodGet, "/api/stocks/accounts", "", http.StatusOK); got != `[{"id":1,"name":"미래에셋"}]` {
		t.Fatalf("list = %s", got)
	}

	// The other account is also a stocks member here, so only ownership can reject it.
	t.Setenv("DASHBOARD_STOCKS_MEMBERS", "b@example.com")
	s.stocks = newStocksService()
	other := testutil.AsUser(s.routes(), testutil.AddUser(t, s.db, "sub-b", "b@example.com"))
	testutil.Expect(t, testutil.Do(other, http.MethodPatch, "/api/stocks/accounts/1", `{"name":"x"}`), http.StatusNotFound)
	enableStocks(t, s)

	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades",
		`{"accountId":1,"date":"2026-11-01","symbol":"005930","side":"buy","quantity":1,"price":100,"fee":0}`), http.StatusCreated)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/accounts/1", ""), http.StatusNoContent)
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM stock_trades`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("trades after account delete = %d, %v", n, err)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/accounts/1", ""), http.StatusNotFound)
}

func TestStockAccountLimit(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	for range maxManualAccounts {
		testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"계좌"}`), http.StatusCreated)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"계좌"}`), http.StatusBadRequest)
}

func trade(date, side string, q, price, fee float64) string {
	return fmt.Sprintf(`{"accountId":1,"date":%q,"symbol":"005930","side":%q,"quantity":%v,"price":%v,"fee":%v}`, date, side, q, price, fee)
}

func TestManualTrades(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/accounts", `{"name":"미래에셋증권"}`), http.StatusCreated)

	for _, in := range []string{
		trade("2099-01-01", "buy", 1, 100, 0),
		`{"accountId":1,"date":"2026-11-01","symbol":"aapl","side":"buy","quantity":1,"price":100,"fee":0}`,
		trade("2026-11-01", "hold", 1, 100, 0),
		trade("2026-11-01", "buy", 0, 100, 0),
		trade("2026-11-01", "buy", 0.0000001, 100, 0),
		trade("2026-11-01", "sell", 1e-13, 100, 0),
	} {
		testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", in), http.StatusBadRequest)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades",
		`{"accountId":9,"date":"2026-11-01","symbol":"005930","side":"buy","quantity":1,"price":100,"fee":0}`), http.StatusNotFound)

	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", trade("2026-11-01", "buy", 10, 100, 10)), http.StatusCreated)
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", trade("2026-11-02", "buy", 10, 200, 0)), http.StatusCreated)
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", trade("2026-11-03", "sell", 5, 300, 5)), http.StatusCreated)

	got, err := s.manualPositions(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].AccountID != 1 || got[0].Symbol != "005930" || got[0].Quantity != 15 || got[0].Cost != 2257.5 {
		t.Fatalf("positions = %+v", got)
	}

	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", trade("2026-11-04", "sell", 16, 300, 0)), http.StatusConflict)

	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/manual-trades", trade("2026-11-04", "sell", 15, 300, 0)), http.StatusCreated)
	if got, err := s.manualPositions(context.Background(), 1); err != nil || len(got) != 0 {
		t.Fatalf("positions after full sell = %+v, %v", got, err)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/manual-trades/2", ""), http.StatusConflict)
	testutil.Expect(t, testutil.Do(h, http.MethodPatch, "/api/stocks/manual-trades/1", trade("2026-11-05", "buy", 10, 100, 10)), http.StatusConflict)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/manual-trades/99", ""), http.StatusNotFound)

	trades, err := s.manualTradesOf(context.Background(), 1)
	if err != nil || len(trades) != 4 || trades[0].Date != "2026-11-04" || trades[3].ID != 1 {
		t.Fatalf("trades = %+v, %v", trades, err)
	}
}
