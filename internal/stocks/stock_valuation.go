package stocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Multiple valuation bands (#35): GET /api/stocks/valuation?symbol= shows a watchlist stock's PER, PBR, PSR
// and EV/EBITDA today against their own daily history over the last five and ten years (percentile
// bands). Nothing is scraped from valuation sites; both inputs are what the server already reads:
//   - statements, one row per fiscal quarter (stock_valuation_periods): trailing-twelve-month revenue,
//     operating income, depreciation and amortization, net income (owners of the parent) and EPS, and the
//     quarter-end equity (owners of the parent), cash, interest-bearing debt and share count. US stocks
//     from SEC EDGAR XBRL company facts (stock_valuation_edgar.go, keyless), domestic ones from the
//     OpenDART quarterly, half-year and business reports (stock_valuation_dart.go, DART_API_KEY).
//   - prices: the stored daily closes, Yahoo's (split-adjusted, not dividend-adjusted) when the symbol
//     has them, else Toss's.
//
// A trading day uses the newest quarter filed before it, so no day sees a report before it was public,
// and none older than valuationStaleDays after its quarter end. Per-share figures are stored on the
// share basis of their fetch and put on the closes' basis with the stored splits. Days whose multiple
// is undefined (a loss, negative equity, EV at or below zero) are left out of the bands.
//
// Only watchlist symbols are fetched, and only when a stock tab asks, in the background: the request
// answers with what is stored. A symbol is fetched again valuationTTL after the last fetch (recorded in
// stock_event_fetches as 'edgar-valuation' or 'dart-valuation'); its rows go once that record is pruned.

const (
	edgarValuationSource = "edgar-valuation"
	dartValuationSource  = "dart-valuation"
	valuationTTL         = 7 * 24 * time.Hour
	valuationRetry       = 30 * time.Minute
	// valuationFetchTimeout bounds one fetch: a domestic stock's first one reads about 48 reports.
	valuationFetchTimeout = 5 * time.Minute
	// valuationYears is the longest band; statements are read a year further back so that the first
	// quarters have the fiscal year before them.
	valuationYears = 10
	// valuationRecentDays: after its first fetch a domestic stock asks DART only for the reports of
	// quarters that ended this recently (the older ones are stored or do not exist).
	valuationRecentDays = 400
	// valuationStaleDays: a quarter values the days up to this long after its end. The next report is
	// due within 45 days of the next quarter's end (90 days for a business report), so a company that
	// files keeps every day covered.
	valuationStaleDays = 200
	// valuationMinDays: a band needs about a year of trading days with a value.
	valuationMinDays = 250
	// valuationStatementQuarters: the newest stored quarters the answer lists for the financials table,
	// enough for three fiscal years before the newest quarter and its year-over-year change.
	valuationStatementQuarters = 16
)

// Reason a multiple is undefined beyond the fundamentals' (missingNoData, missingDeficit, missingImpaired).
const missingNegativeEV = "negative-ev" // cash above market cap and debt

// valuationMetrics are the multiples in answer order, and valuationBandYears the band windows.
var (
	valuationMetrics   = []string{"per", "pbr", "psr", "evEbitda"}
	valuationBandYears = []int{5, valuationYears}
)

// Flows of a valuationPeriod, each over the trailing twelve months.
const (
	flowRevenue = iota
	flowOperating
	flowDepreciation // depreciation and amortization
	flowNetIncome    // attributable to the owners of the parent
	flowEPS          // per share, on the period's share basis
	flowCount
)

type flowSet [flowCount]*float64

// valuationPeriod is one stored fiscal quarter of a symbol. filed is the date its figures became public;
// basis the date whose share count EPS and shares are expressed in (the fetch's market date).
type valuationPeriod struct {
	end, filed, basis string
	flows             flowSet
	// At the quarter end; debt is interest-bearing (borrowings, bonds, commercial paper), shares the
	// diluted weighted average (US) or the outstanding count (domestic).
	equity, cash, debt, shares *float64
}

// ValuationBand is one multiple over one window ending on the answer's date. Days counts the trading days
// with a value; the percentiles and Rank (where the current value lies among those days, 0 lowest, 1
// highest) are null below valuationMinDays of them or without a current value.
type ValuationBand struct {
	Years int      `json:"years"`
	From  *string  `json:"from"` // first day with a value
	Days  int      `json:"days"`
	P10   *float64 `json:"p10"`
	P25   *float64 `json:"p25"`
	P50   *float64 `json:"p50"`
	P75   *float64 `json:"p75"`
	P90   *float64 `json:"p90"`
	Rank  *float64 `json:"rank"`
}

// ValuationMetric is one multiple: its value on the answer's date (Missing names why it is null) and its
// bands, five then ten years.
type ValuationMetric struct {
	ID      string          `json:"id"`
	Current *float64        `json:"current"`
	Missing *string         `json:"missing"`
	Bands   []ValuationBand `json:"bands"`
}

// ValuationPoint is the multiples of one trading day; the series keeps each month's last one.
type ValuationPoint struct {
	Date     string   `json:"date"`
	PER      *float64 `json:"per"`
	PBR      *float64 `json:"pbr"`
	PSR      *float64 `json:"psr"`
	EVEBITDA *float64 `json:"evEbitda"`
}

// ValuationQuarter names the quarter the current values come from.
type ValuationQuarter struct {
	End   string `json:"end"`
	Filed string `json:"filed"`
}

// ValuationStatement is one stored quarter as filed: revenue, operating income and net income (owners
// of the parent) over the trailing twelve months to End, and equity (owners of the parent) at End, in
// the symbol's currency; nil where the filing did not give it.
type ValuationStatement struct {
	End             string   `json:"end"`
	Filed           string   `json:"filed"`
	Revenue         *float64 `json:"revenue"`
	OperatingIncome *float64 `json:"operatingIncome"`
	NetIncome       *float64 `json:"netIncome"`
	Equity          *float64 `json:"equity"`
}

// StockValuation answers GET /api/stocks/valuation. Tracked: on the session account's watchlist;
// otherwise nothing is fetched or answered. Status: "ok"; "pending" (not fetched yet); "failed" (the
// last fetch failed, the stored quarters are used); "unconfigured" (a domestic symbol without
// DART_API_KEY). Date is the newest stored close, Quarter the quarter that values it. Statements are the
// newest valuationStatementQuarters stored quarters, oldest first.
type StockValuation struct {
	Symbol      string               `json:"symbol"`
	Currency    string               `json:"currency"`
	Tracked     bool                 `json:"tracked"`
	Status      string               `json:"status"`
	Source      string               `json:"source"` // "edgar" or "dart"
	FetchedAt   *string              `json:"fetchedAt"`
	Quarters    int                  `json:"quarters"`    // stored quarters
	PriceSource *string              `json:"priceSource"` // "yahoo" or "toss"; null without closes
	Date        *string              `json:"date"`
	Quarter     *ValuationQuarter    `json:"quarter"`
	Metrics     []ValuationMetric    `json:"metrics"`
	Series      []ValuationPoint     `json:"series"` // oldest first, the last trading day of each month and Date
	Statements  []ValuationStatement `json:"statements"`
}

// valuationStatements lists the newest valuationStatementQuarters of periods (oldest first) as filed.
func valuationStatements(periods []valuationPeriod) []ValuationStatement {
	out := []ValuationStatement{}
	for _, p := range periods[max(0, len(periods)-valuationStatementQuarters):] {
		out = append(out, ValuationStatement{End: p.end, Filed: p.filed, Revenue: p.flows[flowRevenue],
			OperatingIncome: p.flows[flowOperating], NetIncome: p.flows[flowNetIncome], Equity: p.equity})
	}
	return out
}

type valuationService struct {
	s     *Server
	edgar *edgarSource // own ticker table; guarded by fetchMu
	dart  *dartSource  // stocksService.dart, shared with the events and fundamentals
	// autoRefresh lets a read start a background fetch; tests fetch themselves.
	autoRefresh bool

	fetchMu sync.Mutex // one fetch at a time
	mu      sync.Mutex // guards the maps below
	// failedAt: symbol -> last failed fetch, cleared by a good one.
	failedAt map[string]time.Time
	running  map[string]bool
}

func newValuationService(s *Server) *valuationService {
	return &valuationService{
		s:           s,
		edgar:       newEdgarSource(s.stocks.owner),
		dart:        s.stocks.dart,
		autoRefresh: true,
		failedAt:    map[string]time.Time{},
		running:     map[string]bool{},
	}
}

// valuationSourceOf is the statement source of symbol and its fetch record's source.
func valuationSourceOf(symbol string) (source, ledger string) {
	if stockMarketOf(symbol) == "KR" {
		return "dart", dartValuationSource
	}
	return "edgar", edgarValuationSource
}

// addYears moves a YYYY-MM-DD date by years.
func addYears(date string, years int) string {
	t, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return ""
	}
	return t.AddDate(years, 0, 0).Format(shared.DateLayout)
}

// multiples values one day at close (on the closes' share basis) with period p; adj turns p's per-share
// figures to the closes' basis (multiply EPS, divide shares). Each null multiple has its reason, the others
// an empty one.
func (p *valuationPeriod) multiples(close, adj float64) (vals [4]*float64, why [4]string) {
	for i := range why {
		why[i] = missingNoData
	}
	var mcap *float64
	if p.shares != nil && *p.shares > 0 {
		mcap = new(close * *p.shares / adj)
	}
	ratio := func(i int, num *float64, den *float64, below string) {
		switch {
		case num == nil || den == nil:
		case *den <= 0:
			why[i] = below
		default:
			vals[i], why[i] = new(*num / *den), ""
		}
	}
	if eps := p.flows[flowEPS]; eps != nil {
		ratio(0, &close, new(*eps*adj), missingDeficit)
	} else {
		ratio(0, mcap, p.flows[flowNetIncome], missingDeficit)
	}
	ratio(1, mcap, p.equity, missingImpaired)
	ratio(2, mcap, p.flows[flowRevenue], missingNoData)
	if op, da := p.flows[flowOperating], p.flows[flowDepreciation]; mcap != nil && op != nil && da != nil && p.cash != nil {
		ebitda := *op + *da
		ev := *mcap - *p.cash
		if p.debt != nil {
			ev += *p.debt
		}
		switch {
		case ebitda <= 0:
			why[3] = missingDeficit
		case ev <= 0:
			why[3] = missingNegativeEV
		default:
			vals[3], why[3] = new(ev/ebitda), ""
		}
	}
	for i, v := range vals {
		if v != nil && (math.IsInf(*v, 0) || math.IsNaN(*v)) {
			vals[i], why[i] = nil, missingNoData
		}
	}
	return vals, why
}

// valuationDays values every close with the newest period filed before its day, no more than
// valuationStaleDays after that period's end. A multiple that period has no figures for (no-data, not a
// loss) comes from the newest older one that has them within the same span: some companies tag a figure
// only in their annual report. periods may come in any order; closes are oldest first. used[k] is the
// index in periods of the newest period that valued closes[k], -1 for none.
func valuationDays(periods []valuationPeriod, closes []dailyClose, splits []stockSplit, today string) (vals [][4]*float64, why [][4]string, used []int) {
	order := make([]int, len(periods))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(periods[a].filed, periods[b].filed) })
	vals, why, used = make([][4]*float64, len(closes)), make([][4]string, len(closes)), make([]int, len(closes))
	// avail are the periods filed so far, newest end first.
	var avail []int
	next := 0
	adj := map[string]float64{}
	for k, c := range closes {
		for ; next < len(order) && periods[order[next]].filed < c.date; next++ {
			i := order[next]
			at, _ := slices.BinarySearchFunc(avail, periods[i].end, func(j int, end string) int { return strings.Compare(end, periods[j].end) })
			avail = slices.Insert(avail, at, i)
		}
		used[k] = -1
		why[k] = [4]string{missingNoData, missingNoData, missingNoData, missingNoData}
		for _, i := range avail {
			p := &periods[i]
			if dayDiff(p.end, c.date) > valuationStaleDays {
				break
			}
			a, ok := adj[p.basis]
			if !ok {
				a = splitRatio(splits, today, p.basis)
				adj[p.basis] = a
			}
			v, w := p.multiples(c.close, a)
			open := false
			for m := range v {
				if vals[k][m] == nil && why[k][m] == missingNoData && (used[k] < 0 || w[m] != missingNoData) {
					vals[k][m], why[k][m] = v[m], w[m]
				}
				open = open || vals[k][m] == nil && why[k][m] == missingNoData
			}
			if used[k] < 0 {
				used[k] = i
			}
			if !open {
				break
			}
		}
	}
	return vals, why, used
}

// valuationBand sums up metric i over the closes dated after from (the last close included).
func valuationBand(years int, closes []dailyClose, vals [][4]*float64, i int) ValuationBand {
	b := ValuationBand{Years: years}
	if len(closes) == 0 {
		return b
	}
	from := addYears(closes[len(closes)-1].date, -years)
	var xs []float64
	for k, c := range closes {
		if c.date <= from || vals[k][i] == nil {
			continue
		}
		if b.From == nil {
			b.From = new(c.date)
		}
		xs = append(xs, *vals[k][i])
	}
	b.Days = len(xs)
	current := vals[len(vals)-1][i]
	if b.Days < valuationMinDays || current == nil {
		return b
	}
	rank := percentileOf(*current, xs)
	slices.Sort(xs)
	b.P10, b.P25, b.P50 = new(quantile(xs, 0.1)), new(quantile(xs, 0.25)), new(quantile(xs, 0.5))
	b.P75, b.P90, b.Rank = new(quantile(xs, 0.75)), new(quantile(xs, 0.9)), &rank
	return b
}

// valuationAnswer fills out's date, quarter, metrics and series from the stored periods and closes.
func valuationAnswer(out *StockValuation, periods []valuationPeriod, closes []dailyClose, splits []stockSplit, today string) {
	out.Metrics = make([]ValuationMetric, len(valuationMetrics))
	for i, id := range valuationMetrics {
		out.Metrics[i] = ValuationMetric{ID: id, Missing: new(missingNoData), Bands: []ValuationBand{}}
		for _, y := range valuationBandYears {
			out.Metrics[i].Bands = append(out.Metrics[i].Bands, ValuationBand{Years: y})
		}
	}
	out.Series = []ValuationPoint{}
	if len(closes) == 0 {
		return
	}
	vals, why, used := valuationDays(periods, closes, splits, today)
	last := len(closes) - 1
	out.Date = new(closes[last].date)
	if p := used[last]; p >= 0 {
		out.Quarter = &ValuationQuarter{End: periods[p].end, Filed: periods[p].filed}
	}
	for i := range valuationMetrics {
		m := &out.Metrics[i]
		m.Current = vals[last][i]
		if m.Current != nil {
			m.Missing = nil
		} else {
			m.Missing = new(why[last][i])
		}
		for k, y := range valuationBandYears {
			m.Bands[k] = valuationBand(y, closes, vals, i)
		}
	}
	from := addYears(closes[last].date, -valuationYears)
	for k, c := range closes {
		if c.date <= from || k < last && closes[k+1].date[:7] == c.date[:7] {
			continue
		}
		v := vals[k]
		if v[0] == nil && v[1] == nil && v[2] == nil && v[3] == nil {
			continue
		}
		out.Series = append(out.Series, ValuationPoint{Date: c.date, PER: v[0], PBR: v[1], PSR: v[2], EVEBITDA: v[3]})
	}
}

const valuationColumns = `period_end, filed, basis, revenue, operating_income, depreciation, net_income, eps,
	equity, cash, debt, shares`

// loadPeriods reads the stored quarters of symbol, oldest first.
func (v *valuationService) loadPeriods(ctx context.Context, symbol string) ([]valuationPeriod, error) {
	rows, err := v.s.db.QueryContext(ctx, `SELECT `+valuationColumns+` FROM stock_valuation_periods
		WHERE symbol = ? ORDER BY period_end`, symbol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []valuationPeriod
	for rows.Next() {
		var p valuationPeriod
		f := &p.flows
		if err := rows.Scan(&p.end, &p.filed, &p.basis, &f[flowRevenue], &f[flowOperating], &f[flowDepreciation],
			&f[flowNetIncome], &f[flowEPS], &p.equity, &p.cash, &p.debt, &p.shares); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// save replaces the stored quarters of symbol and records the fetch in the same transaction, then drops
// the quarters of symbols whose fetch record was pruned (off every watchlist for 60 days).
func (v *valuationService) save(ctx context.Context, symbol string, periods []valuationPeriod, now time.Time) error {
	source, ledger := valuationSourceOf(symbol)
	tx, err := v.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_valuation_periods WHERE symbol = ?`, symbol); err != nil {
		return err
	}
	for _, p := range periods {
		f := p.flows
		for _, x := range append(f[:], p.equity, p.cash, p.debt, p.shares) {
			if !finiteOrNil(x) {
				return errors.New("invalid valuation figures")
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_valuation_periods (symbol, period_end, source, filed, basis,
			revenue, operating_income, depreciation, net_income, eps, equity, cash, debt, shares)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, symbol, p.end, source, p.filed, p.basis,
			f[flowRevenue], f[flowOperating], f[flowDepreciation], f[flowNetIncome], f[flowEPS],
			p.equity, p.cash, p.debt, p.shares); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES (?, ?, ?, '[]')
		ON CONFLICT (source, key) DO UPDATE SET fetched_at = excluded.fetched_at, events = excluded.events`,
		ledger, symbol, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_valuation_periods WHERE NOT EXISTS (SELECT 1 FROM stock_event_fetches f
		WHERE f.key = stock_valuation_periods.symbol
		AND f.source = CASE stock_valuation_periods.source WHEN 'dart' THEN ? ELSE ? END)`,
		dartValuationSource, edgarValuationSource); err != nil {
		return err
	}
	return tx.Commit()
}

// fetchedAt is when symbol's statements were last fetched; nil: never.
func (v *valuationService) fetchedAt(ctx context.Context, symbol string) (*time.Time, error) {
	_, ledger := valuationSourceOf(symbol)
	var at int64
	err := v.s.db.QueryRowContext(ctx, `SELECT fetched_at FROM stock_event_fetches WHERE source = ? AND key = ?`,
		ledger, symbol).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return new(time.Unix(at, 0)), nil
}

// fetch reads symbol's statements and stores its quarters. Symbols stay out of the log: they reveal
// holdings.
func (v *valuationService) fetch(ctx context.Context, symbol string, now time.Time) error {
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, valuationFetchTimeout)
	defer cancel()
	err := v.fetchLocked(ctx, symbol, now)
	v.mu.Lock()
	if err != nil {
		v.failedAt[symbol] = now
	} else {
		delete(v.failedAt, symbol)
	}
	v.mu.Unlock()
	if err != nil {
		log.Printf("valuation: %v", err)
	}
	return err
}

func (v *valuationService) fetchLocked(ctx context.Context, symbol string, now time.Time) error {
	splits, err := loadSplits(ctx, v.s.db, symbol)
	if err != nil {
		return err
	}
	var periods []valuationPeriod
	if stockMarketOf(symbol) == "KR" {
		periods, err = v.fetchDart(ctx, symbol, splits, now)
		if err != nil {
			return fmt.Errorf("dart: %w", err)
		}
	} else {
		periods, err = v.fetchEdgar(ctx, symbol, splits, now)
		if err != nil {
			return fmt.Errorf("edgar: %w", err)
		}
	}
	return v.save(ctx, symbol, periods, now)
}

func (v *valuationService) recentlyFailed(symbol string, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	at, ok := v.failedAt[symbol]
	return ok && now.Sub(at) < valuationRetry
}

// refreshLater fetches symbol in the background unless a fetch of it is running.
func (v *valuationService) refreshLater(symbol string) {
	v.mu.Lock()
	start := v.autoRefresh && !v.running[symbol]
	if start {
		v.running[symbol] = true
	}
	v.mu.Unlock()
	if !start {
		return
	}
	go func() {
		_ = v.fetch(context.Background(), symbol, time.Now())
		v.mu.Lock()
		delete(v.running, symbol)
		v.mu.Unlock()
	}()
}

// valuationCloses reads symbol's stored closes from since on, Yahoo's when it has any, else Toss's.
func valuationCloses(ctx context.Context, q queryer, symbol, since string) ([]dailyClose, string, error) {
	closes, err := loadDailyCloses(ctx, q, `SELECT date, close FROM stock_yahoo_candles WHERE symbol = ? AND date >= ? ORDER BY date`, symbol, since)
	if err != nil || len(closes) > 0 {
		return closes, "yahoo", err
	}
	closes, err = loadDailyCloses(ctx, q, tossClosesQuery, symbol, since)
	return closes, "toss", err
}

// answer is one symbol for an account: the bands of a tracked symbol from what is stored, starting a
// background fetch when the statements are due.
func (v *valuationService) answer(ctx context.Context, symbol string, tracked bool, now time.Time) (StockValuation, error) {
	source, _ := valuationSourceOf(symbol)
	out := StockValuation{Symbol: symbol, Currency: stockCurrencyOf(symbol), Tracked: tracked, Status: "ok", Source: source,
		Statements: []ValuationStatement{}}
	valuationAnswer(&out, nil, nil, nil, "")
	if source == "dart" && !v.dart.configured() {
		out.Status = "unconfigured"
		return out, nil
	}
	if !tracked {
		return out, nil
	}
	at, err := v.fetchedAt(ctx, symbol)
	if err != nil {
		return out, err
	}
	failed := v.recentlyFailed(symbol, now)
	if !failed && (at == nil || now.Sub(*at) >= valuationTTL) {
		v.refreshLater(symbol)
	}
	switch {
	case failed:
		out.Status = "failed"
	case at == nil:
		out.Status = "pending"
	}
	if at != nil {
		out.FetchedAt = new(at.UTC().Format(time.RFC3339))
	}
	periods, err := v.loadPeriods(ctx, symbol)
	if err != nil {
		return out, err
	}
	out.Quarters = len(periods)
	if len(periods) == 0 {
		return out, nil
	}
	out.Statements = valuationStatements(periods)
	today := marketToday(symbol, now)
	// A day of the oldest band may use a quarter that ended up to valuationStaleDays before it.
	closes, priceSource, err := valuationCloses(ctx, v.s.db, symbol, addYears(today, -valuationYears-1))
	if err != nil {
		return out, err
	}
	splits, err := loadSplits(ctx, v.s.db, symbol)
	if err != nil {
		return out, err
	}
	if len(closes) > 0 {
		out.PriceSource = &priceSource
	}
	valuationAnswer(&out, periods, closes, splits, today)
	return out, nil
}

// getStockValuation serves GET /api/stocks/valuation?symbol=.
func (s *Server) getStockValuation(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "stock valuation: read tracked symbols", err)
		return
	}
	out, err := s.valuations.answer(r.Context(), symbol, slices.Contains(tracked, symbol), time.Now())
	if err != nil {
		shared.InternalError(w, "stock valuation", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
