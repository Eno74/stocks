package trading

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The known prices behind the splits (docs/trading.md 8 '액면분할과 병합'). Two rules keep a jump that may be
// a split apart from a fall. A price is of the shares of the last session opened before it was traded
// (openedDay), whichever trading day the clock that reads it is in. And what is known of a price
// (trade_marks) is only what was read of it: a price in doubt, or the one counted in its place, is
// never compared with. A day that ends in doubt keeps the price read as its close, noted in
// trade_day_doubts, and is measured anew once the doubt ends.

// splitMark is a known price of a symbol: one read as a trade of the shares of day, the date of the last
// session opened before it, never one that stands in for a price in doubt. jump is the split ratio the
// price has been away from it since, 0 while it is not in doubt.
type splitMark struct {
	day   string
	price float64
	jump  float64
}

// openedDay is the date of market's last session opened by t, the trading day whose shares a trade at t is
// of. live is set from that open to the end of the date's trading (dayEnd): two trades of one live day
// have no split between them, whatever the trading day of the clock that reads them.
func openedDay(market string, t time.Time) (day string, live bool) {
	local := t.In(shared.MarketLocation(market))
	y, m, d := local.Date()
	for back := range 15 {
		date := time.Date(y, m, d-back, 12, 0, 0, 0, local.Location())
		if s, ok := OrderSession(market, date); ok && !t.Before(s.Open) {
			return date.Format(shared.DateLayout), back == 0 && local.Hour() < dayEnd
		}
	}
	return tradingDay(t), false
}

// mark is the symbol's latest known price before the trading day before, on the shares of booked: a
// mark of trade_marks, else the close of a day's snapshot that is not in doubt, or a fill. While the
// newest mark is in doubt nothing after it counts. ok is false without any.
func (e *Engine) mark(ctx context.Context, c *splitCheck, before string, booked []BookedSplit) (m splitMark, ok bool, err error) {
	list, err := e.marks(ctx, c, before, booked, 1)
	if err != nil || len(list) == 0 {
		return m, false, err
	}
	return list[0], true, nil
}

// marks are the newest n known prices before the trading day before, newest first (mark).
func (e *Engine) marks(ctx context.Context, c *splitCheck, before string, booked []BookedSplit, n int) ([]splitMark, error) {
	out, err := e.ledger.marks(ctx, c.symbol, before, n)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 || out[0].jump == 0 {
		closes, err := e.ledger.closesBefore(ctx, e.name, c.symbol, before, n)
		if err != nil {
			return nil, err
		}
		for _, f := range slices.Backward(c.fills) {
			if f.day < before && len(closes) < 2*n {
				closes = append(closes, splitMark{day: f.day, price: f.price})
			}
		}
		for _, k := range closes {
			if !slices.ContainsFunc(out, func(m splitMark) bool { return m.day == k.day }) {
				out = append(out, k)
			}
		}
		slices.SortFunc(out, func(a, b splitMark) int { return strings.Compare(b.day, a.day) })
		out = out[:min(n, len(out))]
	}
	latestShares(out, booked)
	return out, nil
}

// latestShares turns the prices of list, each as it was read on its day, into ones of the shares after booked.
func latestShares(list []splitMark, booked []BookedSplit) {
	for i := range list {
		for _, s := range booked {
			if s.Effective > list[i].day {
				list[i].price /= s.ratio()
			}
		}
	}
}

// marks reads the newest n marks of symbol before the day before, newest first.
func (l *Ledger) marks(ctx context.Context, symbol, before string, n int) ([]splitMark, error) {
	return l.readMarks(ctx, `SELECT day, price, coalesce(jump, 0) FROM trade_marks WHERE symbol = ? AND day < ?
		ORDER BY day DESC LIMIT ?`, symbol, before, n)
}

// closesBefore reads broker's newest n snapshot closes of symbol before the trading day before, newest
// first, without those in doubt.
func (l *Ledger) closesBefore(ctx context.Context, broker Broker, symbol, before string, n int) ([]splitMark, error) {
	return l.readMarks(ctx, `SELECT date, max(close), 0 FROM trade_positions_daily p
		WHERE book = ? AND broker = ? AND symbol = ? AND date >= ? AND date < ? AND NOT EXISTS (SELECT 1 FROM trade_day_doubts d
			WHERE d.book = p.book AND d.broker = p.broker AND d.date = p.date AND d.symbol = p.symbol AND d.settled_at IS NULL)
		GROUP BY date ORDER BY date DESC LIMIT ?`, l.book, broker, symbol, l.firstDay(), before, n)
}

func (l *Ledger) readMarks(ctx context.Context, query string, args ...any) ([]splitMark, error) {
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []splitMark
	for rows.Next() {
		var m splitMark
		if err := rows.Scan(&m.day, &m.price, &m.jump); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// setMark writes a known price of symbol, traded or collected at at. It ends the doubt of the others.
func (l *Ledger) setMark(ctx context.Context, symbol string, m splitMark, at time.Time) error {
	return setMark(ctx, l.db, symbol, m, at)
}

// endDoubt ends the doubt of symbol's known prices without a new one: a split booked without a quote tells it.
func endDoubt(ctx context.Context, db execer, symbol string) error {
	_, err := db.ExecContext(ctx, `UPDATE trade_marks SET jump = NULL WHERE symbol = ? AND jump IS NOT NULL`, symbol)
	return err
}

func setMark(ctx context.Context, db execer, symbol string, m splitMark, at time.Time) error {
	if err := endDoubt(ctx, db, symbol); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO trade_marks (symbol, day, price, at) VALUES (?, ?, ?, ?)
		ON CONFLICT (symbol, day) DO UPDATE SET price = excluded.price, at = excluded.at`, symbol, m.day, m.price, at.UnixMilli())
	return err
}

// doubtMark notes that symbol's price is m.jump away from its known price m, writing m when only a
// snapshot or a fill had it.
func (l *Ledger) doubtMark(ctx context.Context, symbol string, m splitMark, at time.Time) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO trade_marks (symbol, day, price, at, jump) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (symbol, day) DO UPDATE SET jump = excluded.jump WHERE jump IS NOT excluded.jump`,
		symbol, m.day, m.price, at.UnixMilli(), m.jump)
	return err
}

// collected are the closes after ref both sources have, oldest first, when neither has adjusted its
// series for a split since: their closes of days the ledger knows a price of are that price. The way from
// ref to the newest is then trades alone, over however many days, and they are known prices themselves.
func (e *Engine) collected(ctx context.Context, c *splitCheck, ref splitMark) ([]splitMark, error) {
	if e.cfg.Adjusted == nil {
		return nil, nil
	}
	known, err := e.marks(ctx, c, dayAfter(ref.day), c.booked, marksRead)
	if err != nil {
		return nil, err
	}
	toss, yahoo, err := e.cfg.Adjusted(ctx, c.symbol, addDays(ref.day, -2*splitTwin))
	if err != nil {
		return nil, err
	}
	unadjusted := func(closes []Close) bool {
		return slices.ContainsFunc(known, func(k splitMark) bool {
			v := closeOn(closes, k.day)
			return v > 0 && off(v, 1, k.price) <= splitNear
		})
	}
	if !unadjusted(toss) || !unadjusted(yahoo) {
		return nil, nil
	}
	var out []splitMark
	for _, k := range toss {
		if other := closeOn(yahoo, k.Date); k.Date > ref.day && k.Close > 0 && other > 0 && off(k.Close, 1, other) <= splitNear {
			out = append(out, splitMark{day: k.Date, price: k.Close})
		}
	}
	return out, nil
}

// priceVerdict is what a price read turns out to be: known, or in doubt against ref, the symbol's latest
// known price, by the split ratio ref.jump. closes are the known prices found on the way (collected).
type priceVerdict struct {
	ref    splitMark
	doubt  bool
	closes []splitMark
}

// weighPrice judges the price c read against the symbol's latest known price. It is in doubt when it is
// splitGap or more away and nothing tells that trades took it there. Two trades of one live day
// (openedDay) are such trades, however far apart: a fall within a session is a fall when the trading day
// has changed or the server started anew since. So is a price the sources' closes lead to (collected). A
// doubt lasts until then, or until the price is back within splitGap of the known one and nearer to it than
// to that of the split. A symbol that is not held is judged only while its price is in doubt already: a stop may have sold it since.
// It writes nothing (keepPrice does).
func (e *Engine) weighPrice(ctx context.Context, c *splitCheck) (v priceVerdict, err error) {
	ref, ok, err := e.mark(ctx, c, allDays, c.booked)
	v.ref = ref
	if !c.quoted || c.quote.At.IsZero() {
		// Without a price nothing ends a doubt.
		v.doubt = ok && ref.jump != 0
		return v, err
	}
	if err != nil || !ok || c.held <= 0 && ref.jump == 0 {
		return v, err
	}
	day, live := openedDay(c.market, c.quote.At)
	price := c.quote.Price
	jumps := func() bool {
		away := off(price, 1, v.ref.price)
		if v.ref.jump != 0 {
			return away > math.Log(splitGap) || away > off(price, v.ref.jump, v.ref.price)
		}
		if live && v.ref.day == day || v.ref.day < addDays(c.today, -splitStale) || away <= math.Log(splitGap) {
			return false
		}
		v.ref.jump = nearestRatio(v.ref.price / price)
		return true
	}
	if v.doubt = jumps(); !v.doubt {
		return v, nil
	}
	if v.closes, err = e.collected(ctx, c, v.ref); err != nil || len(v.closes) == 0 {
		return v, err
	}
	v.ref = v.closes[len(v.closes)-1]
	v.doubt = jumps()
	return v, nil
}

// keepPrice writes what v tells of the price c read: the known prices, or that the latest one is in
// doubt; and measures anew the days whose doubt it ends.
func (e *Engine) keepPrice(ctx context.Context, c *splitCheck, v priceVerdict) error {
	for _, m := range v.closes {
		if err := e.ledger.setMark(ctx, c.symbol, m, c.now); err != nil {
			return err
		}
	}
	if v.doubt {
		// The days up to the known price are told, also when it was the other book that found it.
		if err := e.settleDays(ctx, c.symbol, v.ref.day, c.now); err != nil {
			return err
		}
		// The known price is kept as it was read: on the shares of its day.
		m := v.ref
		for _, s := range c.booked {
			if s.Effective > m.day {
				m.price *= s.ratio()
			}
		}
		return e.ledger.doubtMark(ctx, c.symbol, m, c.now)
	}
	day, _ := openedDay(c.market, c.quote.At)
	m := splitMark{day: max(day, v.ref.day), price: c.quote.Price}
	written, err := e.ledger.marks(ctx, c.symbol, dayAfter(m.day), 1)
	if err != nil {
		return err
	}
	if len(written) == 0 || written[0] != m {
		if err := e.ledger.setMark(ctx, c.symbol, m, c.quote.At); err != nil {
			return err
		}
	}
	return e.settleDays(ctx, c.symbol, allDays, c.now)
}

// doubtDay notes that date ended with symbol's price in doubt: read is its close and held the known price
// the day's profit counts.
func (l *Ledger) doubtDay(ctx context.Context, broker Broker, date, symbol string, held, read float64) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO trade_day_doubts (book, broker, date, symbol, held_price, read_price) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (book, broker, date, symbol) DO UPDATE SET held_price = excluded.held_price, read_price = excluded.read_price,
			settled_at = NULL`, l.book, broker, date, symbol, held, read)
	return err
}

// dayDoubts reads the days of broker in doubt and not settled: date → symbol → the price it is held at.
func (l *Ledger) dayDoubts(ctx context.Context, broker Broker) (map[string]map[string]float64, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT date, symbol, held_price FROM trade_day_doubts
		WHERE book = ? AND broker = ? AND settled_at IS NULL AND date >= ?`, l.book, broker, l.firstDay())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var date, symbol string
		var held float64
		if err := rows.Scan(&date, &symbol, &held); err != nil {
			return nil, err
		}
		if out[date] == nil {
			out[date] = map[string]float64{}
		}
		out[date][symbol] = held
	}
	return out, rows.Err()
}

// settleDays ends the doubt of symbol's days up to the trading day through, whose prices are told now, and
// measures the days from the first of them on anew.
func (e *Engine) settleDays(ctx context.Context, symbol, through string, now time.Time) error {
	doubts, err := e.ledger.dayDoubts(ctx, e.name)
	if err != nil {
		return err
	}
	first := ""
	for date, held := range doubts {
		if _, ok := held[symbol]; ok && date <= through && (first == "" || date < first) {
			first = date
		}
	}
	if first == "" {
		return nil
	}
	// Noted last: a day the measuring did not reach stays in doubt, and the next check takes it again.
	if err := e.measureDays(ctx, symbol, first, through); err != nil {
		return err
	}
	_, err = e.ledger.db.ExecContext(ctx, `UPDATE trade_day_doubts SET settled_at = ?
		WHERE book = ? AND broker = ? AND symbol = ? AND date <= ? AND settled_at IS NULL`,
		now.UnixMilli(), e.ledger.book, e.name, symbol, through)
	return err
}

// measureDays writes the snapshots of the trading days from from on anew for symbol: its shares and cost as
// the ledger counts them now at the close read that day, and each sleeve's profit with them. A split whose
// data dates it late counts from the day its price was first read (sharesFrom), whatever from is. The closes of
// the days, the other symbols and the days before stay as they are, and a sale booked after its day (a stop's
// order, read late) or a fill the owner released counts from the day it was booked on, a buy he released from
// its own when he sold its shares in the app before. symbol's days in doubt up to told count their close, the
// others the price they are held at; "" tells none (a sale booked late, hands.go). It may run again.
func (e *Engine) measureDays(ctx context.Context, symbol, from, told string) error {
	days, err := e.measured(ctx, symbol, from, told)
	if err != nil || len(days) == 0 {
		return err
	}
	for _, d := range days {
		if err := e.ledger.RecordPositions(ctx, d.row.Date, e.name, d.row.Sleeve, d.ps); err != nil {
			return err
		}
		if err := e.ledger.RecordPnL(ctx, d.row); err != nil {
			return err
		}
	}
	log.Printf("trading: book %s: the days from %s on are measured anew: a price in doubt is told", e.ledger.book, from)
	return nil
}

// measuredDay is a sleeve's rows of one trading day.
type measuredDay struct {
	row DailyPnL
	ps  []Position
}

// measured are the rows measureDays writes, oldest first.
func (e *Engine) measured(ctx context.Context, symbol, from, told string) (out []measuredDay, err error) {
	l := e.ledger
	rows, err := l.PnL(ctx, e.name, from, allDays)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	fills, err := l.fills(ctx, e.name)
	if err != nil {
		return nil, err
	}
	released, err := l.wereStuck(ctx, e.name)
	if err != nil {
		return nil, err
	}
	ds, err := l.dividends(ctx, e.name, "")
	if err != nil {
		return nil, err
	}
	splits, err := readSplits(ctx, l.db)
	if err != nil {
		return nil, err
	}
	effective := make([]string, len(splits))
	for i, s := range splits {
		if effective[i] = s.Effective; s.Symbol == symbol && s.Effective > from {
			if effective[i], err = l.sharesFrom(ctx, s, splits); err != nil {
				return nil, err
			}
		}
	}
	for i := range splits {
		splits[i].Effective = effective[i]
	}
	doubts, err := l.dayDoubts(ctx, e.name)
	if err != nil {
		return nil, err
	}
	all := replay(fills, ds, splitsBySymbol(splits, allDays))
	byDay := map[string][]DailyPnL{}
	for _, r := range rows {
		byDay[r.Date] = append(byDay[r.Date], r)
	}
	for _, day := range slices.Sorted(maps.Keys(byDay)) {
		positions, err := l.Positions(ctx, day, e.name)
		if err != nil {
			return nil, err
		}
		since := slices.DeleteFunc(slices.Clone(fills), func(f fill) bool {
			if f.day > day || tradingDay(f.at) <= day {
				return f.day > day
			}
			// Booked after the day. A sale's profit is of the day it was booked on, and its shares are held until then.
			return f.side == SideSell || released[f.intentID] && !slices.ContainsFunc(fills, func(h fill) bool {
				return h.hand && h.sleeve == f.sleeve && h.symbol == f.symbol && h.day <= day && !h.placed.Before(f.placed)
			})
		})
		books := replay(since, ds, splitsBySymbol(splits, day))
		for _, r := range byDay[day] {
			var ps []Position
			for _, p := range positions {
				if p.Sleeve == r.Sleeve {
					ps = append(ps, p)
				}
			}
			if p := all[r.Sleeve]; p != nil {
				// Of every fill: one booked after the day may have been paid a part of a share on it.
				r.Realized = p.realized[day]
			}
			if p := books[r.Sleeve]; p != nil {
				if ps, err = e.countAnew(ctx, ps, r, symbol, p.lots[symbol], splits); err != nil {
					return nil, err
				}
			}
			r.Unrealized = 0
			for _, p := range ps {
				price := p.Close
				if held, ok := doubts[day][p.Symbol]; ok && (p.Symbol != symbol || day > told) {
					price = held
				}
				r.Unrealized += p.Quantity*price*p.FX - p.Cost
			}
			out = append(out, measuredDay{r, ps})
		}
	}
	return out, nil
}

// sharesFrom is the trading day whose price was the first one of s's new shares: s.Effective, unless the
// prices read of the days in doubt right before it say an earlier one (splitDay). A day before the last known
// price is none: that price was told to be one of its shares.
func (l *Ledger) sharesFrom(ctx context.Context, s BookedSplit, booked []BookedSplit) (string, error) {
	ends, err := l.marks(ctx, s.Symbol, s.Effective, 1)
	if err != nil || len(ends) == 0 {
		return s.Effective, err
	}
	var from string
	if err := l.db.QueryRowContext(ctx, `SELECT coalesce(min(date), '') FROM trade_day_doubts WHERE symbol = ? AND date > ? AND date >= ? AND date < ?`,
		s.Symbol, ends[0].day, addDays(s.Effective, -splitTwin), s.Effective).Scan(&from); err != nil || from == "" {
		return s.Effective, err
	}
	others := slices.DeleteFunc(slices.Clone(booked), func(o BookedSplit) bool { return o.Symbol != s.Symbol || o.ID == s.ID })
	ends = append(ends, splitMark{day: s.Effective, price: s.Price})
	latestShares(ends, others)
	return l.splitDay(ctx, s.Symbol, s.ratio(), others, from, s.Effective, ends[0], ends[1])
}

// splitDay is the first of the days from from on whose price was one of the shares after a split of ratio:
// day, unless the prices read say another. A real move may lie between any two of the days, so the split
// goes where the rest of the way, from the price first before from to the price last, is the shortest, and
// a day other than day has to make it shorter by splitSlack. first and last are of the shares after others,
// the symbol's other booked splits.
func (l *Ledger) splitDay(ctx context.Context, symbol string, ratio float64, others []BookedSplit, from, day string, first, last splitMark) (string, error) {
	// What was read of each day, whichever book did: the close of its rows, in doubt or not, or a mark.
	read, err := l.readMarks(ctx, `SELECT day, price, 0 FROM (
			SELECT date AS day, close AS price, 0 AS source FROM trade_positions_daily WHERE symbol = ?1
			UNION ALL SELECT date, read_price, 1 FROM trade_day_doubts WHERE symbol = ?1
			UNION ALL SELECT day, price, 2 FROM trade_marks WHERE symbol = ?1)
		WHERE day >= ?2 AND day <= ?3 ORDER BY day, source`, symbol, from, last.day)
	if err != nil {
		return "", err
	}
	read = slices.CompactFunc(read, func(a, b splitMark) bool { return a.day == b.day })
	latestShares(read, others)
	way := append([]splitMark{first}, read...)
	if way[len(way)-1].day < last.day {
		way = append(way, last)
	}
	// saved is how much shorter the way is with the split before way[i] than without one.
	saved := func(i int) float64 {
		return off(way[i].price, 1, way[i-1].price) - off(way[i].price, ratio, way[i-1].price)
	}
	dated := slices.IndexFunc(way, func(m splitMark) bool { return m.day >= day })
	if dated < 1 {
		return day, nil
	}
	most := saved(dated) + splitSlack
	for i := 1; i < len(way); i++ {
		if v := saved(i); i != dated && v > most {
			day, most = way[i].day, v
		}
	}
	return day, nil
}

// wereStuck are broker's intents whose outcome was unknown: their fills came with the owner's release.
func (l *Ledger) wereStuck(ctx context.Context, broker Broker) (map[int64]bool, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT e.intent_id FROM trade_order_events e JOIN trade_intents i ON i.id = e.intent_id
		WHERE i.book = ? AND i.broker = ? AND e.kind = 'stuck'`, l.book, broker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// countAnew is ps, the positions of a sleeve on r's day, with symbol's shares and cost as lot has them. Shares
// the day's snapshot did not know (a stop sold the ones before a split, or a buy was released later) are at
// the price read that day and its rate: the one the day's snapshots of other dollar holdings have, whichever
// book's, else the one they were bought at or, after a split since, the split's.
func (e *Engine) countAnew(ctx context.Context, ps []Position, r DailyPnL, symbol string, l *lot, splits []BookedSplit) ([]Position, error) {
	i := slices.IndexFunc(ps, func(p Position) bool { return p.Symbol == symbol })
	switch {
	case l == nil || l.qty <= 0:
		if i >= 0 {
			ps = slices.Delete(ps, i, i+1)
		}
		return ps, nil
	case i >= 0:
		ps[i].Quantity, ps[i].AvgPrice, ps[i].Cost = l.qty, l.avg(), l.cost
		return ps, nil
	}
	p := Position{Date: r.Date, Broker: r.Broker, Sleeve: r.Sleeve, Symbol: symbol, Currency: l.currency, Quantity: l.qty,
		AvgPrice: l.avg(), Cost: l.cost, FX: 1}
	if l.currency == "USD" {
		p.FX = l.cost / l.local
	}
	for _, s := range splits {
		if s.Symbol == symbol && s.Effective <= r.Date && s.Effective >= l.bought {
			p.Close, p.FX = s.Price, s.FX
		}
	}
	if l.currency == "USD" {
		err := e.ledger.db.QueryRowContext(ctx, `SELECT fx FROM trade_positions_daily WHERE date = ? AND currency = 'USD' LIMIT 1`, r.Date).Scan(&p.FX)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	read, err := e.ledger.readMarks(ctx, `SELECT date, read_price, 0 FROM trade_day_doubts
			WHERE book = ? AND broker = ? AND date = ? AND symbol = ?
		UNION ALL SELECT day, price, 0 FROM trade_marks WHERE day = ? AND symbol = ?`,
		e.ledger.book, e.name, r.Date, symbol, r.Date, symbol)
	if err != nil {
		return nil, err
	}
	if len(read) > 0 {
		p.Close = read[0].price
	}
	if !(p.Close > 0) {
		return ps, nil
	}
	return append(ps, p), nil
}
