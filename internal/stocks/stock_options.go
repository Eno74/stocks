package stocks

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"time"

	"stocks/internal/shared"
)

// Daily option metrics of US watchlist symbols (#32): after the US candle collection of each NYSE
// trading day, the option collector (stock_options_yahoo.go) reads the closing option quotes Yahoo
// reports and stores one row per symbol and day in stock_option_snapshots:
//
//   - iv: the 30-day at-the-money implied volatility. Each expiry's volatilities are solved from the
//     out-of-the-money mid quotes (Black-76 on the forward the put-call parity of the closest-priced
//     strike gives, no discounting) and read at the forward; the two expiries around 30 days are
//     interpolated in total variance.
//   - skew: the 25-delta put volatility minus the 25-delta call volatility, at 30 days the same way.
//   - move: the at-the-money straddle of the first expiry after the next earnings date, over the
//     forward: what the options price the stock to move, either way, from the close to that expiry.
//
// GET /api/stocks/options?symbol= answers the stored year of one symbol. Nothing else reads the rows.

const (
	// optionTargetDays is the constant maturity of iv and skew, in calendar days.
	optionTargetDays = 30
	// optionMinDays leaves out the expiries closer than this: their quotes say little about a month.
	optionMinDays = 7
	// optionAloneMin and optionAloneMax bound the one expiry that stands for 30 days when the two
	// around it are not both priced.
	optionAloneMin, optionAloneMax = 20, 45
	// optionEarningsDays is how far ahead an earnings date gets a move.
	optionEarningsDays = 90
	// optionStrikeBand keeps the strikes within this fraction of the forward; far wings are mostly stale.
	optionStrikeBand = 0.5
	// optionSmileDelta is the delta the skew compares.
	optionSmileDelta = 0.25
	// optionServeDays is the span GET /api/stocks/options answers.
	optionServeDays = 365
)

// OptionSnapshot is one stored trading day of a US symbol's option metrics.
type OptionSnapshot struct {
	Date  string  `json:"date"`  // New York trading date of the closing quotes
	Price float64 `json:"price"` // the regular-session close Yahoo reported with them
	IV    float64 `json:"iv"`    // 30-day at-the-money implied volatility, annualized (0.25 = 25%)
	// Skew is the 25-delta put volatility minus the 25-delta call volatility at 30 days (0.04 = 4
	// points); nil when either wing is not priced.
	Skew *float64 `json:"skew"`
	// EarningsDate is the next earnings date Yahoo reported (New York), and whether Yahoo marks it an
	// estimate; nil when none was within optionEarningsDays.
	EarningsDate      *string `json:"earningsDate"`
	EarningsEstimated bool    `json:"earningsEstimated"`
	// Move is the straddle of MoveExpiry, the first expiry after EarningsDate, over the forward
	// (0.06 = ±6%); nil without an earnings date or a priced straddle.
	Move       *float64 `json:"move"`
	MoveExpiry *string  `json:"moveExpiry"`
}

// StockOptions answers GET /api/stocks/options. Covered: a US symbol (domestic ones have no source).
// Tracked: on the session account's watchlist, which is what the collector reads.
type StockOptions struct {
	Symbol    string           `json:"symbol"`
	Covered   bool             `json:"covered"`
	Tracked   bool             `json:"tracked"`
	Snapshots []OptionSnapshot `json:"snapshots"` // oldest first, the last optionServeDays days
}

// optionQuote is one contract's closing quote.
type optionQuote struct {
	strike, bid, ask float64
}

// mid is the quote's midpoint, ok only for a two-sided quote.
func (q optionQuote) mid() (float64, bool) {
	if !finitePositive(q.bid) || !finitePositive(q.ask) || q.ask < q.bid {
		return 0, false
	}
	return (q.bid + q.ask) / 2, true
}

// optionMids maps the strikes of quotes with a two-sided quote to their midpoint.
func optionMids(quotes []optionQuote) map[float64]float64 {
	out := make(map[float64]float64, len(quotes))
	for _, q := range quotes {
		if m, ok := q.mid(); ok && finitePositive(q.strike) {
			out[q.strike] = m
		}
	}
	return out
}

// normCDF is the standard normal distribution function.
func normCDF(x float64) float64 { return 0.5 * math.Erfc(-x/math.Sqrt2) }

// black76 is the undiscounted price of a call or put on forward f at strike k, with t years to expiry
// and volatility sigma, and the option's forward delta.
func black76(f, k, t, sigma float64, call bool) (price, delta float64) {
	sd := sigma * math.Sqrt(t)
	d1 := (math.Log(f/k) + sd*sd/2) / sd
	d2 := d1 - sd
	if call {
		return f*normCDF(d1) - k*normCDF(d2), normCDF(d1)
	}
	return k*normCDF(-d2) - f*normCDF(-d1), normCDF(d1) - 1
}

// impliedVol solves black76 for the volatility that prices an option at price, by bisection between
// 0.1% and 500%. ok is false for a price outside what any volatility in that range gives.
func impliedVol(price, f, k, t float64, call bool) (float64, bool) {
	lo, hi := 0.001, 5.0
	if p, _ := black76(f, k, t, lo, call); price <= p {
		return 0, false
	}
	if p, _ := black76(f, k, t, hi, call); price >= p {
		return 0, false
	}
	for range 100 {
		mid := (lo + hi) / 2
		if p, _ := black76(f, k, t, mid, call); p < price {
			lo = mid
		} else {
			hi = mid
		}
		if hi-lo < 1e-7 {
			break
		}
	}
	return (lo + hi) / 2, true
}

// optionForward is the forward put-call parity gives at the strike whose call and put are closest in
// price: strike + call - put. ok is false without a strike quoted on both sides.
func optionForward(calls, puts map[float64]float64) (float64, bool) {
	best, f := math.Inf(1), 0.0
	for k, c := range calls {
		p, ok := puts[k]
		if !ok {
			continue
		}
		if d := math.Abs(c - p); d < best || d == best && k < f {
			best, f = d, k+c-p
		}
	}
	return f, finitePositive(f)
}

// smilePoint is the volatility solved from one out-of-the-money quote, and the call delta at it (a
// put's delta is this minus one).
type smilePoint struct {
	strike, iv, delta float64
}

// optionSmile is what one expiry's quotes give: t is the years to expiry.
type optionSmile struct {
	t, forward, atm float64
	skew            *float64
}

// smileOf reads one expiry t years away: its forward, the at-the-money volatility interpolated in
// strike at the forward, and the 25-delta skew. ok is false when the forward or the volatilities on
// both sides of it are missing.
func smileOf(calls, puts []optionQuote, t float64) (optionSmile, bool) {
	cm, pm := optionMids(calls), optionMids(puts)
	f, ok := optionForward(cm, pm)
	if !ok || t <= 0 {
		return optionSmile{}, false
	}
	// Out of the money: the puts below the forward, the calls at or above it.
	var points []smilePoint
	solve := func(mids map[float64]float64, call bool) {
		for k, price := range mids {
			if call != (k >= f) || math.Abs(k/f-1) > optionStrikeBand {
				continue
			}
			if iv, ok := impliedVol(price, f, k, t, call); ok {
				_, delta := black76(f, k, t, iv, true)
				points = append(points, smilePoint{k, iv, delta})
			}
		}
	}
	solve(pm, false)
	solve(cm, true)
	slices.SortFunc(points, func(a, b smilePoint) int { return cmpFloat(a.strike, b.strike) })
	i := slices.IndexFunc(points, func(p smilePoint) bool { return p.strike >= f })
	if i <= 0 {
		return optionSmile{}, false
	}
	lo, hi := points[i-1], points[i]
	out := optionSmile{t: t, forward: f, atm: lo.iv + (hi.iv-lo.iv)*(f-lo.strike)/(hi.strike-lo.strike)}
	put, okPut := ivAtDelta(points, 1-optionSmileDelta)
	call, okCall := ivAtDelta(points, optionSmileDelta)
	if okPut && okCall {
		out.skew = new(put - call)
	}
	return out, true
}

// ivAtDelta interpolates the volatility at call delta between the first two neighbouring points
// (by strike) whose deltas lie on either side of it.
func ivAtDelta(points []smilePoint, delta float64) (float64, bool) {
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		if (a.delta-delta)*(b.delta-delta) > 0 || a.delta == b.delta {
			continue
		}
		return a.iv + (b.iv-a.iv)*(delta-a.delta)/(b.delta-a.delta), true
	}
	return 0, false
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// constantMaturity combines the smiles of the expiries just before and after optionTargetDays: total
// variance and skew interpolated in time. With only one of them priced, that one stands for 30 days if
// it is between optionAloneMin and optionAloneMax days away. ok is false otherwise.
func constantMaturity(near, far *optionSmile) (iv float64, skew *float64, ok bool) {
	target := optionTargetDays / 365.0
	if near != nil && far != nil {
		w := near.atm*near.atm*near.t + (far.atm*far.atm*far.t-near.atm*near.atm*near.t)*(target-near.t)/(far.t-near.t)
		if w <= 0 {
			return 0, nil, false
		}
		if near.skew != nil && far.skew != nil {
			skew = new(*near.skew + (*far.skew-*near.skew)*(target-near.t)/(far.t-near.t))
		}
		return math.Sqrt(w / target), skew, true
	}
	for _, s := range []*optionSmile{near, far} {
		if s != nil && s.t >= optionAloneMin/365.0 && s.t <= optionAloneMax/365.0 {
			return s.atm, s.skew, true
		}
	}
	return 0, nil, false
}

// straddleMove is the at-the-money straddle over the forward: the call and put of the strike nearest
// the forward, both quoted on two sides.
func straddleMove(calls, puts []optionQuote) (float64, bool) {
	cm, pm := optionMids(calls), optionMids(puts)
	f, ok := optionForward(cm, pm)
	if !ok {
		return 0, false
	}
	best, move := math.Inf(1), 0.0
	for k, c := range cm {
		p, ok := pm[k]
		if !ok {
			continue
		}
		if d := math.Abs(k - f); d < best {
			best, move = d, (c+p)/f
		}
	}
	return move, finitePositive(move)
}

// storeOptionSnapshot upserts symbol's snapshot.
func storeOptionSnapshot(ctx context.Context, s *Server, symbol string, o OptionSnapshot) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO stock_option_snapshots
		(symbol, date, price, iv, skew, earnings_date, earnings_estimated, move, move_expiry) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (symbol, date) DO UPDATE SET price = excluded.price, iv = excluded.iv, skew = excluded.skew,
		earnings_date = excluded.earnings_date, earnings_estimated = excluded.earnings_estimated, move = excluded.move,
		move_expiry = excluded.move_expiry`,
		symbol, o.Date, o.Price, o.IV, o.Skew, o.EarningsDate, o.EarningsEstimated, o.Move, o.MoveExpiry)
	return err
}

// loadOptionSnapshots reads symbol's snapshots from since on, oldest first.
func loadOptionSnapshots(ctx context.Context, q queryer, symbol, since string) ([]OptionSnapshot, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, price, iv, skew, earnings_date, earnings_estimated, move, move_expiry
		FROM stock_option_snapshots WHERE symbol = ? AND date >= ? ORDER BY date`, symbol, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OptionSnapshot{}
	for rows.Next() {
		var o OptionSnapshot
		if err := rows.Scan(&o.Date, &o.Price, &o.IV, &o.Skew, &o.EarningsDate, &o.EarningsEstimated, &o.Move, &o.MoveExpiry); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// pruneOptionSnapshots deletes the rows of symbols that are not in keep (the tracked US symbols).
func pruneOptionSnapshots(ctx context.Context, s *Server, keep []string) error {
	list, err := json.Marshal(append([]string{}, keep...))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM stock_option_snapshots WHERE symbol NOT IN (SELECT value FROM json_each(?))`, string(list))
	return err
}

// getStockOptions serves GET /api/stocks/options?symbol=.
func (s *Server) getStockOptions(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	out := StockOptions{Symbol: symbol, Covered: stockMarketOf(symbol) == "US", Snapshots: []OptionSnapshot{}}
	if out.Covered {
		tracked, err := s.userTrackedSymbols(r.Context(), uid, "US")
		if err != nil {
			shared.InternalError(w, "read tracked symbols", err)
			return
		}
		out.Tracked = slices.Contains(tracked, symbol)
		since := time.Now().In(newYork).AddDate(0, 0, -optionServeDays).Format(shared.DateLayout)
		if out.Snapshots, err = loadOptionSnapshots(r.Context(), s.db, symbol, since); err != nil {
			shared.InternalError(w, "read option snapshots", err)
			return
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
