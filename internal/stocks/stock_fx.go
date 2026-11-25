package stocks

import (
	"context"
	"net/http"
	"time"

	"dashboard/internal/shared"
)

// stockFxTTL is how long one Toss USD/KRW rate serves every stocks account.
const stockFxTTL = 30 * time.Second

// StockFx answers GET /api/stocks/fx: the current Toss USD/KRW mid rate, null without Toss or when the
// last fetch failed.
type StockFx struct {
	UsdKrw *float64 `json:"usdKrw"`
}

type fxEntry struct {
	at   time.Time
	rate *float64
}

// usdKrwRate is the shared Toss USD/KRW rate; a failed fetch is cached as nil for stockFxTTL too.
func (st *stocksService) usdKrwRate(ctx context.Context) *float64 {
	if st.toss == nil {
		return nil
	}
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	if !st.fx.at.IsZero() && time.Since(st.fx.at) < stockFxTTL {
		return st.fx.rate
	}
	st.fx = fxEntry{at: time.Now()}
	if rate, err := st.toss.usdKrw(ctx); err == nil {
		st.fx.rate = &rate
	}
	return st.fx.rate
}

func (s *Server) getStockFx(w http.ResponseWriter, r *http.Request, uid int64) {
	// The rate is cached for everyone, so a closed request must not cut the fetch short.
	shared.WriteJSON(w, http.StatusOK, StockFx{UsdKrw: s.stocks.usdKrwRate(context.WithoutCancel(r.Context()))})
}
