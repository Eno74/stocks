package stocks

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// fakeKisETFs are made-up ETF/ETN 현재가 outputs by symbol; any other symbol answers zeros, as KIS
// does for a listing without a NAV.
var fakeKisETFs = map[string]string{
	"9E0001": `{"stck_prpr":"10150","nav":"10100.50","prdy_last_nav":"10080.25","trc_errt":"0.21","dprt":"0.49"}`,
}

// The NAV read in the KRX regular session is the intraday estimate, the one read after the close the
// latest NAV; the premium is the price over the NAV.
func TestKisETFPremium(t *testing.T) {
	kis := newFakeKIS(t)
	client := kisapi.New("kkey", "ksecret", kis.srv.URL)
	client.Gap, client.ThrottleWait = 0, 0
	c := &kisClient{market: client.Market()}
	ctx := context.Background()
	in := time.Date(2026, 12, 21, 10, 0, 0, 0, shared.Seoul)
	p, err := c.etfPremium(ctx, "9E0001", in)
	if err != nil || p.Symbol != "9E0001" || p.NAVKind != NAVIntraday || p.Price != 10_150 || p.NAV != 10_100.5 || p.Premium != 0.4901 ||
		!near(p.PrevNAV, 10_080.25) || !near(p.TrackingError, 0.21) || !p.At.Equal(in) {
		t.Fatalf("premium = %+v (%v)", p, err)
	}
	if p, err := c.etfPremium(ctx, "9E0001", in.Add(6*time.Hour)); err != nil || p.NAVKind != NAVLatest {
		t.Fatalf("after the close: %+v (%v)", p, err)
	}
	if _, err := c.etfPremium(ctx, "9E0002", in); !errors.Is(err, errStockNotFound) {
		t.Fatalf("no NAV: %v", err)
	}
}

// The page asks one symbol: an ETF Toss lists gets its premium, read from KIS at most every
// etfPremiumTTL; a stock, a US symbol or a server without KIS gets none and no KIS call.
func TestETFPremiumAPI(t *testing.T) {
	_, h, _, kis := stocksTestServer(t, true, true)
	var got ETFPremiumAnswer
	getStocksJSON(t, h, "/api/stocks/etf-premium?symbol=9E0001", &got)
	if !got.Configured || !got.ETF || got.Premium == nil || got.Premium.Premium != 0.4901 || got.Premium.NAV != 10_100.5 {
		t.Fatalf("ETF = %+v", got)
	}
	getStocksJSON(t, h, "/api/stocks/etf-premium?symbol=9E0001", &got)
	if n := kis.callCount(kisapi.ETFPricePath); n != 1 {
		t.Fatalf("%d KIS calls for two reads within the TTL", n)
	}
	for _, symbol := range []string{"005930", "AAPL"} {
		var other ETFPremiumAnswer
		getStocksJSON(t, h, "/api/stocks/etf-premium?symbol="+symbol, &other)
		if !other.Configured || other.ETF || other.Premium != nil {
			t.Fatalf("%s = %+v", symbol, other)
		}
	}
	if n := kis.callCount(kisapi.ETFPricePath); n != 1 {
		t.Fatalf("%d KIS calls after asking a stock", n)
	}
	// Toss lists it as an ETF but KIS gives no NAV.
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/etf-premium?symbol=9E0002", ""), http.StatusNotFound)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/etf-premium?symbol=bad!", ""), http.StatusBadRequest)

	_, none, _, _ := stocksTestServer(t, true, false)
	var off ETFPremiumAnswer
	getStocksJSON(t, none, "/api/stocks/etf-premium?symbol=9E0001", &off)
	if off.Configured || off.ETF || off.Premium != nil {
		t.Fatalf("without KIS = %+v", off)
	}
}
