package trading

import (
	"context"
	"errors"
	"net/http"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// RealAccount is the owner's real Toss account as GET /api/trading/account shows it (docs/trading.md 8
// '화면 API'): what it holds, read through the read-only asset capability (toss.Assets), apart from the
// ledger and whatever the engine's mode. Nothing here orders.
type RealAccount struct {
	// Holdings reads the account's positions and sums.
	Holdings func(context.Context) (toss.Portfolio, error)
	// USDKRW reads the rate dollar amounts are shown in won at: Toss's USD/KRW middle rate, the
	// engine's and the page's.
	USDKRW func(context.Context) (float64, error)
}

// TossAccount is the real account of the asset capability a, its dollar amounts in won at the middle
// rate of m.
func TossAccount(a *toss.Assets, m *toss.Market) *RealAccount {
	return &RealAccount{Holdings: a.Holdings, USDKRW: TossUSDKRW(m)}
}

type positionJSON struct {
	Symbol   string  `json:"symbol"`
	Name     string  `json:"name"`
	Market   string  `json:"market"`
	Currency string  `json:"currency"`
	Quantity float64 `json:"quantity"`
	AvgPrice float64 `json:"avgPrice"`
	Price    float64 `json:"price"`
	Cost     float64 `json:"cost"`
	Value    float64 `json:"value"`
	PnL      float64 `json:"pnl"`
	PnLRate  float64 `json:"pnlRate"`
	DayPnL   float64 `json:"dayPnl"`
	DayRate  float64 `json:"dayRate"`
}

type moneyJSON struct {
	KRW float64 `json:"krw"`
	USD float64 `json:"usd"`
}

func moneyOut(m toss.Money) moneyJSON { return moneyJSON{KRW: m.KRW, USD: m.USD} }

type accountJSON struct {
	At        string         `json:"at"`
	USDKRW    *float64       `json:"usdkrw"`
	Positions []positionJSON `json:"positions"`
	Cost      moneyJSON      `json:"cost"`
	Value     moneyJSON      `json:"value"`
	PnL       moneyJSON      `json:"pnl"`
	DayPnL    moneyJSON      `json:"dayPnl"`
	PnLRate   float64        `json:"pnlRate"`
	DayRate   float64        `json:"dayRate"`
}

// getAccount answers what the real account holds now, in Toss's order, with the USD/KRW rate when it
// holds dollar stocks (null when that read failed). 503 without the account, 502 when Toss failed.
func (a *API) getAccount(w http.ResponseWriter, r *http.Request, _ int64) {
	if a.Account == nil {
		http.Error(w, "toss account not configured", http.StatusServiceUnavailable)
		return
	}
	p, err := a.Account.Holdings(r.Context())
	switch {
	case errors.Is(err, toss.ErrNoAccount):
		http.Error(w, "toss account not found: set TOSS_ACCOUNT_SEQ", http.StatusServiceUnavailable)
		return
	case err != nil:
		http.Error(w, "toss holdings unavailable", http.StatusBadGateway)
		return
	}
	out := accountJSON{At: a.now().UTC().Format(time.RFC3339), Positions: make([]positionJSON, 0, len(p.Positions)),
		Cost: moneyOut(p.Cost), Value: moneyOut(p.Value), PnL: moneyOut(p.PnL), DayPnL: moneyOut(p.DayPnL),
		PnLRate: p.PnLRate, DayRate: p.DayRate}
	dollars := false
	for _, pos := range p.Positions {
		dollars = dollars || pos.Currency == "USD"
		out.Positions = append(out.Positions, positionJSON{Symbol: pos.Symbol, Name: pos.Name, Market: pos.Market,
			Currency: pos.Currency, Quantity: pos.Quantity, AvgPrice: pos.AvgPrice, Price: pos.Price, Cost: pos.Cost,
			Value: pos.Value, PnL: pos.PnL, PnLRate: pos.PnLRate, DayPnL: pos.DayPnL, DayRate: pos.DayRate})
	}
	if dollars {
		if rate, err := a.Account.USDKRW(r.Context()); err == nil {
			out.USDKRW = &rate
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
