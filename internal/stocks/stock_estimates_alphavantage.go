package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// US analyst EPS estimates from Alpha Vantage EARNINGS_ESTIMATES (the same free key as the events): one
// call per symbol gives each fiscal year's average EPS estimate now and 7, 30, 60 and 90 days ago. They
// become consensus snapshots (source "alphavantage", no opinion, target or brokers): the 12-month forward
// EPS blended from the averages as they stood 90, 60, 30 and 7 days before the call and now, each dated
// that many days before the Seoul date of the call, so the revision factor (now against 30 to 60 days
// before) compares at once and has a past. A snapshot of Seoul date d is taken before New York's close of
// d, so the US grade of d may use it. Alpha Vantage allows 25 calls a day: the events, these estimates and
// the earnings surprises (stock_earnings_surprise.go) share alphaVantageDailyCalls in any 24 hours
// (alphaVantageCalls), the estimates at most alphaVantageEstimateCalls of them,
// tracked symbols first and then the grade universe, each again after alphaVantageEstimateTTL, so the 100
// universe stocks are all covered after a week and stay fresh. Class shares are asked as "BRK-B".

const (
	// alphaVantageEstimatesSource keys the calls in stock_event_fetches, the Alpha Vantage call ledger.
	alphaVantageEstimatesSource = "alphavantage-estimates"
	// consensusSourceAlphaVantage is the stock_consensus source of the estimates.
	consensusSourceAlphaVantage = "alphavantage"
	alphaVantageEstimateCalls   = 15
	alphaVantageEstimateTTL     = 7 * 24 * time.Hour
)

// alphaVantageEstimate is one horizon of EARNINGS_ESTIMATES ("fiscal year" or "fiscal quarter" ending
// Date); figures are decimal strings or null, counts too ("16.0000").
type alphaVantageEstimate struct {
	Date            string  `json:"date"`
	Horizon         string  `json:"horizon"`
	Avg             *string `json:"eps_estimate_average"`
	Avg7            *string `json:"eps_estimate_average_7_days_ago"`
	Avg30           *string `json:"eps_estimate_average_30_days_ago"`
	Avg60           *string `json:"eps_estimate_average_60_days_ago"`
	Avg90           *string `json:"eps_estimate_average_90_days_ago"`
	Analysts        *string `json:"eps_estimate_analyst_count"`
	Revenue         *string `json:"revenue_estimate_average"`
	RevenueAnalysts *string `json:"revenue_estimate_analyst_count"`
}

// alphaVantageAgo are the past averages an answer carries, oldest first, in days before the call.
var alphaVantageAgo = []int{90, 60, 30, 7, 0}

// figure is the average daysAgo days before the call (0: now).
func (r alphaVantageEstimate) figure(daysAgo int) *string {
	switch daysAgo {
	case 7:
		return r.Avg7
	case 30:
		return r.Avg30
	case 60:
		return r.Avg60
	case 90:
		return r.Avg90
	}
	return r.Avg
}

// alphaVantageForward blends the fiscal-year estimates into a 12-month forward EPS as of at: the year
// running at at and the next one, by the share of the running year still ahead (as forwardEPS does for
// KIS), from the averages daysAgo days before the call. Nil when either year or figure is missing.
func alphaVantageForward(rows []alphaVantageEstimate, at time.Time, daysAgo int) *float64 {
	type year struct {
		end time.Time
		eps float64
	}
	var years []year
	for _, r := range rows {
		if r.Horizon != "fiscal year" {
			continue
		}
		end, err := time.ParseInLocation(shared.DateLayout, r.Date, newYork)
		figure := r.figure(daysAgo)
		if err != nil || figure == nil {
			continue
		}
		eps, err := strconv.ParseFloat(strings.TrimSpace(*figure), 64)
		if err != nil || math.IsNaN(eps) || math.IsInf(eps, 0) {
			continue
		}
		years = append(years, year{end.AddDate(0, 0, 1), eps}) // the first day after the year
	}
	slices.SortFunc(years, func(a, b year) int { return a.end.Compare(b.end) })
	cur := slices.IndexFunc(years, func(y year) bool { return y.end.After(at) })
	if cur < 0 || cur+1 >= len(years) {
		return nil
	}
	length := years[cur].end.Sub(years[cur].end.AddDate(-1, 0, 0)).Hours()
	ahead := min(1, years[cur].end.Sub(at).Hours()/length)
	return new(ahead*years[cur].eps + (1-ahead)*years[cur+1].eps)
}

// alphaVantageEstimates parses an EARNINGS_ESTIMATES answer.
func alphaVantageEstimates(data []byte) ([]alphaVantageEstimate, error) {
	var body struct {
		Estimates []alphaVantageEstimate `json:"estimates"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("%w: malformed estimates", errStockEventUpstream)
	}
	return body.Estimates, nil
}

// storeEstimates stores the snapshots of one answer for symbol called at now: the 12-month forward EPS
// as it stood 90, 60, 30 and 7 days before and now, each dated that many days before the Seoul date of
// the call and only where the symbol has no snapshot that date. A snapshot dated d holds what the
// analysts estimated by d, before New York's close of d. It returns how many it stored.
func (s *Server) storeEstimates(ctx context.Context, symbol string, rows []alphaVantageEstimate, now time.Time) (int, error) {
	today := now.In(shared.Seoul)
	stored := 0
	for _, ago := range alphaVantageAgo {
		at := today.AddDate(0, 0, -ago)
		eps := alphaVantageForward(rows, at, ago)
		if eps == nil {
			continue
		}
		date := at.Format(shared.DateLayout)
		var have bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stock_consensus WHERE symbol = ? AND date = ?)`,
			symbol, date).Scan(&have); err != nil {
			return stored, err
		}
		if have {
			continue
		}
		snap := &ConsensusSnapshot{Date: date, Source: consensusSourceAlphaVantage, EPS12M: eps, Brokers: []BrokerConsensus{}}
		if err := s.storeConsensus(ctx, symbol, snap); err != nil {
			return stored, err
		}
		stored++
	}
	return stored, nil
}

// alphaVantageCalls counts the Alpha Vantage calls of the last 24 hours by ledger source of
// stock_event_fetches ("alphavantage", alphaVantageEstimatesSource, alphaVantageEarningsSource), and
// all of them under "". A call stamped exactly 24 hours before now no longer counts: a run's calls carry
// its start in whole seconds, so the next day's 06:30 run (in the same second) would otherwise find the
// day's calls all spent and the collection would get its calls only every other day.
func alphaVantageCalls(ctx context.Context, q queryer, now time.Time) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT source, count(*) FROM stock_event_fetches WHERE source IN (?, ?, ?) AND fetched_at > ?
		GROUP BY source`, "alphavantage", alphaVantageEstimatesSource, alphaVantageEarningsSource, now.Add(-24*time.Hour).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var source string
		var n int
		if err := rows.Scan(&source, &n); err != nil {
			return nil, err
		}
		out[source] = n
		out[""] += n
	}
	return out, rows.Err()
}

// refreshEstimates asks the estimates of the collected US symbols that are due within the shared
// budget left after the watched releases' reports (refreshReleaseReports, run before it): first, daily,
// the watched releases' (WatchReleases) whose release is in the window of the pre-release estimates,
// then weekly the tracked symbols and the rest. An answer of a symbol whose release is in that window
// also adds the quarter's pre-release row. It grades again when it stored a snapshot. Symbols stay out
// of the log; a run that finds symbols due without calls left says so once.
func (a *alphaVantageSource) refreshEstimates(ctx context.Context, c *eventCollector, tracked []string, now time.Time) error {
	collected, err := c.s.collectedSymbols(ctx, "US")
	if err != nil {
		return err
	}
	var order []string
	daily := map[string]bool{}
	for _, sym := range c.s.releases {
		if stockMarketOf(sym) != "US" || daily[sym] {
			continue
		}
		rel, err := c.s.upcomingRelease(ctx, sym, now)
		if err != nil {
			return err
		}
		if rel != nil {
			order, daily[sym] = append(order, sym), true
		}
	}
	for _, sym := range slices.Concat(tracked, collected) {
		if !slices.Contains(order, sym) {
			order = append(order, sym)
		}
	}
	used, err := alphaVantageCalls(ctx, c.s.db, now)
	if err != nil {
		return err
	}
	budget := min(alphaVantageEstimateCalls-used[alphaVantageEstimatesSource], alphaVantageDailyCalls-used[""])
	calls, failed, stored, before, waiting := 0, 0, 0, 0, 0
	defer func() {
		note := ""
		switch {
		case calls > 0:
			log.Printf("estimates alphavantage: %d calls, %d failed, %d snapshots stored, %d before a release",
				calls, failed, stored, before)
		case waiting > 0:
			note = fmt.Sprintf("estimates alphavantage: %d symbols due, no calls left (%d of %d in the last 24 hours, %d of them estimates)",
				waiting, used[""], alphaVantageDailyCalls, used[alphaVantageEstimatesSource])
		}
		c.mu.Lock()
		repeat := note == c.estimatesNote
		c.estimatesNote = note
		c.mu.Unlock()
		if note != "" && !repeat {
			log.Print(note)
		}
		if stored > 0 {
			c.s.updateGrades(ctx, now)
		}
	}()
	for _, sym := range order {
		ttl := alphaVantageEstimateTTL
		if daily[sym] {
			ttl = releaseEstimateTTL
		}
		if !c.due(ctx, alphaVantageEstimatesSource, sym, ttl, now) {
			continue
		}
		if budget <= 0 {
			waiting++
			continue
		}
		calls++
		budget--
		data, err := a.query(ctx, url.Values{"function": {"EARNINGS_ESTIMATES"}, "symbol": {strings.ReplaceAll(sym, ".", "-")}})
		switch {
		case errors.Is(err, errAlphaVantageSymbol):
			// Not covered: recorded so the symbol waits a week like the others.
			if err := c.save(ctx, alphaVantageEstimatesSource, sym, nil, now); err != nil {
				return err
			}
			continue
		case err != nil:
			failed++
			c.fail(alphaVantageEstimatesSource, sym, now)
			return err // the key is rejected or the daily limit spent: stop
		}
		rows, err := alphaVantageEstimates(data)
		if err != nil {
			failed++
			c.fail(alphaVantageEstimatesSource, sym, now)
			continue
		}
		n, err := c.s.storeEstimates(ctx, sym, rows, now)
		stored += n
		if err != nil {
			return err
		}
		rel, err := c.s.upcomingRelease(ctx, sym, now)
		if err != nil {
			return err
		}
		if rel != nil {
			if q := quarterEstimate(rows, *rel); q != nil {
				n, err := c.s.storeReleaseEstimates(ctx, releaseSourceEstimates, []releaseEstimate{*q}, now)
				before += n
				if err != nil {
					return err
				}
			}
		}
		if err := c.save(ctx, alphaVantageEstimatesSource, sym, nil, now); err != nil {
			return err
		}
	}
	return nil
}
