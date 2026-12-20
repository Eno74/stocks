package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

// Investment theses: an account writes a thesis on a symbol (direction, target price, deadline and a
// note); the server fixes the Toss quote at writing as the start price and judges the thesis against
// the stored daily closes (stock_daily_candles) after each candle collection. Each account sees and
// changes only its own theses. Once written, the terms are fixed: only the note changes, and an open
// thesis can be canceled (kept with status canceled, never deleted).
//
// Judgement, deterministic over the stored row and the stored closes:
//   - Only closes dated after the start date (the market-local date of the start quote) up to the
//     deadline count; the close of the start date itself does not, whether it came before or after
//     the writing.
//   - Achieved on the first counted close at or beyond the target: up when close >= target, down when
//     close <= target. Intraday highs and lows are not looked at.
//   - Expired once a close dated on or after the deadline is stored without such a close. A deadline
//     on a closed day waits for the next trading day's candle. Nothing is judged for a day whose
//     candle is not stored yet.
//   - The resolved date and price are the close that decided it: the achieving close, or for an
//     expiry the last counted close (none when no trading day fell in the window).
//   - Adjusted prices: stored candles are the upstream's adjusted prices, and a split replaces the
//     whole stored series. The first judgement records an anchor: the newest stored close, as stored
//     then. Every later close is divided by
//     stored close of the anchor date now / (anchor close as recorded × split ratio)
//     which brings it back to the basis of the start price and target. The split ratio comes from
//     the stored splits (Yahoo, stock_history_yahoo.go) dated between the start date and the anchor
//     date: a split the series took in before the first judgement, or one on the start date that it
//     had not taken in yet. A split Yahoo reports late still corrects the open theses from then on.
//     Without the anchor date's candle nothing is judged.
//   - A resolution is final; later rewrites of the series do not reopen it.

const (
	thesisOpen     = "open"
	thesisAchieved = "achieved"
	thesisExpired  = "expired"
	thesisCanceled = "canceled"

	maxThesisNote  = 2000 // characters
	maxThesisYears = 5
)

// ThesisClose is a stored daily close on the price basis of a thesis.
type ThesisClose struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
}

// StockThesis is one of the account's theses. Prices are in the symbol's currency on the basis of the
// start price; Latest is the newest stored close (nil without candles or without the anchor's candle).
type StockThesis struct {
	ID            int64        `json:"id"`
	Symbol        string       `json:"symbol"`
	Name          string       `json:"name"`
	Currency      string       `json:"currency"`
	Direction     string       `json:"direction"`
	StartPrice    float64      `json:"startPrice"`
	StartDate     string       `json:"startDate"`
	StartAt       string       `json:"startAt"`
	TargetPrice   float64      `json:"targetPrice"`
	Deadline      string       `json:"deadline"`
	Note          string       `json:"note"`
	CreatedAt     string       `json:"createdAt"`
	UpdatedAt     string       `json:"updatedAt"`
	Status        string       `json:"status"`
	ResolvedDate  *string      `json:"resolvedDate"`
	ResolvedPrice *float64     `json:"resolvedPrice"`
	CanceledAt    *string      `json:"canceledAt"`
	Latest        *ThesisClose `json:"latest"`
}

// thesisTerms is what a judgement reads of a thesis. anchorDate is "" until the first judgement.
type thesisTerms struct {
	direction           string
	target              float64
	startDate, deadline string
	anchorDate          string
	anchorClose         float64
}

// thesisVerdict is the outcome of one judgement. date and price are the deciding close (price on the
// thesis' basis); an expiry without a counted close has date "" and price nil.
type thesisVerdict struct {
	status string
	date   string
	price  *float64
}

// thesisBasis is the factor that turns a stored close into the thesis' price basis (stored / factor):
// the anchor date's stored close over the anchor close as recorded, brought to the start date's share
// basis by the splits between the two dates. ok is false without the anchor or its candle.
func thesisBasis(t thesisTerms, closes []dailyClose, splits []stockSplit) (float64, bool) {
	if t.anchorDate == "" || t.anchorClose <= 0 {
		return 0, false
	}
	i, found := slices.BinarySearchFunc(closes, t.anchorDate, func(c dailyClose, d string) int { return strings.Compare(c.date, d) })
	if !found || closes[i].close <= 0 {
		return 0, false
	}
	return closes[i].close / (t.anchorClose * splitRatio(splits, t.startDate, t.anchorDate)), true
}

// judgeThesis judges t over closes (oldest first, one per date) and the symbol's splits. ok is false
// when it cannot be judged (no anchor or no candle of the anchor date); an open verdict means no close
// decided it yet.
func judgeThesis(t thesisTerms, closes []dailyClose, splits []stockSplit) (thesisVerdict, bool) {
	factor, ok := thesisBasis(t, closes, splits)
	if !ok {
		return thesisVerdict{}, false
	}
	var last *dailyClose
	for i := range closes {
		c := &closes[i]
		if c.date <= t.startDate {
			continue
		}
		if c.date > t.deadline {
			break
		}
		price := c.close / factor
		if (t.direction == "up" && price >= t.target) || (t.direction == "down" && price <= t.target) {
			return thesisVerdict{status: thesisAchieved, date: c.date, price: &price}, true
		}
		last = c
	}
	if n := len(closes); n == 0 || closes[n-1].date < t.deadline {
		return thesisVerdict{status: thesisOpen}, true
	}
	if last == nil {
		return thesisVerdict{status: thesisExpired}, true
	}
	price := last.close / factor
	return thesisVerdict{status: thesisExpired, date: last.date, price: &price}, true
}

// loadClosesFrom reads symbol's stored closes from the newest one on or before from on, oldest first.
func loadClosesFrom(ctx context.Context, q queryer, symbol, from string) ([]dailyClose, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, close FROM stock_daily_candles
		WHERE kind = 'stock' AND symbol = ? AND date >= coalesce((SELECT max(date) FROM stock_daily_candles
			WHERE kind = 'stock' AND symbol = ? AND date <= ?), ?)
		ORDER BY date`, symbol, symbol, from, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dailyClose
	for rows.Next() {
		var c dailyClose
		if err := rows.Scan(&c.date, &c.close); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// thesisSymbols lists the symbols of market with an open thesis of an account that may use stocks, so
// the candle collector keeps fetching them after they leave the watchlist.
func (s *Server) thesisSymbols(ctx context.Context, market string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.symbol, u.email FROM stock_theses t
		JOIN users u ON u.id = t.user_id WHERE t.status = 'open'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var symbol, email string
		if err := rows.Scan(&symbol, &email); err != nil {
			return nil, err
		}
		if s.stocks.allowed(email) && stockMarketOf(symbol) == market {
			out = append(out, symbol)
		}
	}
	return out, rows.Err()
}

// candleSymbols is what the candle collector fetches for market: collectedSymbols, the symbols of
// open theses and those the auto-trading strategies read, sorted.
func (s *Server) candleSymbols(ctx context.Context, market string) ([]string, error) {
	collected, err := s.collectedSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	theses, err := s.thesisSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	out := uniqueSymbols(append(append(collected, theses...), s.tradingSymbols(market)...))
	slices.Sort(out)
	return out, nil
}

type openThesis struct {
	id     int64
	symbol string
	terms  thesisTerms
}

// judgeTheses judges every open thesis on the stored closes, recording the anchor on its first
// judgement. It runs after each candle collection; symbols stay out of the log.
func (s *Server) judgeTheses(ctx context.Context) {
	open, err := s.openTheses(ctx)
	if err != nil {
		log.Printf("theses: list open: %v", err)
		return
	}
	bySymbol := map[string][]openThesis{}
	for _, t := range open {
		bySymbol[t.symbol] = append(bySymbol[t.symbol], t)
	}
	resolved, failed := 0, 0
	for symbol, list := range bySymbol {
		from := list[0].terms.startDate
		for _, t := range list {
			from = min(from, t.terms.startDate)
			if t.terms.anchorDate != "" {
				from = min(from, t.terms.anchorDate)
			}
		}
		closes, err := loadClosesFrom(ctx, s.db, symbol, from)
		if err != nil {
			failed += len(list)
			continue
		}
		splits, err := loadSplits(ctx, s.db, symbol)
		if err != nil {
			failed += len(list)
			continue
		}
		for _, t := range list {
			newAnchor := t.terms.anchorDate == ""
			if newAnchor {
				if len(closes) == 0 {
					continue
				}
				a := closes[len(closes)-1]
				t.terms.anchorDate, t.terms.anchorClose = a.date, a.close
			}
			v, ok := judgeThesis(t.terms, closes, splits)
			if !ok || (v.status == thesisOpen && !newAnchor) {
				continue
			}
			var date *string
			if v.date != "" {
				date = &v.date
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE stock_theses SET anchor_date = ?, anchor_close = ?, status = ?,
				resolved_date = ?, resolved_price = ? WHERE id = ? AND status = 'open'`,
				t.terms.anchorDate, t.terms.anchorClose, v.status, date, v.price, t.id); err != nil {
				failed++
				continue
			}
			if v.status != thesisOpen {
				resolved++
			}
		}
	}
	if len(open) > 0 {
		log.Printf("theses: %d open, %d resolved, %d failed", len(open), resolved, failed)
	}
}

func (s *Server) openTheses(ctx context.Context) ([]openThesis, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, symbol, direction, target_price, start_date, deadline,
		coalesce(anchor_date, ''), coalesce(anchor_close, 0) FROM stock_theses WHERE status = 'open' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openThesis
	for rows.Next() {
		var t openThesis
		if err := rows.Scan(&t.id, &t.symbol, &t.terms.direction, &t.terms.target, &t.terms.startDate, &t.terms.deadline,
			&t.terms.anchorDate, &t.terms.anchorClose); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---- reading ----

const thesisColumns = `id, symbol, name, currency, direction, start_price, start_date, start_at, target_price, deadline,
	note, created_at, updated_at, status, resolved_date, resolved_price, canceled_at, coalesce(anchor_date, ''), coalesce(anchor_close, 0)`

func millisString(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

// scanTheses reads rows of thesisColumns and adds each thesis' newest stored close.
func (s *Server) scanTheses(ctx context.Context, rows *sql.Rows) ([]StockThesis, error) {
	type row struct {
		t     StockThesis
		terms thesisTerms
	}
	var list []row
	for rows.Next() {
		var r row
		var startAt, created, updated int64
		var resolvedDate sql.NullString
		var resolvedPrice sql.NullFloat64
		var canceled sql.NullInt64
		if err := rows.Scan(&r.t.ID, &r.t.Symbol, &r.t.Name, &r.t.Currency, &r.t.Direction, &r.t.StartPrice, &r.t.StartDate, &startAt,
			&r.t.TargetPrice, &r.t.Deadline, &r.t.Note, &created, &updated, &r.t.Status, &resolvedDate, &resolvedPrice, &canceled,
			&r.terms.anchorDate, &r.terms.anchorClose); err != nil {
			return nil, err
		}
		r.t.StartAt, r.t.CreatedAt, r.t.UpdatedAt = millisString(startAt), millisString(created), millisString(updated)
		if resolvedDate.Valid {
			r.t.ResolvedDate = &resolvedDate.String
		}
		if resolvedPrice.Valid {
			r.t.ResolvedPrice = &resolvedPrice.Float64
		}
		if canceled.Valid {
			at := millisString(canceled.Int64)
			r.t.CanceledAt = &at
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := make([]StockThesis, 0, len(list))
	for _, r := range list {
		latest, err := s.thesisLatest(ctx, r.t.Symbol, r.terms)
		if err != nil {
			return nil, err
		}
		r.t.Latest = latest
		out = append(out, r.t)
	}
	return out, nil
}

// thesisLatest is the newest stored close of symbol on the thesis' basis; before the first judgement
// (no anchor yet) the stored close brought to the start date's share basis by the stored splits. Nil
// without candles or without the anchor's candle.
func (s *Server) thesisLatest(ctx context.Context, symbol string, terms thesisTerms) (*ThesisClose, error) {
	var c ThesisClose
	err := s.db.QueryRowContext(ctx, `SELECT date, close FROM stock_daily_candles WHERE kind = 'stock' AND symbol = ?
		ORDER BY date DESC LIMIT 1`, symbol).Scan(&c.Date, &c.Close)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	factor, ok, err := s.thesisFactor(ctx, symbol, terms, c.Date)
	if err != nil || !ok {
		return nil, err
	}
	c.Close /= factor
	return &c, nil
}

// thesisFactor is what a price of symbol on market date date is divided by to be on the thesis' basis:
// thesisBasis over the anchor date's stored close, or before the first judgement the inverse of the
// stored splits between the start date and date. ok is false when the anchor date's candle is gone.
func (s *Server) thesisFactor(ctx context.Context, symbol string, terms thesisTerms, date string) (float64, bool, error) {
	splits, err := loadSplits(ctx, s.db, symbol)
	if err != nil {
		return 0, false, err
	}
	if terms.anchorDate == "" {
		return 1 / splitRatio(splits, terms.startDate, date), true, nil
	}
	var anchor float64
	err = s.db.QueryRowContext(ctx, `SELECT close FROM stock_daily_candles WHERE kind = 'stock' AND symbol = ? AND date = ?`,
		symbol, terms.anchorDate).Scan(&anchor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	factor, ok := thesisBasis(terms, []dailyClose{{date: terms.anchorDate, close: anchor}}, splits)
	return factor, ok, nil
}

// thesisOf is one thesis of the account; ok is false when the account has no thesis with id.
func (s *Server) thesisOf(ctx context.Context, uid, id int64) (StockThesis, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+thesisColumns+` FROM stock_theses WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		return StockThesis{}, false, err
	}
	defer rows.Close()
	list, err := s.scanTheses(ctx, rows)
	if err != nil || len(list) == 0 {
		return StockThesis{}, false, err
	}
	return list[0], true, nil
}

// getStockTheses answers the account's theses, newest first; symbol narrows them to one symbol.
func (s *Server) getStockTheses(w http.ResponseWriter, r *http.Request, uid int64) {
	query, args := `SELECT `+thesisColumns+` FROM stock_theses WHERE user_id = ?`, []any{uid}
	if symbol := r.URL.Query().Get("symbol"); symbol != "" {
		if !stockSymbolRe.MatchString(symbol) {
			http.Error(w, "invalid symbol", http.StatusBadRequest)
			return
		}
		query, args = query+` AND symbol = ?`, append(args, symbol)
	}
	rows, err := s.db.QueryContext(r.Context(), query+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		shared.InternalError(w, "list stock theses", err)
		return
	}
	defer rows.Close()
	out, err := s.scanTheses(r.Context(), rows)
	if err != nil {
		shared.InternalError(w, "list stock theses", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// ---- writing ----

// decodeThesisBody decodes one JSON object into v, refusing unknown fields (a term that cannot be
// set) and trailing data.
func decodeThesisBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStockBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	var extra json.RawMessage
	return dec.Decode(&extra) == io.EOF
}

func validThesisNote(note string) bool { return utf8.RuneCountInString(note) <= maxThesisNote }

// postStockThesis writes a thesis at the symbol's current Toss quote: 201 with the thesis.
func (s *Server) postStockThesis(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		Symbol      string  `json:"symbol"`
		Direction   string  `json:"direction"`
		TargetPrice float64 `json:"targetPrice"`
		Deadline    string  `json:"deadline"`
		Note        string  `json:"note"`
	}
	if !decodeThesisBody(w, r, &in) {
		http.Error(w, "body must be a thesis", http.StatusBadRequest)
		return
	}
	deadline, err := time.Parse(shared.DateLayout, in.Deadline)
	switch {
	case !stockSymbolRe.MatchString(in.Symbol):
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	case in.Direction != "up" && in.Direction != "down":
		http.Error(w, "direction must be up or down", http.StatusBadRequest)
		return
	case in.TargetPrice <= 0:
		http.Error(w, "invalid target price", http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, "invalid deadline", http.StatusBadRequest)
		return
	case !validThesisNote(in.Note):
		http.Error(w, "note too long", http.StatusBadRequest)
		return
	}

	got, err := s.stocks.quotes(r.Context(), []string{in.Symbol})
	if err != nil {
		stockMarketError(w, listError(err))
		return
	}
	q, ok := got[in.Symbol]
	if !ok || q.Price <= 0 {
		http.Error(w, "unknown symbol", http.StatusNotFound)
		return
	}
	now := time.Now()
	at := now
	if q.At != nil {
		if t, err := time.Parse(time.RFC3339, *q.At); err == nil {
			at = t
		}
	}
	start := at.In(stockLocation(in.Symbol))
	startDate := start.Format(shared.DateLayout)
	latest := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC).AddDate(maxThesisYears, 0, 0)
	switch {
	case in.Deadline <= startDate || deadline.After(latest):
		http.Error(w, "deadline must be after the start date and within five years", http.StatusBadRequest)
		return
	case in.Direction == "up" && in.TargetPrice <= q.Price, in.Direction == "down" && in.TargetPrice >= q.Price:
		http.Error(w, "target must be beyond the start price in the thesis' direction", http.StatusBadRequest)
		return
	}

	var id int64
	if err := s.db.QueryRowContext(r.Context(), `INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price,
		start_date, start_at, target_price, deadline, note, created_at, updated_at, status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open') RETURNING id`,
		uid, in.Symbol, q.Name, q.Currency, in.Direction, q.Price, startDate, at.UnixMilli(), in.TargetPrice, in.Deadline, in.Note,
		now.UnixMilli(), now.UnixMilli()).Scan(&id); err != nil {
		shared.InternalError(w, "write stock thesis", err)
		return
	}
	s.answerThesis(w, r, uid, id, http.StatusCreated)
}

// thesisID is the {id} of the path; ok is false (and 404 sent) when it is not a thesis id.
func thesisID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "thesis not found", http.StatusNotFound)
		return 0, false
	}
	return id, true
}

// patchStockThesis replaces the note, the only part of a thesis that changes: 200 with the thesis.
func (s *Server) patchStockThesis(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := thesisID(w, r)
	if !ok {
		return
	}
	var in struct {
		Note *string `json:"note"`
	}
	if !decodeThesisBody(w, r, &in) || in.Note == nil {
		http.Error(w, "body must be {note}", http.StatusBadRequest)
		return
	}
	if !validThesisNote(*in.Note) {
		http.Error(w, "note too long", http.StatusBadRequest)
		return
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE stock_theses SET note = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		*in.Note, shared.NowMillis(), id, uid)
	if err != nil {
		shared.InternalError(w, "edit stock thesis", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		http.Error(w, "thesis not found", http.StatusNotFound)
		return
	}
	s.answerThesis(w, r, uid, id, http.StatusOK)
}

// cancelStockThesis ends an open thesis as canceled: 200 with the thesis. A resolved or canceled
// thesis is 400.
func (s *Server) cancelStockThesis(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := thesisID(w, r)
	if !ok {
		return
	}
	now := shared.NowMillis()
	res, err := s.db.ExecContext(r.Context(), `UPDATE stock_theses SET status = 'canceled', canceled_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ? AND status = 'open'`, now, now, id, uid)
	if err != nil {
		shared.InternalError(w, "cancel stock thesis", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if _, found, err := s.thesisOf(r.Context(), uid, id); err != nil {
			shared.InternalError(w, "cancel stock thesis", err)
		} else if found {
			http.Error(w, "only an open thesis can be canceled", http.StatusBadRequest)
		} else {
			http.Error(w, "thesis not found", http.StatusNotFound)
		}
		return
	}
	s.answerThesis(w, r, uid, id, http.StatusOK)
}

func (s *Server) answerThesis(w http.ResponseWriter, r *http.Request, uid, id int64, status int) {
	t, found, err := s.thesisOf(r.Context(), uid, id)
	if err == nil && !found {
		err = errors.New("written thesis missing")
	}
	if err != nil {
		shared.InternalError(w, "read stock thesis", err)
		return
	}
	shared.WriteJSON(w, status, t)
}
