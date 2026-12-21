package trading

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"stocks/internal/brokerapi"
	"stocks/internal/brokerapi/toss"
)

// fakeTossAccount is a Toss API with one won and one dollar holding (made-up amounts) and the USD/KRW
// rate; rate "" fails the rate read.
func fakeTossAccount(t *testing.T, rate string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
		case "/api/v1/holdings":
			if r.Header.Get("X-Tossinvest-Account") != "7" {
				t.Errorf("holdings of account %q", r.Header.Get("X-Tossinvest-Account"))
			}
			fmt.Fprint(w, `{"result":{"totalPurchaseAmount":{"krw":"100000","usd":"50"},
				"marketValue":{"amount":{"krw":"110000","usd":"40"}},"profitLoss":{"amount":{"krw":"10000","usd":"-10"},"rate":"-0.03"},
				"dailyProfitLoss":{"amount":{"krw":"1000","usd":"-1"},"rate":"0.001"},"items":[
				{"symbol":"A00001","name":"가상전자","marketCountry":"KR","currency":"KRW","quantity":"10","lastPrice":"11000",
				 "averagePurchasePrice":"10000","marketValue":{"purchaseAmount":"100000","amount":"110000"},
				 "profitLoss":{"amount":"10000","rate":"0.1"},"dailyProfitLoss":{"amount":"1000","rate":"0.0092"}},
				{"symbol":"ZZZT","name":"","marketCountry":"US","currency":"USD","quantity":"0.5","lastPrice":"80",
				 "averagePurchasePrice":"100","marketValue":{"purchaseAmount":"50","amount":"40"},
				 "profitLoss":{"amount":"-10","rate":"-0.2"},"dailyProfitLoss":{"amount":"-1","rate":"-0.0244"}}]}}`)
		case "/api/v1/exchange-rate":
			if rate == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"result":{"midRate":%q}}`, rate)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAPIAccountShowsTheRealHoldings(t *testing.T) {
	for _, tc := range []struct{ rate, want string }{{"1400.5", "1400.5"}, {"", "<nil>"}} {
		a := newAPIRig(t, nil)
		c := toss.New("made-up-id", "made-up-secret", fakeTossAccount(t, tc.rate).URL)
		assets, err := c.Assets("7")
		if err != nil {
			t.Fatal(err)
		}
		a.api.Account = TossAccount(assets, c.Market())
		var got accountJSON
		a.call("GET", "/api/trading/account", "", http.StatusOK, &got)
		rate := "<nil>"
		if got.USDKRW != nil {
			rate = fmt.Sprint(*got.USDKRW)
		}
		if rate != tc.want {
			t.Errorf("rate %q: usdkrw = %s, want %s", tc.rate, rate, tc.want)
		}
		want := []positionJSON{
			{Symbol: "A00001", Name: "가상전자", Market: "KR", Currency: "KRW", Quantity: 10, AvgPrice: 10000, Price: 11000, Cost: 100000,
				Value: 110000, PnL: 10000, PnLRate: 0.1, DayPnL: 1000, DayRate: 0.0092},
			{Symbol: "ZZZT", Name: "ZZZT", Market: "US", Currency: "USD", Quantity: 0.5, AvgPrice: 100, Price: 80, Cost: 50, Value: 40,
				PnL: -10, PnLRate: -0.2, DayPnL: -1, DayRate: -0.0244},
		}
		if fmt.Sprint(got.Positions) != fmt.Sprint(want) {
			t.Errorf("positions = %+v, want %+v", got.Positions, want)
		}
		if got.Value != (moneyJSON{KRW: 110000, USD: 40}) || got.PnL != (moneyJSON{KRW: 10000, USD: -10}) || got.PnLRate != -0.03 ||
			got.At == "" {
			t.Errorf("sums = %+v", got)
		}
	}
}

func TestAPIAccountWithoutTheAccount(t *testing.T) {
	a := newAPIRig(t, nil)
	a.call("GET", "/api/trading/account", "", http.StatusServiceUnavailable, nil)
	rateRead := false
	for err, want := range map[error]int{toss.ErrNoAccount: http.StatusServiceUnavailable, brokerapi.ErrUpstream: http.StatusBadGateway} {
		a.api.Account = &RealAccount{
			Holdings: func(context.Context) (toss.Portfolio, error) { return toss.Portfolio{}, err },
			USDKRW:   func(context.Context) (float64, error) { rateRead = true; return 0, errors.New("unused") },
		}
		a.call("GET", "/api/trading/account", "", want, nil)
	}
	// Without dollar holdings the rate is not read.
	a.api.Account.Holdings = func(context.Context) (toss.Portfolio, error) {
		return toss.Portfolio{Positions: []toss.Position{{Symbol: "A00001", Market: "KR", Currency: "KRW"}}}, nil
	}
	var got accountJSON
	a.call("GET", "/api/trading/account", "", http.StatusOK, &got)
	if rateRead || got.USDKRW != nil || len(got.Positions) != 1 {
		t.Errorf("won holdings only: rate read %v, answer %+v", rateRead, got)
	}
}
