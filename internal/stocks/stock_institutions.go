package stocks

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"stocks/internal/shared"
)

// Institutional holdings from SEC Form 13F (#34): the quarterly long positions of the investment
// managers the owner names (STOCKS_13F_MANAGERS, Berkshire Hathaway when unset), each position's weight
// against the quarters before, and which of them hold a US watchlist symbol. A 13F reports the
// positions at a quarter's end and is due 45 days later, so it tells what a manager held, not what it
// holds. Every filing of the last institutionQuarters quarters is read once and its positions stored
// (stock_13f_managers, stock_13f_filings, stock_13f_holdings); a request starts a background fetch when
// a manager's copy is missing, older than institutionTTL or unfinished, and answers with what is
// stored. Requests go through an EDGAR client of its own and keep secSpacer's pacing.

const (
	institutionEnv = "STOCKS_13F_MANAGERS"
	// berkshireCIK is Berkshire Hathaway Inc, the manager followed when STOCKS_13F_MANAGERS is unset.
	berkshireCIK           = 1067983
	institutionMaxManagers = 10
	// institutionQuarters quarters are kept: the latest and three before it for the weight history.
	institutionQuarters     = 4
	institutionTTL          = 12 * time.Hour
	institutionRetry        = 30 * time.Minute
	institutionFetchTimeout = 15 * time.Minute
	institutionTitlesTTL    = 7 * 24 * time.Hour
	// institutionTop positions of the latest quarter are listed (the watchlist's always are), and
	// institutionExited of the ones sold out since the quarter before.
	institutionTop    = 25
	institutionExited = 10
	// thirteenFDueDays: a 13F is due this many days after the quarter's end.
	thirteenFDueDays = 45
)

// institutionManagers reads STOCKS_13F_MANAGERS: CIKs separated by commas or spaces, at most
// institutionMaxManagers. Unset is Berkshire Hathaway alone; set but empty turns the holdings off.
// Values that are not a CIK are skipped and counted in the log.
func institutionManagers() []int {
	v, ok := os.LookupEnv(institutionEnv)
	if !ok {
		return []int{berkshireCIK}
	}
	var out []int
	skipped := 0
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 || n > 9_999_999_999 || slices.Contains(out, n) || len(out) == institutionMaxManagers {
			skipped++
			continue
		}
		out = append(out, n)
	}
	if skipped > 0 {
		log.Printf("%s: %d values skipped", institutionEnv, skipped)
	}
	return out
}

// InstitutionQuarter is one reported quarter of a manager: its report and the amendments that changed
// it. Value is the dollar total of the positions, Positions their count.
type InstitutionQuarter struct {
	Period string `json:"period"`
	Filed  string `json:"filed"`
	// AmendedAt is the filing date of the last amendment applied (restated or added holdings).
	AmendedAt *string `json:"amendedAt"`
	Value     float64 `json:"value"`
	Positions int     `json:"positions"`
	URL       string  `json:"url"`
}

// InstitutionHolding is one position (a security and option side) of a manager. Shares and Value are
// of the latest quarter (0 for one sold out); Weights follow the manager's Quarters, nil where the
// position was not held. Change compares the shares with the quarter before: "new", "added", "reduced",
// "same", "exited", or "" when there is no quarter before.
type InstitutionHolding struct {
	Issuer  string `json:"issuer"`
	Class   string `json:"class"`
	CUSIP   string `json:"cusip"`
	PutCall string `json:"putCall"` // "", "put" or "call"
	// Symbols are the session's US watchlist symbols matched to the issuer by name.
	Symbols    []string   `json:"symbols"`
	Rank       int        `json:"rank"` // by value in the latest quarter from 1; 0 for one sold out
	Shares     float64    `json:"shares"`
	ShareType  string     `json:"shareType"` // "SH" shares or "PRN" principal amount
	Value      float64    `json:"value"`
	Weights    []*float64 `json:"weights"`
	PrevShares *float64   `json:"prevShares"`
	Change     string     `json:"change"`
}

// InstitutionManager is one followed manager. Status: "ok"; "pending" (no fetch has finished yet);
// "failed" (the last fetch failed, the quarters are the stored ones); "nofilings" (SEC lists no 13F
// report under the CIK). Pending counts the filings not read yet. NextPeriod is the quarter after the
// latest one and NextDue the day its report is due.
type InstitutionManager struct {
	CIK        int                  `json:"cik"`
	Name       string               `json:"name"`
	Status     string               `json:"status"`
	FetchedAt  *string              `json:"fetchedAt"`
	Pending    int                  `json:"pending"`
	NextPeriod *string              `json:"nextPeriod"`
	NextDue    *string              `json:"nextDue"`
	Quarters   []InstitutionQuarter `json:"quarters"`
	Holdings   []InstitutionHolding `json:"holdings"`
	Exited     []InstitutionHolding `json:"exited"`
}

// StockInstitutions answers GET /api/stocks/institutions. Configured false: STOCKS_13F_MANAGERS is set
// empty. Matched false: SEC's company names are not loaded yet, so no position carries a symbol.
type StockInstitutions struct {
	Configured bool                 `json:"configured"`
	Matched    bool                 `json:"matched"`
	Managers   []InstitutionManager `json:"managers"`
}

type institutionService struct {
	s        *Server
	edgar    *edgarSource
	managers []int
	// autoRefresh lets a read start a background fetch; tests fetch themselves.
	autoRefresh bool

	fetchMu sync.Mutex // one refresh at a time
	mu      sync.Mutex // guards the fields below
	// failedAt: manager CIK -> last failed fetch, cleared by a good one.
	failedAt map[int]time.Time
	running  bool
	// titles: SEC ticker -> company name, for matching the watchlist; loaded by a refresh.
	titles         map[string]string
	titlesAt       time.Time
	titlesFailedAt time.Time
}

func newInstitutionService(s *Server) *institutionService {
	return &institutionService{
		s:           s,
		edgar:       newEdgarSource(s.stocks.owner),
		managers:    institutionManagers(),
		autoRefresh: true,
		failedAt:    map[int]time.Time{},
	}
}

func (d *institutionService) recentlyFailed(cik int, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.failedAt[cik]
	return ok && now.Sub(at) < institutionRetry
}

// titlesDue reports whether a refresh should load SEC's company names.
func (d *institutionService) titlesDue(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return (d.titles == nil || now.Sub(d.titlesAt) >= institutionTitlesTTL) && now.Sub(d.titlesFailedAt) >= institutionRetry
}

// due reports whether manager cik needs a fetch: never fetched, stale or unfinished, and not failed
// a moment ago.
func (d *institutionService) due(st *storedManager, cik int, now time.Time) bool {
	return !d.recentlyFailed(cik, now) && (st == nil || st.pending > 0 || now.Sub(st.fetchedAt) >= institutionTTL)
}

// refresh loads SEC's company names when stale and fetches every manager that is due, then drops the
// managers no longer followed. It returns the first error; one manager's failure does not stop the
// others. Manager names and holdings stay out of the log.
func (d *institutionService) refresh(ctx context.Context, now time.Time) error {
	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, institutionFetchTimeout)
	defer cancel()
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	if d.titlesDue(now) {
		titles, err := d.edgar.tickerTitles(ctx)
		d.mu.Lock()
		if err != nil {
			d.titlesFailedAt = now
		} else {
			d.titles, d.titlesAt = titles, now
		}
		d.mu.Unlock()
		if err != nil {
			log.Printf("stock institutions: company names: %v", err)
			keep(err)
		}
	}
	for _, cik := range d.managers {
		st, err := d.loadManager(ctx, cik)
		if err != nil {
			return err
		}
		if !d.due(st, cik, now) {
			continue
		}
		unread, err := d.fetch(ctx, cik, now)
		d.mu.Lock()
		if err != nil {
			d.failedAt[cik] = now
		} else {
			delete(d.failedAt, cik)
		}
		d.mu.Unlock()
		if err != nil {
			log.Printf("stock institutions: %v", err)
			keep(err)
		}
		if unread > 0 {
			log.Printf("stock institutions: %d filings unreadable", unread)
		}
	}
	if err := d.prune(ctx); err != nil {
		return err
	}
	return first
}

// fetch lists the manager's 13F filings, keeps those of its last institutionQuarters reported quarters
// and reads the ones not stored yet, oldest first, each saved as it is read.
func (d *institutionService) fetch(ctx context.Context, cik int, now time.Time) (int, error) {
	name, filings, err := d.edgar.thirteenFFilings(ctx, cik)
	if err != nil {
		return 0, err
	}
	filings = latestThirteenFQuarters(filings, institutionQuarters)
	known, err := d.storedFilings(ctx, cik)
	if err != nil {
		return 0, err
	}
	var todo []thirteenFFiling
	for _, f := range filings {
		if !known[f.accession] {
			todo = append(todo, f)
		}
	}
	slices.SortStableFunc(todo, func(a, b thirteenFFiling) int { return cmp.Compare(a.filed, b.filed) })
	if err := d.saveManager(ctx, cik, name, len(todo), now); err != nil {
		return 0, err
	}
	unread := 0
	for i, f := range todo {
		kind, holdings, err := d.edgar.thirteenFRead(ctx, cik, f)
		if errors.Is(err, errThirteenFUnreadable) {
			unread++
			kind, err = "unreadable", nil
		}
		if err != nil {
			return unread, err
		}
		if err := d.saveFiling(ctx, cik, f, kind, holdings, len(todo)-i-1, now); err != nil {
			return unread, err
		}
	}
	kept := make([]any, 0, len(filings)+1)
	kept = append(kept, cik)
	for _, f := range filings {
		kept = append(kept, f.accession)
	}
	// Filings of the quarters that left the window go with their positions.
	_, err = d.s.db.ExecContext(ctx, `DELETE FROM stock_13f_filings WHERE cik = ? AND accession NOT IN (`+placeholders(len(filings))+`)`, kept...)
	return unread, err
}

// latestThirteenFQuarters keeps the filings of the n latest quarters that have an original report.
func latestThirteenFQuarters(filings []thirteenFFiling, n int) []thirteenFFiling {
	var periods []string
	for _, f := range filings {
		if f.form == "13F-HR" && !slices.Contains(periods, f.period) {
			periods = append(periods, f.period)
		}
	}
	slices.SortFunc(periods, func(a, b string) int { return cmp.Compare(b, a) })
	periods = periods[:min(n, len(periods))]
	var out []thirteenFFiling
	for _, f := range filings {
		if slices.Contains(periods, f.period) {
			out = append(out, f)
		}
	}
	return out
}

// placeholders is "?, ?, ?" for n values; "" for none (SQLite takes an empty list: NOT IN () holds for
// every row).
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func (d *institutionService) storedFilings(ctx context.Context, cik int) (map[string]bool, error) {
	rows, err := d.s.db.QueryContext(ctx, `SELECT accession FROM stock_13f_filings WHERE cik = ?`, cik)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (d *institutionService) saveManager(ctx context.Context, cik int, name string, pending int, now time.Time) error {
	_, err := d.s.db.ExecContext(ctx, `INSERT INTO stock_13f_managers (cik, name, fetched_at, pending) VALUES (?, ?, ?, ?)
		ON CONFLICT (cik) DO UPDATE SET name = excluded.name, fetched_at = excluded.fetched_at, pending = excluded.pending`,
		cik, name, now.Unix(), pending)
	return err
}

// saveFiling stores a read filing with its positions and the count left, in one transaction.
func (d *institutionService) saveFiling(ctx context.Context, cik int, f thirteenFFiling, kind string, holdings []thirteenFHolding,
	pending int, now time.Time) error {
	tx, err := d.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO stock_13f_filings (cik, accession, period, filed, kind, url, read_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, cik, f.accession, f.period, f.filed, kind, f.url, now.Unix()); err != nil {
		return err
	}
	for _, h := range holdings {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_13f_holdings
			(cik, accession, cusip, put_call, issuer, class, value, shares, share_type) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			cik, f.accession, h.cusip, h.putCall, h.issuer, h.class, h.value, h.shares, h.shareType); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stock_13f_managers SET pending = ? WHERE cik = ?`, pending, cik); err != nil {
		return err
	}
	return tx.Commit()
}

// prune drops the managers no longer followed, with their filings and positions.
func (d *institutionService) prune(ctx context.Context) error {
	args := make([]any, len(d.managers))
	for i, cik := range d.managers {
		args[i] = cik
	}
	_, err := d.s.db.ExecContext(ctx, `DELETE FROM stock_13f_managers WHERE cik NOT IN (`+placeholders(len(args))+`)`, args...)
	return err
}

// refreshLater runs refresh in the background unless one is running.
func (d *institutionService) refreshLater() {
	d.mu.Lock()
	start := d.autoRefresh && !d.running
	if start {
		d.running = true
	}
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		_ = d.refresh(context.Background(), time.Now())
		d.mu.Lock()
		d.running = false
		d.mu.Unlock()
	}()
}

// storedManager is the fetch row of one manager.
type storedManager struct {
	name      string
	fetchedAt time.Time
	pending   int
}

func (d *institutionService) loadManager(ctx context.Context, cik int) (*storedManager, error) {
	var st storedManager
	var fetched int64
	err := d.s.db.QueryRowContext(ctx, `SELECT name, fetched_at, pending FROM stock_13f_managers WHERE cik = ?`, cik).
		Scan(&st.name, &fetched, &st.pending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st.fetchedAt = time.Unix(fetched, 0)
	return &st, nil
}

// storedThirteenF is a stored filing with its positions.
type storedThirteenF struct {
	accession, period, filed, kind, url string
	holdings                            []thirteenFHolding
}

// loadFilings reads the manager's stored filings, by period then filing order.
func (d *institutionService) loadFilings(ctx context.Context, cik int) ([]storedThirteenF, error) {
	rows, err := d.s.db.QueryContext(ctx, `SELECT f.accession, f.period, f.filed, f.kind, f.url,
		h.cusip, h.put_call, h.issuer, h.class, h.value, h.shares, h.share_type
		FROM stock_13f_filings f LEFT JOIN stock_13f_holdings h ON h.cik = f.cik AND h.accession = f.accession
		WHERE f.cik = ? ORDER BY f.period, f.filed, f.accession, h.cusip, h.put_call`, cik)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedThirteenF
	for rows.Next() {
		var f storedThirteenF
		var cusip, putCall, issuer, class, shareType sql.NullString
		var value, shares sql.NullFloat64
		if err := rows.Scan(&f.accession, &f.period, &f.filed, &f.kind, &f.url, &cusip, &putCall, &issuer, &class, &value, &shares,
			&shareType); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].accession != f.accession {
			out = append(out, f)
		}
		if cusip.Valid {
			last := &out[len(out)-1]
			last.holdings = append(last.holdings, thirteenFHolding{cusip: cusip.String, putCall: putCall.String, issuer: issuer.String,
				class: class.String, shareType: shareType.String, value: value.Float64, shares: shares.Float64})
		}
	}
	return out, rows.Err()
}

// thirteenFQuarter is one quarter's positions once its amendments are applied.
type thirteenFQuarter struct {
	quarter   InstitutionQuarter
	positions []thirteenFHolding
}

func thirteenFKey(h thirteenFHolding) string { return h.cusip + "|" + h.putCall }

// buildThirteenFQuarters applies each quarter's filings in filing order: an original report or a
// restatement replaces the positions, an amendment of new holdings adds to them, notices and unread
// filings change nothing. A quarter without a readable original report is left out. Newest first.
func buildThirteenFQuarters(filings []storedThirteenF) []thirteenFQuarter {
	byPeriod := map[string][]storedThirteenF{}
	var periods []string
	for _, f := range filings {
		if _, ok := byPeriod[f.period]; !ok {
			periods = append(periods, f.period)
		}
		byPeriod[f.period] = append(byPeriod[f.period], f)
	}
	slices.SortFunc(periods, func(a, b string) int { return cmp.Compare(b, a) })
	var out []thirteenFQuarter
	for _, period := range periods {
		list := byPeriod[period]
		slices.SortStableFunc(list, func(a, b storedThirteenF) int {
			return cmp.Or(cmp.Compare(a.filed, b.filed), cmp.Compare(a.accession, b.accession))
		})
		var q *thirteenFQuarter
		for _, f := range list {
			switch {
			case f.kind == "original":
				q = &thirteenFQuarter{quarter: InstitutionQuarter{Period: period, Filed: f.filed, URL: f.url}}
				q.positions = slices.Clone(f.holdings)
			case q == nil:
			case f.kind == "restatement":
				q.positions = slices.Clone(f.holdings)
				q.quarter.AmendedAt = new(f.filed)
			case f.kind == "new":
				q.positions = mergeThirteenF(q.positions, f.holdings)
				q.quarter.AmendedAt = new(f.filed)
			}
		}
		if q == nil {
			continue
		}
		for _, h := range q.positions {
			q.quarter.Value += h.value
		}
		q.quarter.Positions = len(q.positions)
		out = append(out, *q)
	}
	return out
}

// mergeThirteenF adds the positions of more to base, summing the ones it already has.
func mergeThirteenF(base, more []thirteenFHolding) []thirteenFHolding {
	out := slices.Clone(base)
	at := map[string]int{}
	for i, h := range out {
		at[thirteenFKey(h)] = i
	}
	for _, h := range more {
		if i, ok := at[thirteenFKey(h)]; ok {
			out[i].value += h.value
			out[i].shares += h.shares
			continue
		}
		at[thirteenFKey(h)] = len(out)
		out = append(out, h)
	}
	return out
}

// thirteenFView lists the latest quarter's positions by value (the first institutionTop, and every
// one with a symbol) and those sold out since the quarter before (the largest institutionExited, and
// every one with a symbol), with their weights over the quarters. symbolsOf gives an issuer's symbols.
func thirteenFView(quarters []thirteenFQuarter, symbolsOf func(issuer string) []string) (holdings, exited []InstitutionHolding) {
	holdings, exited = []InstitutionHolding{}, []InstitutionHolding{}
	if len(quarters) == 0 {
		return holdings, exited
	}
	byKey := make([]map[string]thirteenFHolding, len(quarters))
	for i, q := range quarters {
		byKey[i] = make(map[string]thirteenFHolding, len(q.positions))
		for _, h := range q.positions {
			byKey[i][thirteenFKey(h)] = h
		}
	}
	weights := func(key string) []*float64 {
		out := make([]*float64, len(quarters))
		for i, q := range quarters {
			if h, ok := byKey[i][key]; ok && q.quarter.Value > 0 {
				out[i] = new(h.value / q.quarter.Value)
			}
		}
		return out
	}
	view := func(h thirteenFHolding) InstitutionHolding {
		symbols := symbolsOf(h.issuer)
		if symbols == nil {
			symbols = []string{}
		}
		return InstitutionHolding{Issuer: h.issuer, Class: h.class, CUSIP: h.cusip, PutCall: h.putCall, Symbols: symbols,
			ShareType: h.shareType, Weights: weights(thirteenFKey(h))}
	}
	latest := slices.Clone(quarters[0].positions)
	slices.SortStableFunc(latest, func(a, b thirteenFHolding) int { return cmp.Compare(b.value, a.value) })
	for i, h := range latest {
		v := view(h)
		if i >= institutionTop && len(v.Symbols) == 0 {
			continue
		}
		v.Rank, v.Shares, v.Value = i+1, h.shares, h.value
		if len(quarters) > 1 {
			prev, ok := byKey[1][thirteenFKey(h)]
			switch {
			case !ok:
				v.Change = "new"
			case h.shares > prev.shares:
				v.Change, v.PrevShares = "added", new(prev.shares)
			case h.shares < prev.shares:
				v.Change, v.PrevShares = "reduced", new(prev.shares)
			default:
				v.Change, v.PrevShares = "same", new(prev.shares)
			}
		}
		holdings = append(holdings, v)
	}
	if len(quarters) == 1 {
		return holdings, exited
	}
	var gone []thirteenFHolding
	for _, h := range quarters[1].positions {
		if _, ok := byKey[0][thirteenFKey(h)]; !ok {
			gone = append(gone, h)
		}
	}
	slices.SortStableFunc(gone, func(a, b thirteenFHolding) int { return cmp.Compare(b.value, a.value) })
	for i, h := range gone {
		v := view(h)
		if i >= institutionExited && len(v.Symbols) == 0 {
			continue
		}
		v.PrevShares, v.Change = new(h.shares), "exited"
		exited = append(exited, v)
	}
	return holdings, exited
}

// nextThirteenF is the quarter after period and the day its report is due.
func nextThirteenF(period string) (string, string, bool) {
	t, err := time.Parse(shared.DateLayout, period)
	if err != nil {
		return "", "", false
	}
	// The last day of the third month after period's month.
	end := time.Date(t.Year(), t.Month()+4, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	return end.Format(shared.DateLayout), end.AddDate(0, 0, thirteenFDueDays).Format(shared.DateLayout), true
}

// list answers the followed managers for an account with the US watchlist symbols, starting a
// background refresh when a manager or the company names are due.
func (d *institutionService) list(ctx context.Context, symbols []string, now time.Time) (StockInstitutions, error) {
	out := StockInstitutions{Configured: len(d.managers) > 0, Managers: []InstitutionManager{}}
	if !out.Configured {
		return out, nil
	}
	d.mu.Lock()
	titles := d.titles
	d.mu.Unlock()
	out.Matched = titles != nil
	refresh := d.titlesDue(now)
	for _, cik := range d.managers {
		st, err := d.loadManager(ctx, cik)
		if err != nil {
			return out, err
		}
		refresh = refresh || d.due(st, cik, now)
		m := InstitutionManager{CIK: cik, Name: "CIK " + strconv.Itoa(cik), Status: "ok", Quarters: []InstitutionQuarter{},
			Holdings: []InstitutionHolding{}, Exited: []InstitutionHolding{}}
		failed := d.recentlyFailed(cik, now)
		if failed {
			m.Status = "failed"
		}
		if st == nil {
			if !failed {
				m.Status = "pending"
			}
			out.Managers = append(out.Managers, m)
			continue
		}
		if st.name != "" {
			m.Name = st.name
		}
		m.FetchedAt = new(st.fetchedAt.UTC().Format(time.RFC3339))
		m.Pending = st.pending
		filings, err := d.loadFilings(ctx, cik)
		if err != nil {
			return out, err
		}
		quarters := buildThirteenFQuarters(filings)
		if len(quarters) == 0 && st.pending == 0 && !failed {
			m.Status = "nofilings"
		}
		var issuers []string
		for _, q := range quarters[:min(2, len(quarters))] {
			for _, h := range q.positions {
				if !slices.Contains(issuers, h.issuer) {
					issuers = append(issuers, h.issuer)
				}
			}
		}
		matches := matchIssuers(issuers, symbols, titles)
		m.Holdings, m.Exited = thirteenFView(quarters, func(issuer string) []string { return matches[issuer] })
		for _, q := range quarters {
			m.Quarters = append(m.Quarters, q.quarter)
		}
		if len(quarters) > 0 {
			if period, due, ok := nextThirteenF(quarters[0].quarter.Period); ok {
				m.NextPeriod, m.NextDue = &period, &due
			}
		}
		out.Managers = append(out.Managers, m)
	}
	if refresh {
		d.refreshLater()
	}
	return out, nil
}

// getStockInstitutions serves GET /api/stocks/institutions.
func (s *Server) getStockInstitutions(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, err := s.userTrackedSymbols(r.Context(), uid, "US")
	if err != nil {
		shared.InternalError(w, "stock institutions: read tracked symbols", err)
		return
	}
	list, err := s.institutions.list(r.Context(), symbols, time.Now())
	if err != nil {
		shared.InternalError(w, "stock institutions: list", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, list)
}
