package stocks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"math"
	"slices"
	"time"

	"stocks/internal/shared"
)

// Daily candle collection: after each market's close the server stores the daily candles of every
// stocks account's watchlist, of the grade universe, of open theses and of the auto-trading sleeves
// (candleSymbols; one shared series per symbol, Toss), of the domestic indices (Toss) and of the US
// indices (KIS) in stock_daily_candles, fetched with the server's keys.
// The stored series are the shared input of grades, volatility, backtests and thesis judgements and feed
// the index sparklines.

const (
	candleHistoryYears = 10
	candlePageSize     = 200
	// candleMaxPages bounds one backfill; ten years of trading days is about 13 Toss pages
	// (candlePageSize) or 26 KIS pages (kisIndexPageSize).
	candleMaxPages = 30
	// Collector calls to Toss are spaced below each rate group so the stocks page keeps headroom:
	// MARKET_DATA_CHART allows 20/s, MARKET_INDICATOR_CHART 5/s.
	candleStockGap = 100 * time.Millisecond
	candleIndexGap = 300 * time.Millisecond
	// candleSettleHour:candleSettleMinute (market time) is when a day's candle counts as final and is
	// collected: after the NXT session (until 20:00 Seoul) and US after-hours (until 20:00 New York).
	candleSettleHour   = 20
	candleSettleMinute = 30
	// indexHistoryDays is the sparkline span of GET /api/stocks/indices.
	indexHistoryDays = 92
)

// candleIndexCodes are the domestic indices Toss has candles for. Toss has no US index data; the US
// indices of marketIndexList come from KIS.
var candleIndexCodes = []string{"KOSPI", "KOSDAQ"}

// candleMarkets is the collection order of one startup run and the zone of each market's schedule.
var candleMarkets = []struct {
	market string
	loc    *time.Location
}{{"KR", shared.Seoul}, {"US", newYork}}

// candleSeries is one stored series and the upstream call that pages through it, newest first.
type candleSeries struct {
	kind, symbol string // kind "stock" or "index"
	loc          *time.Location
	gap          time.Duration // spacing before each call; KIS paces its own calls
	fetch        func(ctx context.Context, before string) ([]tossCandle, string, error)
}

type candleCollector struct {
	s                  *Server
	stockGap, indexGap time.Duration
	last               time.Time // previous Toss call
}

func newCandleCollector(s *Server) *candleCollector {
	return &candleCollector{s: s, stockGap: candleStockGap, indexGap: candleIndexGap}
}

// settledDate is the newest market-local date whose daily candle is final at now.
func settledDate(loc *time.Location, now time.Time) string {
	local := now.In(loc)
	y, m, d := local.Date()
	if local.Before(time.Date(y, m, d, candleSettleHour, candleSettleMinute, 0, 0, loc)) {
		return time.Date(y, m, d-1, 0, 0, 0, 0, loc).Format(shared.DateLayout)
	}
	return local.Format(shared.DateLayout)
}

// nextCandleRun is the next settle time after now of any market, and that market.
func nextCandleRun(now time.Time) (time.Time, string) {
	var at time.Time
	market := ""
	for _, m := range candleMarkets {
		y, mo, d := now.In(m.loc).Date()
		t := time.Date(y, mo, d, candleSettleHour, candleSettleMinute, 0, 0, m.loc)
		if !t.After(now) {
			t = time.Date(y, mo, d+1, candleSettleHour, candleSettleMinute, 0, 0, m.loc)
		}
		if market == "" || t.Before(at) {
			at, market = t, m.market
		}
	}
	return at, market
}

// run catches up every market once and then collects each market at its settle time.
func (c *candleCollector) run(ctx context.Context) {
	for _, m := range candleMarkets {
		c.collect(ctx, m.market, time.Now())
	}
	for {
		at, market := nextCandleRun(time.Now())
		timer := time.NewTimer(time.Until(at))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		c.collect(ctx, market, time.Now())
	}
}

// stockSeries is the Toss daily candle series of the stock symbol.
func (c *candleCollector) stockSeries(toss *tossClient, symbol string) candleSeries {
	return candleSeries{kind: "stock", symbol: symbol, loc: stockLocation(symbol), gap: c.stockGap,
		fetch: func(ctx context.Context, before string) ([]tossCandle, string, error) {
			return toss.dailyCandles(ctx, symbol, candlePageSize, before)
		}}
}

// collect syncs every series of market ("KR" also covers the domestic indices, "US" the US indices),
// one collection at a time (Server.collecting). Symbols stay out of the log.
func (c *candleCollector) collect(ctx context.Context, market string, now time.Time) {
	c.s.collecting.Lock()
	defer c.s.collecting.Unlock()
	var series []candleSeries
	if toss := c.s.stocks.toss; toss != nil {
		symbols, err := c.s.candleSymbols(ctx, market)
		if err != nil {
			log.Printf("candles %s: tracked symbols: %v", market, err)
			return
		}
		for _, sym := range symbols {
			series = append(series, c.stockSeries(toss, sym))
		}
		if market == "KR" {
			for _, code := range candleIndexCodes {
				series = append(series, candleSeries{kind: "index", symbol: code, loc: shared.Seoul, gap: c.indexGap,
					fetch: func(ctx context.Context, before string) ([]tossCandle, string, error) {
						return toss.indicatorDailyCandles(ctx, code, candlePageSize, before)
					}})
			}
		}
	}
	if kis := c.s.stocks.kis; kis != nil && market == "US" {
		for _, m := range marketIndexList {
			if m.kis == "" {
				continue
			}
			series = append(series, candleSeries{kind: "index", symbol: m.code, loc: newYork,
				fetch: func(ctx context.Context, before string) ([]tossCandle, string, error) {
					return kis.indexDailyCandles(ctx, m.kis, before)
				}})
		}
	}
	rows, failed := 0, 0
	for _, se := range series {
		n, err := c.sync(ctx, se, now)
		if err != nil {
			failed++
			continue
		}
		rows += n
	}
	log.Printf("candles %s: %d series, %d rows written, %d failed", market, len(series), rows, failed)
	if market == "US" && c.s.shortVolume != nil {
		// FINRA's file of a day is out by 18:00 New York, before this run: the US grades below read it.
		c.s.shortVolume.syncAndLog(ctx, now)
	}
	c.s.updateGrades(ctx, now)
	if c.s.yahoo != nil {
		// The theses below read Yahoo's splits.
		c.s.yahoo.collect(ctx, market, now)
	}
	c.s.judgeTheses(ctx)
	if c.s.yahoo != nil {
		c.s.yahoo.collectLevels(ctx, market, now)
	}
	if market == "US" && c.s.options != nil {
		// After the theses: nothing waits on the option chains, up to four calls per symbol.
		c.s.options.collect(ctx, now)
	}
}

// trackedSymbols is the union of userTrackedSymbols over every stocks account, sorted: what the shared
// collectors (candles, consensus, events) fetch.
func (s *Server) trackedSymbols(ctx context.Context, market string) ([]string, error) {
	uids, err := s.stocksUsers(ctx)
	if err != nil {
		return nil, err
	}
	var all []string
	for _, uid := range uids {
		got, err := s.userTrackedSymbols(ctx, uid, market)
		if err != nil {
			return nil, err
		}
		all = append(all, got...)
	}
	out := uniqueSymbols(all)
	slices.Sort(out)
	return out, nil
}

// stocksUsers lists the accounts that may use stocks now (the owner, once signed in), by id.
func (s *Server) stocksUsers(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var uid int64
		var email string
		if err := rows.Scan(&uid, &email); err != nil {
			return nil, err
		}
		if s.stocks.allowed(email) {
			out = append(out, uid)
		}
	}
	return out, rows.Err()
}

// userTrackedSymbols lists one account's watchlist symbols of market, sorted.
func (s *Server) userTrackedSymbols(ctx context.Context, uid int64, market string) ([]string, error) {
	var all []string
	rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM stock_watchlist WHERE user_id = ?`, uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, sym)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, sym := range uniqueSymbols(all) {
		if stockSymbolRe.MatchString(sym) && stockMarketOf(sym) == market {
			out = append(out, sym)
		}
	}
	slices.Sort(out)
	return out, nil
}

// fetch calls the upstream for one page, spaced by the series' gap.
func (c *candleCollector) fetch(ctx context.Context, se candleSeries, before string) ([]tossCandle, string, error) {
	if err := shared.Sleep(ctx, time.Until(c.last.Add(se.gap))); err != nil {
		return nil, "", err
	}
	defer func() { c.last = time.Now() }()
	return se.fetch(ctx, before)
}

// sync appends the settled candles newer than the stored ones. A series with no rows, or whose newest
// stored close no longer matches the upstream (re-adjusted prices, a vanished bar), is fetched again
// whole: back to candleHistoryYears or the listing start. It returns the number of rows written.
func (c *candleCollector) sync(ctx context.Context, se candleSeries, now time.Time) (int, error) {
	settled := settledDate(se.loc, now)
	var lastDate string
	var lastClose float64
	err := c.s.db.QueryRowContext(ctx, `SELECT date, close FROM stock_daily_candles
		WHERE kind = ? AND symbol = ? ORDER BY date DESC LIMIT 1`, se.kind, se.symbol).Scan(&lastDate, &lastClose)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if lastDate != "" {
		fresh, ok, err := c.forward(ctx, se, settled, lastDate, lastClose)
		if err != nil {
			return 0, err
		}
		if ok {
			return len(fresh), c.store(ctx, se, fresh, false)
		}
	}
	cutoff := now.In(se.loc).AddDate(-candleHistoryYears, 0, 0).Format(shared.DateLayout)
	bars, err := c.backfill(ctx, se, settled, cutoff)
	if err != nil || len(bars) == 0 {
		return 0, err
	}
	return len(bars), c.store(ctx, se, bars, true)
}

// forward pages back from the newest candle until it meets lastDate. ok is false when the candle of
// lastDate is missing or its close differs, so the stored series must be replaced.
func (c *candleCollector) forward(ctx context.Context, se candleSeries, settled, lastDate string, lastClose float64) ([]StockCandle, bool, error) {
	var fresh []StockCandle
	before := ""
	for range candleMaxPages {
		got, next, err := c.fetch(ctx, se, before)
		if err != nil {
			return nil, false, err
		}
		for _, k := range got {
			d := k.At.In(se.loc).Format(shared.DateLayout)
			switch {
			case d > settled:
			case d > lastDate:
				fresh = append(fresh, dailyCandle(d, k))
			case d == lastDate && math.Abs(k.Close-lastClose) <= 1e-9*math.Max(1, math.Abs(lastClose)):
				return fresh, true, nil
			default:
				return nil, false, nil
			}
		}
		if next == "" || len(got) == 0 {
			return nil, false, nil
		}
		before = next
	}
	return nil, false, nil
}

// backfill fetches the settled candles from the newest back to cutoff or the listing start.
func (c *candleCollector) backfill(ctx context.Context, se candleSeries, settled, cutoff string) ([]StockCandle, error) {
	var bars []StockCandle
	before := ""
	for range candleMaxPages {
		got, next, err := c.fetch(ctx, se, before)
		if err != nil {
			return nil, err
		}
		for _, k := range got {
			d := k.At.In(se.loc).Format(shared.DateLayout)
			if d < cutoff {
				return bars, nil
			}
			if d <= settled {
				bars = append(bars, dailyCandle(d, k))
			}
		}
		if next == "" || len(got) == 0 {
			break
		}
		before = next
	}
	return bars, nil
}

func dailyCandle(date string, k tossCandle) StockCandle {
	return StockCandle{Date: date, Open: k.Open, High: k.High, Low: k.Low, Close: k.Close, Volume: k.Volume}
}

// store upserts bars; replace first drops every stored row of the series.
func (c *candleCollector) store(ctx context.Context, se candleSeries, bars []StockCandle, replace bool) error {
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM stock_daily_candles WHERE kind = ? AND symbol = ?`, se.kind, se.symbol); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (kind, symbol, date) DO UPDATE SET
		open = excluded.open, high = excluded.high, low = excluded.low, close = excluded.close, volume = excluded.volume`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, b := range bars {
		if _, err := stmt.ExecContext(ctx, se.kind, se.symbol, b.Date, b.Open, b.High, b.Low, b.Close, b.Volume); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// withIndexHistory copies the shared index list and adds each index's collected closes since
// indexHistoryDays ago, plus the current value when its trading date is past the newest stored one.
func (s *Server) withIndexHistory(ctx context.Context, list []MarketIndex, now time.Time) ([]MarketIndex, error) {
	out := slices.Clone(list)
	since := now.In(shared.Seoul).AddDate(0, 0, -indexHistoryDays).Format(shared.DateLayout)
	for i := range out {
		it := &out[i]
		it.History = []IndexClose{}
		rows, err := s.db.QueryContext(ctx, `SELECT date, close FROM stock_daily_candles
			WHERE kind = 'index' AND symbol = ? AND date >= ? ORDER BY date`, it.Code, since)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p IndexClose
			if err := rows.Scan(&p.Date, &p.Close); err != nil {
				rows.Close()
				return nil, err
			}
			it.History = append(it.History, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(it.History) == 0 || it.Value == nil || it.date == "" {
			continue
		}
		if it.date > it.History[len(it.History)-1].Date {
			it.History = append(it.History, IndexClose{Date: it.date, Close: *it.Value})
		}
	}
	return out, nil
}
