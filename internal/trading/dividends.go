package trading

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"time"

	"stocks/internal/shared"
)

// Distributions (docs/trading.md 8 '분배금'): the ledger books each stored cash distribution of a
// symbol its sleeves held before the ex-date, once, net of the tax withheld, on the estimated pay date.
// The engine books them from the stored distributions (stock_dividends) and the ledger's fills; the
// paper broker's own record of its holdings is reconciled with what the ledger books.

const (
	// DividendTaxKR is the tax withheld from a KRX listing's distribution: the 14% dividend income tax
	// and the 1.4% local income tax on it (배당소득세 15.4%).
	DividendTaxKR = 0.154
	// DividendTaxUS is the US tax withheld from a US listing's dividend to a resident of Korea under
	// the tax treaty; Korea withholds nothing more.
	DividendTaxUS = 0.15
	// dividendPayLag is how many trading days of its market after the ex-date a distribution is
	// booked. A KRX ETF pays it within two business days after the record date, the trading day after
	// the ex-date (T+2): the third trading day after the ex-date. A US listing's record date is its
	// ex-date (T+1) and its pay date varies (often weeks later); the same lag books it early.
	dividendPayLag = 3
)

// DividendFunc reads the stored distributions of symbols whose ex-date is on or after from (a
// market-local YYYY-MM-DD), oldest first.
type DividendFunc func(ctx context.Context, symbols []string, from string) ([]Dividend, error)

// BookedDividend is one distribution booked to a sleeve (trade_dividends): the Shares the sleeve held
// before the ex-date, Amount per share in Currency, Rate the tax withheld, FX the won per unit it was
// booked at and Net the won left after the tax. PayDate is the trading day it counts on (its estimated
// pay date) and At when it was booked.
type BookedDividend struct {
	ID               int64
	Broker           Broker
	Sleeve           string
	Symbol           string
	Market, Currency string
	ExDate, PayDate  string
	Shares, Amount   float64
	Rate, FX, Net    float64
	At               time.Time
}

// gross is the won of the distribution before the tax.
func (d BookedDividend) gross() float64 { return d.Shares * d.Amount * d.FX }

// dividendTax is the tax withheld from a distribution of a listing of market.
func dividendTax(market string) float64 {
	if market == "US" {
		return DividendTaxUS
	}
	return DividendTaxKR
}

// marketOf is the market of a listing in currency: the ledger's KRW listings trade at KRX and its USD
// ones in New York (trade_intents holds the two together).
func marketOf(currency string) string {
	if currency == "USD" {
		return "US"
	}
	return "KR"
}

// payDate is the estimated pay date of a distribution of market with the ex-date exDate: the
// dividendPayLag-th trading day after it by the built-in holiday tables, a weekday of a year they do
// not list counting as one. It is "" for a market or date that does not parse.
func payDate(market, exDate string) string {
	loc := shared.MarketLocation(market)
	if loc == nil {
		return ""
	}
	d, err := time.ParseInLocation(shared.DateLayout, exDate, loc)
	if err != nil {
		return ""
	}
	for n := 0; n < dividendPayLag; {
		d = d.AddDate(0, 0, 1)
		day, listed := shared.TableDay(market, d)
		if day.Open || !listed && d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			n++
		}
	}
	return d.Format(shared.DateLayout)
}

// exCutoff is when the trading day of the ex-date exDate begins: the shares held then are the ones a
// distribution is paid on. The trading day holds that date's KRX session and the NYSE session of the
// same New York date, so a fill before it was in an earlier session of either market.
func exCutoff(exDate string) (time.Time, error) {
	d, err := time.ParseInLocation(shared.DateLayout, exDate, shared.Seoul)
	return d.Add(dayStartHour * time.Hour), err
}

// entitlement is one stored distribution due to a book: its market, currency, estimated pay date and
// cutoff, and the shares each sleeve held then (none of them 0).
type entitlement struct {
	d                Dividend
	market, currency string
	pay              string
	cutoff           time.Time
	shares           map[string]float64
}

// total is the shares all sleeves held together.
func (en entitlement) total() float64 {
	sum := 0.0
	for _, q := range en.shares {
		sum += q
	}
	return sum
}

// entitlements are the stored distributions of the symbols the ledger's fills ever held that are due
// by now (their estimated pay date has come) and that a sleeve held shares of before the ex-date. A
// failed read of the stored distributions is logged and leaves none.
func (e *Engine) entitlements(ctx context.Context, now time.Time) ([]entitlement, error) {
	if e.cfg.Dividends == nil {
		return nil, nil
	}
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil || len(fills) == 0 {
		return nil, err
	}
	splits, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return nil, err
	}
	currency := map[string]string{}
	first := fills[0].at
	for _, f := range fills {
		currency[f.symbol] = f.currency
		if f.at.Before(first) {
			first = f.at
		}
	}
	symbols := make([]string, 0, len(currency))
	for s := range currency {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)
	stored, err := e.cfg.Dividends(ctx, symbols, tradingDay(first))
	if err != nil {
		log.Printf("trading: book %s: stored distributions: %v", e.ledger.book, err)
		return nil, nil
	}
	today := tradingDay(now)
	var out []entitlement
	for _, d := range stored {
		cur, ok := currency[d.Symbol]
		if !ok || !(d.Amount > 0) {
			continue
		}
		market := marketOf(cur)
		pay := payDate(market, d.Date)
		cutoff, err := exCutoff(d.Date)
		if pay == "" || err != nil || pay > today {
			continue
		}
		var before []fill
		for _, f := range fills {
			if f.symbol == d.Symbol && f.at.Before(cutoff) {
				before = append(before, f)
			}
		}
		shares := map[string]float64{}
		for sleeve, p := range replay(before, nil, splitsBySymbol(splits, dayBefore(d.Date))) {
			if q := p.held(d.Symbol); q > 0 {
				shares[sleeve] = q
			}
		}
		// The stored amount is per share of today; the shares are those of the ex-date.
		for _, s := range splits {
			if s.Symbol == d.Symbol && s.Effective > d.Date {
				d.Amount *= s.ratio()
			}
		}
		if len(shares) > 0 {
			out = append(out, entitlement{d: d, market: market, currency: cur, pay: pay, cutoff: cutoff, shares: shares})
		}
	}
	return out, nil
}

// pastHoldings is a broker that knows what it held at a past time: the paper broker. The ledger's
// distributions are reconciled with it.
type pastHoldings interface {
	HoldingsAt(ctx context.Context, at time.Time) ([]Holding, error)
}

// dividendsAgree reports whether the broker held, before the ex-date of each of ents, at least the
// shares the ledger's sleeves held together then (docs/trading.md 8 '재시작 때 복구'): a broker that
// cannot say agrees.
func (e *Engine) dividendsAgree(ctx context.Context, ents []entitlement) (bool, error) {
	past, ok := e.broker.(pastHoldings)
	if !ok {
		return true, nil
	}
	for _, en := range ents {
		held, err := past.HoldingsAt(ctx, en.cutoff)
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(held, func(h Holding) bool { return h.Symbol == en.d.Symbol })
		if i < 0 || held[i].Quantity < en.total() {
			log.Printf("trading: book %s: the %s broker held fewer shares before an ex-date than the ledger books",
				e.ledger.book, e.name)
			return false, nil
		}
	}
	return true, nil
}

// payDividends books, at most every inputsEvery, the distributions due by now (entitlements) that are
// not booked yet: to each sleeve on the shares it held before the ex-date, net of the market's tax, in
// won at usdkrw (a dollar distribution waits for a rate, and one of a symbol that waits for a split for it). The broker must have held those shares
// (dividendsAgree); one that did not is a mismatch, which halts as a reconciliation does, and nothing
// is booked. It reports false on a mismatch.
func (e *Engine) payDividends(ctx context.Context, now time.Time, usdkrw float64) (bool, error) {
	if e.cfg.Dividends == nil || !e.dividendsAt.IsZero() && now.Sub(e.dividendsAt) < inputsEvery && !now.Before(e.dividendsAt) {
		return true, nil
	}
	e.dividendsAt = now
	ents, err := e.entitlements(ctx, now)
	if err != nil || len(ents) == 0 {
		return true, err
	}
	booked, err := e.ledger.dividends(ctx, e.name, "")
	if err != nil {
		return false, err
	}
	type key struct{ sleeve, symbol, exDate string }
	done := map[key]bool{}
	for _, d := range booked {
		done[key{d.Sleeve, d.Symbol, d.ExDate}] = true
	}
	var due []entitlement
	for _, en := range ents {
		if e.waitsOnSplit(en.d.Symbol) {
			// The stored amount may be one of a split's new shares, which the ledger does not count yet.
			continue
		}
		for sleeve := range en.shares {
			if !done[key{sleeve, en.d.Symbol, en.d.Date}] {
				due = append(due, en)
				break
			}
		}
	}
	if len(due) == 0 {
		return true, nil
	}
	if agree, err := e.dividendsAgree(ctx, due); err != nil || !agree {
		if err != nil {
			return false, err
		}
		e.reconciled.Store(false)
		e.mismatched(now)
		return false, e.autoHalt(ctx, now, TriggerMismatch)
	}
	var rows []BookedDividend
	for _, en := range due {
		fx := wonPer(en.currency, usdkrw)
		if !(fx > 0) && e.cfg.USDKRW != nil {
			if rate, err := e.cfg.USDKRW(ctx); err == nil && rate > 0 {
				usdkrw, fx = rate, rate
			}
		}
		if !(fx > 0) {
			continue
		}
		rate := dividendTax(en.market)
		for _, sleeve := range slices.Sorted(maps.Keys(en.shares)) {
			if done[key{sleeve, en.d.Symbol, en.d.Date}] {
				continue
			}
			shares := en.shares[sleeve]
			rows = append(rows, BookedDividend{Broker: e.name, Sleeve: sleeve, Symbol: en.d.Symbol, Market: en.market,
				Currency: en.currency, ExDate: en.d.Date, PayDate: en.pay, Shares: shares, Amount: en.d.Amount, Rate: rate, FX: fx,
				Net: shares * en.d.Amount * (1 - rate) * fx, At: now})
		}
	}
	n, err := e.ledger.bookDividends(ctx, rows)
	if n > 0 {
		log.Printf("trading: book %s: %d distributions booked", e.ledger.book, n)
	}
	return err == nil, err
}

const dividendColumns = `id, broker, sleeve, symbol, market, currency, ex_date, pay_date, shares, amount, rate, fx, net, at`

// bookDividends writes ds, each the first time its sleeve, symbol and ex-date come, in one
// transaction, and returns how many it wrote: one already booked stays as it was.
func (l *Ledger) bookDividends(ctx context.Context, ds []BookedDividend) (int, error) {
	if len(ds) == 0 {
		return 0, nil
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, d := range ds {
		res, err := tx.ExecContext(ctx, `INSERT INTO trade_dividends (book, broker, sleeve, symbol, market, currency, ex_date,
				pay_date, shares, amount, rate, fx, net, at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (book, broker, sleeve, symbol, ex_date) DO NOTHING`,
			l.book, d.Broker, d.Sleeve, d.Symbol, d.Market, d.Currency, d.ExDate, d.PayDate, d.Shares, d.Amount, d.Rate, d.FX, d.Net,
			d.At.UnixMilli())
		if err != nil {
			return 0, fmt.Errorf("book a distribution: %w", err)
		}
		added, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		n += int(added)
	}
	return n, tx.Commit()
}

// dividends reads broker's booked distributions in the order they were booked; with where, only the
// ones it picks (an SQL condition on the columns, its arguments in args).
func (l *Ledger) dividends(ctx context.Context, broker Broker, where string, args ...any) ([]BookedDividend, error) {
	if where == "" {
		where = "1"
	}
	rows, err := l.db.QueryContext(ctx, `SELECT `+dividendColumns+` FROM trade_dividends WHERE book = ? AND broker = ? AND at >= ? AND `+
		where+` ORDER BY id`, append([]any{l.book, broker, l.since.Load()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookedDividend
	for rows.Next() {
		var d BookedDividend
		var at int64
		if err := rows.Scan(&d.ID, &d.Broker, &d.Sleeve, &d.Symbol, &d.Market, &d.Currency, &d.ExDate, &d.PayDate, &d.Shares,
			&d.Amount, &d.Rate, &d.FX, &d.Net, &at); err != nil {
			return nil, err
		}
		d.At = time.UnixMilli(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

// dividendsBetween reads broker's distributions booked in [from, to), newest first.
func (l *Ledger) dividendsBetween(ctx context.Context, broker Broker, from, to time.Time) ([]BookedDividend, error) {
	out, err := l.dividends(ctx, broker, `at >= ? AND at < ?`, from.UnixMilli(), to.UnixMilli())
	slices.Reverse(out)
	return out, err
}

// books are each sleeve's holdings and profit at broker, replayed from the ledger's fills with the
// distributions and splits it booked, by sleeve, and the fills.
func (l *Ledger) books(ctx context.Context, broker Broker) (map[string]*positions, []fill, error) {
	return l.booksTo(ctx, broker, allDays)
}

// booksTo is books with the shares as they were on the trading day to: without the splits after it.
func (l *Ledger) booksTo(ctx context.Context, broker Broker, to string) (map[string]*positions, []fill, error) {
	fills, err := l.fills(ctx, broker)
	if err != nil {
		return nil, nil, fmt.Errorf("fills: %w", err)
	}
	ds, err := l.dividends(ctx, broker, "")
	if err != nil {
		return nil, nil, fmt.Errorf("distributions: %w", err)
	}
	splits, err := readSplits(ctx, l.db)
	if err != nil {
		return nil, nil, fmt.Errorf("splits: %w", err)
	}
	return replay(fills, ds, splitsBySymbol(splits, to)), fills, nil
}

// HoldingsAt are the paper orders filled before at replayed in fill order, by symbol: what the paper
// account held then.
func (p *PaperBroker) HoldingsAt(ctx context.Context, at time.Time) ([]Holding, error) {
	return p.holdings(ctx, p.db, tradingDay(at.Add(-time.Millisecond)), `AND filled_at < ?`, at.UnixMilli())
}

var _ pastHoldings = (*PaperBroker)(nil)
