package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Investor flows (#18): once a day the server stores, for every tracked domestic symbol, the daily
// net buying of individuals, foreigners and institutions, the short-sold volume and the lending
// balance in stock_flows, one row per trading day. GET /api/stocks/flows sums them over 5 and 20
// trading days for the stock detail, and the grades' flow factor reads them as of each graded day.
//
// Sources: three KIS domestic quotations (stock_flows_kis.go), market data only. US stocks have no
// source: KIS gives investor-type trading, short selling and lending for domestic stocks only, and
// no free US feed splits trading by investor type. The API answers covered false for them.
//
// Each run asks for the days before the run's date (today's investor figures come after the close
// and lending a day later), from the newest stored day of each part minus flowOverlapDays, so a
// figure KIS fills or corrects late is picked up. A newly tracked symbol is backfilled over
// flowKeepDays. Like consensus and fundamentals, the API answers only for the session account's
// own tracked symbols.

const (
	// flowRunHour (Seoul) is the daily run, before the domestic open.
	flowRunHour = 7
	flowRetry   = 30 * time.Minute
	// flowKickGap spaces the background runs a request for a symbol without rows starts.
	flowKickGap     = 10 * time.Minute
	flowOverlapDays = 7
	// flowShortDays and flowLongDays are the trading-day windows summed.
	flowShortDays = 5
	flowLongDays  = 20
	// flowWindowSpan calendar days hold flowLongDays trading days and a long holiday; a window that
	// takes longer has gaps and is not used by the grades.
	flowWindowSpan = 40
	// flowKeepDays is the span kept: the grades read the flows before every day they grade,
	// gradeHistoryDays back.
	flowKeepDays = gradeHistoryDays + flowWindowSpan
	// flowSummaryDays of rows feed the API: the 20-day lending change of a balance that lags a day.
	flowSummaryDays = 2 * flowWindowSpan
	// flowForeignDays of stored foreign ownership (stock_fundamentals) feed the API: a three-month change.
	flowForeignDays = 100
	// flowMaxPages bounds one part's backfill; flowKeepDays fit in 6 investor pages.
	flowMaxPages = 10
)

// flowRow is one stored trading day; each part (investors, short sales, lending) is nil until fetched.
// Amounts are in KRW, volumes and the balance in shares.
type flowRow struct {
	date                             string
	individual, foreign, institution *float64 // net buy value
	traded                           *float64 // traded value
	volume, short                    *float64 // traded and short-sold volume
	lending, lendingValue            *float64 // lending balance
}

// InvestorFlowWindow is the net buying by investor type over the Days trading days From..To, in KRW.
type InvestorFlowWindow struct {
	Days        int     `json:"days"`
	From        string  `json:"from"`
	To          string  `json:"to"`
	Individual  float64 `json:"individual"`
	Foreign     float64 `json:"foreign"`
	Institution float64 `json:"institution"`
	TradedValue float64 `json:"tradedValue"`
}

// ShortSaleWindow is the short selling over the Days trading days From..To; Share is the percentage
// of the volume sold short, nil when nothing traded.
type ShortSaleWindow struct {
	Days        int      `json:"days"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Volume      float64  `json:"volume"`
	ShortVolume float64  `json:"shortVolume"`
	Share       *float64 `json:"share"`
}

// LendingBalance is the newest lending balance (shares, and KRW when KIS gives it) with its change
// over the last 5 and 20 trading days, nil without a balance that far back.
type LendingBalance struct {
	Date      string   `json:"date"`
	Balance   float64  `json:"balance"`
	Value     *float64 `json:"value"`
	Change5d  *float64 `json:"change5d"`
	Change20d *float64 `json:"change20d"`
}

// ForeignRate is the percent of a domestic stock's listed shares held by foreigners on one Seoul date,
// as the daily fundamentals stored it.
type ForeignRate struct {
	Date string  `json:"date"`
	Rate float64 `json:"rate"`
}

// StockFlows is the answer of GET /api/stocks/flows. Configured: the KIS key is set, so the collector
// runs. Covered: the market has a source (KR only). Tracked: the session account watches
// the symbol. The windows list the complete ones of flowShortDays and flowLongDays, shortest first.
// ForeignRates are the stored daily foreign ownership of the last flowForeignDays, oldest first.
type StockFlows struct {
	Symbol       string               `json:"symbol"`
	Configured   bool                 `json:"configured"`
	Covered      bool                 `json:"covered"`
	Tracked      bool                 `json:"tracked"`
	Investors    []InvestorFlowWindow `json:"investors"`
	ShortSales   []ShortSaleWindow    `json:"shortSales"`
	Lending      *LendingBalance      `json:"lending"`
	ForeignRates []ForeignRate        `json:"foreignRates"`
}

// flowEnd is the newest Seoul date a run at now asks for: the day before its run slot's date.
func flowEnd(now time.Time) string {
	local := now.In(shared.Seoul)
	y, m, d := local.Date()
	if local.Hour() < flowRunHour {
		d--
	}
	return time.Date(y, m, d-1, 0, 0, 0, 0, shared.Seoul).Format(shared.DateLayout)
}

// nextFlowRun is the first run slot after now.
func nextFlowRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, flowRunHour, 0, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, flowRunHour, 0, 0, 0, shared.Seoul)
	}
	return t
}

// shiftDate adds days to a YYYY-MM-DD date.
func shiftDate(date string, days int) string {
	t, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, days).Format(shared.DateLayout)
}

// flowPart is one source of a stored row's columns.
type flowPart struct {
	name   string // the column whose newest non-null date says how far the part is stored
	size   int    // rows a full page answers
	fetch  func(ctx context.Context, symbol, from, to string) ([]flowRow, error)
	upsert string
	args   func(r flowRow) []any
}

type flowCollector struct {
	s     *Server
	parts []flowPart

	runMu sync.Mutex // one run at a time

	mu       sync.Mutex
	kickedAt time.Time
}

func newFlowCollector(s *Server) *flowCollector {
	kis := s.stocks.kis
	return &flowCollector{s: s, parts: []flowPart{
		{
			name: "traded_value", size: kisInvestorFlowPage,
			fetch: func(ctx context.Context, symbol, _, to string) ([]flowRow, error) {
				return kis.investorFlows(ctx, symbol, to)
			},
			upsert: `INSERT INTO stock_flows (symbol, date, individual_net, foreign_net, institution_net, traded_value)
				VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (symbol, date) DO UPDATE SET individual_net = excluded.individual_net,
				foreign_net = excluded.foreign_net, institution_net = excluded.institution_net, traded_value = excluded.traded_value`,
			args: func(r flowRow) []any { return []any{r.individual, r.foreign, r.institution, r.traded} },
		},
		{
			name: "short_volume", size: kisFlowRangePage, fetch: kis.shortSales,
			upsert: `INSERT INTO stock_flows (symbol, date, volume, short_volume) VALUES (?, ?, ?, ?)
				ON CONFLICT (symbol, date) DO UPDATE SET volume = excluded.volume, short_volume = excluded.short_volume`,
			args: func(r flowRow) []any { return []any{r.volume, r.short} },
		},
		{
			name: "lending_balance", size: kisFlowRangePage, fetch: kis.lendingBalances,
			upsert: `INSERT INTO stock_flows (symbol, date, lending_balance, lending_value) VALUES (?, ?, ?, ?)
				ON CONFLICT (symbol, date) DO UPDATE SET lending_balance = excluded.lending_balance, lending_value = excluded.lending_value`,
			args: func(r flowRow) []any { return []any{r.lending, r.lendingValue} },
		},
	}}
}

// run fills the current slot once and then each daily slot; a run with failures is repeated after
// flowRetry.
func (c *flowCollector) run(ctx context.Context) {
	for {
		wait := time.Until(nextFlowRun(time.Now()))
		if c.collect(ctx, time.Now()) > 0 {
			wait = min(wait, flowRetry)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// kick starts a background run unless one started within flowKickGap.
func (c *flowCollector) kick() {
	c.mu.Lock()
	due := time.Since(c.kickedAt) >= flowKickGap
	if due {
		c.kickedAt = time.Now()
	}
	c.mu.Unlock()
	if due {
		go c.collect(context.Background(), time.Now())
	}
}

// collect brings every tracked domestic symbol's parts up to flowEnd(now), then drops the rows older
// than flowKeepDays and those of symbols no account tracks any more. It returns how many symbols
// failed. Symbols stay out of the log: they reveal holdings.
func (c *flowCollector) collect(ctx context.Context, now time.Time) int {
	if !c.runMu.TryLock() {
		return 0
	}
	defer c.runMu.Unlock()
	c.mu.Lock()
	c.kickedAt = now
	c.mu.Unlock()
	symbols, err := c.s.trackedSymbols(ctx, "KR")
	if err != nil {
		log.Printf("flows: tracked symbols: %v", err)
		return 1
	}
	end := flowEnd(now)
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -flowKeepDays).Format(shared.DateLayout)
	written, failed := 0, 0
	for _, sym := range symbols {
		n, err := c.sync(ctx, sym, keepFrom, end)
		written += n
		if err != nil {
			if ctx.Err() != nil {
				return failed + 1
			}
			failed++
		}
	}
	pruned, err := c.prune(ctx, symbols, keepFrom)
	if err != nil {
		log.Printf("flows: prune: %v", err)
		failed++
	}
	log.Printf("flows %s: %d symbols, %d rows written, %d failed, %d rows pruned", end, len(symbols), written, failed, pruned)
	return failed
}

// sync fetches each part of symbol up to end, from flowOverlapDays before its newest stored day
// (keepFrom for a new symbol), and returns the rows written. Without a trading calendar a weekend or
// holiday cannot be told from a missing day, so every part is asked each run: one call when current.
// A failed part does not stop the others; the first error is returned.
func (c *flowCollector) sync(ctx context.Context, symbol, keepFrom, end string) (int, error) {
	written := 0
	var first error
	for _, p := range c.parts {
		var newest sql.NullString
		if err := c.s.db.QueryRowContext(ctx, `SELECT max(date) FROM stock_flows WHERE symbol = ? AND `+p.name+` IS NOT NULL`,
			symbol).Scan(&newest); err != nil {
			return written, err
		}
		from := keepFrom
		if newest.Valid {
			from = max(keepFrom, shiftDate(newest.String, -flowOverlapDays))
		}
		n, err := c.syncPart(ctx, p, symbol, keepFrom, from, end)
		written += n
		if err != nil && first == nil {
			first = err
		}
	}
	return written, first
}

// syncPart pages one part back from end until from, storing the rows dated keepFrom..end.
func (c *flowCollector) syncPart(ctx context.Context, p flowPart, symbol, keepFrom, from, end string) (int, error) {
	written := 0
	to := end
	for range flowMaxPages {
		rows, err := p.fetch(ctx, symbol, from, to)
		if err != nil {
			return written, err
		}
		oldest := to
		var keep []flowRow
		for _, r := range rows {
			oldest = min(oldest, r.date)
			if r.date >= keepFrom && r.date <= end {
				keep = append(keep, r)
			}
		}
		n, err := c.store(ctx, p, symbol, keep)
		written += n
		if err != nil {
			log.Printf("flows: store: %v", err)
			return written, err
		}
		if len(rows) < p.size || oldest <= from {
			return written, nil
		}
		to = shiftDate(oldest, -1)
	}
	return written, nil
}

func (c *flowCollector) store(ctx context.Context, p flowPart, symbol string, rows []flowRow) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, p.upsert)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, append([]any{symbol, r.date}, p.args(r)...)...); err != nil {
			return 0, err
		}
	}
	return len(rows), tx.Commit()
}

// prune deletes the rows dated before keepFrom and those of symbols not in tracked.
func (c *flowCollector) prune(ctx context.Context, tracked []string, keepFrom string) (int64, error) {
	// A nil list would marshal to null, which json_each reads as one NULL row that matches nothing.
	list, err := json.Marshal(append([]string{}, tracked...))
	if err != nil {
		return 0, err
	}
	res, err := c.s.db.ExecContext(ctx, `DELETE FROM stock_flows
		WHERE date < ? OR symbol NOT IN (SELECT value FROM json_each(?))`, keepFrom, string(list))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// readFlows returns the stored rows of symbol dated from on, oldest first. It reads shared market data
// and does not check who tracks the symbol; callers pass only the session account's own.
func readFlows(ctx context.Context, q queryer, symbol, from string) ([]flowRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, individual_net, foreign_net, institution_net, traded_value,
		volume, short_volume, lending_balance, lending_value FROM stock_flows WHERE symbol = ? AND date >= ? ORDER BY date`,
		symbol, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []flowRow
	for rows.Next() {
		var r flowRow
		if err := rows.Scan(&r.date, &r.individual, &r.foreign, &r.institution, &r.traded, &r.volume, &r.short,
			&r.lending, &r.lendingValue); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (r flowRow) hasInvestors() bool {
	return r.individual != nil && r.foreign != nil && r.institution != nil && r.traded != nil
}

// summarize fills the windows and the lending balance of out from rows, oldest first.
func (out *StockFlows) summarize(rows []flowRow) {
	var inv, short, lend []flowRow
	for _, r := range rows {
		if r.hasInvestors() {
			inv = append(inv, r)
		}
		if r.volume != nil && r.short != nil {
			short = append(short, r)
		}
		if r.lending != nil {
			lend = append(lend, r)
		}
	}
	for _, n := range []int{flowShortDays, flowLongDays} {
		if len(inv) >= n {
			w := InvestorFlowWindow{Days: n, From: inv[len(inv)-n].date, To: inv[len(inv)-1].date}
			for _, r := range inv[len(inv)-n:] {
				w.Individual += *r.individual
				w.Foreign += *r.foreign
				w.Institution += *r.institution
				w.TradedValue += *r.traded
			}
			out.Investors = append(out.Investors, w)
		}
		if len(short) >= n {
			w := ShortSaleWindow{Days: n, From: short[len(short)-n].date, To: short[len(short)-1].date}
			for _, r := range short[len(short)-n:] {
				w.Volume += *r.volume
				w.ShortVolume += *r.short
			}
			if w.Volume > 0 {
				w.Share = new(w.ShortVolume / w.Volume * 100)
			}
			out.ShortSales = append(out.ShortSales, w)
		}
	}
	if len(lend) == 0 {
		return
	}
	last := lend[len(lend)-1]
	b := &LendingBalance{Date: last.date, Balance: *last.lending, Value: last.lendingValue}
	if k := len(lend) - 1 - flowShortDays; k >= 0 {
		b.Change5d = new(*last.lending - *lend[k].lending)
	}
	if k := len(lend) - 1 - flowLongDays; k >= 0 {
		b.Change20d = new(*last.lending - *lend[k].lending)
	}
	out.Lending = b
}

// getStockFlows answers from the stored rows only. A tracked domestic symbol without rows starts a
// background run, so a newly watched stock does not wait for the next daily slot.
func (s *Server) getStockFlows(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	market := stockMarketOf(symbol)
	tracked, err := s.userTrackedSymbols(r.Context(), uid, market)
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out := StockFlows{
		Symbol:       symbol,
		Configured:   s.stocks.kis != nil,
		Covered:      market == "KR",
		Tracked:      slices.Contains(tracked, symbol),
		Investors:    []InvestorFlowWindow{},
		ShortSales:   []ShortSaleWindow{},
		ForeignRates: []ForeignRate{},
	}
	if out.Tracked && out.Covered {
		today := time.Now().In(shared.Seoul)
		rows, err := readFlows(r.Context(), s.db, symbol, today.AddDate(0, 0, -flowSummaryDays).Format(shared.DateLayout))
		if err != nil {
			shared.InternalError(w, "read flows", err)
			return
		}
		if len(rows) == 0 && s.flows != nil {
			s.flows.kick()
		}
		out.summarize(rows)
		if out.ForeignRates, err = readForeignRates(r.Context(), s.db, symbol, today.AddDate(0, 0, -flowForeignDays).Format(shared.DateLayout)); err != nil {
			shared.InternalError(w, "read foreign rates", err)
			return
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// readForeignRates reads the stored foreign ownership of symbol from date since, oldest first.
func readForeignRates(ctx context.Context, db *sql.DB, symbol, since string) ([]ForeignRate, error) {
	rows, err := db.QueryContext(ctx, `SELECT date, foreign_rate FROM stock_fundamentals
		WHERE symbol = ? AND date >= ? AND foreign_rate IS NOT NULL ORDER BY date`, symbol, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ForeignRate{}
	for rows.Next() {
		var f ForeignRate
		if err := rows.Scan(&f.Date, &f.Rate); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
