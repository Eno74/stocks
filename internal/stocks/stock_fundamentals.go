package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Fundamentals (#19): once a day the server stores the valuation inputs of every tracked symbol and grade
// universe stock (collectedSymbols; price,
// listed shares, EPS, BPS, cash dividend per share, foreign ownership) in stock_fundamentals. Market
// cap, PER, PBR, dividend yield and ROE are derived from them when a snapshot is read, so the API and
// latestFundamentals (the input of the value and quality factors) always agree.
//
// Sources, all read-only market data:
//   - KR quote: KIS 주식현재가 시세 (stock_fundamentals_kis.go): price, listed shares, foreign holdings.
//   - KR statements: the OpenDART business report of the last fiscal year (stock_fundamentals_dart.go):
//     EPS, controlling equity over outstanding shares (BPS), cash dividend per common share.
//   - US quote: KIS 해외주식 현재가상세: price, shares, EPS, BPS. The EPS comes without its minus, so a loss
//     is read from SEC EDGAR (stock_fundamentals_sign.go).
//   - US dividends: KIS 해외주식 기간별권리조회: confirmed cash dividends of the last 365 days. KIS lists
//     amounts the company never paid (11.51 dollars for a stock that paid 0.76) and does not restate
//     them for a later split, so a stock with Yahoo's history is read from that instead
//     (yahooDividends).
//
// The Toss Open API has no fundamentals endpoint. Alpha Vantage OVERVIEW is not used: the event
// collector already spends most of its 25 calls a day.
//
// Statements (KR EPS, BPS and dividends; US dividends) change a few times a year, so a snapshot
// reuses the previous one's for statementsTTL. Like consensus, GET /api/stocks/fundamentals answers
// only for symbols the session account tracks itself. The grades (#14) read the value and quality
// inputs through fundamentalsSince.

const (
	// fundamentalsRunHour (Seoul) is the daily run: after the US close in both daylight and standard
	// time, before the KR open, so both markets give their last close. Earlier runs belong to the
	// previous day's slot.
	fundamentalsRunHour = 7
	fundamentalsRetry   = 30 * time.Minute
	// fundamentalsKickGap spaces the background runs a request for a symbol without snapshot starts.
	fundamentalsKickGap = 10 * time.Minute
	statementsTTL       = 7 * 24 * time.Hour
	// fundamentalsKeepDays is the span kept: the grades read the snapshots as of every day they
	// grade, gradeHistoryDays back plus the month the change against last month needs.
	fundamentalsKeepDays = gradeHistoryDays + gradeMonthDays
)

// Reasons a FundamentalsSnapshot field is null (FundamentalsSnapshot.Missing).
const (
	missingNotConfigured = "not-configured" // the source's key is not set (DART_API_KEY)
	missingNotCovered    = "not-covered"    // the source does not list the stock (DART: no corp code, KIS: no quote)
	missingNotApplicable = "not-applicable" // the market has no such figure (US foreign ownership)
	missingNoData        = "no-data"        // the source lists the stock without the figure (ETF EPS, no report)
	missingDeficit       = "deficit"        // EPS at or below zero: no PER
	missingImpaired      = "impaired"       // BPS at or below zero: no PBR or ROE
	missingUpstream      = "upstream"       // the source failed and no earlier value is stored
)

// FundamentalsSnapshot is the stored fundamentals of one symbol on one Seoul date, in its currency.
// Every null field has its reason in Missing. DividendYield, ForeignRate and ROE are percentages.
type FundamentalsSnapshot struct {
	Date            string            `json:"date"`
	Currency        string            `json:"currency"`
	Price           *float64          `json:"price"`
	Shares          *float64          `json:"shares"`
	MarketCap       *float64          `json:"marketCap"`
	EPS             *float64          `json:"eps"`
	BPS             *float64          `json:"bps"`
	DPS             *float64          `json:"dps"`
	PER             *float64          `json:"per"`
	PBR             *float64          `json:"pbr"`
	DividendYield   *float64          `json:"dividendYield"`
	ROE             *float64          `json:"roe"`
	ForeignRate     *float64          `json:"foreignRate"`
	Period          *string           `json:"period"`          // fiscal year of the DART business report; nil otherwise
	QuoteSource     string            `json:"quoteSource"`     // "kis"
	StatementSource *string           `json:"statementSource"` // source of EPS, BPS and DPS: "dart" (KR) or "kis" (US)
	DividendSource  *string           `json:"dividendSource"`  // source of DPS when read: StatementSource, or "yahoo" (US)
	IncomeEnd       *string           `json:"incomeEnd"`       // US: end of the four quarters whose net income gave EPS its sign; nil: not known
	Missing         map[string]string `json:"missing"`

	statementsAt *int64 // Unix seconds the statements were fetched; nil: none fetched
	incomeAt     *int64 // Unix seconds SEC answered for the sign of EPS; nil: not yet for this EPS
}

// StockFundamentals is the answer of GET /api/stocks/fundamentals. Configured: the KIS key is set, so
// the collector runs. Tracked: the session account watches the symbol.
type StockFundamentals struct {
	Symbol     string                `json:"symbol"`
	Currency   string                `json:"currency"`
	Configured bool                  `json:"configured"`
	Tracked    bool                  `json:"tracked"`
	Latest     *FundamentalsSnapshot `json:"latest"`
}

// fundamentalsQuote is one quote call: price and what the quote source gives besides it. Nil fields
// get their reason from the market (US foreign ownership) or missingNoData.
type fundamentalsQuote struct {
	price                           float64
	shares, eps, bps, foreignHolder *float64 // foreignHolder: shares held by foreigners (KR)
}

// fundamentalsStatements is one statements fetch; nil fields have their reason in missing.
type fundamentalsStatements struct {
	eps, bps, dps *float64
	period        *string
	missing       map[string]string
}

// statementFields are the snapshot fields the statements fetch fills, per market.
var statementFields = map[string][]string{"KR": {"eps", "bps", "dps"}, "US": {"dps"}}

// fundamentalsDate is the Seoul date of the newest run slot at or before now.
func fundamentalsDate(now time.Time) string {
	local := now.In(shared.Seoul)
	y, m, d := local.Date()
	if local.Hour() < fundamentalsRunHour {
		return time.Date(y, m, d-1, 0, 0, 0, 0, shared.Seoul).Format(shared.DateLayout)
	}
	return local.Format(shared.DateLayout)
}

// nextFundamentalsRun is the first run slot after now.
func nextFundamentalsRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, fundamentalsRunHour, 0, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, fundamentalsRunHour, 0, 0, 0, shared.Seoul)
	}
	return t
}

type fundamentalsCollector struct {
	s    *Server
	kis  *kisClient
	dart *dartSource // stocksService.dart, shared with the event collector
	// edgar rebuilds the US snapshots before a stock's first one (stock_fundamentals_edgar.go; set by
	// New, nil in tests unless set); edgarTried, guarded by runMu, are the stocks done or not
	// rebuildable since start.
	edgar      *edgarSource
	edgarTried map[string]bool
	// income tells a US loss from a profit (stock_fundamentals_sign.go); set by New, nil in tests unless set.
	income *incomeSource

	runMu sync.Mutex // one run at a time

	mu        sync.Mutex
	kickedAt  time.Time
	exchanges map[string]string // US symbol -> KIS exchange code that quotes it; also used by grade previews
}

func newFundamentalsCollector(s *Server) *fundamentalsCollector {
	return &fundamentalsCollector{s: s, kis: s.stocks.kis, dart: s.stocks.dart, exchanges: map[string]string{},
		edgarTried: map[string]bool{}}
}

// run fills the current slot once and then each daily slot; a run with failures is repeated after
// fundamentalsRetry for what is still missing.
func (c *fundamentalsCollector) run(ctx context.Context) {
	for {
		wait := time.Until(nextFundamentalsRun(time.Now()))
		if c.collect(ctx, time.Now()) > 0 {
			wait = min(wait, fundamentalsRetry)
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

// kick starts a background run unless one started within fundamentalsKickGap.
func (c *fundamentalsCollector) kick() {
	c.mu.Lock()
	due := time.Since(c.kickedAt) >= fundamentalsKickGap
	if due {
		c.kickedAt = time.Now()
	}
	c.mu.Unlock()
	if due {
		go c.collect(context.Background(), time.Now())
	}
}

// collect stores the snapshot of every collected symbol that has none for the slot of now, or one with a
// failed part or an EPS whose sign is to be asked for, then drops the rows older than fundamentalsKeepDays and those of symbols no longer
// collected. It returns how many symbols failed. Symbols stay out of the log: they reveal holdings.
func (c *fundamentalsCollector) collect(ctx context.Context, now time.Time) int {
	if !c.runMu.TryLock() {
		return 0
	}
	defer c.runMu.Unlock()
	c.mu.Lock()
	c.kickedAt = now
	c.mu.Unlock()
	date := fundamentalsDate(now)
	var symbols []string
	for _, market := range []string{"KR", "US"} {
		got, err := c.s.collectedSymbols(ctx, market)
		if err != nil {
			log.Printf("fundamentals: tracked symbols: %v", err)
			return 1
		}
		symbols = append(symbols, got...)
	}
	stored, failed := 0, 0
	for _, sym := range symbols {
		prev, err := readFundamentals(ctx, c.s.db, sym)
		if err != nil {
			log.Printf("fundamentals: read: %v", err)
			return failed + 1
		}
		if prev != nil && prev.Date == date && !prev.hasUpstream() && !c.signDue(prev, now) {
			continue
		}
		snap, err := c.snapshot(ctx, sym, date, prev, now)
		if err != nil {
			if ctx.Err() != nil {
				return failed + 1
			}
			failed++
			continue
		}
		if err := storeFundamentals(ctx, c.s.db, sym, snap); err != nil {
			log.Printf("fundamentals: store: %v", err)
			failed++
			continue
		}
		stored++
		if snap.hasUpstream() || c.signDue(snap, now) {
			failed++
		}
	}
	if c.edgar != nil {
		n, err := c.backfillEdgar(ctx, symbols, now)
		stored += n
		if err != nil {
			log.Printf("fundamentals edgar: %v", err)
			failed++
		}
	}
	pruned, err := c.prune(ctx, symbols, now)
	if err != nil {
		log.Printf("fundamentals: prune: %v", err)
		failed++
	}
	log.Printf("fundamentals %s: %d symbols, %d stored, %d failed, %d rows pruned", date, len(symbols), stored, failed, pruned)
	if stored > 0 {
		// A symbol's first snapshot (a newly collected universe stock) rebuilds the grades it is compared in.
		c.s.updateGrades(ctx, now)
	}
	return failed
}

// prune deletes the rows dated before fundamentalsKeepDays ago and those of symbols not in tracked.
func (c *fundamentalsCollector) prune(ctx context.Context, tracked []string, now time.Time) (int64, error) {
	// A nil list would marshal to null, which json_each reads as one NULL row that matches nothing.
	list, err := json.Marshal(append([]string{}, tracked...))
	if err != nil {
		return 0, err
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -fundamentalsKeepDays).Format(shared.DateLayout)
	res, err := c.s.db.ExecContext(ctx, `DELETE FROM stock_fundamentals
		WHERE date < ? OR symbol NOT IN (SELECT value FROM json_each(?))`, keepFrom, string(list))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// snapshot fetches the quote of sym and, unless prev's are fresh, its statements. A failed quote is an
// error; failed statements keep prev's when it has any and are missingUpstream otherwise.
func (c *fundamentalsCollector) snapshot(ctx context.Context, sym, date string, prev *FundamentalsSnapshot, now time.Time) (*FundamentalsSnapshot, error) {
	market := stockMarketOf(sym)
	snap := &FundamentalsSnapshot{Date: date, Currency: stockCurrencyOf(sym), QuoteSource: "kis", Missing: map[string]string{}}
	q, ok, err := c.quote(ctx, sym)
	if err != nil {
		return nil, err
	}
	if !ok {
		for _, f := range []string{"price", "shares", "eps", "bps", "dps", "foreignRate"} {
			snap.Missing[f] = missingNotCovered
		}
		return snap, nil
	}
	snap.Price = &q.price
	snap.Shares = orMissing(snap.Missing, "shares", q.shares, missingNoData)
	if market == "KR" {
		if q.foreignHolder != nil && q.shares != nil {
			snap.ForeignRate = new(*q.foreignHolder / *q.shares * 100)
		} else {
			snap.Missing["foreignRate"] = missingNoData
		}
	} else {
		snap.Missing["foreignRate"] = missingNotApplicable
		snap.EPS = orMissing(snap.Missing, "eps", q.eps, missingNoData)
		snap.BPS = orMissing(snap.Missing, "bps", q.bps, missingNoData)
		c.signEPS(ctx, sym, snap, prev, now)
	}

	if prev != nil && prev.statementsAt != nil && now.Sub(time.Unix(*prev.statementsAt, 0)) < statementsTTL {
		snap.copyStatements(prev, market)
		return snap, nil
	}
	st, source, err := c.statements(ctx, sym, q, now)
	switch {
	case err != nil && prev != nil && prev.statementsAt != nil:
		// Keep the older statements; statementsAt stays old, so the next run asks again.
		snap.copyStatements(prev, market)
	case err != nil:
		for _, f := range statementFields[market] {
			snap.Missing[f] = missingUpstream
		}
		snap.StatementSource = source
	default:
		at := now.Unix()
		snap.statementsAt, snap.StatementSource, snap.Period = &at, source, st.period
		if market == "KR" {
			snap.EPS = orMissing(snap.Missing, "eps", st.eps, st.missing["eps"])
			snap.BPS = orMissing(snap.Missing, "bps", st.bps, st.missing["bps"])
		}
		snap.DPS = orMissing(snap.Missing, "dps", st.dps, st.missing["dps"])
	}
	return snap, nil
}

// quote asks KIS for the quote of sym; ok false: KIS does not quote it.
func (c *fundamentalsCollector) quote(ctx context.Context, sym string) (fundamentalsQuote, bool, error) {
	if stockMarketOf(sym) == "KR" {
		return c.kis.domesticFundamentals(ctx, sym)
	}
	c.mu.Lock()
	ex, ok := c.exchanges[sym]
	c.mu.Unlock()
	if ok {
		return c.kis.overseasFundamentals(ctx, sym, ex)
	}
	for _, ex := range kisExchanges {
		q, ok, err := c.kis.overseasFundamentals(ctx, sym, ex.code)
		if err != nil || ok {
			if ok {
				c.mu.Lock()
				c.exchanges[sym] = ex.code
				c.mu.Unlock()
			}
			return q, ok, err
		}
	}
	return fundamentalsQuote{}, false, nil
}

// statements fetches the statement fields of sym and names their source; a source without key
// answers missingNotConfigured and no error.
func (c *fundamentalsCollector) statements(ctx context.Context, sym string, q fundamentalsQuote, now time.Time) (fundamentalsStatements, *string, error) {
	if stockMarketOf(sym) == "US" {
		c.mu.Lock()
		ex := c.exchanges[sym]
		c.mu.Unlock()
		dps, err := c.kis.trailingDividends(ctx, sym, ex, now)
		return fundamentalsStatements{dps: &dps}, new("kis"), err
	}
	if !c.dart.configured() {
		return fundamentalsStatements{missing: missingAll(statementFields["KR"], missingNotConfigured)}, nil, nil
	}
	st, err := c.dart.annualStatements(ctx, sym, now)
	if err != nil {
		log.Printf("fundamentals dart: %v", err)
	}
	return st, new("dart"), err
}

func missingAll(fields []string, reason string) map[string]string {
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		out[f] = reason
	}
	return out
}

// orMissing returns v, recording reason for field when v is nil.
func orMissing(missing map[string]string, field string, v *float64, reason string) *float64 {
	if v == nil {
		if reason == "" {
			reason = missingNoData
		}
		missing[field] = reason
	}
	return v
}

func (f *FundamentalsSnapshot) hasUpstream() bool {
	for _, r := range f.Missing {
		if r == missingUpstream {
			return true
		}
	}
	return false
}

// copyStatements takes the statement fields of market from prev.
func (f *FundamentalsSnapshot) copyStatements(prev *FundamentalsSnapshot, market string) {
	f.statementsAt, f.StatementSource, f.Period = prev.statementsAt, prev.StatementSource, prev.Period
	if market == "KR" {
		f.EPS, f.BPS = prev.EPS, prev.BPS
	}
	f.DPS = prev.DPS
	for _, field := range statementFields[market] {
		if r, ok := prev.Missing[field]; ok {
			f.Missing[field] = r
		}
	}
}

// derive fills market cap, PER, PBR, dividend yield and ROE from the stored fields, with the reason
// of the input that is missing.
func (f *FundamentalsSnapshot) derive() {
	why := func(fields ...string) string {
		for _, field := range fields {
			if r, ok := f.Missing[field]; ok {
				return r
			}
		}
		return missingNoData
	}
	set := func(field string, v *float64, reason string) *float64 {
		if v == nil {
			f.Missing[field] = reason
		}
		return v
	}
	var mcap, per, pbr, yield, roe *float64
	if f.Price != nil && f.Shares != nil {
		mcap = new(*f.Price * *f.Shares)
	}
	f.MarketCap = set("marketCap", mcap, why("price", "shares"))

	perWhy := why("price", "eps")
	if f.Price != nil && f.EPS != nil {
		if *f.EPS > 0 {
			per = new(*f.Price / *f.EPS)
		} else {
			perWhy = missingDeficit
		}
	}
	f.PER = set("per", per, perWhy)

	pbrWhy, roeWhy := why("price", "bps"), why("eps", "bps")
	if f.BPS != nil && *f.BPS <= 0 {
		pbrWhy, roeWhy = missingImpaired, missingImpaired
	}
	if f.BPS != nil && *f.BPS > 0 {
		if f.Price != nil {
			pbr = new(*f.Price / *f.BPS)
		}
		if f.EPS != nil {
			roe = new(*f.EPS / *f.BPS * 100)
		}
	}
	f.PBR = set("pbr", pbr, pbrWhy)
	f.ROE = set("roe", roe, roeWhy)

	if f.Price != nil && f.DPS != nil && *f.Price > 0 {
		yield = new(*f.DPS / *f.Price * 100)
	}
	f.DividendYield = set("dividendYield", yield, why("price", "dps"))
}

// storeFundamentals writes snap (its stored fields; derived ones are not stored) as the row of its date.
func storeFundamentals(ctx context.Context, db *sql.DB, symbol string, snap *FundamentalsSnapshot) error {
	for _, v := range []*float64{snap.Price, snap.Shares, snap.EPS, snap.BPS, snap.DPS, snap.ForeignRate} {
		if !finiteOrNil(v) {
			return errors.New("invalid fundamentals values")
		}
	}
	missing, err := json.Marshal(snap.Missing)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO stock_fundamentals
		(symbol, date, currency, price, shares, eps, bps, dps, foreign_rate, period, quote_source, statement_source, statements_at, missing,
			income_end, income_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (symbol, date) DO UPDATE SET currency = excluded.currency, price = excluded.price,
			shares = excluded.shares, eps = excluded.eps, bps = excluded.bps, dps = excluded.dps,
			foreign_rate = excluded.foreign_rate, period = excluded.period, quote_source = excluded.quote_source,
			statement_source = excluded.statement_source, statements_at = excluded.statements_at, missing = excluded.missing,
			income_end = excluded.income_end, income_at = excluded.income_at`,
		symbol, snap.Date, snap.Currency, snap.Price, snap.Shares, snap.EPS, snap.BPS, snap.DPS, snap.ForeignRate,
		snap.Period, snap.QuoteSource, snap.StatementSource, snap.statementsAt, string(missing),
		snap.IncomeEnd, snap.incomeAt)
	return err
}

const fundamentalsColumns = `date, currency, price, shares, eps, bps, dps, foreign_rate, period,
	quote_source, statement_source, statements_at, missing, income_end, income_at`

// scanFundamentals reads one row of fundamentalsColumns without derived fields.
func scanFundamentals(row interface{ Scan(...any) error }) (*FundamentalsSnapshot, error) {
	f := &FundamentalsSnapshot{}
	var missing string
	if err := row.Scan(&f.Date, &f.Currency, &f.Price, &f.Shares, &f.EPS, &f.BPS, &f.DPS, &f.ForeignRate, &f.Period,
		&f.QuoteSource, &f.StatementSource, &f.statementsAt, &missing, &f.IncomeEnd, &f.incomeAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(missing), &f.Missing); err != nil {
		return nil, err
	}
	if f.Missing == nil {
		f.Missing = map[string]string{}
	}
	return f, nil
}

// readFundamentals reads the newest stored snapshot of symbol without derived fields, or nil.
func readFundamentals(ctx context.Context, q queryer, symbol string) (*FundamentalsSnapshot, error) {
	f, err := scanFundamentals(q.QueryRowContext(ctx, `SELECT `+fundamentalsColumns+` FROM stock_fundamentals
		WHERE symbol = ? ORDER BY date DESC LIMIT 1`, symbol))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

// latestFundamentals returns the newest snapshot of each symbol that has one, with the derived ratios
// filled. It reads shared market data and does not check who tracks the symbols; handlers must answer
// only for the session account's own.
func latestFundamentals(ctx context.Context, q queryer, symbols []string) (map[string]FundamentalsSnapshot, error) {
	out := make(map[string]FundamentalsSnapshot, len(symbols))
	for _, sym := range symbols {
		f, err := readFundamentals(ctx, q, sym)
		if err != nil {
			return nil, err
		}
		if f != nil {
			f.DividendSource = f.StatementSource
			if stockMarketOf(sym) == "US" {
				if err := f.yahooDividends(ctx, q, sym); err != nil {
					return nil, err
				}
			}
			f.derive()
			out[sym] = *f
		}
	}
	return out, nil
}

// yahooFreshDays: Yahoo's history of a stock is used while its newest close is at most this much older
// than the snapshot.
const yahooFreshDays = 14

// yahooDividends replaces the dividend per share by the sum of Yahoo's stored distributions with an
// ex-date in the year up to the snapshot, on today's share basis. A stock without a current Yahoo
// history keeps the stored one.
func (f *FundamentalsSnapshot) yahooDividends(ctx context.Context, q queryer, symbol string) error {
	day, err := time.Parse(shared.DateLayout, f.Date)
	if err != nil {
		return err
	}
	var fresh bool
	var sum float64
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stock_yahoo_candles WHERE symbol = ?1 AND date >= ?2),
		(SELECT coalesce(sum(amount), 0.0) FROM stock_dividends WHERE symbol = ?1 AND date > ?3 AND date <= ?4)`,
		symbol, day.AddDate(0, 0, -yahooFreshDays).Format(shared.DateLayout), day.AddDate(-1, 0, 0).Format(shared.DateLayout),
		f.Date).Scan(&fresh, &sum); err != nil || !fresh {
		return err
	}
	f.DPS, f.DividendSource = &sum, new("yahoo")
	delete(f.Missing, "dps")
	return nil
}

// fundamentalsSince returns the stored snapshots of symbol dated from on, oldest first, with the
// derived ratios filled: the grades read the value and quality inputs (#14) as of each graded day.
// Like latestFundamentals it does not check who tracks the symbol.
func fundamentalsSince(ctx context.Context, q queryer, symbol, from string) ([]FundamentalsSnapshot, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+fundamentalsColumns+` FROM stock_fundamentals
		WHERE symbol = ? AND date >= ? ORDER BY date`, symbol, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FundamentalsSnapshot
	for rows.Next() {
		f, err := scanFundamentals(rows)
		if err != nil {
			return nil, err
		}
		f.derive()
		out = append(out, *f)
	}
	return out, rows.Err()
}

// getStockFundamentals answers from the stored snapshots only. A tracked symbol without one starts a
// background run, so a newly watched stock does not wait for the next daily slot.
func (s *Server) getStockFundamentals(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out := StockFundamentals{
		Symbol:     symbol,
		Currency:   stockCurrencyOf(symbol),
		Configured: s.stocks.kis != nil,
		Tracked:    slices.Contains(tracked, symbol),
	}
	if out.Tracked {
		got, err := latestFundamentals(r.Context(), s.db, []string{symbol})
		if err != nil {
			shared.InternalError(w, "read fundamentals", err)
			return
		}
		if f, ok := got[symbol]; ok {
			out.Latest = &f
		} else if s.fundamentals != nil {
			s.fundamentals.kick()
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
