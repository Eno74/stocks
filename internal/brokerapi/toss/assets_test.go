package toss

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"stocks/internal/brokerapi"
)

// holdingsAnswer is Toss's documented example of GET /api/v1/holdings (OpenAPI 1.2.32), made-up
// amounts, with a loss on the dollar stock.
const holdingsAnswer = `{"result":{
 "totalPurchaseAmount":{"krw":"6500000","usd":"1553"},
 "marketValue":{"amount":{"krw":"7200000","usd":"1485"},"amountAfterCost":{"krw":"7050000","usd":"1471.43"}},
 "profitLoss":{"amount":{"krw":"700000","usd":"-68"},"amountAfterCost":{"krw":"550000","usd":"-81.57"},"rate":"0.0716","rateAfterCost":"0.05"},
 "dailyProfitLoss":{"amount":{"krw":"100000","usd":"-25"},"rate":"0.0091"},
 "items":[
  {"symbol":"005930","name":"삼성전자","marketCountry":"KR","currency":"KRW","quantity":"100","lastPrice":"72000",
   "averagePurchasePrice":"65000","marketValue":{"purchaseAmount":"6500000","amount":"7200000","amountAfterCost":"7050000"},
   "profitLoss":{"amount":"700000","amountAfterCost":"550000","rate":"0.1077","rateAfterCost":"0.0846"},
   "dailyProfitLoss":{"amount":"100000","rate":"0.0141"},"cost":{"commission":"14400","tax":"135600"}},
  {"symbol":"AAPL","name":"Apple Inc.","marketCountry":"US","currency":"USD","quantity":"10.5","lastPrice":"141.43",
   "averagePurchasePrice":"147.9","marketValue":{"purchaseAmount":"1553","amount":"1485","amountAfterCost":"1471.43"},
   "profitLoss":{"amount":"-68","amountAfterCost":"-81.57","rate":"-0.0438","rateAfterCost":"-0.0525"},
   "dailyProfitLoss":{"amount":"-25","rate":"-0.0166"},"cost":{"commission":"3.57","tax":"10"}}]}}`

// fakeAssets is a Toss API that answers the account list with accounts and the holdings with holdings,
// and records each request's path and account header.
func fakeAssets(t *testing.T, accounts, holdings string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
			return
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" account="+r.Header.Get(accountHeader))
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/accounts":
			fmt.Fprint(w, accounts)
		case "/api/v1/holdings":
			fmt.Fprint(w, holdings)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestAssetsReadTheHoldingsOfTheGivenAccount(t *testing.T) {
	srv, seen := fakeAssets(t, "", holdingsAnswer)
	a, err := New("made-up-id", "made-up-secret", srv.URL).Assets("7")
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Holdings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 || got[0] != "GET /api/v1/holdings account=7" {
		t.Fatalf("requests = %q, want the holdings of account 7 alone", got)
	}
	want := Portfolio{
		Positions: []Position{
			{Symbol: "005930", Name: "삼성전자", Market: "KR", Currency: "KRW", Quantity: 100, AvgPrice: 65000, Price: 72000,
				Cost: 6500000, Value: 7200000, PnL: 700000, PnLRate: 0.1077, DayPnL: 100000, DayRate: 0.0141},
			{Symbol: "AAPL", Name: "Apple Inc.", Market: "US", Currency: "USD", Quantity: 10.5, AvgPrice: 147.9, Price: 141.43,
				Cost: 1553, Value: 1485, PnL: -68, PnLRate: -0.0438, DayPnL: -25, DayRate: -0.0166},
		},
		Cost: Money{KRW: 6500000, USD: 1553}, Value: Money{KRW: 7200000, USD: 1485}, PnL: Money{KRW: 700000, USD: -68},
		DayPnL: Money{KRW: 100000, USD: -25}, PnLRate: 0.0716, DayRate: 0.0091,
	}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("holdings =\n%+v\nwant\n%+v", p, want)
	}
}

// Without an account the account list names the one brokerage account, read once; the list goes without
// the account header and the holdings with that account.
func TestAssetsFindTheOneBrokerageAccount(t *testing.T) {
	srv, seen := fakeAssets(t, `{"result":[{"accountNo":"00000000000","accountSeq":3,"accountType":"BROKERAGE"},
		{"accountNo":"00000000001","accountSeq":4,"accountType":"PENSION_SAVINGS"}]}`, `{"result":{
		"totalPurchaseAmount":{"krw":"0","usd":"0"},"marketValue":{"amount":{"krw":"0","usd":"0"}},
		"profitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"dailyProfitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"items":[]}}`)
	a, err := New("made-up-id", "made-up-secret", srv.URL).Assets("")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if p, err := a.Holdings(context.Background()); err != nil || len(p.Positions) != 0 {
			t.Fatalf("holdings = %+v, %v; want none", p, err)
		}
	}
	want := []string{"GET /api/v1/accounts account=", "GET /api/v1/holdings account=3", "GET /api/v1/holdings account=3"}
	if got := seen(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

func TestAssetsWithoutOneBrokerageAccount(t *testing.T) {
	for _, list := range []string{`{"result":[]}`,
		`{"result":[{"accountSeq":1,"accountType":"BROKERAGE"},{"accountSeq":2,"accountType":"BROKERAGE"}]}`} {
		srv, seen := fakeAssets(t, list, holdingsAnswer)
		a, _ := New("made-up-id", "made-up-secret", srv.URL).Assets("")
		if _, err := a.Holdings(context.Background()); !errors.Is(err, ErrNoAccount) {
			t.Errorf("%s: err = %v, want ErrNoAccount", list, err)
		}
		if got := seen(); len(got) != 1 {
			t.Errorf("%s: requests = %q, want the account list alone", list, got)
		}
	}
}

func TestAssetsRefuseMalformedHoldings(t *testing.T) {
	for name, answer := range map[string]string{
		"no summary":      `{"result":{"items":[]}}`,
		"no market value": `{"result":{"totalPurchaseAmount":{"krw":"0","usd":"0"},"marketValue":{"amount":{"krw":"0","usd":"0"}},"profitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"dailyProfitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"items":[{"symbol":"005930","marketCountry":"KR","currency":"KRW","quantity":"1","lastPrice":"1","averagePurchasePrice":"1"}]}}`,
		"other currency":  `{"result":{"totalPurchaseAmount":{"krw":"0","usd":"0"},"marketValue":{"amount":{"krw":"0","usd":"0"}},"profitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"dailyProfitLoss":{"amount":{"krw":"0","usd":"0"},"rate":"0"},"items":[{"symbol":"005930","marketCountry":"KR","currency":"USD","quantity":"1","lastPrice":"1","averagePurchasePrice":"1","marketValue":{"purchaseAmount":"1","amount":"1"},"profitLoss":{"amount":"0","rate":"0"},"dailyProfitLoss":{"amount":"0","rate":"0"}}]}}`,
	} {
		srv, _ := fakeAssets(t, "", answer)
		a, _ := New("made-up-id", "made-up-secret", srv.URL).Assets("7")
		if _, err := a.Holdings(context.Background()); !errors.Is(err, brokerapi.ErrUpstream) {
			t.Errorf("%s: err = %v, want ErrUpstream", name, err)
		}
	}
}

// Assets sends the account list without the account header and the holdings with it, nothing else:
// an order, buying-power or market path is refused before a token is issued or a request sent.
func TestAssetsRefuseCallsOutsideTheirAllowlist(t *testing.T) {
	srv, seen := fakeAssets(t, "", holdingsAnswer)
	a, _ := New("made-up-id", "made-up-secret", srv.URL).Assets("7")
	var out any
	for _, call := range [][2]string{
		{"/api/v1/orders", "7"}, {"/api/v1/buying-power", "7"}, {"/api/v1/transactions", "7"}, {"/api/v1/prices", ""},
		{"/api/v1/holdings", ""}, {"/api/v1/accounts", "7"}, {"/api/v1/orders/ord_1", "7"}, {"/api/v1/conditional-orders", "7"},
	} {
		if err := a.get(context.Background(), call[0], call[1], &out); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("GET %s with account %q: err = %v, want ErrPathNotAllowed", call[0], call[1], err)
		}
	}
	if got := seen(); len(got) != 0 {
		t.Errorf("refused calls sent %q", got)
	}
	for _, account := range []string{" 7", "7a", "-1", "7\r\nX-Other: 1"} {
		if a, err := New("made-up-id", "made-up-secret", srv.URL).Assets(account); !errors.Is(err, ErrAccount) || a != nil {
			t.Errorf("Assets(%q) = %v, %v", account, a, err)
		}
	}
}
