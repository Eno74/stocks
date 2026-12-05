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

// Earnings surprise (#31): GET /api/stocks/earnings-surprise?symbol= shows, quarter by quarter, how far a
// US watchlist stock's EPS came out above or below what analysts expected. The expectation is Alpha
// Vantage EARNINGS (the events' key): each reported quarter's mean analyst EPS estimate, with the EPS
// Alpha Vantage records as reported (the company's adjusted figure, the basis most estimates are made
// on). The actual is the GAAP diluted (else basic) EPS the company filed with SEC EDGAR (XBRL company
// concept, keyless): a 10-Q's three months, or for the fourth quarter the 10-K's year less the first
// nine months. Both surprises are shown, as the two bases differ by one-off items and stock pay.
//
// Domestic stocks are not covered: Alpha Vantage has no estimates for them, and the stored KIS consensus
// is a 12-month forward blend of two fiscal years, never the estimate of the year a report covers.
//
// Only watchlist symbols are fetched, and only when a stock tab asks, in the background: the request
// answers with what is stored (stock_quarterly_eps). Alpha Vantage is asked again 30 days after the last
// call, or daily for two weeks after a release (the disclosure timeline's) it does not list yet; EDGAR
// weekly, or daily for 75 days after a release until a filing after it is stored. The Alpha Vantage
// calls are recorded in stock_event_fetches ('alphavantage-earnings') and share the events' and
// estimates' alphaVantageDailyCalls, at most alphaVantageEarningsCalls of them in any 24 hours.

const (
	// alphaVantageEarningsSource and edgarEPSSource key the fetches in stock_event_fetches.
	alphaVantageEarningsSource = "alphavantage-earnings"
	edgarEPSSource             = "edgar-eps"
	alphaVantageEarningsCalls  = 5
	alphaVantageEarningsTTL    = 30 * 24 * time.Hour
	edgarEPSTTL                = 7 * 24 * time.Hour
	// surpriseRecheck spaces the fetches after a release; a day keeps the Alpha Vantage call count
	// exact (a key fetched twice within 24 hours counts once).
	surpriseRecheck = 24 * time.Hour
	// alphaVantageEarningsWindow and edgarEPSWindow are the days after a release the sources are asked
	// daily for it: Alpha Vantage lists results within days, a 10-K may come two months later.
	alphaVantageEarningsWindow = 14
	edgarEPSWindow             = 75
	// surpriseReleaseSlack: a stored quarter reported or filed this many days before a release is
	// still that release (Alpha Vantage's date may differ from the 8-K's by a day or two).
	surpriseReleaseSlack = 3
	surpriseRetry        = 30 * time.Minute
	surpriseFetchTimeout = 2 * time.Minute
	// surpriseQuarters bounds the quarters stored and answered (three years), surpriseStatQuarters
	// the newest ones the stats count (two years).
	surpriseQuarters     = 12
	surpriseStatQuarters = 8
	// surpriseMatchDays: an EDGAR quarter ending this close to Alpha Vantage's fiscal date is that
	// quarter (52/53-week years end on a weekday near the month end Alpha Vantage gives).
	surpriseMatchDays = 15
	// surpriseMinEstimate: below this estimate (in dollars) the percentage says nothing.
	surpriseMinEstimate = 0.01
)

// EarningsSurprise is one reported quarter. Estimate is Alpha Vantage's mean analyst estimate,
// Reported its record of the EPS as announced (usually adjusted); Actual is the GAAP EPS filed with
// SEC, on today's share basis. Surprises are (EPS - Estimate) / |Estimate| (0.05 = 5% above).
type EarningsSurprise struct {
	Quarter string  `json:"quarter"` // fiscal quarter end, as Alpha Vantage gives it
	Date    *string `json:"date"`    // the report date
	Timing  *string `json:"timing"`  // "pre", "post" or nil
	// Estimate is nil when Alpha Vantage has none.
	Estimate         *float64 `json:"estimate"`
	Reported         *float64 `json:"reported"`
	ReportedSurprise *float64 `json:"reportedSurprise"`
	Actual           *float64 `json:"actual"`
	// ActualDerived: a fourth quarter, the year less the first nine months.
	ActualDerived  bool     `json:"actualDerived"`
	ActualFiled    *string  `json:"actualFiled"` // the filing date of Actual
	ActualSurprise *float64 `json:"actualSurprise"`
}

// SurpriseStat sums up the newest surpriseStatQuarters quarters on one basis.
type SurpriseStat struct {
	Basis  string   `json:"basis"` // "gaap" (Actual) or "adjusted" (Reported)
	Count  int      `json:"count"` // quarters with that surprise
	Beat   int      `json:"beat"`  // above the estimate
	Miss   int      `json:"miss"`  // below it
	Mean   *float64 `json:"mean"`
	Median *float64 `json:"median"`
}

// StockEarningsSurprise answers GET /api/stocks/earnings-surprise. Covered: a US symbol. Tracked: on the
// session account's watchlist; otherwise nothing is fetched or answered. Status: "ok"; "pending" (Alpha
// Vantage not asked yet); "failed" (the last fetch failed, the stored quarters are answered);
// "unconfigured" (ALPHAVANTAGE_API_KEY is not set). EstimatesAt and ActualsAt: the last fetches.
type StockEarningsSurprise struct {
	Symbol      string             `json:"symbol"`
	Covered     bool               `json:"covered"`
	Tracked     bool               `json:"tracked"`
	Status      string             `json:"status"`
	EstimatesAt *string            `json:"estimatesAt"`
	ActualsAt   *string            `json:"actualsAt"`
	Quarters    []EarningsSurprise `json:"quarters"` // newest first
	Stats       []SurpriseStat     `json:"stats"`    // "gaap", then "adjusted"
}

// quarterlyEPS is one stored row of stock_quarterly_eps.
type quarterlyEPS struct {
	periodEnd string
	date      *string // Alpha Vantage: report date; EDGAR: filing date
	timing    *string
	estimate  *float64
	eps       *float64
	derived   bool
}

type surpriseService struct {
	s     *Server
	av    *alphaVantageSource
	edgar *edgarSource // own ticker table; guarded by fetchMu
	// autoRefresh lets a read start a background fetch; tests fetch themselves.
	autoRefresh bool

	fetchMu sync.Mutex // one fetch at a time
	mu      sync.Mutex // guards the maps below
	// failedAt: symbol -> last failed fetch, cleared by a good one.
	failedAt map[string]time.Time
	running  map[string]bool
}

func newSurpriseService(s *Server) *surpriseService {
	return &surpriseService{
		s:           s,
		av:          newAlphaVantageSource(),
		edgar:       newEdgarSource(s.stocks.owner),
		autoRefresh: true,
		failedAt:    map[string]time.Time{},
		running:     map[string]bool{},
	}
}

// alphaVantageEarnings parses an EARNINGS answer into the reported quarters, newest first, at most
// surpriseQuarters. Figures are decimal strings or "None".
func alphaVantageEarnings(data []byte) ([]quarterlyEPS, error) {
	var body struct {
		Quarters []struct {
			End      string `json:"fiscalDateEnding"`
			Date     string `json:"reportedDate"`
			Reported string `json:"reportedEPS"`
			Estimate string `json:"estimatedEPS"`
			Time     string `json:"reportTime"`
		} `json:"quarterlyEarnings"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("%w: malformed earnings", errStockEventUpstream)
	}
	figure := func(s string) *float64 {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return &v
	}
	var out []quarterlyEPS
	for _, q := range body.Quarters {
		if _, err := time.Parse(shared.DateLayout, q.End); err != nil {
			continue
		}
		row := quarterlyEPS{periodEnd: q.End, estimate: figure(q.Estimate), eps: figure(q.Reported)}
		if _, err := time.Parse(shared.DateLayout, q.Date); err == nil {
			row.date = new(q.Date)
		}
		switch q.Time {
		case "pre-market":
			row.timing = new("pre")
		case "post-market":
			row.timing = new("post")
		}
		if row.estimate != nil || row.eps != nil {
			out = append(out, row)
		}
	}
	slices.SortFunc(out, func(a, b quarterlyEPS) int { return strings.Compare(b.periodEnd, a.periodEnd) })
	return out[:min(len(out), surpriseQuarters)], nil
}

// edgarDays is the length of a fact's period in days; -1 without a start.
func edgarDays(f edgarFact) int {
	if f.Start == "" {
		return -1
	}
	return dayDiff(f.Start, f.End)
}

// edgarQuarters turns EPS facts into fiscal quarters, newest first, at most surpriseQuarters: each
// period's latest filed value from a 10-Q or 10-K, put on today's share basis with the splits after its
// filing (a filing restates the periods it shows for the splits before it). A quarter of 80 to 100 days
// is taken as filed; a fiscal year (edgarMinYear to edgarMaxYear days) without its last quarter gives
// that quarter as the year less the nine months from the same start, or less its three quarters.
func edgarQuarters(facts []edgarFact, splits []stockSplit, today string) []quarterlyEPS {
	type period struct{ start, end string }
	latest := map[period]edgarFact{}
	for _, f := range facts {
		if f.Start == "" || !strings.HasPrefix(f.Form, "10-Q") && !strings.HasPrefix(f.Form, "10-K") {
			continue
		}
		p := period{f.Start, f.End}
		if old, ok := latest[p]; !ok || f.Filed > old.Filed {
			latest[p] = f
		}
	}
	value := func(f edgarFact) float64 { return f.Val * splitRatio(splits, today, f.Filed) }
	quarters := map[string]quarterlyEPS{}
	var years []edgarFact
	for _, f := range latest {
		switch days := edgarDays(f); {
		case days >= 80 && days <= 100:
			if old, ok := quarters[f.End]; !ok || f.Filed > *old.date {
				quarters[f.End] = quarterlyEPS{periodEnd: f.End, date: new(f.Filed), eps: new(value(f))}
			}
		case days >= edgarMinYear && days <= edgarMaxYear:
			years = append(years, f)
		}
	}
	for _, y := range years {
		if _, ok := quarters[y.End]; ok {
			continue
		}
		var nine *edgarFact
		var three []edgarFact
		for _, f := range latest {
			switch days := edgarDays(f); {
			case days >= 250 && days <= 290 && abs(dayDiff(y.Start, f.Start)) <= 3 && (nine == nil || f.Filed > nine.Filed):
				nine = new(f)
			case days >= 80 && days <= 100 && f.Start >= addDate(y.Start, -3) && dayDiff(f.End, y.End) > 45:
				three = append(three, f)
			}
		}
		filed, rest := y.Filed, 0.0
		switch {
		case nine != nil:
			filed, rest = max(filed, nine.Filed), value(*nine)
		case len(three) == 3:
			for _, f := range three {
				filed, rest = max(filed, f.Filed), rest+value(f)
			}
		default:
			continue
		}
		eps := math.Round((value(y)-rest)*1e4) / 1e4
		quarters[y.End] = quarterlyEPS{periodEnd: y.End, date: new(filed), eps: &eps, derived: true}
	}
	out := make([]quarterlyEPS, 0, len(quarters))
	for _, q := range quarters {
		out = append(out, q)
	}
	slices.SortFunc(out, func(a, b quarterlyEPS) int { return strings.Compare(b.periodEnd, a.periodEnd) })
	return out[:min(len(out), surpriseQuarters)]
}

// surpriseOf is (eps - estimate) / |estimate|; nil without both or for an estimate too small to divide by.
// The difference is rounded to a millionth of a dollar so that split-adjusted or derived figures equal to
// the estimate count as neither above nor below it.
func surpriseOf(eps, estimate *float64) *float64 {
	if eps == nil || estimate == nil || math.Abs(*estimate) < surpriseMinEstimate {
		return nil
	}
	return new(math.Round((*eps-*estimate)*1e6) / 1e6 / math.Abs(*estimate))
}

// earningsSurprises pairs each Alpha Vantage quarter (newest first) with the EDGAR quarter ending within
// surpriseMatchDays of it.
func earningsSurprises(estimates, actuals []quarterlyEPS) []EarningsSurprise {
	out := make([]EarningsSurprise, 0, len(estimates))
	for _, e := range estimates {
		row := EarningsSurprise{Quarter: e.periodEnd, Date: e.date, Timing: e.timing, Estimate: e.estimate, Reported: e.eps,
			ReportedSurprise: surpriseOf(e.eps, e.estimate)}
		best := -1
		for i, a := range actuals {
			d := abs(dayDiff(e.periodEnd, a.periodEnd))
			if d <= surpriseMatchDays && (best < 0 || d < abs(dayDiff(e.periodEnd, actuals[best].periodEnd))) {
				best = i
			}
		}
		if best >= 0 {
			a := actuals[best]
			row.Actual, row.ActualDerived, row.ActualFiled = a.eps, a.derived, a.date
			row.ActualSurprise = surpriseOf(a.eps, e.estimate)
		}
		out = append(out, row)
	}
	return out
}

// surpriseStats sums up the newest surpriseStatQuarters quarters, GAAP then adjusted.
func surpriseStats(quarters []EarningsSurprise) []SurpriseStat {
	quarters = quarters[:min(len(quarters), surpriseStatQuarters)]
	out := make([]SurpriseStat, 0, 2)
	for _, basis := range []string{"gaap", "adjusted"} {
		st := SurpriseStat{Basis: basis}
		var values []float64
		for _, q := range quarters {
			v := q.ActualSurprise
			if basis == "adjusted" {
				v = q.ReportedSurprise
			}
			if v == nil {
				continue
			}
			values = append(values, *v)
			switch {
			case *v > 0:
				st.Beat++
			case *v < 0:
				st.Miss++
			}
		}
		if st.Count = len(values); st.Count > 0 {
			var sum float64
			for _, v := range values {
				sum += v
			}
			slices.Sort(values)
			median := values[st.Count/2]
			if st.Count%2 == 0 {
				median = (values[st.Count/2-1] + median) / 2
			}
			st.Mean, st.Median = new(sum/float64(st.Count)), &median
		}
		out = append(out, st)
	}
	return out
}

// surpriseDue reports whether a source is fetched again: never fetched, older than ttl, or a release
// within window days that the newest stored row (its report or filing date) does not reach yet, last
// fetched surpriseRecheck ago or more.
func surpriseDue(fetched *time.Time, newest, release, today string, ttl time.Duration, window int, now time.Time) bool {
	if fetched == nil || now.Sub(*fetched) >= ttl {
		return true
	}
	return release != "" && newest < addDate(release, -surpriseReleaseSlack) && dayDiff(release, today) <= window &&
		now.Sub(*fetched) >= surpriseRecheck
}

// newestDate is the latest report or filing date of rows; "" without one.
func newestDate(rows []quarterlyEPS) string {
	newest := ""
	for _, r := range rows {
		if r.date != nil && r.eps != nil {
			newest = max(newest, *r.date)
		}
	}
	return newest
}

// fetchedAt is when source last fetched symbol (stock_event_fetches); nil: never.
func (d *surpriseService) fetchedAt(ctx context.Context, source, symbol string) (*time.Time, error) {
	var at int64
	err := d.s.db.QueryRowContext(ctx, `SELECT fetched_at FROM stock_event_fetches WHERE source = ? AND key = ?`,
		source, symbol).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return new(time.Unix(at, 0)), nil
}

func (d *surpriseService) loadRows(ctx context.Context, symbol, source string) ([]quarterlyEPS, error) {
	rows, err := d.s.db.QueryContext(ctx, `SELECT period_end, date, timing, estimate, eps, derived FROM stock_quarterly_eps
		WHERE symbol = ? AND source = ? ORDER BY period_end DESC`, symbol, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []quarterlyEPS
	for rows.Next() {
		var q quarterlyEPS
		if err := rows.Scan(&q.periodEnd, &q.date, &q.timing, &q.estimate, &q.eps, &q.derived); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// save replaces the rows of one source of symbol and records the fetch in the same transaction, then
// drops the rows of symbols whose fetch record was pruned (off every watchlist for 60 days).
func (d *surpriseService) save(ctx context.Context, symbol, source string, rows []quarterlyEPS, now time.Time) error {
	ledger := map[string]string{"alphavantage": alphaVantageEarningsSource, "edgar": edgarEPSSource}[source]
	tx, err := d.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_quarterly_eps WHERE symbol = ? AND source = ?`, symbol, source); err != nil {
		return err
	}
	for _, q := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_quarterly_eps (symbol, source, period_end, date, timing, estimate, eps, derived)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, symbol, source, q.periodEnd, q.date, q.timing, q.estimate, q.eps, boolInt(q.derived)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES (?, ?, ?, '[]')
		ON CONFLICT (source, key) DO UPDATE SET fetched_at = excluded.fetched_at, events = excluded.events`,
		ledger, symbol, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_quarterly_eps WHERE NOT EXISTS (SELECT 1 FROM stock_event_fetches f
		WHERE f.key = stock_quarterly_eps.symbol
		AND f.source = CASE stock_quarterly_eps.source WHEN 'alphavantage' THEN ? ELSE ? END)`,
		alphaVantageEarningsSource, edgarEPSSource); err != nil {
		return err
	}
	return tx.Commit()
}

// fetchEstimates asks Alpha Vantage EARNINGS for symbol within the shared daily budget; without budget
// it does nothing and the next request tries again.
func (d *surpriseService) fetchEstimates(ctx context.Context, symbol string, now time.Time) error {
	used, err := alphaVantageCalls(ctx, d.s.db, now)
	if err != nil {
		return err
	}
	if used[""] >= alphaVantageDailyCalls || used[alphaVantageEarningsSource] >= alphaVantageEarningsCalls {
		return nil
	}
	data, err := d.av.query(ctx, url.Values{"function": {"EARNINGS"}, "symbol": {strings.ReplaceAll(symbol, ".", "-")}})
	if errors.Is(err, errAlphaVantageSymbol) {
		// Not covered (a fund, a foreign listing): recorded so the symbol waits like the others.
		return d.save(ctx, symbol, "alphavantage", nil, now)
	}
	if err != nil {
		return err
	}
	rows, err := alphaVantageEarnings(data)
	if err != nil {
		return err
	}
	return d.save(ctx, symbol, "alphavantage", rows, now)
}

// fetchActuals reads symbol's EPS facts from EDGAR; a symbol without a CIK or EPS stores no rows.
func (d *surpriseService) fetchActuals(ctx context.Context, symbol string, now time.Time) error {
	if err := d.edgar.loadTickers(ctx, now); err != nil {
		return err
	}
	cik, ok := d.edgar.ciks[strings.ReplaceAll(symbol, ".", "-")]
	if !ok {
		return d.save(ctx, symbol, "edgar", nil, now)
	}
	var facts []edgarFact
	for _, name := range []string{"EarningsPerShareDiluted", "EarningsPerShareBasic"} {
		got, err := d.edgar.edgarConcept(ctx, cik, name, "USD/shares")
		if err != nil {
			return err
		}
		if facts = got; len(facts) > 0 {
			break
		}
	}
	splits, err := loadSplits(ctx, d.s.db, symbol)
	if err != nil {
		return err
	}
	return d.save(ctx, symbol, "edgar", edgarQuarters(facts, splits, marketToday(symbol, now)), now)
}

// fetch asks the due sources of symbol. Symbols stay out of the log: they reveal holdings.
func (d *surpriseService) fetch(ctx context.Context, symbol string, estimates, actuals bool, now time.Time) error {
	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, surpriseFetchTimeout)
	defer cancel()
	var errs []error
	if estimates {
		if err := d.fetchEstimates(ctx, symbol, now); err != nil {
			errs = append(errs, fmt.Errorf("alphavantage: %w", err))
		}
	}
	if actuals {
		if err := d.fetchActuals(ctx, symbol, now); err != nil {
			errs = append(errs, fmt.Errorf("edgar: %w", err))
		}
	}
	err := errors.Join(errs...)
	d.mu.Lock()
	if err != nil {
		d.failedAt[symbol] = now
	} else {
		delete(d.failedAt, symbol)
	}
	d.mu.Unlock()
	if err != nil {
		log.Printf("earnings surprise: %v", err)
	}
	return err
}

func (d *surpriseService) recentlyFailed(symbol string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.failedAt[symbol]
	return ok && now.Sub(at) < surpriseRetry
}

// refreshLater fetches symbol in the background unless a fetch of it is running.
func (d *surpriseService) refreshLater(symbol string, estimates, actuals bool) {
	d.mu.Lock()
	start := d.autoRefresh && !d.running[symbol]
	if start {
		d.running[symbol] = true
	}
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		_ = d.fetch(context.Background(), symbol, estimates, actuals, time.Now())
		d.mu.Lock()
		delete(d.running, symbol)
		d.mu.Unlock()
	}()
}

// newestRelease is the newest past earnings release of symbol's stored disclosure timeline; "" without
// one. It reads the stored copy only.
func (d *surpriseService) newestRelease(ctx context.Context, symbol string, now time.Time) (string, error) {
	if d.s.disclosures == nil {
		return "", nil
	}
	st, err := d.s.disclosures.load(ctx, symbol)
	if err != nil || st == nil {
		return "", err
	}
	releases := earningsReleases(st.items, disclosureWindow(symbol, now), marketToday(symbol, now))
	if len(releases) == 0 {
		return "", nil
	}
	return releases[0].date, nil
}

// list answers one symbol for an account: the stored quarters of a tracked US symbol, starting a
// background fetch of the sources that are due.
func (d *surpriseService) list(ctx context.Context, symbol string, tracked bool, now time.Time) (StockEarningsSurprise, error) {
	out := StockEarningsSurprise{Symbol: symbol, Covered: stockMarketOf(symbol) == "US", Tracked: tracked, Status: "ok",
		Quarters: []EarningsSurprise{}, Stats: surpriseStats(nil)}
	if !out.Covered {
		return out, nil
	}
	if !d.av.configured() {
		out.Status = "unconfigured"
		return out, nil
	}
	if !tracked {
		return out, nil
	}
	estimatesAt, err := d.fetchedAt(ctx, alphaVantageEarningsSource, symbol)
	if err != nil {
		return out, err
	}
	actualsAt, err := d.fetchedAt(ctx, edgarEPSSource, symbol)
	if err != nil {
		return out, err
	}
	estimates, err := d.loadRows(ctx, symbol, "alphavantage")
	if err != nil {
		return out, err
	}
	actuals, err := d.loadRows(ctx, symbol, "edgar")
	if err != nil {
		return out, err
	}
	release, err := d.newestRelease(ctx, symbol, now)
	if err != nil {
		return out, err
	}
	today := marketToday(symbol, now)
	failed := d.recentlyFailed(symbol, now)
	dueEstimates := surpriseDue(estimatesAt, newestDate(estimates), release, today, alphaVantageEarningsTTL, alphaVantageEarningsWindow, now)
	dueActuals := surpriseDue(actualsAt, newestDate(actuals), release, today, edgarEPSTTL, edgarEPSWindow, now)
	if !failed && (dueEstimates || dueActuals) {
		d.refreshLater(symbol, dueEstimates, dueActuals)
	}
	switch {
	case failed:
		out.Status = "failed"
	case estimatesAt == nil:
		out.Status = "pending"
	}
	stamp := func(t *time.Time) *string {
		if t == nil {
			return nil
		}
		return new(t.UTC().Format(time.RFC3339))
	}
	out.EstimatesAt, out.ActualsAt = stamp(estimatesAt), stamp(actualsAt)
	out.Quarters = earningsSurprises(estimates, actuals)
	out.Stats = surpriseStats(out.Quarters)
	return out, nil
}

// getStockEarningsSurprise serves GET /api/stocks/earnings-surprise?symbol=.
func (s *Server) getStockEarningsSurprise(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "stock earnings surprise: read tracked symbols", err)
		return
	}
	out, err := s.surprises.list(r.Context(), symbol, slices.Contains(tracked, symbol), time.Now())
	if err != nil {
		shared.InternalError(w, "stock earnings surprise", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
