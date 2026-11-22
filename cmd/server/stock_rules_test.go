package main

import (
	"net/http"
	"path/filepath"
	"testing"
)

func TestStockRulesCRUD(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	expect(t, do(h, http.MethodGet, "/api/stocks/rules", ""), http.StatusForbidden)
	enableStocks(t, s)

	if got := body(t, h, http.MethodPost, "/api/stocks/rules", `{"kind":"stopLoss","symbol":null,"value":10}`, http.StatusCreated); got != `{"id":1,"kind":"stopLoss","symbol":null,"value":10,"cash":null}` {
		t.Fatalf("create = %s", got)
	}
	expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"stopLoss","value":12}`), http.StatusConflict)
	expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"stopLoss","symbol":"005930","value":7}`), http.StatusCreated)
	expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"cashFloor","value":10,"cash":3000000}`), http.StatusCreated)

	for _, in := range []string{
		`{"kind":"stopLoss","value":0}`,
		`{"kind":"stopLoss","value":100}`,
		`{"kind":"weightCap","value":100.5}`,
		`{"kind":"earningsBlackout","value":2.5}`,
		`{"kind":"earningsBlackout","value":61}`,
		`{"kind":"stopLoss","symbol":"aapl","value":5}`,
		`{"kind":"stopLoss","value":5,"cash":1}`,
		`{"kind":"cashFloor","value":10}`,
		`{"kind":"cashFloor","symbol":"AAPL","value":10,"cash":1}`,
		`{"kind":"cashFloor","value":10,"cash":-1}`,
		`{"kind":"buyLimit","value":1}`,
		`{"kind":"stopLoss","value":5}{}`,
	} {
		expect(t, do(h, http.MethodPost, "/api/stocks/rules", in), http.StatusBadRequest)
	}

	if got := body(t, h, http.MethodPatch, "/api/stocks/rules/2", `{"kind":"stopLoss","symbol":"AAPL","value":8}`, http.StatusOK); got != `{"id":2,"kind":"stopLoss","symbol":"AAPL","value":8,"cash":null}` {
		t.Fatalf("update = %s", got)
	}
	// Moving rule 2 onto rule 1's kind and symbol would duplicate it.
	expect(t, do(h, http.MethodPatch, "/api/stocks/rules/2", `{"kind":"stopLoss","value":8}`), http.StatusConflict)
	// Saving a rule unchanged is not a conflict with itself.
	expect(t, do(h, http.MethodPatch, "/api/stocks/rules/2", `{"kind":"stopLoss","symbol":"AAPL","value":8}`), http.StatusOK)
	expect(t, do(h, http.MethodPatch, "/api/stocks/rules/9", `{"kind":"weightCap","value":20}`), http.StatusNotFound)

	if got := body(t, h, http.MethodGet, "/api/stocks/rules", "", http.StatusOK); got != `[{"id":1,"kind":"stopLoss","symbol":null,"value":10,"cash":null},{"id":2,"kind":"stopLoss","symbol":"AAPL","value":8,"cash":null},{"id":3,"kind":"cashFloor","symbol":null,"value":10,"cash":3000000}]` {
		t.Fatalf("list = %s", got)
	}

	// Another stocks account sees none of these and cannot change them.
	t.Setenv("DASHBOARD_STOCKS_MEMBERS", "b@example.com")
	s.stocks = newStocksService()
	other := withSession(s.routes(), signInForTest(t, s, "sub-b", "b@example.com"))
	if got := body(t, other, http.MethodGet, "/api/stocks/rules", "", http.StatusOK); got != `[]` {
		t.Fatalf("other list = %s", got)
	}
	expect(t, do(other, http.MethodPatch, "/api/stocks/rules/1", `{"kind":"stopLoss","value":3}`), http.StatusNotFound)
	expect(t, do(other, http.MethodDelete, "/api/stocks/rules/1", ""), http.StatusNotFound)
	// Its own all-holdings stop-loss does not collide with the first account's.
	expect(t, do(other, http.MethodPost, "/api/stocks/rules", `{"kind":"stopLoss","value":10}`), http.StatusCreated)

	expect(t, do(h, http.MethodDelete, "/api/stocks/rules/1", ""), http.StatusNoContent)
	expect(t, do(h, http.MethodDelete, "/api/stocks/rules/1", ""), http.StatusNotFound)
	expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"stopLoss","value":12}`), http.StatusCreated)
}

func TestStockRuleLimit(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	symbols := []string{}
	for i := range maxStockRules {
		symbols = append(symbols, string(rune('A'+i/26))+string(rune('A'+i%26)))
	}
	for _, sym := range symbols {
		expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"weightCap","symbol":"`+sym+`","value":20}`), http.StatusCreated)
	}
	expect(t, do(h, http.MethodPost, "/api/stocks/rules", `{"kind":"weightCap","value":20}`), http.StatusBadRequest)
}
