package trading

import (
	"context"
	"math"
	"sort"
	"time"

	"stocks/internal/shared"
)

// The compounding book (docs/trading.md 14 '장부 B의 규칙'): book B alone may reinvest what it earns
// (Config.Compound). Its money is its starting capital and everything it realized since, the
// distributions included, where every other book's is the capital limit alone. Each sleeve compounds on
// its own until the first trading day of a year, when the sleeves are set back to their weights of the
// account's equity (yearlyTransfers); a sleeve that gave up more won than it had sells down to it (fit).
// Its loss limits are fractions of its equity, not of the starting capital (Book.Equity).

// sleeveMoney is one sleeve's money in won: its capital (its weight of the starting capital, what it
// realized and what the yearly resets moved to it), and the cost and the value of its holdings. The
// capital less the cost is its won; below 0 it owes them until it sells.
type sleeveMoney struct {
	capital, cost, value float64
}

func (m sleeveMoney) won() float64    { return m.capital - m.cost }
func (m sleeveMoney) equity() float64 { return m.won() + m.value }

// spendable are the sleeves' capitals as they may be bought up to now: a sleeve that owes won keeps its
// own, which its sales are measured by, and the others wait for that part of theirs, so the account
// never buys with won a sale has yet to bring in.
func spendable(ms []sleeveMoney) []float64 {
	owed, have := 0.0, 0.0
	for _, m := range ms {
		owed += math.Max(0, -m.won())
		have += math.Max(0, m.won())
	}
	keep := 1.0
	if owed > 0 && have > 0 {
		keep = math.Max(0, 1-owed/have)
	}
	out := make([]float64, len(ms))
	for i, m := range ms {
		out[i] = m.capital
		if m.won() > 0 {
			out[i] = m.cost + m.won()*keep
		}
	}
	return out
}

// yearlyTransfers is the won each sleeve gets (or gives, below 0) to hold weights of equity again.
func yearlyTransfers(weights []float64, ms []sleeveMoney, equity float64) []float64 {
	out := make([]float64, len(ms))
	for i, m := range ms {
		out[i] = weights[i]*equity - m.equity()
	}
	return out
}

// newYear reports whether now's trading day is in a later year than last, a trading day.
func newYear(last string, now time.Time) bool {
	return len(last) >= 4 && tradingDay(now)[:4] > last[:4]
}

// decideOn is st's decision on s, fitted to the won a compounding sleeve has (fit).
func decideOn(st Strategy, s Snapshot) Decision {
	d := st.Decide(s)
	if s.Equity > 0 {
		return fit(s, d)
	}
	return d
}

// fit is d for a compounding sleeve whose holdings cost more than its capital by a share or more: it
// buys nothing and sells as many shares of its largest holding as bring that won in. A decision that
// sells already is left alone: its proceeds come first.
func fit(s Snapshot, d Decision) Decision {
	owed := s.sleeveCost() - s.Capital
	if owed <= 0 {
		return d
	}
	for _, t := range d.Targets {
		if t.Kind == TargetQuantity && t.Value < s.Holdings[t.Symbol] {
			return d
		}
	}
	symbols := make([]string, 0, len(s.Holdings))
	for symbol := range s.Holdings {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)
	largest, price, most := "", 0.0, 0.0
	for _, symbol := range symbols {
		if p, ok := s.wonPrice(symbol); ok && p*s.Holdings[symbol] > most {
			largest, price, most = symbol, p, p*s.Holdings[symbol]
		}
	}
	if largest == "" || owed < price {
		return d
	}
	held := s.Holdings[largest]
	d.Targets = []Target{{Symbol: largest, Kind: TargetQuantity, Value: math.Max(0, held-math.Ceil(owed/price)),
		Evidence: map[string]float64{"capital_krw": s.Capital, "cost_krw": s.sleeveCost(), "price_krw": price}}}
	return d
}

// compounded is a compounding book's money at one check: each sleeve's spendable capital and equity,
// and the account's.
type compounded struct {
	sleeves  map[string]sleeveMoney
	capitals map[string]float64 // spendable
	capital  float64
	equity   float64
}

// CompoundSnapshot is the part of a compounding book's money its sleeve's record keeps beyond the
// snapshot's capital: the sleeve's and the account's equity and the account's capital.
type CompoundSnapshot struct {
	Equity         float64 `json:"equity"`
	AccountEquity  float64 `json:"accountEquity"`
	AccountCapital float64 `json:"accountCapital"`
}

// compoundLimits are the limits of a sleeve of a compounding book: its spendable capital, and no
// drawdown of its own, as the book's drawdown is the account's alone.
func compoundLimits(limits Limits, capital float64) Limits {
	limits[LimitCapitalKRW], limits[LimitDrawdown] = capital, 1
	return limits
}

// accountLimits are account's limits with its capital compounded.
func accountLimits(account Limits, capital float64) Limits {
	out := make(Limits, len(account))
	for key, v := range account {
		out[key] = v
	}
	out[LimitCapitalKRW] = capital
	return out
}

// compound measures the money of a compounding book at mkt with the yearly resets booked so far. ok is
// false while a holding has no quote or rate, or the capital limit is unset.
func (e *Engine) compound(ctx context.Context, books map[string]*positions, mkt market, account Limits) (*compounded, string, bool, error) {
	start, set := account[LimitCapitalKRW]
	if !set {
		return nil, "", false, nil
	}
	moved, last, err := e.ledger.transfers(ctx)
	if err != nil {
		return nil, "", false, err
	}
	c := &compounded{sleeves: map[string]sleeveMoney{}, capitals: map[string]float64{}, capital: start, equity: start}
	weights := map[string]float64{}
	ids := e.sleeveOrder()
	for _, s := range e.cfg.Sleeves {
		weights[s.ID] = s.Weight
	}
	for _, id := range allSleeves(books) {
		if _, ok := weights[id]; !ok {
			ids = append(ids, id)
		}
	}
	ms := make([]sleeveMoney, len(ids))
	for i, id := range ids {
		m := sleeveMoney{capital: weights[id]*start + moved[id]}
		if p := books[id]; p != nil {
			for _, v := range p.realized {
				m.capital += v
				c.capital += v
				c.equity += v
			}
			for symbol, l := range p.lots {
				if l.qty == 0 {
					continue
				}
				q, ok := mkt.quotes[symbol]
				fx := wonPer(l.currency, mkt.usdkrw)
				if !ok || q.Price <= 0 || fx <= 0 {
					return nil, "", false, nil
				}
				m.cost += l.cost
				m.value += l.qty * q.Price * fx
			}
			c.equity += m.value - m.cost
		}
		ms[i], c.sleeves[id] = m, m
	}
	for i, capital := range spendable(ms) {
		c.capitals[ids[i]] = capital
	}
	return c, last, true, nil
}

// money is the compounding book's money for the check at now, the sleeves reset first on the first
// trading day of a year (once KRX's order window is open, so the reset is measured at that day's
// prices, and only while the book may buy what the reset asks for). Nil without ok: the book decides
// nothing this check.
func (e *Engine) money(ctx context.Context, now time.Time, halt Halt, books map[string]*positions, mkt market,
	account Limits) (*compounded, bool, error) {
	c, last, ok, err := e.compound(ctx, books, mkt, account)
	if err != nil || !ok {
		return nil, false, err
	}
	if last == "" && !e.started.IsZero() {
		last = tradingDay(e.started)
	}
	if w, open := OrderWindow("KR", now, account); halt != HaltActive || !open || !w.Contains(now) || !newYear(last, now) {
		return c, true, nil
	}
	ids := e.sleeveOrder()
	weights, ms := make([]float64, len(ids)), make([]sleeveMoney, len(ids))
	for i, s := range e.cfg.Sleeves {
		weights[i], ms[i] = s.Weight, c.sleeves[s.ID]
	}
	if err := e.ledger.recordTransfers(ctx, now, ids, yearlyTransfers(weights, ms, c.equity)); err != nil {
		return nil, false, err
	}
	c, _, ok, err = e.compound(ctx, books, mkt, account)
	return c, ok, err
}

// transfers is the won the yearly resets moved to each sleeve so far, and the trading day of the latest
// one ("" before the first).
func (l *Ledger) transfers(ctx context.Context) (map[string]float64, string, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT sleeve, amount, date FROM trading_transfers WHERE book = ? AND at >= ? ORDER BY date`,
		l.book, l.since.Load())
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out, last := map[string]float64{}, ""
	for rows.Next() {
		var sleeve string
		var amount float64
		if err := rows.Scan(&sleeve, &amount, &last); err != nil {
			return nil, "", err
		}
		out[sleeve] += amount
	}
	return out, last, rows.Err()
}

// recordTransfers writes the yearly reset of at, amounts by sleeve of ids, in one transaction.
func (l *Ledger) recordTransfers(ctx context.Context, at time.Time, ids []string, amounts []float64) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO trading_transfers (book, date, sleeve, amount, at) VALUES (?, ?, ?, ?, ?)`,
			l.book, tradingDay(at), id, amounts[i], at.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// firstDay is the trading day the ledger's round began, "" for a book's first.
func (l *Ledger) firstDay() string {
	since := l.since.Load()
	if since == 0 {
		return ""
	}
	return tradingDay(time.UnixMilli(since).In(shared.Seoul))
}
