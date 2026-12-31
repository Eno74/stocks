package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Yahoo Finance daily history: a secondary source next to Toss, never the source of live or current
// prices. Yahoo's chart API is unofficial (no key, no contract; read for the owner's own research
// only) and may change or refuse requests at any time. After each market's candle collection, right
// before the theses are judged, the collector stores for every tracked symbol and every symbol of an
// open thesis of that market its long daily history with Yahoo's adjusted close, and its splits and
// dividends (stock_yahoo_candles, stock_splits, stock_dividends). The theses read the splits to put a
// first judgement's anchor on the start price's basis (stock_theses.go).
//
// The same collector keeps the long daily history of the indices behind the market level card
// (market_level.go), under Yahoo's own symbols ("^GSPC"), after the theses are judged.
//
// Any failure but an unlisted symbol ends the run; it is logged once and not again until a run
// succeeds. Nothing else waits on Yahoo or breaks with it: the theses are judged as before, without
// splits the collector could not fetch.

const (
	yahooHistoryYears = 20
	// yahooGap spaces the chart calls; a first run fetches one long chart per symbol.
	yahooGap = time.Second
	// yahooOverlapDays is how far before the newest stored bar an update fetches, so the newest stored
	// bar is among the answer and a re-adjusted series (split, dividend) is noticed.
	yahooOverlapDays = 14
	// yahooUserAgent identifies the client; Yahoo answers Go's default agent with 429.
	yahooUserAgent = "Mozilla/5.0 (compatible; stocks-research/1.0)"
)

// errYahooNotListed is a symbol Yahoo has no chart for: skipped, the run goes on.
var errYahooNotListed = errors.New("yahoo: symbol not listed")

// stockSplit is one split (or reverse split) of a stored symbol: from date on, denominator shares
// became numerator shares, so prices before it divide by numerator / denominator.
type stockSplit struct {
	date                   string
	numerator, denominator float64
}

func (sp stockSplit) ratio() float64 { return sp.numerator / sp.denominator }

// stockDividend is one cash dividend per share on its ex-date, in the symbol's currency and on the
// basis of today's shares (Yahoo adjusts it for later splits).
type stockDividend struct {
	date   string
	amount float64
}

// yahooBar is one settled daily bar. close is adjusted for splits only, adjClose for splits and
// dividends.
type yahooBar struct {
	date                                     string
	open, high, low, close, adjClose, volume float64
}

type yahooHistory struct {
	bars      []yahooBar // oldest first, one per date
	splits    []stockSplit
	dividends []stockDividend
}

type yahooCollector struct {
	s    *Server
	base string
	gap  time.Duration
	last time.Time // previous chart call
	// failing is set when a run stopped on a failure, so the next ones stay quiet until one succeeds.
	failing bool

	levelMu      sync.Mutex      // guards levelFailing
	levelFailing map[string]bool // market level index code → its last fetch failed
}

func newYahooCollector(s *Server) *yahooCollector {
	return &yahooCollector{s: s, base: shared.EnvOr("YAHOO_BASE_URL", "https://query1.finance.yahoo.com"), gap: yahooGap}
}

// yahooSymbol is symbol as Yahoo names it: US tickers with '-' for a class ("BRK.B" → "BRK-B"),
// domestic codes with the suffix of their Toss market ("KOSPI" .KS, "KOSDAQ" .KQ). ok is false for a
// domestic symbol of another or an unknown market.
func yahooSymbol(symbol, market string) (string, bool) {
	if stockMarketOf(symbol) == "US" {
		return strings.ReplaceAll(symbol, ".", "-"), true
	}
	switch market {
	case "KOSPI":
		return symbol + ".KS", true
	case "KOSDAQ":
		return symbol + ".KQ", true
	}
	return "", false
}

// historySymbols is what the Yahoo collector fetches for market: the tracked symbols, those of open
// theses and those the auto-trading strategies read, sorted.
func (s *Server) historySymbols(ctx context.Context, market string) ([]string, error) {
	tracked, err := s.trackedSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	theses, err := s.thesisSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	out := uniqueSymbols(append(append(tracked, theses...), s.tradingSymbols(market)...))
	slices.Sort(out)
	return out, nil
}

// collect syncs every history symbol of market. Symbols stay out of the log.
func (c *yahooCollector) collect(ctx context.Context, market string, now time.Time) {
	symbols, err := c.s.historySymbols(ctx, market)
	if err != nil {
		log.Printf("yahoo %s: symbols: %v", market, err)
		return
	}
	if len(symbols) == 0 {
		return
	}
	rows, unlisted, err := c.syncAll(ctx, market, symbols, now)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if !c.failing {
			log.Printf("yahoo %s: %v; skipped until Yahoo answers again", market, err)
			c.failing = true
		}
		return
	}
	if err := c.prune(ctx); err != nil {
		log.Printf("yahoo %s: prune: %v", market, err)
	}
	if c.failing {
		log.Print("yahoo: answering again")
		c.failing = false
	}
	log.Printf("yahoo %s: %d symbols, %d rows written, %d not listed", market, len(symbols), rows, unlisted)
}

// syncAll syncs symbols of market in order, stopping at the first failure but an unlisted symbol: the
// bars written and the symbols Yahoo does not list.
func (c *yahooCollector) syncAll(ctx context.Context, market string, symbols []string, now time.Time) (rows, unlisted int, err error) {
	var markets map[string]tossStockInfo
	if market == "KR" {
		// A domestic code's Yahoo suffix depends on its market, which only Toss tells.
		markets = c.s.stocks.stockInfosOf(ctx, symbols)
	}
	for _, sym := range symbols {
		ysym, ok := yahooSymbol(sym, markets[sym].Market)
		if !ok {
			unlisted++
			continue
		}
		n, err := c.sync(ctx, sym, ysym, now)
		rows += n
		switch {
		case errors.Is(err, errYahooNotListed):
			unlisted++
		case err != nil:
			return rows, unlisted, err
		}
	}
	return rows, unlisted, nil
}

// collectLevels syncs the index histories of the market level card for market's indices. A failure is
// logged once per index until it succeeds; the stored bars stay.
func (c *yahooCollector) collectLevels(ctx context.Context, market string, now time.Time) {
	for _, x := range levelIndexes {
		if x.market != market {
			continue
		}
		var err error
		for _, symbol := range x.symbols() {
			if _, err = c.syncFrom(ctx, symbol, symbol, x.loc, levelHistoryStart, now); err != nil {
				break
			}
		}
		if ctx.Err() != nil {
			return
		}
		c.levelMu.Lock()
		was := c.levelFailing[x.code]
		if c.levelFailing == nil {
			c.levelFailing = map[string]bool{}
		}
		c.levelFailing[x.code] = err != nil
		c.levelMu.Unlock()
		switch {
		case err != nil && !was:
			log.Printf("yahoo index %s: %v; the stored history stays", x.code, err)
		case err == nil && was:
			log.Printf("yahoo index %s: answering again", x.code)
		}
	}
}

// levelFailed reports whether the last fetch of code's index history failed.
func (c *yahooCollector) levelFailed(code string) bool {
	c.levelMu.Lock()
	defer c.levelMu.Unlock()
	return c.levelFailing[code]
}

// sync appends the settled bars newer than the stored ones and the events around them. A symbol with
// no rows, whose newest stored bar no longer matches Yahoo (a split or dividend re-adjusted the
// series, a vanished bar), or whose recent splits are not the stored ones (a split that came after the
// bars of its day, one corrected or withdrawn), is fetched again whole and replaced. It returns the bars
// written.
func (c *yahooCollector) sync(ctx context.Context, symbol, ysym string, now time.Time) (int, error) {
	return c.syncFrom(ctx, symbol, ysym, stockLocation(symbol), now.AddDate(-yahooHistoryYears, 0, 0), now)
}

// syncFrom is sync with the market's zone and the start of a whole fetch.
func (c *yahooCollector) syncFrom(ctx context.Context, symbol, ysym string, loc *time.Location, start, now time.Time) (int, error) {
	settled := settledDate(loc, now)
	var last yahooBar
	err := c.s.db.QueryRowContext(ctx, `SELECT date, close, adj_close FROM stock_yahoo_candles WHERE symbol = ?
		ORDER BY date DESC LIMIT 1`, symbol).Scan(&last.date, &last.close, &last.adjClose)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if last.date != "" {
		day, err := time.ParseInLocation(shared.DateLayout, last.date, loc)
		if err != nil {
			return 0, err
		}
		from := day.AddDate(0, 0, -yahooOverlapDays)
		h, err := c.fetch(ctx, ysym, from, now, loc)
		if err != nil {
			return 0, err
		}
		stored, err := loadSplits(ctx, c.s.db, symbol)
		if err != nil {
			return 0, err
		}
		recent := slices.DeleteFunc(stored, func(sp stockSplit) bool { return sp.date < from.Format(shared.DateLayout) })
		if fresh, ok := h.after(last, settled); ok && slices.Equal(recent, h.splits) {
			return len(fresh), c.store(ctx, symbol, yahooHistory{fresh, h.splits, h.dividends}, false)
		}
	}
	h, err := c.fetch(ctx, ysym, start, now, loc)
	if err != nil {
		return 0, err
	}
	h.bars = slices.DeleteFunc(h.bars, func(b yahooBar) bool { return b.date > settled })
	if len(h.bars) == 0 {
		return 0, nil
	}
	return len(h.bars), c.store(ctx, symbol, h, true)
}

// after is the bars dated after last up to settled. ok is false when last's bar is missing or differs,
// so the stored series must be replaced.
func (h yahooHistory) after(last yahooBar, settled string) ([]yahooBar, bool) {
	i, found := slices.BinarySearchFunc(h.bars, last.date, func(b yahooBar, d string) int { return strings.Compare(b.date, d) })
	if !found || !samePrice(h.bars[i].close, last.close) || !samePrice(h.bars[i].adjClose, last.adjClose) {
		return nil, false
	}
	var out []yahooBar
	for _, b := range h.bars[i+1:] {
		if b.date <= settled {
			out = append(out, b)
		}
	}
	return out, true
}

func samePrice(a, b float64) bool { return math.Abs(a-b) <= 1e-6*math.Max(1, math.Abs(b)) }

// ChartBar is one bar of a Yahoo chart: its local date (a monthly bar's is the first day of its month,
// or a day in it while the month runs) and its open and close.
type ChartBar struct {
	Date        string
	Open, Close float64
}

// YahooChart fetches ysym's Yahoo chart (YAHOO_BASE_URL overrides the host) at interval ("1d" or
// "1mo") from from to to, its bars dated in loc, oldest first; bars without prices are left out. It
// stores nothing: the backtest's stand-in histories (cmd/server synthetic, docs/trading.md 11) read the
// KOSPI and the KOSPI 200 through it.
func YahooChart(ctx context.Context, ysym, interval string, from, to time.Time, loc *time.Location) ([]ChartBar, error) {
	h, err := newYahooCollector(nil).chart(ctx, ysym, interval, from, to, loc)
	if err != nil {
		return nil, err
	}
	out := make([]ChartBar, len(h.bars))
	for i, b := range h.bars {
		out[i] = ChartBar{Date: b.date, Open: b.open, Close: b.close}
	}
	return out, nil
}

// fetch asks Yahoo for ysym's daily chart from from to the end of the market's day of now, spaced by the
// collector's gap: Yahoo dates a split at the open of its first day, which may be ahead. A 404 is
// errYahooNotListed; errors carry no URL or body.
func (c *yahooCollector) fetch(ctx context.Context, ysym string, from, now time.Time, loc *time.Location) (yahooHistory, error) {
	y, m, d := now.In(loc).Date()
	return c.chart(ctx, ysym, "1d", from, time.Date(y, m, d+1, 0, 0, 0, 0, loc), loc)
}

// chart is fetch at interval.
func (c *yahooCollector) chart(ctx context.Context, ysym, interval string, from, to time.Time, loc *time.Location) (yahooHistory, error) {
	if err := shared.Sleep(ctx, time.Until(c.last.Add(c.gap))); err != nil {
		return yahooHistory{}, err
	}
	defer func() { c.last = time.Now() }()
	q := url.Values{
		"period1": {strconv.FormatInt(from.Unix(), 10)}, "period2": {strconv.FormatInt(to.Unix(), 10)},
		"interval": {interval}, "events": {"div|splits"}, "includeAdjustedClose": {"true"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v8/finance/chart/"+url.PathEscape(ysym)+"?"+q.Encode(), nil)
	if err != nil {
		return yahooHistory{}, err
	}
	req.Header.Set("User-Agent", yahooUserAgent)
	req.Header.Set("Accept", "application/json")
	data, status, _, err := readStockResponse(req)
	switch {
	case err != nil:
		return yahooHistory{}, fmt.Errorf("chart: %w", err)
	case status == http.StatusNotFound:
		return yahooHistory{}, errYahooNotListed
	case status != http.StatusOK:
		return yahooHistory{}, fmt.Errorf("chart: status %d", status)
	}
	return parseYahooChart(data, loc)
}

// parseYahooChart reads one chart answer. Bar and event dates are their market-local dates in loc;
// bars without prices (a halted day) are left out, and of two bars of one date the later is kept.
func parseYahooChart(data []byte, loc *time.Location) (yahooHistory, error) {
	var env struct {
		Chart struct {
			Result []struct {
				Timestamp []int64 `json:"timestamp"`
				Events    struct {
					Dividends map[string]struct {
						Amount float64 `json:"amount"`
						Date   int64   `json:"date"`
					} `json:"dividends"`
					Splits map[string]struct {
						Date        int64   `json:"date"`
						Numerator   float64 `json:"numerator"`
						Denominator float64 `json:"denominator"`
					} `json:"splits"`
				} `json:"events"`
				Indicators struct {
					Quote []struct {
						Open   []*float64 `json:"open"`
						High   []*float64 `json:"high"`
						Low    []*float64 `json:"low"`
						Close  []*float64 `json:"close"`
						Volume []*float64 `json:"volume"`
					} `json:"quote"`
					AdjClose []struct {
						AdjClose []*float64 `json:"adjclose"`
					} `json:"adjclose"`
				} `json:"indicators"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return yahooHistory{}, errors.New("chart: unreadable answer")
	}
	if len(env.Chart.Result) != 1 {
		return yahooHistory{}, errors.New("chart: no result")
	}
	r := env.Chart.Result[0]
	date := func(unix int64) string { return time.Unix(unix, 0).In(loc).Format(shared.DateLayout) }
	var h yahooHistory
	if n := len(r.Timestamp); n > 0 {
		if len(r.Indicators.Quote) != 1 || len(r.Indicators.AdjClose) != 1 {
			return yahooHistory{}, errors.New("chart: no prices")
		}
		q, adj := r.Indicators.Quote[0], r.Indicators.AdjClose[0].AdjClose
		if len(q.Open) != n || len(q.High) != n || len(q.Low) != n || len(q.Close) != n || len(q.Volume) != n || len(adj) != n {
			return yahooHistory{}, errors.New("chart: price arrays do not match the timestamps")
		}
		for i, ts := range r.Timestamp {
			b, ok := yahooBarOf(date(ts), q.Open[i], q.High[i], q.Low[i], q.Close[i], adj[i], q.Volume[i])
			if !ok {
				continue
			}
			if k := len(h.bars); k > 0 && h.bars[k-1].date >= b.date {
				if h.bars[k-1].date > b.date {
					return yahooHistory{}, errors.New("chart: timestamps out of order")
				}
				h.bars[k-1] = b
				continue
			}
			h.bars = append(h.bars, b)
		}
	}
	for _, sp := range r.Events.Splits {
		if finitePositive(sp.Numerator) && finitePositive(sp.Denominator) {
			h.splits = append(h.splits, stockSplit{date(sp.Date), sp.Numerator, sp.Denominator})
		}
	}
	slices.SortFunc(h.splits, func(a, b stockSplit) int { return strings.Compare(a.date, b.date) })
	h.splits = slices.CompactFunc(h.splits, func(a, b stockSplit) bool { return a.date == b.date })
	for _, d := range r.Events.Dividends {
		if finitePositive(d.Amount) {
			h.dividends = append(h.dividends, stockDividend{date(d.Date), d.Amount})
		}
	}
	slices.SortFunc(h.dividends, func(a, b stockDividend) int { return strings.Compare(a.date, b.date) })
	return h, nil
}

// yahooBarOf is one bar when its prices are all there and positive; a missing volume is 0.
func yahooBarOf(date string, open, high, low, close, adj, volume *float64) (yahooBar, bool) {
	for _, p := range []*float64{open, high, low, close, adj} {
		if p == nil || !finitePositive(*p) {
			return yahooBar{}, false
		}
	}
	b := yahooBar{date: date, open: *open, high: *high, low: *low, close: *close, adjClose: *adj}
	if volume != nil && *volume >= 0 && !math.IsInf(*volume, 0) {
		b.volume = *volume
	}
	return b, true
}

func finitePositive(v float64) bool { return v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }

// store upserts h's bars, splits and dividends; replace first drops every stored row of symbol.
func (c *yahooCollector) store(ctx context.Context, symbol string, h yahooHistory, replace bool) error {
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		for _, table := range []string{"stock_yahoo_candles", "stock_splits", "stock_dividends"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE symbol = ?`, symbol); err != nil {
				return err
			}
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (symbol, date) DO UPDATE SET open = excluded.open, high = excluded.high,
		low = excluded.low, close = excluded.close, adj_close = excluded.adj_close, volume = excluded.volume`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, b := range h.bars {
		if _, err := stmt.ExecContext(ctx, symbol, b.date, b.open, b.high, b.low, b.close, b.adjClose, b.volume); err != nil {
			return err
		}
	}
	for _, sp := range h.splits {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_splits (symbol, date, numerator, denominator) VALUES (?, ?, ?, ?)
			ON CONFLICT (symbol, date) DO UPDATE SET numerator = excluded.numerator, denominator = excluded.denominator`,
			symbol, sp.date, sp.numerator, sp.denominator); err != nil {
			return err
		}
	}
	for _, d := range h.dividends {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_dividends (symbol, date, amount) VALUES (?, ?, ?)
			ON CONFLICT (symbol, date) DO UPDATE SET amount = excluded.amount`, symbol, d.date, d.amount); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// prune deletes the rows of symbols that are no history symbol of either market any more; the index
// histories of the market level stay.
func (c *yahooCollector) prune(ctx context.Context) error {
	var keep []string
	for _, x := range levelIndexes {
		keep = append(keep, x.symbols()...)
	}
	for _, m := range candleMarkets {
		symbols, err := c.s.historySymbols(ctx, m.market)
		if err != nil {
			return err
		}
		keep = append(keep, symbols...)
	}
	list, err := json.Marshal(append([]string{}, keep...))
	if err != nil {
		return err
	}
	for _, table := range []string{"stock_yahoo_candles", "stock_splits", "stock_dividends"} {
		if _, err := c.s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE symbol NOT IN (SELECT value FROM json_each(?))`,
			string(list)); err != nil {
			return err
		}
	}
	return nil
}

// loadSplits reads symbol's stored splits, oldest first.
func loadSplits(ctx context.Context, q queryer, symbol string) ([]stockSplit, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, numerator, denominator FROM stock_splits WHERE symbol = ? ORDER BY date`, symbol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stockSplit
	for rows.Next() {
		var sp stockSplit
		if err := rows.Scan(&sp.date, &sp.numerator, &sp.denominator); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// splitRatio turns a price on the share basis after date at's trading into the basis after date
// basis's trading (multiply): the product of the ratios of the splits dated after at up to basis,
// or the inverse of those after basis up to at when at is later.
func splitRatio(splits []stockSplit, basis, at string) float64 {
	lo, hi := min(basis, at), max(basis, at)
	r := 1.0
	for _, sp := range splits {
		if sp.date > lo && sp.date <= hi {
			r *= sp.ratio()
		}
	}
	if at > basis {
		return r
	}
	return 1 / r
}
