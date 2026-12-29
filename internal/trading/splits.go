package trading

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"stocks/internal/shared"
)

// Splits and reverse splits (docs/trading.md 8 '액면분할과 병합'). The orders and fills of the ledger stay
// as they were; the shares and the average price are computed with the splits booked in trade_splits, so
// a split alone moves no profit, weight or loss limit. The engine books a stored split (stock_splits) of a
// symbol it held once the prices agree with it. While a holding looks split and the data is missing,
// disagrees with the prices, or the broker counts other shares, no order of the symbol goes out, and a
// holding whose price jumped by a split's ratio is valued at its price before the jump.

const (
	// splitGap is the smallest move between two trading days taken for a split without data: KRX moves a
	// listing at most 30% a day, so 1/0.7 is still a trade.
	splitGap = 1.43
	// splitNear is how far, in log terms, such a move may be off a split's ratio.
	splitNear = 0.1
	// splitSlack is how far, in log terms, the price may have moved beside a split's ratio for the price
	// alone to confirm it. A ratio within it (a stock dividend) cannot be told from a day's move: it is
	// taken from the data once the symbol has traded.
	splitSlack = 0.2
	// splitTwin is how many days apart two stored splits of one ratio are still the same split.
	splitTwin = 7
	// splitCost is how far, in log terms, the broker's average price may be off the ledger's divided by a
	// split's ratio: a part of a share paid in cash moves it.
	splitCost = 0.25
	// splitStale is how many days old the latest price of an earlier trading day may be for a jump from it
	// to be one overnight. After a longer gap (the server was down) only the data tells.
	splitStale = 7
	// splitTail is how long after its last fill a symbol no longer held is still collected: a broker stop
	// may have sold it on the day of its split.
	splitTail = 7 * 24 * time.Hour
	// splitCredit is how long after a split the broker's count of the shares before it is taken for shares
	// not credited yet (a KRX stock dividend arrives months after its ex-date).
	splitCredit = 365 * 24 * time.Hour
	// The stored splits of the holdings are fetched splitAhead before their market's order session opens
	// and again splitAfter it opened.
	splitAhead = 30 * time.Minute
	splitAfter = 10 * time.Minute
)

// splitRatios are the ratios a jump of the price is taken for; their inverses are reverse splits.
var splitRatios = []float64{1.5, 2, 2.5, 3, 4, 5, 6, 7, 8, 10, 12, 15, 20, 25, 30, 40, 50, 100}

// FlagSplit is no market flag: the status names with it a symbol whose orders wait for a split to be
// told (Engine.watchSplits).
const FlagSplit = "split"

// Split is one stored split or reverse split: from its market-local ex-date on, Denominator shares of
// Symbol are Numerator shares.
type Split struct {
	Symbol                 string
	Date                   string
	Numerator, Denominator float64
}

func (s Split) ratio() float64 { return s.Numerator / s.Denominator }

// small reports whether s's ratio is within a day's move of the price.
func (s Split) small() bool { return math.Abs(math.Log(s.ratio())) <= splitSlack }

// SplitFunc reads the stored splits of symbols whose ex-date is on or after from, oldest first.
type SplitFunc func(ctx context.Context, symbols []string, from string) ([]Split, error)

// AdjustedFunc reads the stored daily closes of symbol from from on, oldest first, as the two sources
// adjust them for splits.
type AdjustedFunc func(ctx context.Context, symbol, from string) (toss, yahoo []Close, err error)

// BookedSplit is a split the ledger counts (trade_splits): Split with Date its ex-date as stored, from the
// trading day Effective on. Price is a trade after it, FX the won per unit then, read at PricedAt.
type BookedSplit struct {
	Split
	ID        int64
	Effective string
	Price, FX float64
	PricedAt  time.Time
}

// readSplits reads the booked splits, the newest row of each symbol and ex-date, by effective day.
func readSplits(ctx context.Context, q queryer) ([]BookedSplit, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, symbol, ex_date, effective, numerator, denominator, price, fx, priced_at
		FROM trade_splits WHERE id IN (SELECT max(id) FROM trade_splits GROUP BY symbol, ex_date) ORDER BY effective, ex_date`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookedSplit
	for rows.Next() {
		var s BookedSplit
		var priced int64
		if err := rows.Scan(&s.ID, &s.Symbol, &s.Date, &s.Effective, &s.Numerator, &s.Denominator, &s.Price, &s.FX, &priced); err != nil {
			return nil, err
		}
		s.PricedAt = time.UnixMilli(priced)
		out = append(out, s)
	}
	return out, rows.Err()
}

// splitsBySymbol is splits in effect by the trading day to, by symbol, in their order.
func splitsBySymbol(splits []BookedSplit, to string) map[string][]BookedSplit {
	if len(splits) == 0 {
		return nil
	}
	out := map[string][]BookedSplit{}
	for _, s := range splits {
		if s.Effective <= to {
			out[s.Symbol] = append(out[s.Symbol], s)
		}
	}
	return out
}

// split brings l, the lot of symbol, to its shares on the trading day day. A split leaves its cost; the
// part of a share left over is sold at the price the split was booked at, as brokers pay it in cash.
func (p *positions) split(symbol string, l *lot, day string) {
	list := p.splits[symbol]
	for ; l.splits < len(list) && list[l.splits].Effective <= day; l.splits++ {
		if l.qty <= 0 {
			continue
		}
		s := list[l.splits]
		shares := l.qty * s.Numerator / s.Denominator
		whole := math.Floor(shares + 1e-9)
		if l.qty = whole; shares-whole > 1e-9 {
			l.qty = shares
			p.sell(symbol, l, shares-whole, s.Price*s.FX, s.Effective)
			if l.qty = whole; whole == 0 {
				l.cost, l.local = 0, 0
			}
		}
	}
}

// errOversold is a split under which a sleeve would have sold more shares than it held.
var errOversold = errors.New("trading: the ledger sold more shares than the split leaves")

// bookSplits appends rows, booked at at, in one transaction. A split the fills of a book contradict is
// errOversold, and nothing is written.
func (l *Ledger) bookSplits(ctx context.Context, rows []BookedSplit, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, s := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO trade_splits (symbol, ex_date, effective, numerator, denominator, price, fx,
				priced_at, at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, s.Symbol, s.Date, s.Effective, s.Numerator, s.Denominator, s.Price, s.FX,
			s.PricedAt.UnixMilli(), at.UnixMilli()); err != nil {
			return errors.Join(fmt.Errorf("book a split: %w", err), tx.Rollback())
		}
	}
	booked, err := readSplits(ctx, tx)
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	splits := splitsBySymbol(booked, allDays)
	for _, book := range []BookID{BookA, BookB} {
		for _, broker := range []Broker{BrokerPaper, BrokerToss} {
			fills, err := NewBookLedger(l.db, book).fillsOf(ctx, tx, broker)
			if err != nil {
				return errors.Join(err, tx.Rollback())
			}
			for _, p := range replay(fills, nil, splits) {
				for _, s := range rows {
					if p.oversold[s.Symbol] {
						return errors.Join(errOversold, tx.Rollback())
					}
				}
			}
		}
	}
	return tx.Commit()
}

// dayBefore and dayAfter are the dates around date (YYYY-MM-DD).
func dayBefore(date string) string { return addDays(date, -1) }
func dayAfter(date string) string  { return addDays(date, 1) }

func addDays(date string, n int) string {
	d, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return date
	}
	return d.AddDate(0, 0, n).Format(shared.DateLayout)
}

// sameSplit reports whether a and b, stored splits of one symbol, are splitTwin days apart at most: one
// split under two dates, or its ratio corrected.
func sameSplit(a, b Split) bool {
	return a.Date <= addDays(b.Date, splitTwin) && b.Date <= addDays(a.Date, splitTwin)
}

func sameRatio(a, b Split) bool { return math.Abs(math.Log(a.ratio()/b.ratio())) < 1e-6 }

// off is how far, in log terms, price is from ref once a split of ratio lies between them.
func off(price, ratio, ref float64) float64 { return math.Abs(math.Log(price * ratio / ref)) }

// nearRatio is the split ratio (of splitRatios or their inverses) within of the factor f in log terms.
func nearRatio(f, within float64) (float64, bool) {
	for _, r := range splitRatios {
		if math.Abs(math.Log(f/r)) <= within {
			return r, true
		}
		if math.Abs(math.Log(f*r)) <= within {
			return 1 / r, true
		}
	}
	return 1, false
}

// Why a symbol's orders wait for a split.
const (
	splitWaits    = "waiting"  // the data is there, the symbol has not traded on its new shares yet
	splitMissing  = "missing"  // the price jumped by a split's ratio without data
	splitMismatch = "mismatch" // the data disagrees with the prices or the ledger
	splitBroker   = "broker"   // the broker counts other shares than the ledger
)

// splitWatch is what the engine keeps of its symbols' splits between checks.
type splitWatch struct {
	holds    map[string]string    // symbols whose orders wait, and why
	raw      map[string]Quote     // the quotes of the holdings valued at an earlier price
	settled  map[string]string    // the trading day a symbol's price was last found to be no split's
	cut      map[string]time.Time // when a symbol's newest split began: a stop placed before it is stale
	booked   int64                // the newest booked split this engine has counted
	started  bool                 // booked was read since the start
	asked    map[string]time.Time // when a held symbol's data was last asked for
	rounds   map[string]string    // the market's fetch around its open that was last asked for
	broker   map[string]bool      // the symbols of splitBroker, as the holdings were last compared
	brokerAt time.Time            // when they were compared; zero asks for a comparison
	awaited  map[string]float64   // the ratio of a symbol's stored splits that are not booked yet
	followed atomic.Pointer[[]string]
}

// splitCheck is one symbol at one check.
type splitCheck struct {
	now     time.Time
	today   string
	symbol  string
	market  string
	fx      float64 // won per unit of its currency, 0 when unknown
	held    float64
	fills   []fill
	booked  []BookedSplit
	stored  []Split
	quote   Quote
	quoted  bool
	awaits  float64       // the ratio of the stored splits not taken yet, 0 for none
	accepts []BookedSplit // the stored splits the prices agree with, to be booked
}

// splitMark is a price of a symbol the ledger knows and the trading day it is of.
type splitMark struct {
	day   string
	price float64
}

// mark is the symbol's latest price before the trading day before on the shares of booked: the close
// of a day's snapshot, a fill, or the trade its newest split was booked at. ok is false without any.
func (e *Engine) mark(ctx context.Context, c *splitCheck, before string, booked []BookedSplit) (m splitMark, ok bool, err error) {
	var newest BookedSplit
	for _, s := range booked {
		if tradingDay(s.PricedAt) <= before && !s.PricedAt.Before(newest.PricedAt) {
			newest = s
		}
	}
	// A snapshot written before the split was booked is of either count of the shares: only later ones tell.
	from := e.ledger.firstDay()
	if newest.Price > 0 {
		m, ok = splitMark{tradingDay(newest.PricedAt), newest.Price}, true
		from = max(from, m.day)
	}
	for _, f := range c.fills {
		if f.day < before && f.day >= from {
			m, ok = splitMark{f.day, f.price}, true
		}
	}
	day, price, found, err := e.ledger.closeBefore(ctx, e.name, c.symbol, from, before)
	if err != nil {
		return m, false, err
	}
	if found && day >= m.day {
		m, ok = splitMark{day, price}, true
	}
	for _, s := range booked {
		if s.Effective > m.day && s.ID != newest.ID {
			m.price /= s.ratio()
		}
	}
	return m, ok, nil
}

// closeBefore is broker's newest snapshot close of symbol from the trading day from to the one before
// before, and its day.
func (l *Ledger) closeBefore(ctx context.Context, broker Broker, symbol, from, before string) (day string, price float64, ok bool, err error) {
	rows, err := l.db.QueryContext(ctx, `SELECT date, close FROM trade_positions_daily
		WHERE book = ? AND broker = ? AND symbol = ? AND date >= ? AND date < ? ORDER BY date DESC LIMIT 1`,
		l.book, broker, symbol, from, before)
	if err != nil {
		return "", 0, false, err
	}
	defer rows.Close()
	if rows.Next() {
		ok = true
		err = rows.Scan(&day, &price)
	}
	return day, price, ok, errors.Join(err, rows.Err())
}

// traded reports whether the symbol has traded since its market opened on date.
func (c *splitCheck) traded(date string) bool {
	loc := shared.MarketLocation(c.market)
	day, err := time.ParseInLocation(shared.DateLayout, date, loc)
	if err != nil || !c.quoted {
		return false
	}
	if s, ok := OrderSession(c.market, day.Add(12*time.Hour)); ok {
		return !c.quote.At.Before(s.Open)
	}
	return !c.quote.At.Before(day)
}

// heldBefore is the shares of the symbol all sleeves held when the trading day date began.
func (c *splitCheck) heldBefore(date string) float64 {
	var before []fill
	for _, f := range c.fills {
		if f.day < date {
			before = append(before, f)
		}
	}
	return heldBy(replay(before, nil, splitsBySymbol(c.booked, dayBefore(date))), c.symbol)
}

func heldBy(books map[string]*positions, symbol string) float64 {
	sum := 0.0
	for _, p := range books {
		sum += p.held(symbol)
	}
	return sum
}

// uncounted are the stored splits in effect by today that the ledger should count and does not, oldest
// first: ones of shares it held. One of the ratio and about the date of another is that split again (its
// date moved, or it came twice). mismatch is set when a booked split's ratio is
// corrected and the prices do not tell for it.
func (e *Engine) uncounted(ctx context.Context, c *splitCheck) (out []Split, mismatch bool, err error) {
next:
	for _, s := range c.stored {
		if s.Date > c.today || !(s.Numerator > 0) || !(s.Denominator > 0) || math.Abs(math.Log(s.ratio())) < 1e-6 {
			continue
		}
		for _, b := range c.booked {
			if !sameSplit(s, b.Split) {
				continue
			}
			switch {
			case sameRatio(s, b.Split):
				continue next
			case !slices.ContainsFunc(c.stored, func(x Split) bool { return x.Date == b.Date && sameRatio(x, b.Split) }):
				ok, err := e.corrected(ctx, c, s, b)
				if err != nil {
					return nil, false, err
				}
				mismatch = mismatch || !ok
				continue next
			}
		}
		for _, p := range out {
			if sameSplit(s, p) && sameRatio(s, p) {
				continue next
			}
		}
		if c.heldBefore(s.Date) > 0 {
			out = append(out, s)
		}
	}
	return out, mismatch, nil
}

// corrected takes b's ratio corrected to s's into c.accepts when the price b was booked at fits it better,
// or the two are too close to tell. ok is false when that price speaks for b.
func (e *Engine) corrected(ctx context.Context, c *splitCheck, s Split, b BookedSplit) (bool, error) {
	others := slices.DeleteFunc(slices.Clone(c.booked), func(x BookedSplit) bool { return x.ID == b.ID })
	ref, ok, err := e.mark(ctx, c, min(s.Date, b.Date), others)
	if err != nil || !ok {
		return false, err
	}
	if off(b.Price, s.ratio(), ref.price) >= off(b.Price, b.ratio(), ref.price) && math.Abs(math.Log(s.ratio()/b.ratio())) > splitSlack {
		return false, nil
	}
	b.Numerator, b.Denominator = s.Numerator, s.Denominator
	c.accepts = append(c.accepts, b)
	return true, nil
}

// judge decides c's stored splits against the prices: the ones they agree with go to c.accepts. hold is
// why its orders wait for the others, "" when none is left.
func (e *Engine) judge(ctx context.Context, c *splitCheck) (hold string, err error) {
	list, mismatch, err := e.uncounted(ctx, c)
	if mismatch {
		hold = splitMismatch
	}
	if err != nil || len(list) == 0 {
		return hold, err
	}
	ref, ok, err := e.mark(ctx, c, list[0].Date, c.booked)
	if err != nil {
		return "", err
	}
	// ratios[n] is the ratio of the first n splits together.
	ratios := []float64{1}
	for _, s := range list {
		ratios = append(ratios, ratios[len(ratios)-1]*s.ratio())
	}
	c.awaits = ratios[len(list)]
	if !ok || !(c.fx > 0) {
		return splitWaits, nil
	}
	// told reports whether the price is that of a symbol after the first n splits. One of a small ratio
	// moves it less than a day may: it has to have traded since.
	told := func(n int) bool {
		if !c.quoted || off(c.quote.Price, ratios[n], ref.price) > splitSlack {
			return false
		}
		return list[n-1].small() && c.traded(list[n-1].Date) ||
			!list[n-1].small() && off(c.quote.Price, ratios[n], ref.price) < off(c.quote.Price, ratios[n-1], ref.price)
	}
	taken := 0
	for n := 1; n <= len(list); n++ {
		if told(n) && (taken == 0 || list[n-1].small() ||
			off(c.quote.Price, ratios[n], ref.price) < off(c.quote.Price, ratios[taken], ref.price)) {
			taken = n
		}
	}
	// A price that has moved since does not tell: the broker's own adjusted closes may.
	for n := len(list); n > 0 && taken == 0; n-- {
		if c.quoted && !c.traded(list[n-1].Date) {
			continue
		}
		agree, err := e.candlesAgree(ctx, c.symbol, ref, ratios[n])
		if err != nil {
			return "", err
		}
		if agree {
			taken = n
		}
	}
	price := c.quote.Price
	if !c.quoted {
		price = ref.price / ratios[taken]
	}
	for i, s := range list[:taken] {
		b := BookedSplit{Split: s, Effective: s.Date, FX: c.fx, PricedAt: c.now, Price: price * ratios[taken] / ratios[i+1]}
		if taken == 1 {
			if b.Effective, err = e.effective(ctx, c, s, ref); err != nil {
				return "", err
			}
		}
		c.accepts = append(c.accepts, b)
	}
	switch {
	case taken == len(list):
		return hold, nil
	case !c.traded(list[taken].Date):
		return splitWaits, nil
	}
	return splitMismatch, nil
}

// effective is the trading day s counts from: its ex-date, or the day after the last one from it on whose
// price was still that of the shares before it, when the data dates the split early or KRX halted the
// symbol past the date. A fill since at a price of the new shares keeps the ex-date.
func (e *Engine) effective(ctx context.Context, c *splitCheck, s Split, ref splitMark) (string, error) {
	last, ok, err := e.mark(ctx, c, c.today, c.booked)
	old := func(price float64) bool { return off(price, 1, ref.price) < off(price, s.ratio(), ref.price) }
	if err != nil || !ok || s.small() || last.day < s.Date || !old(last.price) {
		return s.Date, err
	}
	for _, f := range c.fills {
		if f.day >= s.Date && !old(f.price) {
			return s.Date, nil
		}
	}
	return dayAfter(last.day), nil
}

// candlesAgree reports whether the broker's stored closes, which it adjusts for splits, have the close of
// ref's day ratio times lower than the ledger saw it then.
func (e *Engine) candlesAgree(ctx context.Context, symbol string, ref splitMark, ratio float64) (bool, error) {
	if e.cfg.Adjusted == nil {
		return false, nil
	}
	toss, _, err := e.cfg.Adjusted(ctx, symbol, addDays(ref.day, -splitTwin))
	if err != nil {
		return false, err
	}
	i, _ := slices.BinarySearchFunc(toss, dayAfter(ref.day), func(k Close, day string) int { return strings.Compare(k.Date, day) })
	if i == 0 || !(toss[i-1].Close > 0) {
		return false, nil
	}
	d := off(toss[i-1].Close, ratio, ref.price)
	return d <= splitNear && d < off(toss[i-1].Close, 1, ref.price), nil
}

// moved reports whether a jump of the symbol's price from ref was a trade's and no split: both sources
// have closes since, and still have the jump in the series they adjust for splits.
func (e *Engine) moved(ctx context.Context, symbol string, ref splitMark, price float64) (bool, error) {
	if e.cfg.Adjusted == nil {
		return false, nil
	}
	toss, yahoo, err := e.cfg.Adjusted(ctx, symbol, addDays(ref.day, -2*splitTwin))
	if err != nil {
		return false, err
	}
	jumps := func(closes []Close) bool {
		for i := 1; i < len(closes); i++ {
			a, b := closes[i-1].Close, closes[i].Close
			if a > 0 && b > 0 && off(a, 1, ref.price) <= splitNear && off(b, 1, a) >= math.Log(splitGap) && (b > a) == (price > ref.price) {
				return true
			}
		}
		return false
	}
	return jumps(toss) && jumps(yahoo), nil
}

// jumped reports whether c's holding trades a split's ratio away from its latest price of an earlier
// trading day, which it returns, and nothing tells that it was a trade. A price seen in today's session
// short of such a jump settles the day: a split shows at the open, a fall within a session is a fall.
func (e *Engine) jumped(ctx context.Context, c *splitCheck, latched bool) (splitMark, bool, error) {
	w := &e.splits
	if !c.quoted || c.held <= 0 || w.settled[c.symbol] == c.today {
		return splitMark{}, false, nil
	}
	ref, ok, err := e.mark(ctx, c, c.today, c.booked)
	if err != nil || !ok || ref.day < addDays(c.today, -splitStale) {
		return ref, false, err
	}
	if off(c.quote.Price, 1, ref.price) <= math.Log(splitGap) {
		if s, ok := OrderSession(c.market, c.now); ok && !c.now.Before(s.Open) && !c.quote.At.Before(s.Open) {
			w.settled[c.symbol] = c.today
		}
		return ref, false, nil
	}
	if _, like := nearRatio(ref.price/c.quote.Price, splitNear); !like && !latched {
		return ref, false, nil
	}
	real, err := e.moved(ctx, c.symbol, ref, c.quote.Price)
	if real {
		w.settled[c.symbol] = c.today
	}
	return ref, !real && err == nil, err
}

// watchSplits keeps the ledger's shares in step with splits (docs/trading.md 8 '액면분할과 병합'), before
// anything is filled, compared or decided on mkt: it books the stored splits the prices agree with, holds
// the orders of a symbol whose split it cannot tell (splitWatch.holds) and values a holding whose price
// jumped by a split's ratio at its price before the jump: the quote in mkt is replaced, the one read is
// kept in raw. It asks for the data of the symbols held around their market's open, and of the ones in
// doubt every inputsEvery.
func (e *Engine) watchSplits(ctx context.Context, now time.Time, mkt market) error {
	w := &e.splits
	doubted := w.raw
	w.raw = nil
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return err
	}
	booked, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return err
	}
	bySymbol := map[string][]fill{}
	for _, f := range fills {
		bySymbol[f.symbol] = append(bySymbol[f.symbol], f)
	}
	symbols := slices.Sorted(maps.Keys(bySymbol))
	var stored []Split
	if e.cfg.Splits != nil && len(symbols) > 0 {
		if stored, err = e.cfg.Splits(ctx, symbols, fills[0].day); err != nil {
			log.Printf("trading: book %s: stored splits: %v", e.ledger.book, err)
			stored = nil
		}
	}
	books := replay(fills, nil, splitsBySymbol(booked, allDays))
	holds, cut, awaited := map[string]string{}, map[string]time.Time{}, map[string]float64{}
	accepted := false
	var follow []string
	for _, symbol := range symbols {
		own := bySymbol[symbol]
		currency := own[0].currency
		c := &splitCheck{now: now, today: tradingDay(now), symbol: symbol, market: marketOf(currency), fx: wonPer(currency, mkt.usdkrw),
			held: heldBy(books, symbol), fills: own}
		c.quote, c.quoted = mkt.quotes[symbol]
		c.quoted = c.quoted && c.quote.Price > 0
		c.booked = slices.DeleteFunc(slices.Clone(booked), func(s BookedSplit) bool { return s.Symbol != symbol })
		for _, s := range stored {
			if s.Symbol == symbol {
				c.stored = append(c.stored, s)
			}
		}
		if c.held > 0 || now.Sub(own[len(own)-1].at) < splitTail {
			follow = append(follow, symbol)
		}
		hold, err := e.judge(ctx, c)
		if err != nil {
			return err
		}
		if len(c.accepts) > 0 {
			switch err := e.ledger.bookSplits(ctx, c.accepts, now); {
			case errors.Is(err, errOversold):
				hold = splitMismatch
			case err != nil:
				return err
			default:
				accepted = true
				if hold != "" {
					holds[symbol] = hold
				}
				continue
			}
		}
		_, latched := doubted[symbol]
		ref, jumped, err := e.jumped(ctx, c, latched)
		if err != nil {
			return err
		}
		if jumped {
			if hold == "" {
				hold = splitMissing
			}
			if w.raw == nil {
				w.raw = map[string]Quote{}
			}
			w.raw[symbol] = c.quote
			c.quote.Price = ref.price
			mkt.quotes[symbol] = c.quote
		}
		if hold != "" {
			holds[symbol] = hold
			if c.awaits != 0 {
				awaited[symbol] = c.awaits
			}
		}
		if hold == splitWaits {
			for _, s := range c.stored {
				if s.Date <= c.today {
					cut[symbol], _ = exCutoff(s.Date)
				}
			}
		}
	}
	w.awaited = awaited
	w.followed.Store(&follow)
	if accepted {
		if booked, err = readSplits(ctx, e.ledger.db); err != nil {
			return err
		}
	}
	for _, s := range booked {
		if at, err := exCutoff(s.Effective); err == nil && at.After(cut[s.Symbol]) {
			cut[s.Symbol] = at
		}
	}
	w.cut = cut
	if err := e.countSplits(ctx, now, booked, fills); err != nil {
		return err
	}
	for symbol := range w.broker {
		if holds[symbol] == "" {
			holds[symbol] = splitBroker
		}
	}
	e.holdSplits(now, holds, booked)
	e.askSplits(now, follow, bySymbol)
	return nil
}

// countSplits takes the booked splits this engine has not counted yet into what it keeps in shares (the
// pins of adjust.go) and in prices (the strategies' inputs are read again), alerts them, and compares the
// broker's shares of split symbols: at once after a new split and every inputsEvery while they differ.
func (e *Engine) countSplits(ctx context.Context, now time.Time, booked []BookedSplit, fills []fill) error {
	w := &e.splits
	latest := w.booked
	for _, s := range booked {
		latest = max(latest, s.ID)
		if !w.started || s.ID <= w.booked {
			continue
		}
		for key, pin := range e.pins {
			switch {
			case key.symbol != s.Symbol:
			case s.PricedAt.Equal(now):
				pin.base = math.Floor(pin.base*s.ratio() + 1e-9)
				e.pins[key] = pin
			default:
				// A corrected ratio: the base is taken anew from the holding.
				delete(e.pins, key)
			}
		}
		e.inputsAt, w.brokerAt = time.Time{}, time.Time{}
		before := heldBy(replay(fills, nil, splitsBySymbol(withoutSplit(booked, s), allDays)), s.Symbol)
		after := heldBy(replay(fills, nil, splitsBySymbol(booked, allDays)), s.Symbol)
		log.Printf("trading: book %s: a split of a symbol is counted from %s on", e.ledger.book, s.Effective)
		if before != 0 || after != 0 {
			e.cfg.Alerts.splitBooked(s, before, after, now)
			if w.broker == nil {
				w.broker = map[string]bool{}
			}
			w.broker[s.Symbol] = true
		}
	}
	w.booked, w.started = latest, true
	if len(w.broker) == 0 || e.broker == nil || !w.brokerAt.IsZero() && now.Sub(w.brokerAt) < inputsEvery && !now.Before(w.brokerAt) {
		return nil
	}
	w.brokerAt = now
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		// The orders of the symbols stay held until the broker answers.
		log.Printf("trading: comparing the shares of a split with the %s broker: %v", e.name, err)
		return nil
	}
	_, err = e.splitApart(ctx, now, holdings)
	return err
}

func withoutSplit(booked []BookedSplit, s BookedSplit) []BookedSplit {
	return slices.DeleteFunc(slices.Clone(booked), func(x BookedSplit) bool { return x.ID == s.ID })
}

// splitApart are the symbols the broker counts other shares of than the ledger as a split explains, which
// holds their orders (splitBroker): the shares before a booked split, not credited yet, or a split's ratio
// times the shares, by data not booked yet or at an average price about as many times lower. A symbol that
// is no longer apart has the day's comparison of the holdings made anew (compareDaily).
func (e *Engine) splitApart(ctx context.Context, now time.Time, holdings []Holding) (map[string]bool, error) {
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return nil, err
	}
	booked, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return nil, err
	}
	shares, local := map[string]float64{}, map[string]float64{}
	for _, p := range replay(fills, nil, splitsBySymbol(booked, allDays)) {
		for symbol, l := range p.lots {
			shares[symbol] += l.qty
			local[symbol] += l.local
		}
	}
	apart := map[string]bool{}
	at := map[string]Holding{}
	for _, h := range holdings {
		at[h.Symbol] = h
	}
	for symbol, own := range shares {
		if splitExplains(now, symbol, own, local[symbol], at[symbol], fills, booked, e.splits.awaited[symbol]) {
			apart[symbol] = true
		}
	}
	for symbol := range e.splits.broker {
		if !apart[symbol] {
			e.compared = ""
		}
	}
	e.splits.broker = apart
	return apart, nil
}

// splitExplains reports whether a split explains that the broker holds h of symbol where the ledger, its
// fills with the booked splits, counts own shares that cost local in the symbol's currency: splitApart's
// rule. awaited is the ratio of the stored splits not booked yet, 0 for none.
func splitExplains(now time.Time, symbol string, own, local float64, h Holding, fills []fill, booked []BookedSplit, awaited float64) bool {
	if h.Quantity == own {
		return false
	}
	for _, s := range booked {
		if s.Symbol != symbol || now.Sub(s.PricedAt) > splitCredit {
			continue
		}
		before := heldBy(replay(fills, nil, splitsBySymbol(withoutSplit(booked, s), allDays)), symbol)
		if before != own && (h.Quantity == before || before <= h.Quantity && h.Quantity < own) {
			return true
		}
	}
	after := func(ratio float64) bool { return h.Quantity == math.Floor(own*ratio+1e-9) }
	if awaited != 0 && after(awaited) {
		return true
	}
	if own > 0 && h.AvgPrice > 0 {
		f := local / own / h.AvgPrice
		for _, r := range splitRatios {
			if after(r) && math.Abs(math.Log(f/r)) <= splitCost || after(1/r) && math.Abs(math.Log(f*r)) <= splitCost {
				return true
			}
		}
	}
	return false
}

// holdSplits makes holds the symbols whose orders wait for a split, logging and alerting what changed. A
// split that only waits for the symbol's first trade is not alerted, nor the end of a hold a booked split
// ended.
func (e *Engine) holdSplits(now time.Time, holds map[string]string, booked []BookedSplit) {
	w := &e.splits
	symbols := map[string]bool{}
	for s := range holds {
		symbols[s] = true
	}
	for s := range w.holds {
		symbols[s] = true
	}
	for _, s := range slices.Sorted(maps.Keys(symbols)) {
		before, why := w.holds[s], holds[s]
		if before == why {
			continue
		}
		log.Printf("trading: book %s: a symbol's orders wait for a split: %q after %q", e.ledger.book, why, before)
		switch {
		case why != "" && why != splitWaits:
			e.cfg.Alerts.splitHeld(s, why, now)
		case why == "" && before != splitWaits &&
			!slices.ContainsFunc(booked, func(b BookedSplit) bool { return b.Symbol == s && b.PricedAt.Equal(now) }):
			e.cfg.Alerts.splitCleared(s, now)
		}
	}
	w.holds = holds
}

// askSplits has the daily collections fetch the data of the symbols follow now (Config.Recollect): each
// market's around its open, once before it and once after, and the ones whose split is missing or
// disagrees every inputsEvery.
func (e *Engine) askSplits(now time.Time, follow []string, fills map[string][]fill) {
	w := &e.splits
	if e.cfg.Recollect == nil {
		return
	}
	due := map[string]bool{}
	for _, m := range []string{"KR", "US"} {
		s, ok := OrderSession(m, now)
		round := ""
		switch {
		case !ok || now.Before(s.Open.Add(-splitAhead)) || !now.Before(s.Close):
		case now.Before(s.Open):
			round = tradingDay(now) + " before"
		case !now.Before(s.Open.Add(splitAfter)):
			round = tradingDay(now) + " after"
		}
		if round != "" && w.rounds[m] != round {
			w.rounds[m] = round
			due[m] = true
		}
	}
	var want []string
	for _, symbol := range follow {
		doubt := w.holds[symbol] == splitMissing || w.holds[symbol] == splitMismatch
		if at := w.asked[symbol]; due[marketOf(fills[symbol][0].currency)] || doubt && (now.Sub(at) >= inputsEvery || now.Before(at)) {
			w.asked[symbol] = now
			want = append(want, symbol)
		}
	}
	if len(want) > 0 {
		e.cfg.Recollect(want)
	}
}

// waitsOnSplit reports whether symbol's orders wait for a split.
func (e *Engine) waitsOnSplit(symbol string) bool {
	return e.splits.holds[symbol] != "" || e.splits.broker[symbol]
}

// followed are the symbols whose splits the ledger needs: the ones held and the ones sold lately.
func (e *Engine) followed() []string {
	if list := e.splits.followed.Load(); list != nil {
		return *list
	}
	return nil
}

// lossUntold reports whether the buy c has to wait because a holding is valued at its price before a
// jump (splitWatch.raw) and the price read would put a loss limit of the sleeve or the account at its
// end: the jump is no reason to halt before it is told, nor is it one to add risk.
func (e *Engine) lossUntold(now time.Time, halt Halt, c candidate, open []Intent, books map[string]*positions, mkt market,
	account Limits, rows []DailyPnL, counts map[string]int, last map[sleeveSymbol]lastIntent) bool {
	if len(e.splits.raw) == 0 || c.order.Side != SideBuy {
		return false
	}
	mkt.quotes = maps.Clone(mkt.quotes)
	maps.Copy(mkt.quotes, e.splits.raw)
	sleeve, whole, ok := e.riskBooks(now, halt, c, open, books, mkt, rows, counts, last)
	if !ok {
		return true
	}
	v := CheckSleeveOrder(c.order, sleeve, c.limits, whole, account)
	return slices.ContainsFunc(slices.Concat(v.Sleeve.Checks, v.Account.Checks), func(r RiskCheck) bool {
		return !r.OK && (r.Check == "daily_loss" || r.Check == "drawdown")
	})
}

// booksOn is books, the prices of mkt with them, as the shares were on the trading day day: the day's
// snapshot written after a split later than it.
func (e *Engine) booksOn(ctx context.Context, day string, books map[string]*positions, mkt market) (map[string]*positions, market, error) {
	booked, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return nil, mkt, err
	}
	later := slices.DeleteFunc(booked, func(s BookedSplit) bool { return s.Effective <= day })
	if len(later) == 0 {
		return books, mkt, nil
	}
	if books, _, err = e.ledger.booksTo(ctx, e.name, day); err != nil {
		return nil, mkt, err
	}
	mkt.quotes = maps.Clone(mkt.quotes)
	for _, s := range later {
		if q, ok := mkt.quotes[s.Symbol]; ok {
			q.Price *= s.ratio()
			mkt.quotes[s.Symbol] = q
		}
	}
	return books, mkt, nil
}
