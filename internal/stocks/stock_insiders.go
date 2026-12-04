package stocks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Insider and major-holder trades (#16): what the officers, directors and large holders of a
// watchlist symbol bought and sold, from SEC Form 4 (US) and from DART's 임원ㆍ주요주주 특정증권등
// 소유상황보고서 and 주식등의 대량보유상황보고서 (domestic). Every filing of the last insiderDays is
// read once and its trades are stored (stock_insider_filings, stock_insider_trades); a later fetch
// reads only the filings it has not seen. Only watchlist symbols are fetched, and only when a stock
// tab asks: a copy older than insiderTTL, or one with filings left to read, starts a background
// fetch, and the request answers with what is stored. The upstreams are the DART client of the event
// collector and an EDGAR client of its own, both keeping their pacing (secSpacer for SEC's limit).

const (
	insiderDays  = 365
	insiderTTL   = 6 * time.Hour
	insiderRetry = 30 * time.Minute
	// insiderPrune drops a symbol not fetched for this long (off every watchlist), insiderKeepDays the
	// filings that left the window.
	insiderPrune    = 60 * 24 * time.Hour
	insiderKeepDays = 400
	// insiderBatch filings are read between two saves, so a long first fetch shows up as it goes.
	insiderBatch        = 20
	insiderFetchTimeout = 15 * time.Minute
	// insiderListed bounds the trades of a response; the summaries count every stored trade.
	insiderListed = 200
)

// insiderWindows are the summary windows in days.
var insiderWindows = []int{90, 365}

// errInsiderUnreadable marks a filing document that could not be parsed: it is stored without
// trades instead of being asked again on every fetch.
var errInsiderUnreadable = errors.New("insider filing unreadable")

// StockInsiderTrade is one trade of a filing. Date is the trade date (DART's 변동일, Form 4's
// transaction date), Filed the filing date. Shares is positive; Side tells the direction.
type StockInsiderTrade struct {
	FilingID string `json:"filingId"`
	// Form: "4" (SEC Form 4), "elestock" (임원ㆍ주요주주 소유상황보고서) or "majorstock" (대량보유상황보고서).
	Form  string `json:"form"`
	Filed string `json:"filed"`
	Date  string `json:"date"`
	Name  string `json:"name"`
	Role  string `json:"role"`
	Side  string `json:"side"` // "buy" or "sell"
	// Code: the Form 4 transaction code (P, S, A, M, F, G …) or DART's 보고사유 without its sign
	// (장내매수, 장내매도, 신규보고 …); "" when the filing had no detail table (DART summary row).
	Code string `json:"code"`
	// OpenMarket: an open-market purchase or sale (Form 4 P or S, DART 장내매수·장내매도), the trades
	// the summaries count.
	OpenMarket bool     `json:"openMarket"`
	Shares     float64  `json:"shares"`
	Price      *float64 `json:"price"`
	OwnedAfter *float64 `json:"ownedAfter"`
	// Plan: the Form 4 says the trade follows a Rule 10b5-1 plan; always false for DART.
	Plan bool   `json:"plan"`
	URL  string `json:"url"`
}

// InsiderSummary counts the open-market trades of the last Days days (by trade date). Values are
// shares times price in the stock's currency over the priced trades; Unpriced trades have no price.
type InsiderSummary struct {
	Days         int     `json:"days"`
	Buys         int     `json:"buys"`
	Sells        int     `json:"sells"`
	Buyers       int     `json:"buyers"`
	Sellers      int     `json:"sellers"`
	BoughtShares float64 `json:"boughtShares"`
	SoldShares   float64 `json:"soldShares"`
	BoughtValue  float64 `json:"boughtValue"`
	SoldValue    float64 `json:"soldValue"`
	Unpriced     int     `json:"unpriced"`
}

// StockInsiderTrades answers GET /api/stocks/insiders. Status: "ok"; "pending" (no fetch has finished
// yet); "failed" (the last fetch failed, trades are the stored ones); "unconfigured" (DART_API_KEY is
// not set); "nofiler" (the source lists no company under the symbol). Pending counts the filings of the
// window not read yet. Tracked false: not on the session's watchlist, nothing is fetched.
type StockInsiderTrades struct {
	Symbol    string              `json:"symbol"`
	Source    string              `json:"source"`
	Currency  string              `json:"currency"`
	Tracked   bool                `json:"tracked"`
	Status    string              `json:"status"`
	FetchedAt *string             `json:"fetchedAt"`
	Pending   int                 `json:"pending"`
	Summaries []InsiderSummary    `json:"summaries"`
	Trades    []StockInsiderTrade `json:"trades"`
}

// insiderFiling is one filing a source lists: where to read its trades, and for DART the list's own
// figures, the trade row stored when the document has no detail table.
type insiderFiling struct {
	id, form, filed, url string
	target               string // EDGAR: the Form 4 XML; DART: unused (the document is asked by id)
	name, role           string
	change, owned        *float64
}

// insiderSource lists the filings of a symbol (filer false: no company under it) and reads one.
type insiderSource interface {
	insiderFilings(ctx context.Context, symbol string, now time.Time) ([]insiderFiling, bool, error)
	insiderTrades(ctx context.Context, f insiderFiling) ([]StockInsiderTrade, error)
}

type insiderService struct {
	s     *Server
	dart  *dartSource
	edgar *edgarSource // own ticker table; guarded by fetchMu
	// autoRefresh lets a read start a background fetch; tests fetch themselves.
	autoRefresh bool

	fetchMu sync.Mutex // one symbol fetch at a time
	mu      sync.Mutex // guards the maps below
	// failedAt: symbol -> last failed fetch, cleared by a good one.
	failedAt map[string]time.Time
	running  map[string]bool
}

func newInsiderService(s *Server) *insiderService {
	return &insiderService{
		s:           s,
		dart:        s.stocks.dart,
		edgar:       newEdgarSource(s.stocks.owner),
		autoRefresh: true,
		failedAt:    map[string]time.Time{},
		running:     map[string]bool{},
	}
}

func (d *insiderService) source(symbol string) insiderSource {
	if stockMarketOf(symbol) == "KR" {
		return d.dart
	}
	return d.edgar
}

func (d *insiderService) recentlyFailed(symbol string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.failedAt[symbol]
	return ok && now.Sub(at) < insiderRetry
}

// fetch lists the symbol's filings of the window and reads the ones not stored yet, newest first,
// saving every insiderBatch. Symbols and names stay out of the log: they reveal holdings.
func (d *insiderService) fetch(ctx context.Context, symbol string, now time.Time) error {
	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, insiderFetchTimeout)
	defer cancel()
	unread, err := d.fetchLocked(ctx, symbol, now)
	d.mu.Lock()
	if err != nil {
		d.failedAt[symbol] = now
	} else {
		delete(d.failedAt, symbol)
	}
	d.mu.Unlock()
	if err != nil {
		log.Printf("stock insiders %s: %v", disclosureSourceOf(symbol), err)
	}
	if unread > 0 {
		log.Printf("stock insiders %s: %d filings unreadable", disclosureSourceOf(symbol), unread)
	}
	return err
}

func (d *insiderService) fetchLocked(ctx context.Context, symbol string, now time.Time) (int, error) {
	src := d.source(symbol)
	filings, filer, err := src.insiderFilings(ctx, symbol, now)
	if err != nil {
		return 0, err
	}
	known, err := d.storedFilings(ctx, symbol)
	if err != nil {
		return 0, err
	}
	var todo []insiderFiling
	for _, f := range filings {
		if !known[f.id] {
			todo = append(todo, f)
		}
	}
	// Newest first: a long first fetch fills the recent trades before the old ones.
	slices.SortStableFunc(todo, func(a, b insiderFiling) int { return strings.Compare(b.filed, a.filed) })
	if err := d.saveFetch(ctx, symbol, filer, len(todo), now); err != nil {
		return 0, err
	}
	unread := 0
	for len(todo) > 0 {
		batch := todo[:min(insiderBatch, len(todo))]
		read := make([][]StockInsiderTrade, len(batch))
		for i, f := range batch {
			trades, err := src.insiderTrades(ctx, f)
			if errors.Is(err, errInsiderUnreadable) {
				unread++
				err = nil
			}
			if err != nil {
				return unread, err
			}
			read[i] = trades
		}
		todo = todo[len(batch):]
		if err := d.saveBatch(ctx, symbol, batch, read, len(todo), now); err != nil {
			return unread, err
		}
	}
	return unread, d.prune(ctx, symbol, now)
}

func (d *insiderService) storedFilings(ctx context.Context, symbol string) (map[string]bool, error) {
	rows, err := d.s.db.QueryContext(ctx, `SELECT id FROM stock_insider_filings WHERE symbol = ?`, symbol)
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

func (d *insiderService) saveFetch(ctx context.Context, symbol string, filer bool, pending int, now time.Time) error {
	_, err := d.s.db.ExecContext(ctx, `INSERT INTO stock_insider_fetches (symbol, fetched_at, filer, pending) VALUES (?, ?, ?, ?)
		ON CONFLICT (symbol) DO UPDATE SET fetched_at = excluded.fetched_at, filer = excluded.filer, pending = excluded.pending`,
		symbol, now.Unix(), boolInt(filer), pending)
	return err
}

// saveBatch stores read filings with their trades and the count left, in one transaction.
func (d *insiderService) saveBatch(ctx context.Context, symbol string, filings []insiderFiling, trades [][]StockInsiderTrade, pending int, now time.Time) error {
	tx, err := d.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, f := range filings {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_insider_filings (symbol, id, form, filed, url, read_at) VALUES (?, ?, ?, ?, ?, ?)`,
			symbol, f.id, f.form, f.filed, f.url, now.Unix()); err != nil {
			return err
		}
		for seq, t := range trades[i] {
			if _, err := tx.ExecContext(ctx, `INSERT INTO stock_insider_trades
				(symbol, filing_id, seq, date, name, role, side, code, open_market, shares, price, owned_after, plan)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				symbol, f.id, seq, t.Date, t.Name, t.Role, t.Side, t.Code, boolInt(t.OpenMarket), t.Shares, t.Price, t.OwnedAfter,
				boolInt(t.Plan)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stock_insider_fetches SET pending = ? WHERE symbol = ?`, pending, symbol); err != nil {
		return err
	}
	return tx.Commit()
}

// prune drops the symbol's filings that left the kept window, and every symbol no fetch has touched
// for insiderPrune (their filings and trades go with them).
func (d *insiderService) prune(ctx context.Context, symbol string, now time.Time) error {
	if _, err := d.s.db.ExecContext(ctx, `DELETE FROM stock_insider_filings WHERE symbol = ? AND filed < ?`,
		symbol, addDate(marketToday(symbol, now), -insiderKeepDays)); err != nil {
		return err
	}
	_, err := d.s.db.ExecContext(ctx, `DELETE FROM stock_insider_fetches WHERE fetched_at < ?`, now.Add(-insiderPrune).Unix())
	return err
}

// refreshLater fetches symbol in the background unless a fetch of it is running.
func (d *insiderService) refreshLater(symbol string) {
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
		_ = d.fetch(context.Background(), symbol, time.Now())
		d.mu.Lock()
		delete(d.running, symbol)
		d.mu.Unlock()
	}()
}

// storedFetch is the fetch row of one symbol.
type storedFetch struct {
	fetchedAt time.Time
	filer     bool
	pending   int
}

func (d *insiderService) loadFetch(ctx context.Context, symbol string) (*storedFetch, error) {
	var fetched int64
	var filer, pending int
	err := d.s.db.QueryRowContext(ctx, `SELECT fetched_at, filer, pending FROM stock_insider_fetches WHERE symbol = ?`,
		symbol).Scan(&fetched, &filer, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &storedFetch{fetchedAt: time.Unix(fetched, 0), filer: filer == 1, pending: pending}, nil
}

// loadTrades reads the stored trades of symbol, newest trade first (then newest filing).
func (d *insiderService) loadTrades(ctx context.Context, symbol string) ([]StockInsiderTrade, error) {
	rows, err := d.s.db.QueryContext(ctx, `SELECT t.filing_id, f.form, f.filed, f.url, t.date, t.name, t.role, t.side, t.code,
		t.open_market, t.shares, t.price, t.owned_after, t.plan
		FROM stock_insider_trades t JOIN stock_insider_filings f ON f.symbol = t.symbol AND f.id = t.filing_id
		WHERE t.symbol = ? ORDER BY t.date DESC, f.filed DESC, t.filing_id DESC, t.seq`, symbol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StockInsiderTrade
	for rows.Next() {
		var t StockInsiderTrade
		var open, plan int
		if err := rows.Scan(&t.FilingID, &t.Form, &t.Filed, &t.URL, &t.Date, &t.Name, &t.Role, &t.Side, &t.Code,
			&open, &t.Shares, &t.Price, &t.OwnedAfter, &plan); err != nil {
			return nil, err
		}
		t.OpenMarket, t.Plan = open == 1, plan == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// dedupeInsiderTrades keeps the first of trades that are the same trade filed twice: a correction
// (DART 정정 reports keep the rows they do not change) or a holder that files both DART reports.
func dedupeInsiderTrades(trades []StockInsiderTrade) []StockInsiderTrade {
	seen := map[string]bool{}
	out := trades[:0:0]
	for _, t := range trades {
		key := strings.Join([]string{t.Date, t.Side, t.Code, strconv.FormatFloat(t.Shares, 'f', -1, 64), priceKey(t.Price),
			strings.ToLower(strings.Join(strings.Fields(t.Name), ""))}, "|")
		if !seen[key] {
			seen[key] = true
			out = append(out, t)
		}
	}
	return out
}

func priceKey(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}

// summarizeInsiderTrades counts the open-market trades of each window ending today.
func summarizeInsiderTrades(trades []StockInsiderTrade, today string) []InsiderSummary {
	out := make([]InsiderSummary, len(insiderWindows))
	for i, days := range insiderWindows {
		from := addDate(today, -days)
		sum := InsiderSummary{Days: days}
		buyers, sellers := map[string]bool{}, map[string]bool{}
		for _, t := range trades {
			if !t.OpenMarket || t.Date < from || t.Date > today {
				continue
			}
			value := 0.0
			if t.Price == nil {
				sum.Unpriced++
			} else {
				value = t.Shares * *t.Price
			}
			if t.Side == "buy" {
				sum.Buys++
				sum.BoughtShares += t.Shares
				sum.BoughtValue += value
				buyers[t.Name] = true
			} else {
				sum.Sells++
				sum.SoldShares += t.Shares
				sum.SoldValue += value
				sellers[t.Name] = true
			}
		}
		sum.Buyers, sum.Sellers = len(buyers), len(sellers)
		out[i] = sum
	}
	return out
}

// list answers one symbol for an account: the stored trades of a tracked symbol, starting a
// background fetch when the copy is missing, stale or unfinished.
func (d *insiderService) list(ctx context.Context, symbol string, tracked bool, now time.Time) (StockInsiderTrades, error) {
	out := StockInsiderTrades{
		Symbol: symbol, Source: disclosureSourceOf(symbol), Currency: stockCurrencyOf(symbol), Tracked: tracked, Status: "ok",
		Summaries: []InsiderSummary{}, Trades: []StockInsiderTrade{},
	}
	if out.Source == "dart" && !d.dart.configured() {
		out.Status = "unconfigured"
		return out, nil
	}
	if !tracked {
		return out, nil
	}
	st, err := d.loadFetch(ctx, symbol)
	if err != nil {
		return out, err
	}
	failed := d.recentlyFailed(symbol, now)
	if !failed && (st == nil || st.pending > 0 || now.Sub(st.fetchedAt) >= insiderTTL) {
		d.refreshLater(symbol)
	}
	switch {
	case failed:
		out.Status = "failed"
	case st == nil:
		out.Status = "pending"
	case !st.filer:
		out.Status = "nofiler"
	}
	if st == nil {
		return out, nil
	}
	fetched := st.fetchedAt.UTC().Format(time.RFC3339)
	out.FetchedAt = &fetched
	out.Pending = st.pending
	trades, err := d.loadTrades(ctx, symbol)
	if err != nil {
		return out, err
	}
	today := marketToday(symbol, now)
	trades = dedupeInsiderTrades(trades)
	out.Summaries = summarizeInsiderTrades(trades, today)
	// Filings stay stored a little past the window; the list shows the window's trades, as the
	// summaries count them.
	from := addDate(today, -insiderDays)
	for _, t := range trades {
		if len(out.Trades) == insiderListed {
			break
		}
		if t.Date >= from {
			out.Trades = append(out.Trades, t)
		}
	}
	return out, nil
}

// getStockInsiders serves GET /api/stocks/insiders?symbol=.
func (s *Server) getStockInsiders(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "stock insiders: read tracked symbols", err)
		return
	}
	list, err := s.insiders.list(r.Context(), symbol, slices.Contains(tracked, symbol), time.Now())
	if err != nil {
		shared.InternalError(w, "stock insiders: list", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, list)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
