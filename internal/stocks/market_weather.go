package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Market weather (#12): four daily FRED series give one risk signal each, and the count of signals
// is the weather (0 clear, 1 partly cloudy, 2+ rain). A collector fetches the series once at startup
// and every day at 08:00 Seoul (after the US close and the 16:15 ET H.15 release) and stores them in
// market_series, so a restart does not call FRED again; GET /api/stocks/market-weather reads only the
// stored rows. FRED is read-only here and the key (FRED_API_KEY) travels in the query string, so the
// URL and transport errors stay out of the log.

const (
	fredDefaultBase = "https://api.stlouisfed.org"
	weatherRunHour  = 8
	// weatherFresh: a series fetched this recently is not fetched again (restarts, deploys).
	weatherFresh = 12 * time.Hour
	// weatherRetry: after a failed run the collector tries again this much later.
	weatherRetry = time.Hour
	// weatherFetchDays is the window requested from FRED; weatherHistoryDays the part served.
	weatherFetchDays   = 400
	weatherHistoryDays = 92
	// weatherChangeDays: the change is against the last observation at least this many days earlier.
	weatherChangeDays = 30
	weatherBodyLimit  = 4 << 20
	// weatherValueLimit bounds a plausible observation (percent or VIX points).
	weatherValueLimit = 1e6
)

// marketSignal is one FRED series and its risk rule. risky gets the latest value and the change over
// weatherChangeDays; the thresholds are documented in docs/architecture.md.
type marketSignal struct {
	id        string
	series    string
	threshold float64
	risky     func(value, change, threshold float64) bool
}

// HighYieldSeries is the FRED series of the ICE BofA US High Yield option-adjusted spread (percent),
// which the dual momentum's credit rule also reads (StoredSeries, docs/trading.md 9).
const HighYieldSeries = "BAMLH0A0HYM2"

var marketSignals = []marketSignal{
	// 10-year minus 2-year Treasury: an inverted curve has preceded every US recession since the 1970s.
	{"curve", "T10Y2Y", 0, func(v, _, t float64) bool { return v < t }},
	// ICE BofA US High Yield option-adjusted spread, percent: above 5 credit markets price stress
	// (calm markets sit near 3-4; 2008, 2011, 2016, 2020 and 2022 all crossed 5).
	{"highYield", HighYieldSeries, 5, func(v, _, t float64) bool { return v > t }},
	// CBOE VIX close: the long-run average is near 19-20; above 25 is elevated fear.
	{"vix", "VIXCLS", 25, func(v, _, t float64) bool { return v > t }},
	// 10-year Treasury yield: a rise of half a percentage point or more within a month is a rate shock.
	{"us10y", "DGS10", 0.5, func(_, c, t float64) bool { return c >= t }},
}

// fredClient refuses redirects: the key is in the query string and must not follow a 3xx to another
// host or to plain HTTP. A redirect then fails the 200 check.
var fredClient = &http.Client{
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var errFredUpstream = errors.New("fred upstream failure")

// MarketPoint is one daily observation; Date is the FRED (US) date.
type MarketPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// MarketWeatherSignal is one series and whether it signals risk. Value, Date, Change and Risk are null
// before the series is stored.
type MarketWeatherSignal struct {
	// ID: "curve" (T10Y2Y), "highYield" (BAMLH0A0HYM2), "vix" (VIXCLS) or "us10y" (DGS10).
	ID        string   `json:"id"`
	Series    string   `json:"series"`
	Value     *float64 `json:"value"`
	Date      *string  `json:"date"`
	Change    *float64 `json:"change"`
	Threshold float64  `json:"threshold"`
	Risk      *bool    `json:"risk"`
	// History: observations of the last weatherHistoryDays days before Date, oldest first.
	History []MarketPoint `json:"history"`
}

// MarketWeather is the served answer. Weather: "clear" (0 risks), "partly-cloudy" (1) or "rain" (2+),
// null unless every signal has a value. Status: "ok", "unconfigured" (FRED_API_KEY unset), "pending"
// (nothing stored yet) or "failed" (the last run had a failure; stored values are still served).
type MarketWeather struct {
	Status    string                `json:"status"`
	Weather   *string               `json:"weather"`
	Risks     int                   `json:"risks"`
	UpdatedAt *string               `json:"updatedAt"`
	Signals   []MarketWeatherSignal `json:"signals"`
}

type weatherCollector struct {
	db     *sql.DB
	apiKey string
	base   string

	runMu  sync.Mutex // one run at a time
	mu     sync.Mutex // guards failed
	failed bool
}

func newWeatherCollector(db *sql.DB) *weatherCollector {
	return &weatherCollector{
		db:     db,
		apiKey: strings.TrimSpace(os.Getenv("FRED_API_KEY")),
		base:   shared.EnvOr("FRED_BASE_URL", fredDefaultBase),
	}
}

func (c *weatherCollector) configured() bool { return c.apiKey != "" }

// nextWeatherRun is the next 08:00 Seoul after now.
func nextWeatherRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, weatherRunHour, 0, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, weatherRunHour, 0, 0, 0, shared.Seoul)
	}
	return t
}

func (c *weatherCollector) run(ctx context.Context) {
	for {
		next := nextWeatherRun(time.Now())
		if !c.collect(ctx, time.Now()) {
			if retry := time.Now().Add(weatherRetry); retry.Before(next) {
				next = retry
			}
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// collect fetches every series not fetched within weatherFresh and reports whether all succeeded.
func (c *weatherCollector) collect(ctx context.Context, now time.Time) bool {
	if !c.configured() || !c.runMu.TryLock() {
		return true
	}
	defer c.runMu.Unlock()
	ok := true
	for _, sig := range marketSignals {
		var fetched int64
		err := c.db.QueryRowContext(ctx, `SELECT fetched_at FROM market_series WHERE series = ?`, sig.series).Scan(&fetched)
		if err == nil && now.Sub(time.Unix(fetched, 0)) < weatherFresh {
			continue
		}
		points, err := fetchFred(ctx, c.base, c.apiKey, sig.series, now)
		if err == nil {
			err = c.save(ctx, sig.series, points, now)
		}
		if err != nil {
			ok = false
			log.Printf("market weather %s: %v", sig.series, err)
		}
	}
	c.mu.Lock()
	c.failed = !ok
	c.mu.Unlock()
	return ok
}

type fredObservations struct {
	Observations []struct {
		Date  string `json:"date"`
		Value string `json:"value"`
	} `json:"observations"`
}

// fetchFred reads the last weatherFetchDays days of one series, oldest first. FRED marks a day without
// a value (holiday) with ".", which is skipped; any other unparsable or implausible value (non-finite,
// or beyond weatherValueLimit, which would also break JSON encoding of the change) means the format
// changed. Points before the requested start are dropped so a misbehaving upstream cannot grow the
// stored row. The market weather and the sentiment collector (market_sentiment.go) share it.
func fetchFred(ctx context.Context, base, apiKey, series string, now time.Time) ([]MarketPoint, error) {
	start := now.AddDate(0, 0, -weatherFetchDays).Format(time.DateOnly)
	q := url.Values{
		"series_id":         {series},
		"api_key":           {apiKey},
		"file_type":         {"json"},
		"observation_start": {start},
		"sort_order":        {"asc"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/fred/series/observations?"+q.Encode(), nil)
	if err != nil {
		return nil, errFredUpstream
	}
	res, err := fredClient.Do(req)
	if err != nil {
		// The *url.Error carries the URL with the key: keep only that it was the transport.
		return nil, fmt.Errorf("%w: transport", errFredUpstream)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", errFredUpstream, res.StatusCode)
	}
	var body fredObservations
	if err := json.NewDecoder(io.LimitReader(res.Body, weatherBodyLimit)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%w: bad body", errFredUpstream)
	}
	points := make([]MarketPoint, 0, len(body.Observations))
	for _, o := range body.Observations {
		if o.Value == "." {
			continue
		}
		v, err := strconv.ParseFloat(o.Value, 64)
		if _, derr := time.Parse(time.DateOnly, o.Date); err != nil || derr != nil || math.IsNaN(v) || math.Abs(v) > weatherValueLimit {
			return nil, fmt.Errorf("%w: bad observation", errFredUpstream)
		}
		if len(points) > 0 && o.Date <= points[len(points)-1].Date {
			return nil, fmt.Errorf("%w: unordered observations", errFredUpstream)
		}
		if o.Date >= start {
			points = append(points, MarketPoint{o.Date, v})
		}
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("%w: no observations", errFredUpstream)
	}
	return points, nil
}

func (c *weatherCollector) save(ctx context.Context, series string, points []MarketPoint, now time.Time) error {
	data, err := json.Marshal(points)
	if err != nil {
		return err
	}
	_, err = c.db.ExecContext(ctx, `INSERT INTO market_series (series, fetched_at, observations) VALUES (?, ?, ?)
		ON CONFLICT (series) DO UPDATE SET fetched_at = excluded.fetched_at, observations = excluded.observations`,
		series, now.Unix(), string(data))
	return err
}

// signalOf evaluates one stored series: the latest value, its change over weatherChangeDays and the
// served history.
func signalOf(sig marketSignal, points []MarketPoint) MarketWeatherSignal {
	out := MarketWeatherSignal{ID: sig.id, Series: sig.series, Threshold: sig.threshold, History: []MarketPoint{}}
	if len(points) == 0 {
		return out
	}
	last := points[len(points)-1]
	out.Value, out.Date = &last.Value, &last.Date
	end, _ := time.Parse(time.DateOnly, last.Date)
	changeBefore := end.AddDate(0, 0, -weatherChangeDays).Format(time.DateOnly)
	historyFrom := end.AddDate(0, 0, -weatherHistoryDays).Format(time.DateOnly)
	for i := len(points) - 1; i >= 0; i-- {
		if points[i].Date <= changeBefore {
			change := last.Value - points[i].Value
			out.Change = &change
			break
		}
	}
	for _, p := range points {
		if p.Date >= historyFrom {
			out.History = append(out.History, p)
		}
	}
	if out.Change != nil {
		risk := sig.risky(last.Value, *out.Change, sig.threshold)
		out.Risk = &risk
	}
	return out
}

// weather assembles the answer from the stored series.
func (c *weatherCollector) weather(ctx context.Context) (MarketWeather, error) {
	stored := map[string][]MarketPoint{}
	var oldest int64
	rows, err := c.db.QueryContext(ctx, `SELECT series, fetched_at, observations FROM market_series`)
	if err != nil {
		return MarketWeather{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var series, data string
		var fetched int64
		if err := rows.Scan(&series, &fetched, &data); err != nil {
			return MarketWeather{}, err
		}
		var points []MarketPoint
		if err := json.Unmarshal([]byte(data), &points); err != nil {
			return MarketWeather{}, err
		}
		stored[series] = points
		if oldest == 0 || fetched < oldest {
			oldest = fetched
		}
	}
	if err := rows.Err(); err != nil {
		return MarketWeather{}, err
	}

	out := MarketWeather{Signals: make([]MarketWeatherSignal, 0, len(marketSignals))}
	complete := true
	for _, sig := range marketSignals {
		s := signalOf(sig, stored[sig.series])
		if s.Risk == nil {
			complete = false
		} else if *s.Risk {
			out.Risks++
		}
		out.Signals = append(out.Signals, s)
	}
	if complete {
		w := "clear"
		switch {
		case out.Risks >= 2:
			w = "rain"
		case out.Risks == 1:
			w = "partly-cloudy"
		}
		out.Weather = &w
	}
	// UpdatedAt is the oldest series fetch, so it never claims more freshness than every signal has.
	if oldest != 0 && len(stored) == len(marketSignals) {
		at := time.Unix(oldest, 0).UTC().Format(time.RFC3339)
		out.UpdatedAt = &at
	}
	c.mu.Lock()
	failed := c.failed
	c.mu.Unlock()
	switch {
	case !c.configured():
		out.Status = "unconfigured"
	case failed:
		out.Status = "failed"
	case len(stored) < len(marketSignals):
		out.Status = "pending"
	default:
		out.Status = "ok"
	}
	return out, nil
}

// StoredSeries reads the stored observations of one market weather series, oldest first; none before
// it is stored. It never calls FRED.
func (s *Server) StoredSeries(ctx context.Context, series string) ([]MarketPoint, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT observations FROM market_series WHERE series = ?`, series).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var points []MarketPoint
	if err := json.Unmarshal([]byte(data), &points); err != nil {
		return nil, fmt.Errorf("market series %s: %w", series, err)
	}
	return points, nil
}

// getMarketWeather serves GET /api/stocks/market-weather from the stored series; it never calls FRED.
func (s *Server) getMarketWeather(w http.ResponseWriter, r *http.Request, _ int64) {
	c := s.weather
	if c == nil {
		c = &weatherCollector{db: s.db}
	}
	out, err := c.weather(r.Context())
	if err != nil {
		shared.InternalError(w, "read market weather", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
