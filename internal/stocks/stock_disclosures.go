package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Disclosure timeline (#97): the filings of one symbol, domestic from OpenDART's disclosure list and US
// from SEC EDGAR's submissions index, with past and upcoming earnings releases, for the stock tab. Any
// symbol a session opens is fetched on demand, not only tracked ones. A fetch is stored per symbol in
// stock_disclosure_fetches; a copy older than disclosureTTL is served while a background run fetches a
// new one, and a symbol without a copy waits for its first fetch. Both upstreams are the clients of the
// event collector (stock_events_dart.go, stock_events_edgar.go) and keep their pacing.

const (
	// disclosureDays reaches back as far as the longest chart period (3Y).
	disclosureDays  = 3*365 + 7
	disclosureTTL   = time.Hour
	disclosureRetry = 10 * time.Minute
	disclosurePrune = 60 * 24 * time.Hour
	// disclosureFetchTimeout bounds one symbol's fetch; DART takes one list per disclosure type.
	disclosureFetchTimeout = 2 * time.Minute
)

// Disclosure kinds, the timeline's filter groups.
const (
	disclosureEarnings  = "earnings"  // results releases: DART (잠정)실적, EDGAR 8-K Item 2.02
	disclosurePeriodic  = "periodic"  // periodic reports: 사업·반기·분기보고서, 10-K, 10-Q, 20-F
	disclosureCurrent   = "current"   // other current reports: 거래소·주요사항 공시, 8-K, 6-K
	disclosureOwnership = "ownership" // ownership: 지분공시, Forms 3/4/5, 144, Schedule 13D/G
	disclosureOther     = "other"
)

var errDisclosuresUnavailable = errors.New("disclosures unavailable")

// StockDisclosure is one timeline entry. Date is the market-local date it became public; At is the
// RFC 3339 acceptance time when the source gives one (EDGAR), null otherwise (DART gives dates only).
type StockDisclosure struct {
	// ID: DART rcept_no, EDGAR accession number, or "<source>:<date>" for an upcoming release.
	ID    string  `json:"id"`
	Date  string  `json:"date"`
	At    *string `json:"at"`
	Kind  string  `json:"kind"`
	Title string  `json:"title"`
	// Form: the EDGAR form type; empty for DART.
	Form string  `json:"form"`
	URL  *string `json:"url"`
	// Estimated: an upcoming release projected from last year's, not announced.
	Estimated bool `json:"estimated"`
	// Timing of a release: "pre" (before the open), "post" (after the close) or nil.
	Timing *string `json:"timing"`
	// Source: "dart", "edgar" or "alphavantage" (an announced US release date).
	Source string `json:"source"`
	// Important: a filing of the types that send an immediate Discord alert for a watchlist symbol
	// (dartImportant, edgarImportant); false for releases.
	Important bool `json:"important"`
}

// StockDisclosureList answers GET /api/stocks/disclosures. Status: "ok"; "failed" (the last fetch
// failed, items are the copy of fetchedAt); "unconfigured" (DART_API_KEY is not set); "nofiler" (the
// source lists no filer for the symbol: ETFs, funds, preferred shares, foreign listings).
type StockDisclosureList struct {
	Symbol    string            `json:"symbol"`
	Source    string            `json:"source"`
	Status    string            `json:"status"`
	FetchedAt *string           `json:"fetchedAt"`
	Items     []StockDisclosure `json:"items"`
}

type disclosureService struct {
	s     *Server
	dart  *dartSource
	edgar *edgarSource // own ticker table; guarded by fetchMu
	// autoRefresh lets a stale read start a background fetch; tests fetch themselves.
	autoRefresh bool
	// now is the clock of requests and background fetches; tests fix it.
	now func() time.Time

	fetchMu sync.Mutex // one symbol fetch at a time
	mu      sync.Mutex // guards the maps below
	// failedAt: symbol -> last failed fetch, cleared by a good one.
	failedAt map[string]time.Time
	running  map[string]bool
}

func newDisclosureService(s *Server) *disclosureService {
	return &disclosureService{
		s:           s,
		dart:        s.stocks.dart,
		edgar:       newEdgarSource(s.stocks.owner),
		autoRefresh: true,
		now:         time.Now,
		failedAt:    map[string]time.Time{},
		running:     map[string]bool{},
	}
}

// storedDisclosures is the last fetch of one symbol.
type storedDisclosures struct {
	fetchedAt time.Time
	filer     bool
	items     []StockDisclosure
}

func (d *disclosureService) load(ctx context.Context, symbol string) (*storedDisclosures, error) {
	return loadDisclosures(ctx, d.s.db, symbol)
}

// loadDisclosures reads the last fetch of symbol from q, nil without one.
func loadDisclosures(ctx context.Context, q queryer, symbol string) (*storedDisclosures, error) {
	var fetched int64
	var filer int
	var data string
	err := q.QueryRowContext(ctx, `SELECT fetched_at, filer, items FROM stock_disclosure_fetches WHERE symbol = ?`,
		symbol).Scan(&fetched, &filer, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := &storedDisclosures{fetchedAt: time.Unix(fetched, 0), filer: filer == 1}
	if err := json.Unmarshal([]byte(data), &st.items); err != nil {
		return nil, err
	}
	return st, nil
}

// loadFresh is the stored copy of symbol, fetched again first when it is missing or older than
// disclosureTTL, while budget lasts and the symbol's last fetch did not just fail.
func (d *disclosureService) loadFresh(ctx, budget context.Context, symbol string, now time.Time) (*storedDisclosures, error) {
	st, err := d.load(ctx, symbol)
	if err != nil {
		return nil, err
	}
	if d.autoRefresh && budget.Err() == nil && (st == nil || now.Sub(st.fetchedAt) >= disclosureTTL) && !d.recentlyFailed(symbol, now) {
		if d.fetch(budget, symbol, now) == nil {
			return d.load(ctx, symbol)
		}
	}
	return st, nil
}

func (d *disclosureService) recentlyFailed(symbol string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.failedAt[symbol]
	return ok && now.Sub(at) < disclosureRetry
}

// fetch asks the symbol's source and stores the result. Symbols stay out of the log: they reveal
// holdings.
func (d *disclosureService) fetch(ctx context.Context, symbol string, now time.Time) error {
	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()
	return d.fetchLocked(ctx, symbol, now)
}

// fetchFirst fetches a symbol without a stored copy unless a fetch that ran meanwhile stored one: the
// timeline and the earnings reaction card of one stock tab ask at the same time.
func (d *disclosureService) fetchFirst(ctx context.Context, symbol string, now time.Time) error {
	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()
	if st, err := d.load(ctx, symbol); err != nil || st != nil {
		return err
	}
	if d.recentlyFailed(symbol, now) {
		return errDisclosuresUnavailable
	}
	return d.fetchLocked(ctx, symbol, now)
}

// fetchLocked is fetch with fetchMu held.
func (d *disclosureService) fetchLocked(ctx context.Context, symbol string, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, disclosureFetchTimeout)
	defer cancel()
	var items []StockDisclosure
	var filer bool
	var err error
	if stockMarketOf(symbol) == "KR" {
		items, filer, err = d.dart.disclosures(ctx, symbol, now)
	} else {
		items, filer, err = d.edgar.disclosures(ctx, symbol, now)
	}
	if err == nil {
		err = d.save(ctx, symbol, filer, items, now)
	}
	d.mu.Lock()
	if err != nil {
		d.failedAt[symbol] = now
	} else {
		delete(d.failedAt, symbol)
	}
	d.mu.Unlock()
	if err != nil {
		log.Printf("stock disclosures %s: %v", disclosureSourceOf(symbol), err)
	}
	return err
}

func (d *disclosureService) save(ctx context.Context, symbol string, filer bool, items []StockDisclosure, now time.Time) error {
	if items == nil {
		items = []StockDisclosure{}
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	flag := 0
	if filer {
		flag = 1
	}
	if _, err := d.s.db.ExecContext(ctx, `INSERT INTO stock_disclosure_fetches (symbol, fetched_at, filer, items) VALUES (?, ?, ?, ?)
		ON CONFLICT (symbol) DO UPDATE SET fetched_at = excluded.fetched_at, filer = excluded.filer, items = excluded.items`,
		symbol, now.Unix(), flag, string(data)); err != nil {
		return err
	}
	_, err = d.s.db.ExecContext(ctx, `DELETE FROM stock_disclosure_fetches WHERE fetched_at < ?`, now.Add(-disclosurePrune).Unix())
	return err
}

// refreshLater fetches symbol in the background unless a fetch of it is running.
func (d *disclosureService) refreshLater(symbol string) {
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
		_ = d.fetch(context.Background(), symbol, d.now())
		d.mu.Lock()
		delete(d.running, symbol)
		d.mu.Unlock()
	}()
}

func disclosureSourceOf(symbol string) string {
	if stockMarketOf(symbol) == "KR" {
		return "dart"
	}
	return "edgar"
}

// list answers one symbol: the stored copy (fetched first when there is none), with the upcoming
// releases still ahead of the market's today. errDisclosuresUnavailable: no copy and the fetch failed.
func (d *disclosureService) list(ctx context.Context, symbol string, now time.Time) (StockDisclosureList, error) {
	out := StockDisclosureList{Symbol: symbol, Source: disclosureSourceOf(symbol), Status: "ok", Items: []StockDisclosure{}}
	if out.Source == "dart" && !d.dart.configured() {
		out.Status = "unconfigured"
		return out, nil
	}
	st, err := d.load(ctx, symbol)
	if err != nil {
		return out, err
	}
	switch {
	case st == nil:
		if d.recentlyFailed(symbol, now) || d.fetchFirst(ctx, symbol, now) != nil {
			return out, errDisclosuresUnavailable
		}
		if st, err = d.load(ctx, symbol); err != nil || st == nil {
			return out, errors.Join(errDisclosuresUnavailable, err)
		}
	case now.Sub(st.fetchedAt) >= disclosureTTL && !d.recentlyFailed(symbol, now):
		d.refreshLater(symbol)
	}
	if d.recentlyFailed(symbol, now) {
		out.Status = "failed"
	} else if !st.filer {
		out.Status = "nofiler"
	}
	fetched := st.fetchedAt.UTC().Format(time.RFC3339)
	out.FetchedAt = &fetched

	today := marketToday(symbol, now)
	items := st.items
	if out.Source == "edgar" {
		announced, err := d.announcedEarnings(ctx, symbol, today)
		if err != nil {
			return out, err
		}
		items = append(slices.Clip(items), announced...)
	}
	for _, it := range dropCoveredDisclosures(items) {
		// A projection whose day has passed is stale until the next fetch replaces it.
		if !it.Estimated || it.Date >= today {
			out.Items = append(out.Items, it)
		}
	}
	sortDisclosures(out.Items)
	return out, nil
}

// announcedEarnings are the stored Alpha Vantage earnings dates of symbol from today on: the event
// collector asks its calendar for tracked US symbols only.
func (d *disclosureService) announcedEarnings(ctx context.Context, symbol, today string) ([]StockDisclosure, error) {
	var data string
	err := d.s.db.QueryRowContext(ctx, `SELECT events FROM stock_event_fetches WHERE source = 'alphavantage' AND key = '*'`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var events []StockEvent
	if err := json.Unmarshal([]byte(data), &events); err != nil {
		return nil, err
	}
	var out []StockDisclosure
	for _, e := range events {
		if e.Symbol == symbol && e.Kind == "earnings" && e.Date >= today {
			out = append(out, StockDisclosure{
				ID: "alphavantage:" + e.Date, Date: e.Date, Kind: disclosureEarnings, Title: "실적 발표 예정",
				Timing: e.Timing, Source: "alphavantage",
			})
		}
	}
	return out, nil
}

// dropCoveredDisclosures removes a projected release when an announced or filed one is within
// stockEventEstimateGap days of it.
func dropCoveredDisclosures(items []StockDisclosure) []StockDisclosure {
	out := items[:0:0]
	for _, it := range items {
		covered := false
		if it.Estimated {
			for _, o := range items {
				if o.Kind == disclosureEarnings && !o.Estimated && abs(dayDiff(o.Date, it.Date)) <= stockEventEstimateGap {
					covered = true
					break
				}
			}
		}
		if !covered {
			out = append(out, it)
		}
	}
	return out
}

// sortDisclosures orders newest first: by date, then time (dated-only entries last within a day), then ID.
func sortDisclosures(items []StockDisclosure) {
	at := func(d StockDisclosure) string {
		if d.At == nil {
			return ""
		}
		return *d.At
	}
	slices.SortStableFunc(items, func(a, b StockDisclosure) int {
		if c := strings.Compare(b.Date, a.Date); c != 0 {
			return c
		}
		if c := strings.Compare(at(b), at(a)); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
}

// disclosureWindow is the first date fetched for symbol.
func disclosureWindow(symbol string, now time.Time) string {
	return addDate(marketToday(symbol, now), -disclosureDays)
}

// getStockDisclosures serves GET /api/stocks/disclosures?symbol=.
func (s *Server) getStockDisclosures(w http.ResponseWriter, r *http.Request, _ int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	// A closed request must not cut the first fetch short: its result serves the next one.
	list, err := s.disclosures.list(context.WithoutCancel(r.Context()), symbol, s.disclosures.now())
	if errors.Is(err, errDisclosuresUnavailable) {
		http.Error(w, "disclosures upstream failed", http.StatusBadGateway)
		return
	}
	if err != nil {
		log.Printf("stock disclosures: list: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}
