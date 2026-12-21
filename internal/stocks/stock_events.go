package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Stock events (#16): earnings dates, dividend record dates and lock-up expiries of tracked symbols
// (the watchlist). The collector fetches the union of every stocks
// account's symbols (shared records); GET /api/stocks/events answers only the session account's own
// symbols. Each upstream lives in its own file
// (stock_events_<source>.go) and only reads. A collector fetches stale keys once at startup, every day
// at 06:30 Seoul and shortly after a request finds the data old; results are kept per source and key in
// stock_event_fetches so a restart does not spend upstream quotas again. Market-wide schedules (FOMC,
// CPI, option expiries, export statistics) stay in the browser (web/src/stocks/marketSchedule.ts).

const (
	// stockEventHorizonDays bounds the events served, from each market's today.
	stockEventHorizonDays = 400
	stockEventRunHour     = 6
	stockEventRunMinute   = 30
	// stockEventKickGap spaces request-triggered runs; a run only fetches stale keys.
	stockEventKickGap = 10 * time.Minute
	// stockEventRetry is how long a failed key waits before the next attempt.
	stockEventRetry = time.Hour
	// stockEventPrune drops keys not fetched for this long (symbols no longer tracked).
	stockEventPrune = 60 * 24 * time.Hour
	// stockEventBodyLimit caps one upstream body (DART corp codes zip, SEC submissions).
	stockEventBodyLimit = 32 << 20
	// stockEventEstimateGap: a report within this many days of a projected date means that quarter is out.
	stockEventEstimateGap = 30
)

// stockEventsClient refuses redirects: keys travel in query strings and must not follow a 3xx to
// another host or to plain HTTP. A redirect then fails the 200 check in fetchStockEventBody.
var stockEventsClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var errStockEventUpstream = errors.New("stock event upstream failure")

// StockEvent is one dated event of one symbol. Date is the market-local date (Seoul for domestic
// symbols, New York for US symbols).
type StockEvent struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
	// Kind: "earnings", "dividend" (record date) or "lockup" (mandatory lock-up release).
	Kind string `json:"kind"`
	Date string `json:"date"`
	// Estimated: projected from past reports or rules, not announced.
	Estimated bool `json:"estimated"`
	// Timing of an earnings release: "pre" (before the open), "post" (after the close) or nil.
	Timing *string `json:"timing"`
	// Amount: dividend per share in the symbol's currency.
	Amount *float64 `json:"amount"`
	// ExDate: US ex-dividend date when known.
	ExDate *string `json:"exDate"`
	// Shares: shares released from lock-up on Date.
	Shares *float64 `json:"shares"`
	// Source: "edgar", "alphavantage", "dart", "datagokr" or "toss".
	Source string `json:"source"`
}

// StockEventSource reports one upstream. Status: "ok", "unconfigured" (its key is not set),
// "pending" (configured, nothing fetched yet) or "failed" (the last run had a failure).
type StockEventSource struct {
	ID        string  `json:"id"`
	Status    string  `json:"status"`
	UpdatedAt *string `json:"updatedAt"`
}

type StockEventList struct {
	Events  []StockEvent       `json:"events"`
	Sources []StockEventSource `json:"sources"`
}

// stockEventSource is one upstream. refresh fetches the stale keys among the tracked symbols and stores
// them with c.save; a key that fails is passed to c.fail and retried later.
type stockEventSource interface {
	id() string
	configured() bool
	refresh(ctx context.Context, c *eventCollector, kr, us []string, now time.Time) error
}

type eventCollector struct {
	s       *Server
	sources []stockEventSource
	// estimates asks Alpha Vantage EPS estimates after the sources and the watched releases' reports
	// (stock_estimates_alphavantage.go); set by New, nil in tests unless set.
	estimates *alphaVantageSource
	// autoKick lets a request start a background run; tests run the collector themselves.
	autoKick bool

	runMu    sync.Mutex // one run at a time
	mu       sync.Mutex // guards the fields below
	failedAt map[string]time.Time
	failed   map[string]bool // source id -> the last run had a failure
	kickedAt time.Time
	// estimatesNote is the last line refreshEstimates logged for a run without calls, so kicks do not
	// repeat it.
	estimatesNote string
}

func newEventCollector(s *Server) *eventCollector {
	return &eventCollector{
		s:        s,
		autoKick: true,
		sources: []stockEventSource{
			newEdgarSource(s.stocks.owner),
			newAlphaVantageSource(),
			s.stocks.dart,
			newDataGoKrSource(s.stocks),
		},
		failedAt: map[string]time.Time{},
		failed:   map[string]bool{},
	}
}

// nextEventRun is the next 06:30 Seoul after now.
func nextEventRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, stockEventRunHour, stockEventRunMinute, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, stockEventRunHour, stockEventRunMinute, 0, 0, shared.Seoul)
	}
	return t
}

func (c *eventCollector) run(ctx context.Context) {
	if c.estimates != nil {
		if c.estimates.configured() {
			log.Printf("alphavantage: on: earnings calendar daily, estimates at most %d and earnings at most %d of %d calls a day; "+
				"estimates before releases of %d watched symbols", alphaVantageEstimateCalls, alphaVantageEarningsCalls,
				alphaVantageDailyCalls, len(c.s.releases))
		} else {
			log.Print("alphavantage: off: ALPHAVANTAGE_API_KEY is not set (no US earnings dates, estimates or estimates before releases)")
		}
	}
	c.collect(ctx, time.Now())
	for {
		timer := time.NewTimer(time.Until(nextEventRun(time.Now())))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		c.collect(ctx, time.Now())
	}
}

// kick starts a background run unless one ran recently or is running.
func (c *eventCollector) kick() {
	if !c.autoKick {
		return
	}
	c.mu.Lock()
	due := time.Since(c.kickedAt) >= stockEventKickGap
	if due {
		c.kickedAt = time.Now()
	}
	c.mu.Unlock()
	if due {
		go c.collect(context.Background(), time.Now())
	}
}

// collect refreshes every configured source. Symbols stay out of the log: they reveal holdings.
func (c *eventCollector) collect(ctx context.Context, now time.Time) {
	if !c.runMu.TryLock() {
		return
	}
	defer c.runMu.Unlock()
	c.mu.Lock()
	c.kickedAt = now
	c.mu.Unlock()
	kr, err := c.s.trackedSymbols(ctx, "KR")
	if err != nil {
		log.Printf("stock events: tracked symbols: %v", err)
		return
	}
	us, err := c.s.trackedSymbols(ctx, "US")
	if err != nil {
		log.Printf("stock events: tracked symbols: %v", err)
		return
	}
	for _, src := range c.sources {
		if !src.configured() {
			continue
		}
		c.mu.Lock()
		c.failed[src.id()] = false
		c.mu.Unlock()
		if err := src.refresh(ctx, c, kr, us, now); err != nil {
			c.mu.Lock()
			c.failed[src.id()] = true
			c.mu.Unlock()
			log.Printf("stock events %s: %v", src.id(), err)
		}
	}
	if c.estimates != nil && c.estimates.configured() {
		// The drift candidates' reports come before the weekly estimates, which would spend the day's
		// calls on the grade universe first.
		c.s.refreshReleaseReports(ctx, now)
		if err := c.estimates.refreshEstimates(ctx, c, us, now); err != nil {
			log.Printf("estimates alphavantage: %v", err)
		}
	}
	if _, err := c.s.db.ExecContext(ctx, `DELETE FROM stock_event_fetches WHERE fetched_at < ?`,
		now.Add(-stockEventPrune).Unix()); err != nil {
		log.Printf("stock events: prune: %v", err)
	}
}

// due reports whether source must fetch key: never fetched, or older than ttl, and not failed within
// stockEventRetry.
func (c *eventCollector) due(ctx context.Context, source, key string, ttl time.Duration, now time.Time) bool {
	c.mu.Lock()
	at, failed := c.failedAt[source+"|"+key]
	c.mu.Unlock()
	if failed && now.Sub(at) < stockEventRetry {
		return false
	}
	var fetched int64
	err := c.s.db.QueryRowContext(ctx, `SELECT fetched_at FROM stock_event_fetches WHERE source = ? AND key = ?`,
		source, key).Scan(&fetched)
	if err != nil {
		return true
	}
	return now.Sub(time.Unix(fetched, 0)) >= ttl
}

// save replaces the stored events of one key.
func (c *eventCollector) save(ctx context.Context, source, key string, events []StockEvent, now time.Time) error {
	if events == nil {
		events = []StockEvent{}
	}
	data, err := json.Marshal(events)
	if err != nil {
		return err
	}
	_, err = c.s.db.ExecContext(ctx, `INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES (?, ?, ?, ?)
		ON CONFLICT (source, key) DO UPDATE SET fetched_at = excluded.fetched_at, events = excluded.events`,
		source, key, now.Unix(), string(data))
	if err == nil {
		c.mu.Lock()
		delete(c.failedAt, source+"|"+key)
		c.mu.Unlock()
	}
	return err
}

// fail records a failed key; the source shows "failed" until its next clean run.
func (c *eventCollector) fail(source, key string, now time.Time) {
	c.mu.Lock()
	c.failedAt[source+"|"+key] = now
	c.failed[source] = true
	c.mu.Unlock()
}

// fetchStockEventBody GETs target and returns the body of a 200 response. The URL may carry an API key,
// so neither it nor the transport error reaches the log; callers log their own reason.
func fetchStockEventBody(ctx context.Context, client *http.Client, target string, header http.Header) ([]byte, error) {
	data, status, err := fetchStockEventResponse(ctx, client, target, header)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", errStockEventUpstream, status)
	}
	return data, nil
}

// fetchStockEventResponse GETs target and returns the body and status of any response, for sources
// that explain errors in the body; the logging rules of fetchStockEventBody apply.
func fetchStockEventResponse(ctx context.Context, client *http.Client, target string, header http.Header) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, errStockEventUpstream
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := client.Do(req)
	if err != nil {
		// The *url.Error carries the URL with its key: keep only that it was the transport.
		return nil, 0, fmt.Errorf("%w: transport", errStockEventUpstream)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, stockEventBodyLimit+1))
	if err != nil || len(data) > stockEventBodyLimit {
		return nil, 0, errStockEventUpstream
	}
	return data, res.StatusCode, nil
}

// marketToday is today's date in the symbol's market.
func marketToday(symbol string, now time.Time) string {
	return now.In(stockLocation(symbol)).Format(shared.DateLayout)
}

func addDate(date string, days int) string {
	t, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, days).Format(shared.DateLayout)
}

func dayDiff(a, b string) int {
	ta, err1 := time.Parse(shared.DateLayout, a)
	tb, err2 := time.Parse(shared.DateLayout, b)
	if err1 != nil || err2 != nil {
		return 1 << 30
	}
	return int(tb.Sub(ta).Hours() / 24)
}

// projectReports estimates upcoming report dates from past ones: a report of the last 52 weeks recurs
// 52 weeks later (same weekday) unless a report already came within stockEventEstimateGap days before
// that date. Projections closer than three weeks to an earlier one are dropped (monthly reporters).
// Returns the indices into past whose projection is upcoming, with the projected dates, by date.
func projectReports(past []string, today string) ([]int, []string) {
	order := make([]int, 0, len(past))
	for i, d := range past {
		if dayDiff(d, today) < 364 && d <= today {
			order = append(order, i)
		}
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(past[a], past[b]) })
	var idx []int
	var dates []string
	for _, i := range order {
		next := addDate(past[i], 364)
		if next < today {
			continue
		}
		reported := false
		for _, d := range past {
			if d <= today && dayDiff(d, next) <= stockEventEstimateGap && dayDiff(d, next) >= -stockEventEstimateGap {
				reported = true
				break
			}
		}
		if reported || len(dates) > 0 && dayDiff(dates[len(dates)-1], next) < 21 {
			continue
		}
		idx = append(idx, i)
		dates = append(dates, next)
	}
	return idx, dates
}

// listingLockups estimates the usual 180-day IPO lock-up expiry of US symbols listed within 180 days.
// Toss gives the listing date; domestic lock-ups come from data.go.kr instead.
func listingLockups(infos map[string]tossStockInfo, us []string, now time.Time) []StockEvent {
	var out []StockEvent
	for _, sym := range us {
		info, ok := infos[sym]
		if !ok || info.ListDate == "" {
			continue
		}
		end := addDate(info.ListDate, 180)
		if end == "" || end < marketToday(sym, now) {
			continue
		}
		out = append(out, StockEvent{Symbol: sym, Kind: "lockup", Date: end, Estimated: true, Source: "toss"})
	}
	return out
}

// list assembles the stored events of uid's tracked symbols within the horizon, and the source states.
func (c *eventCollector) list(ctx context.Context, uid int64, now time.Time) (StockEventList, error) {
	kr, err := c.s.userTrackedSymbols(ctx, uid, "KR")
	if err != nil {
		return StockEventList{}, err
	}
	us, err := c.s.userTrackedSymbols(ctx, uid, "US")
	if err != nil {
		return StockEventList{}, err
	}
	tracked := map[string]bool{}
	for _, sym := range slices.Concat(kr, us) {
		tracked[sym] = true
	}
	rows, err := c.s.db.QueryContext(ctx, `SELECT source, key, fetched_at, events FROM stock_event_fetches`)
	if err != nil {
		return StockEventList{}, err
	}
	defer rows.Close()
	newest := map[string]int64{}
	var events []StockEvent
	for rows.Next() {
		var source, key, data string
		var fetched int64
		if err := rows.Scan(&source, &key, &fetched, &data); err != nil {
			return StockEventList{}, err
		}
		if key != "*" && !tracked[key] {
			continue
		}
		newest[source] = max(newest[source], fetched)
		var got []StockEvent
		if err := json.Unmarshal([]byte(data), &got); err != nil {
			return StockEventList{}, err
		}
		for _, e := range got {
			today := marketToday(e.Symbol, now)
			if tracked[e.Symbol] && e.Date >= today && e.Date <= addDate(today, stockEventHorizonDays) {
				events = append(events, e)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return StockEventList{}, err
	}

	infos := c.s.stocks.stockInfosOf(ctx, slices.Concat(kr, us))
	if c.s.stocks.toss != nil {
		events = append(events, listingLockups(infos, us, now)...)
	}
	events = dropCoveredEstimates(events)
	for i := range events {
		events[i].Name = nameOr(strings.TrimSpace(infos[events[i].Symbol].Name), events[i].Symbol)
	}
	slices.SortFunc(events, func(a, b StockEvent) int {
		return strings.Compare(a.Date+a.Symbol+a.Kind+a.Source, b.Date+b.Symbol+b.Kind+b.Source)
	})
	if events == nil {
		events = []StockEvent{}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	var sources []StockEventSource
	for _, src := range c.sources {
		st := StockEventSource{ID: src.id(), Status: "ok"}
		switch {
		case !src.configured():
			st.Status = "unconfigured"
		case c.failed[src.id()]:
			st.Status = "failed"
		case newest[src.id()] == 0:
			st.Status = "pending"
		}
		if at := newest[src.id()]; at > 0 {
			s := time.Unix(at, 0).UTC().Format(time.RFC3339)
			st.UpdatedAt = &s
		}
		sources = append(sources, st)
	}
	toss := StockEventSource{ID: "toss", Status: "ok"}
	if c.s.stocks.toss == nil {
		toss.Status = "unconfigured"
	}
	sources = append(sources, toss)
	return StockEventList{Events: events, Sources: sources}, nil
}

// dropCoveredEstimates removes an estimated earnings date when an announced one (Alpha Vantage) of the
// same symbol is within stockEventEstimateGap days.
func dropCoveredEstimates(events []StockEvent) []StockEvent {
	out := events[:0:0]
	for _, e := range events {
		covered := false
		if e.Kind == "earnings" && e.Estimated {
			for _, o := range events {
				if o.Kind == "earnings" && !o.Estimated && o.Symbol == e.Symbol && abs(dayDiff(o.Date, e.Date)) <= stockEventEstimateGap {
					covered = true
					break
				}
			}
		}
		if !covered {
			out = append(out, e)
		}
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// getStockEvents serves GET /api/stocks/events from the stored fetches and nudges the collector.
func (s *Server) getStockEvents(w http.ResponseWriter, r *http.Request, uid int64) {
	// Toss symbol infos are cached for everyone, so a closed request must not cut their fetch short.
	list, err := s.events.list(context.WithoutCancel(r.Context()), uid, time.Now())
	if err != nil {
		log.Printf("stock events: list: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.events.kick()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}
