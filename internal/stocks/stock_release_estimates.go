package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Pre-release consensus: the analysts' mean EPS (and revenue) estimate of a US fiscal quarter as Alpha
// Vantage gives it in the releaseEstimateDays before the announced release, kept as fetched with the
// fetch time (stock_release_estimates), so the earnings drift measures a surprise against what was
// expected before the result. Alpha Vantage's EARNINGS keeps a reported quarter's last estimate, and
// EARNINGS_ESTIMATES the estimate as it stands now: neither says what it was before the release, and no
// free source gives a past consensus, so the history starts with this collection.
//
// Two answers, both on the events' Alpha Vantage key and within its daily calls (alphaVantageCalls):
//   - the daily EARNINGS_CALENDAR call (stock_events_alphavantage.go) lists every US company's next
//     release with its fiscal quarter and EPS estimate in cents: a row for each US symbol the server
//     collects (tracked, grade universe, strategy symbols) whose release is one to releaseEstimateDays
//     New York days ahead, at no extra call.
//   - EARNINGS_ESTIMATES (stock_estimates_alphavantage.go) has the quarter's estimate to four decimals,
//     the analyst counts and the revenue estimate. The drift candidates (WatchReleases) in that window
//     are asked daily ahead of the weekly refresh; any other symbol's answer in the window is kept too.
//
// After a release the candidates' reports (Alpha Vantage EARNINGS) are fetched by the events collector
// as the surprise card fetches a watched symbol's (refreshReleaseReports), so the drift does not wait for
// a stock tab to be opened. They are asked right after the calendar, before any EARNINGS_ESTIMATES call,
// so the weekly estimates of the grade universe cannot spend their calls. Domestic stocks have no
// source: the KIS consensus quotations have no quarterly estimate (estimate-perform is its research
// center's yearly one) and OpenDART none at all.

const (
	// releaseEstimateDays: rows are taken one to this many New York days before the release date.
	releaseEstimateDays    = 7
	releaseSourceCalendar  = "calendar"
	releaseSourceEstimates = "estimates"
	// releaseEstimateTTL: a candidate in the window is asked EARNINGS_ESTIMATES again after a day; a day
	// keeps the Alpha Vantage call count exact (a key fetched twice within 24 hours counts once).
	releaseEstimateTTL = 24 * time.Hour
)

// releaseEstimate is one row of stock_release_estimates.
type releaseEstimate struct {
	symbol, periodEnd, releaseDate string
	timing                         *string
	eps                            float64
	epsAnalysts                    *int
	revenue                        *float64
	revenueAnalysts                *int
	fetchedAt                      time.Time
	source                         string
}

// WatchReleases adds the symbols whose estimates are asked daily before each release and whose reports
// are fetched after it: the earnings drift's candidates. Call it before Start.
func (s *Server) WatchReleases(symbols []string) {
	s.releases = uniqueSymbols(append(slices.Clone(s.releases), symbols...))
}

// releaseSymbols are the US symbols whose calendar rows are kept: the collected ones (tracked and the
// grade universe), the strategies' and the watched releases'.
func (s *Server) releaseSymbols(ctx context.Context) (map[string]bool, error) {
	collected, err := s.collectedSymbols(ctx, "US")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, list := range [][]string{collected, s.tradingSymbols("US"), s.releases} {
		for _, sym := range list {
			if stockMarketOf(sym) == "US" {
				out[sym] = true
			}
		}
	}
	return out, nil
}

// releaseAhead is how many New York days the release date is after now's.
func releaseAhead(symbol, release string, now time.Time) int {
	return dayDiff(marketToday(symbol, now), release)
}

// inReleaseWindow reports whether release is one to releaseEstimateDays New York days after now's date.
func inReleaseWindow(symbol, release string, now time.Time) bool {
	ahead := releaseAhead(symbol, release, now)
	return ahead >= 1 && ahead <= releaseEstimateDays
}

// storeReleaseEstimates adds the rows of one fetch of source at now whose release is in the window and
// returns how many it added. Rows are never replaced: a second fetch is a row of its own.
func (s *Server) storeReleaseEstimates(ctx context.Context, source string, rows []releaseEstimate, now time.Time) (int, error) {
	added := 0
	for _, r := range rows {
		if !inReleaseWindow(r.symbol, r.releaseDate, now) || math.IsNaN(r.eps) || math.IsInf(r.eps, 0) ||
			!finiteOrNil(r.revenue) {
			continue
		}
		res, err := s.db.ExecContext(ctx, `INSERT INTO stock_release_estimates (symbol, period_end, source, fetched_at,
			release_date, timing, eps, eps_analysts, revenue, revenue_analysts) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, r.symbol, r.periodEnd, source, now.Unix(), r.releaseDate, r.timing, r.eps,
			r.epsAnalysts, r.revenue, r.revenueAnalysts)
		if err != nil {
			return added, err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			added++
		}
	}
	return added, nil
}

// upcomingRelease is symbol's release in the window of now as its newest calendar row announced it
// (quarter, date and timing), or nil.
func (s *Server) upcomingRelease(ctx context.Context, symbol string, now time.Time) (*releaseEstimate, error) {
	r := releaseEstimate{symbol: symbol}
	err := s.db.QueryRowContext(ctx, `SELECT period_end, release_date, timing FROM stock_release_estimates
		WHERE symbol = ? AND source = ? ORDER BY fetched_at DESC LIMIT 1`, symbol, releaseSourceCalendar).
		Scan(&r.periodEnd, &r.releaseDate, &r.timing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || !inReleaseWindow(symbol, r.releaseDate, now) {
		return nil, err
	}
	return &r, nil
}

// pastRelease is the newest release date of symbol's stored rows that is today or earlier in New York;
// "" without one.
func (s *Server) pastRelease(ctx context.Context, symbol string, now time.Time) (string, error) {
	var date sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT max(release_date) FROM stock_release_estimates WHERE symbol = ? AND release_date <= ?`,
		symbol, marketToday(symbol, now)).Scan(&date)
	return date.String, err
}

// avFigure reads an Alpha Vantage decimal string; nil for null, "None" or anything not finite.
func avFigure(v *string) *float64 {
	if v == nil {
		return nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(*v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

// avCount reads an Alpha Vantage count ("16.0000"); nil unless a whole number of zero or more.
func avCount(v *string) *int {
	f := avFigure(v)
	if f == nil || *f < 0 || *f != math.Trunc(*f) || *f > math.MaxInt32 {
		return nil
	}
	return new(int(*f))
}

// quarterEstimate is rel's row out of an EARNINGS_ESTIMATES answer: its fiscal-quarter row ending
// nearest rel's quarter end, within surpriseMatchDays, with rel's release; nil without one or without
// its EPS average.
func quarterEstimate(rows []alphaVantageEstimate, rel releaseEstimate) *releaseEstimate {
	var best *alphaVantageEstimate
	gap := surpriseMatchDays + 1
	for i, r := range rows {
		if r.Horizon != "fiscal quarter" {
			continue
		}
		d := dayDiff(rel.periodEnd, r.Date)
		if d < 0 {
			d = -d
		}
		if d < gap {
			best, gap = &rows[i], d
		}
	}
	if best == nil {
		return nil
	}
	eps := avFigure(best.Avg)
	if eps == nil {
		return nil
	}
	out := rel
	out.periodEnd, out.eps = best.Date, *eps
	out.epsAnalysts, out.revenue, out.revenueAnalysts = avCount(best.Analysts), avFigure(best.Revenue), avCount(best.RevenueAnalysts)
	return &out
}

// releaseEstimatesOf reads the stored rows of symbols, newest fetch first and, of one fetch time, the
// EARNINGS_ESTIMATES row (four decimals) before the calendar's.
func releaseEstimatesOf(ctx context.Context, q queryer, symbols []string) (map[string][]releaseEstimate, error) {
	out := map[string][]releaseEstimate{}
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT symbol, period_end, source, fetched_at, release_date, eps
		FROM stock_release_estimates WHERE symbol IN (SELECT value FROM json_each(?))
		ORDER BY symbol, fetched_at DESC, source DESC`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r releaseEstimate
		var at int64
		if err := rows.Scan(&r.symbol, &r.periodEnd, &r.source, &at, &r.releaseDate, &r.eps); err != nil {
			return nil, err
		}
		r.fetchedAt = time.Unix(at, 0)
		out[r.symbol] = append(out[r.symbol], r)
	}
	return out, rows.Err()
}

// estimateBefore is the estimate of the quarter ending periodEnd stored before its release on date (a
// New York date), out of one symbol's rows in releaseEstimatesOf's order: the newest row of the quarter
// (its end within surpriseMatchDays) fetched before the release day began in New York, the release day
// being the earlier of date and the one the row was fetched for. nil without one.
func estimateBefore(rows []releaseEstimate, periodEnd, date string) *releaseEstimate {
	for i, r := range rows {
		if d := dayDiff(periodEnd, r.periodEnd); d > surpriseMatchDays || d < -surpriseMatchDays {
			continue
		}
		day, err := time.ParseInLocation(shared.DateLayout, min(date, r.releaseDate), newYork)
		if err == nil && r.fetchedAt.Before(day) {
			return &rows[i]
		}
	}
	return nil
}

// refreshReleaseReports fetches the reports of the watched US symbols (Alpha Vantage EARNINGS) as the
// surprise card fetches a watched symbol's: never fetched, a month old, or daily for two weeks after a
// release the stored quarters do not reach, the release being the newest past one of the stored rows (or
// else of the stored disclosure timeline). The calls come out of the earnings' share of the budget
// (fetchEstimates). Symbols stay out of the log.
func (s *Server) refreshReleaseReports(ctx context.Context, now time.Time) {
	d := s.surprises
	if d == nil || !d.av.configured() {
		return
	}
	for _, sym := range s.releases {
		if stockMarketOf(sym) != "US" || d.recentlyFailed(sym, now) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		release, err := s.pastRelease(ctx, sym, now)
		if err == nil && release == "" {
			release, err = d.newestRelease(ctx, sym, now)
		}
		if err != nil {
			log.Printf("release reports: %v", err)
			return
		}
		fetched, err := d.fetchedAt(ctx, alphaVantageEarningsSource, sym)
		if err != nil {
			log.Printf("release reports: %v", err)
			return
		}
		stored, err := d.loadRows(ctx, sym, "alphavantage")
		if err != nil {
			log.Printf("release reports: %v", err)
			return
		}
		if surpriseDue(fetched, newestDate(stored), release, marketToday(sym, now), alphaVantageEarningsTTL,
			alphaVantageEarningsWindow, now) {
			_ = d.fetch(ctx, sym, true, false, now) // logs its own failure
		}
	}
}
