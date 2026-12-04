package stocks

import (
	"context"
	"math"
	"net/http"
	"time"

	"stocks/internal/shared"
)

// Watchlist correlation and effective diversification (#18): GET /api/stocks/correlation?window=
// correlates the daily log returns of the account's watchlist over a recent window and measures how
// many independent bets the watchlist amounts to when every symbol weighs the same (there are no
// holdings). Closes come from the stored Yahoo history (adjusted for splits and dividends) and
// otherwise from stock_daily_candles. It calls no upstream and stores nothing.

// correlationWindows are the selectable windows in months before the newest stored close.
var correlationWindows = map[string]int{"3m": 3, "6m": 6, "1y": 12}

const (
	correlationDefaultWindow = "6m"
	// correlationMinReturns is the fewest daily returns a correlation is computed on.
	correlationMinReturns = 20
	// correlationYahooSlack is how many more closes the Toss series may have in the window before it is
	// used instead of the Yahoo one (Yahoo is collected for tracked symbols only and may be failing).
	correlationYahooSlack = 5
)

// CorrelationSymbol is one watchlist symbol of the matrix, in watchlist order.
type CorrelationSymbol struct {
	Symbol  string  `json:"symbol"`
	Prices  *string `json:"prices"`  // "yahoo" or "toss"; nil without closes in the window
	Returns int     `json:"returns"` // daily returns of its own series in the window
}

// StockCorrelation answers GET /api/stocks/correlation. Matrix[i][j] is the correlation of the daily
// log returns of symbols i and j between the consecutive dates both have a close (Counts[i][j] such
// returns; the diagonal counts the symbol's own), nil under MinReturns. Included are the symbols the
// measures cover: those with a correlation to every other included symbol. Over them, with equal
// weights: MeanCorrelation is the mean pairwise correlation; EffectiveCount = n / (1 + (n-1) ×
// MeanCorrelation) is the number of uncorrelated symbols whose equal-weighted variance is the same;
// EffectiveBets is the exponential of the entropy of the correlation matrix's eigenvalue shares, and
// FirstFactor the largest eigenvalue's share. The measures are nil with fewer than two included.
type StockCorrelation struct {
	Window          string              `json:"window"`
	From            *string             `json:"from"` // first date of the window; nil without closes
	To              *string             `json:"to"`   // newest stored close of the watchlist
	MinReturns      int                 `json:"minReturns"`
	Symbols         []CorrelationSymbol `json:"symbols"`
	Matrix          [][]*float64        `json:"matrix"`
	Counts          [][]int             `json:"counts"`
	Included        []string            `json:"included"`
	MeanCorrelation *float64            `json:"meanCorrelation"`
	EffectiveCount  *float64            `json:"effectiveCount"`
	EffectiveBets   *float64            `json:"effectiveBets"`
	FirstFactor     *float64            `json:"firstFactor"`
}

// pairCorrelation correlates the log returns of a and b (oldest first, positive closes) between the
// consecutive dates both have a close. n counts those returns; the correlation is nil under
// correlationMinReturns or when either side never moves.
func pairCorrelation(a, b []dailyClose) (*float64, int) {
	var n int
	var sx, sy, sxx, syy, sxy, pa, pb float64
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i].date < b[j].date:
			i++
		case a[i].date > b[j].date:
			j++
		default:
			if pa > 0 {
				x, y := math.Log(a[i].close/pa), math.Log(b[j].close/pb)
				sx, sy, sxx, syy, sxy = sx+x, sy+y, sxx+x*x, syy+y*y, sxy+x*y
				n++
			}
			pa, pb = a[i].close, b[j].close
			i++
			j++
		}
	}
	if n < correlationMinReturns {
		return nil, n
	}
	fn := float64(n)
	vx, vy := sxx-sx*sx/fn, syy-sy*sy/fn
	if vx <= 1e-18 || vy <= 1e-18 {
		return nil, n
	}
	r := max(-1, min(1, (sxy-sx*sy/fn)/math.Sqrt(vx*vy)))
	return &r, n
}

// correlationSet is the indexes the measures cover: symbols with a diagonal, less the one missing the
// most correlations to the others (the later one on a tie) until every pair left has one.
func correlationSet(matrix [][]*float64) []int {
	var set []int
	for i := range matrix {
		if matrix[i][i] != nil {
			set = append(set, i)
		}
	}
	for {
		worst, missing := -1, 0
		for k, i := range set {
			n := 0
			for _, j := range set {
				if matrix[i][j] == nil {
					n++
				}
			}
			if n > 0 && n >= missing {
				worst, missing = k, n
			}
		}
		if worst < 0 {
			return set
		}
		set = append(set[:worst], set[worst+1:]...)
	}
}

// symmetricEigenvalues returns the eigenvalues of the symmetric matrix a by cyclic Jacobi rotations,
// overwriting a.
func symmetricEigenvalues(a [][]float64) []float64 {
	n := len(a)
	for range 100 {
		var off float64
		for p := range n {
			for q := p + 1; q < n; q++ {
				off += a[p][q] * a[p][q]
			}
		}
		if off < 1e-24 {
			break
		}
		for p := range n {
			for q := p + 1; q < n; q++ {
				if a[p][q] == 0 {
					continue
				}
				// The rotation that zeroes a[p][q]: t = tan of its angle, the smaller root of t² + 2θt - 1.
				theta := (a[q][q] - a[p][p]) / (2 * a[p][q])
				t := math.Copysign(1, theta) / (math.Abs(theta) + math.Sqrt(theta*theta+1))
				c := 1 / math.Sqrt(t*t+1)
				s := t * c
				for k := range n {
					akp, akq := a[k][p], a[k][q]
					a[k][p], a[k][q] = c*akp-s*akq, s*akp+c*akq
				}
				for k := range n {
					apk, aqk := a[p][k], a[q][k]
					a[p][k], a[q][k] = c*apk-s*aqk, s*apk+c*aqk
				}
			}
		}
	}
	out := make([]float64, n)
	for i := range n {
		out[i] = a[i][i]
	}
	return out
}

// diversification fills the equal-weight measures of out over the included indexes set.
func diversification(out *StockCorrelation, set []int) {
	n := len(set)
	if n < 2 {
		return
	}
	a := make([][]float64, n)
	var sum float64
	for x, i := range set {
		a[x] = make([]float64, n)
		for y, j := range set {
			a[x][y] = *out.Matrix[i][j]
			if x != y {
				sum += a[x][y]
			}
		}
	}
	mean := sum / float64(n*(n-1))
	out.MeanCorrelation = &mean
	// Pairwise correlations need not form a valid matrix: a mean this low would have none.
	if d := 1 + float64(n-1)*mean; d > 0 {
		out.EffectiveCount = new(float64(n) / d)
	}
	// Negative eigenvalues come from the same pairwise estimate; they hold no variance.
	var total float64
	lambdas := symmetricEigenvalues(a)
	for i, l := range lambdas {
		lambdas[i] = max(0, l)
		total += lambdas[i]
	}
	if total <= 0 {
		return
	}
	var entropy, first float64
	for _, l := range lambdas {
		if p := l / total; p > 0 {
			entropy -= p * math.Log(p)
			first = max(first, p)
		}
	}
	out.EffectiveBets, out.FirstFactor = new(math.Exp(entropy)), &first
}

// positiveCloses drops the non-positive closes of a series, in place.
func positiveCloses(closes []dailyClose) []dailyClose {
	out := closes[:0]
	for _, c := range closes {
		if c.close > 0 {
			out = append(out, c)
		}
	}
	return out
}

// watchlistCorrelation correlates symbols over window, which ends at the newest close stored for any
// of them.
func (s *Server) watchlistCorrelation(ctx context.Context, symbols []string, window string) (StockCorrelation, error) {
	out := StockCorrelation{
		Window: window, MinReturns: correlationMinReturns, Symbols: make([]CorrelationSymbol, len(symbols)),
		Matrix: make([][]*float64, len(symbols)), Counts: make([][]int, len(symbols)), Included: []string{},
	}
	var to string
	for i, symbol := range symbols {
		out.Symbols[i].Symbol = symbol
		out.Matrix[i], out.Counts[i] = make([]*float64, len(symbols)), make([]int, len(symbols))
		var newest string
		if err := s.db.QueryRowContext(ctx, `SELECT max(
			coalesce((SELECT max(date) FROM stock_yahoo_candles WHERE symbol = ?), ''),
			coalesce((SELECT max(date) FROM stock_daily_candles WHERE kind = 'stock' AND symbol = ?), ''))`,
			symbol, symbol).Scan(&newest); err != nil {
			return out, err
		}
		to = max(to, newest)
	}
	if to == "" {
		return out, nil
	}
	end, err := time.Parse(shared.DateLayout, to)
	if err != nil {
		return out, err
	}
	from := monthsBefore(end, correlationWindows[window]).Format(shared.DateLayout)
	out.From, out.To = &from, &to

	series := make([][]dailyClose, len(symbols))
	for i, symbol := range symbols {
		yahoo, err := loadDailyCloses(ctx, s.db, yahooClosesQuery, symbol, from)
		if err != nil {
			return out, err
		}
		toss, err := loadDailyCloses(ctx, s.db, tossClosesQuery, symbol, from)
		if err != nil {
			return out, err
		}
		yahoo, toss = positiveCloses(yahoo), positiveCloses(toss)
		closes, prices := yahoo, "yahoo"
		if len(toss) > len(yahoo)+correlationYahooSlack {
			closes, prices = toss, "toss"
		}
		if len(closes) == 0 {
			continue
		}
		series[i] = closes
		out.Symbols[i].Prices, out.Symbols[i].Returns = &prices, len(closes)-1
	}
	for i := range symbols {
		if n := out.Symbols[i].Returns; n >= correlationMinReturns {
			out.Matrix[i][i] = new(1.0)
		}
		out.Counts[i][i] = out.Symbols[i].Returns
		for j := i + 1; j < len(symbols); j++ {
			r, n := pairCorrelation(series[i], series[j])
			out.Matrix[i][j], out.Matrix[j][i] = r, r
			out.Counts[i][j], out.Counts[j][i] = n, n
		}
	}
	set := correlationSet(out.Matrix)
	for _, i := range set {
		out.Included = append(out.Included, symbols[i])
	}
	diversification(&out, set)
	return out, nil
}

// getStockCorrelation serves GET /api/stocks/correlation?window=: the account's watchlist, in order.
func (s *Server) getStockCorrelation(w http.ResponseWriter, r *http.Request, uid int64) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = correlationDefaultWindow
	}
	if _, ok := correlationWindows[window]; !ok {
		http.Error(w, "invalid window", http.StatusBadRequest)
		return
	}
	symbols, err := s.watchlistOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	out, err := s.watchlistCorrelation(r.Context(), symbols, window)
	if err != nil {
		shared.InternalError(w, "stock correlation", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
