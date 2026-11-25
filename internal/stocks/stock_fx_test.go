package stocks

import (
	"testing"
)

func TestStockFx(t *testing.T) {
	_, h, toss, _ := stocksTestServer(t, true, false)
	var fx StockFx
	getStocksJSON(t, h, "/api/stocks/fx", &fx)
	if fx.UsdKrw == nil || *fx.UsdKrw != 1400.5 {
		t.Fatalf("usdKrw = %v", fx.UsdKrw)
	}
	getStocksJSON(t, h, "/api/stocks/fx", &fx)
	if n := toss.callCount("/api/v1/exchange-rate"); n != 1 {
		t.Errorf("exchange-rate calls = %d, want 1 within the cache window", n)
	}

	_, h, _, _ = stocksTestServer(t, false, false)
	fx = StockFx{}
	getStocksJSON(t, h, "/api/stocks/fx", &fx)
	if fx.UsdKrw != nil {
		t.Fatalf("usdKrw without Toss = %v, want null", *fx.UsdKrw)
	}
}
