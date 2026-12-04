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
	"strconv"
	"time"

	"stocks/internal/shared"
)

// Discord price and thesis alerts. The owner sets price levels per symbol and how near an open
// thesis' target counts (on the page, /api/stocks/alerts). While a market is in its regular session
// (regularSession: KRX 09:00–15:30 Seoul, NYSE 09:30–16:00 New York, trading days only), once a
// minute the loop reads the live quotes (stocksService.quotes, the path the page uses) of the
// owner's alert and open-thesis symbols of that market and posts one message with every alert that
// fired to the morning summary's channel.
//
// One alert per crossing: an alert that fired stays silent until the quote moves back past its level
// by alertResetBand, which arms it again. A thesis alert fires when the price comes within the set
// distance of the target (or beyond it) and arms again once it is alertResetBand further out. The
// state is stored, so a restart neither repeats nor drops an alert; a failed send records nothing
// and pauses the loop for alertFailPause. Symbols, prices and message text stay out of the log.

const (
	maxPriceAlerts = 50
	// alertResetBand is how far (a fraction of the level) the quote has to move back before an alert
	// that fired can fire again, so a price wobbling around a level sends one message, not many.
	alertResetBand    = 0.01
	alertCheckEvery   = time.Minute
	alertFailPause    = 15 * time.Minute
	defaultThesisNear = 3.0 // percent
	maxThesisNear     = 20.0

	alertPricesBudget = 2500
	alertThesesBudget = 2500
)

// PriceAlert is one price level of the account. Direction is "above" when the level was over the
// quote at writing (it fires when the quote reaches it from below), "below" otherwise. Armed is false
// after it fired (FiredAt, FiredPrice) until the quote moves back.
type PriceAlert struct {
	ID         int64    `json:"id"`
	Symbol     string   `json:"symbol"`
	Name       string   `json:"name"`
	Currency   string   `json:"currency"`
	Direction  string   `json:"direction"`
	Price      float64  `json:"price"`
	CreatedAt  string   `json:"createdAt"`
	Armed      bool     `json:"armed"`
	FiredAt    *string  `json:"firedAt"`
	FiredPrice *float64 `json:"firedPrice"`
}

// StockAlerts is the answer of GET /api/stocks/alerts. Delivery reports whether this server sends
// alerts (Discord and Toss configured); ThesisNear is in percent, 0 for off.
type StockAlerts struct {
	Delivery   bool         `json:"delivery"`
	ThesisNear float64      `json:"thesisNear"`
	Alerts     []PriceAlert `json:"alerts"`
}

// ---- settings (routes) ----

// thesisNearOf is the account's thesis distance in percent, defaultThesisNear without a setting.
func (s *Server) thesisNearOf(ctx context.Context, uid int64) (float64, error) {
	near := defaultThesisNear
	err := s.db.QueryRowContext(ctx, `SELECT thesis_near FROM stock_alert_settings WHERE user_id = ?`, uid).Scan(&near)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return near, err
}

const priceAlertColumns = `id, symbol, name, currency, direction, price, created_at, armed, fired_at, fired_price`

func scanPriceAlerts(rows *sql.Rows) ([]PriceAlert, error) {
	defer rows.Close()
	out := []PriceAlert{}
	for rows.Next() {
		var a PriceAlert
		var created int64
		var fired sql.NullInt64
		var firedPrice sql.NullFloat64
		if err := rows.Scan(&a.ID, &a.Symbol, &a.Name, &a.Currency, &a.Direction, &a.Price, &created, &a.Armed, &fired, &firedPrice); err != nil {
			return nil, err
		}
		a.CreatedAt = millisString(created)
		if fired.Valid {
			at := millisString(fired.Int64)
			a.FiredAt = &at
		}
		if firedPrice.Valid {
			a.FiredPrice = &firedPrice.Float64
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// getStockAlerts answers the account's alert settings and price alerts by symbol and level; symbol
// narrows the alerts to one symbol.
func (s *Server) getStockAlerts(w http.ResponseWriter, r *http.Request, uid int64) {
	query, args := `SELECT `+priceAlertColumns+` FROM stock_price_alerts WHERE user_id = ?`, []any{uid}
	if symbol := r.URL.Query().Get("symbol"); symbol != "" {
		if !stockSymbolRe.MatchString(symbol) {
			http.Error(w, "invalid symbol", http.StatusBadRequest)
			return
		}
		query, args = query+` AND symbol = ?`, append(args, symbol)
	}
	near, err := s.thesisNearOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "read alert settings", err)
		return
	}
	rows, err := s.db.QueryContext(r.Context(), query+` ORDER BY symbol, price, id`, args...)
	if err != nil {
		shared.InternalError(w, "list price alerts", err)
		return
	}
	alerts, err := scanPriceAlerts(rows)
	if err != nil {
		shared.InternalError(w, "list price alerts", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, StockAlerts{Delivery: s.alertsOn.Load(), ThesisNear: near, Alerts: alerts})
}

// putAlertSettings sets the thesis distance: {thesisNear} in percent, 0 to 20. 204.
func (s *Server) putAlertSettings(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		ThesisNear *float64 `json:"thesisNear"`
	}
	if !decodeThesisBody(w, r, &in) || in.ThesisNear == nil {
		http.Error(w, "body must be {thesisNear}", http.StatusBadRequest)
		return
	}
	if near := *in.ThesisNear; !(near >= 0 && near <= maxThesisNear) {
		http.Error(w, "thesisNear must be 0 to 20", http.StatusBadRequest)
		return
	}
	if _, err := s.db.ExecContext(r.Context(), `INSERT INTO stock_alert_settings (user_id, thesis_near) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET thesis_near = excluded.thesis_near`, uid, *in.ThesisNear); err != nil {
		shared.InternalError(w, "write alert settings", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// postPriceAlert writes an alert at a level of the symbol: its direction is the side of the current
// Toss quote the level is on. 201 with the alert.
func (s *Server) postPriceAlert(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		Symbol string  `json:"symbol"`
		Price  float64 `json:"price"`
	}
	if !decodeThesisBody(w, r, &in) {
		http.Error(w, "body must be {symbol, price}", http.StatusBadRequest)
		return
	}
	switch {
	case !stockSymbolRe.MatchString(in.Symbol):
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	case !(in.Price > 0) || math.IsInf(in.Price, 0):
		http.Error(w, "invalid price", http.StatusBadRequest)
		return
	}
	var count int
	if err := s.db.QueryRowContext(r.Context(), `SELECT count(*) FROM stock_price_alerts WHERE user_id = ?`, uid).Scan(&count); err != nil {
		shared.InternalError(w, "count price alerts", err)
		return
	}
	if count >= maxPriceAlerts {
		http.Error(w, "too many alerts", http.StatusBadRequest)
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
	var direction string
	switch {
	case in.Price > q.Price:
		direction = "above"
	case in.Price < q.Price:
		direction = "below"
	default:
		http.Error(w, "price must differ from the current price", http.StatusBadRequest)
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `INSERT INTO stock_price_alerts (user_id, symbol, name, currency, direction, price, created_at, armed)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1) RETURNING `+priceAlertColumns,
		uid, in.Symbol, q.Name, q.Currency, direction, in.Price, shared.NowMillis())
	if err != nil {
		shared.InternalError(w, "write price alert", err)
		return
	}
	list, err := scanPriceAlerts(rows)
	if err == nil && len(list) != 1 {
		err = errors.New("written alert missing")
	}
	if err != nil {
		shared.InternalError(w, "write price alert", err)
		return
	}
	shared.WriteJSON(w, http.StatusCreated, list[0])
}

// deletePriceAlert removes one of the account's alerts: 204, or 404 for an alert it does not have.
func (s *Server) deletePriceAlert(w http.ResponseWriter, r *http.Request, uid int64) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "alert not found", http.StatusNotFound)
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM stock_price_alerts WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		shared.InternalError(w, "delete price alert", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		http.Error(w, "alert not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the loop ----

// PriceAlerts turns the alerts on with post (the JSON of a Discord create-message request) and
// returns their loop, which runs until ctx ends; link is the page the message title links to. Call it
// before serving: the page reads from it that alerts are delivered. Without Toss there are no live
// quotes to check, and the error names the variables.
func (s *Server) PriceAlerts(link string, post func(context.Context, []byte) error) (func(context.Context), error) {
	if s.stocks == nil || s.stocks.toss == nil {
		return nil, errors.New("TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty")
	}
	s.alertsOn.Store(true)
	r := &alertRun{s: s, link: link, post: post, quotes: s.stocks.quotes}
	return func(ctx context.Context) {
		ticker := time.NewTicker(alertCheckEvery)
		defer ticker.Stop()
		for {
			r.tick(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}, nil
}

// alertRun is the alert loop of one process.
type alertRun struct {
	s      *Server
	link   string
	post   func(context.Context, []byte) error
	quotes func(context.Context, []string) (map[string]StockQuote, error)
	// paused is the end of the wait after a failed send.
	paused time.Time
}

// priceAlertRow and thesisAlertRow are what a check reads of an alert.
type priceAlertRow struct {
	id                                int64
	symbol, name, currency, direction string
	level                             float64
	armed                             bool
}

type thesisAlertRow struct {
	id                     int64
	symbol, name, currency string
	terms                  thesisTerms
	armed                  bool
}

// firedPrice and firedThesis are alerts a check found, with the quote (on the thesis' basis) that fired them.
type firedPrice struct {
	priceAlertRow
	price float64
}

type firedThesis struct {
	thesisAlertRow
	price, distance float64
}

// priceAlertStep is one check of a level against a quote: fire for an armed alert the quote reached,
// rearm for a fired one the quote left by alertResetBand.
func priceAlertStep(direction string, level, price float64, armed bool) (fire, rearm bool) {
	if direction == "above" {
		return armed && price >= level, !armed && price < level*(1-alertResetBand)
	}
	return armed && price <= level, !armed && price > level*(1+alertResetBand)
}

// thesisDistance is how far price still is from target in the thesis' direction, as a fraction of
// price; zero or below once price is at or beyond it.
func thesisDistance(direction string, target, price float64) float64 {
	if direction == "down" {
		return (price - target) / price
	}
	return (target - price) / price
}

// thesisAlertStep is one check of a thesis: fire when an armed one's distance is within near (a
// fraction), rearm when a fired one is alertResetBand beyond it.
func thesisAlertStep(distance, near float64, armed bool) (fire, rearm bool) {
	return armed && distance <= near, !armed && distance > near+alertResetBand
}

// tick checks the alerts of the markets in their regular session at now.
func (r *alertRun) tick(ctx context.Context, now time.Time) {
	if now.Before(r.paused) {
		return
	}
	markets := map[string]bool{}
	for _, m := range [...]string{"KR", "US"} {
		if regularSession(m, now) {
			markets[m] = true
		}
	}
	if len(markets) == 0 {
		return
	}
	prices, theses, err := r.s.checkAlerts(ctx, now, markets, r.quotes)
	if err != nil {
		log.Printf("alerts: %v", err)
		return
	}
	if len(prices) == 0 && len(theses) == 0 {
		return
	}
	body, err := json.Marshal(alertMessage(now, r.link, prices, theses))
	if err != nil {
		log.Printf("alerts: %v", err)
		return
	}
	if err := r.post(ctx, body); err != nil {
		r.paused = now.Add(alertFailPause)
		log.Printf("alerts not sent: %v", err)
		return
	}
	if err := r.s.recordAlerts(ctx, now, prices, theses); err != nil {
		// Unrecorded alerts would fire again on the next check; wait as after a failed send.
		r.paused = now.Add(alertFailPause)
		log.Printf("alerts sent, not recorded: %v", err)
		return
	}
	log.Printf("alerts sent: %d price, %d thesis", len(prices), len(theses))
}

// checkAlerts reads the owner's alerts and open theses of markets, quotes their symbols, stores the
// alerts that armed again and returns the ones that fired at now. Thesis alerts are left out when the
// owner turned them off.
func (s *Server) checkAlerts(ctx context.Context, now time.Time, markets map[string]bool,
	quotes func(context.Context, []string) (map[string]StockQuote, error)) ([]firedPrice, []firedThesis, error) {
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return nil, nil, err
	}
	alerts, err := s.priceAlertRows(ctx, uid, markets)
	if err != nil {
		return nil, nil, err
	}
	near, err := s.thesisNearOf(ctx, uid)
	if err != nil {
		return nil, nil, err
	}
	var theses []thesisAlertRow
	if near > 0 {
		if theses, err = s.thesisAlertRows(ctx, uid, markets); err != nil {
			return nil, nil, err
		}
	}
	var symbols []string
	for _, a := range alerts {
		symbols = append(symbols, a.symbol)
	}
	for _, t := range theses {
		symbols = append(symbols, t.symbol)
	}
	if len(symbols) == 0 {
		return nil, nil, nil
	}
	got, err := quotes(ctx, uniqueSymbols(symbols))
	if err != nil {
		return nil, nil, fmt.Errorf("quotes: %w", err)
	}

	var fired []firedPrice
	for _, a := range alerts {
		q, ok := got[a.symbol]
		if !ok || q.Price <= 0 {
			continue
		}
		fire, rearm := priceAlertStep(a.direction, a.level, q.Price, a.armed)
		if fire {
			fired = append(fired, firedPrice{a, q.Price})
		}
		if rearm {
			if _, err := s.db.ExecContext(ctx, `UPDATE stock_price_alerts SET armed = 1 WHERE id = ?`, a.id); err != nil {
				return nil, nil, err
			}
		}
	}
	var nearTheses []firedThesis
	for _, t := range theses {
		q, ok := got[t.symbol]
		if !ok || q.Price <= 0 {
			continue
		}
		factor, ok, err := s.thesisFactor(ctx, t.symbol, t.terms, marketToday(t.symbol, now))
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		price := q.Price / factor
		distance := thesisDistance(t.terms.direction, t.terms.target, price)
		fire, rearm := thesisAlertStep(distance, near/100, t.armed)
		if fire {
			nearTheses = append(nearTheses, firedThesis{t, price, distance})
		}
		if rearm {
			if _, err := s.db.ExecContext(ctx, `UPDATE discord_thesis_alerts SET armed = 1 WHERE thesis_id = ?`, t.id); err != nil {
				return nil, nil, err
			}
		}
	}
	return fired, nearTheses, nil
}

func (s *Server) priceAlertRows(ctx context.Context, uid int64, markets map[string]bool) ([]priceAlertRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, symbol, name, currency, direction, price, armed
		FROM stock_price_alerts WHERE user_id = ? ORDER BY symbol, price, id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []priceAlertRow
	for rows.Next() {
		var a priceAlertRow
		if err := rows.Scan(&a.id, &a.symbol, &a.name, &a.currency, &a.direction, &a.level, &a.armed); err != nil {
			return nil, err
		}
		if markets[stockMarketOf(a.symbol)] {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

func (s *Server) thesisAlertRows(ctx context.Context, uid int64, markets map[string]bool) ([]thesisAlertRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.symbol, t.name, t.currency, t.direction, t.target_price,
		t.start_date, t.deadline, coalesce(t.anchor_date, ''), coalesce(t.anchor_close, 0), coalesce(a.armed, 1)
		FROM stock_theses t LEFT JOIN discord_thesis_alerts a ON a.thesis_id = t.id
		WHERE t.user_id = ? AND t.status = 'open' ORDER BY t.id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []thesisAlertRow
	for rows.Next() {
		var t thesisAlertRow
		if err := rows.Scan(&t.id, &t.symbol, &t.name, &t.currency, &t.terms.direction, &t.terms.target,
			&t.terms.startDate, &t.terms.deadline, &t.terms.anchorDate, &t.terms.anchorClose, &t.armed); err != nil {
			return nil, err
		}
		if markets[stockMarketOf(t.symbol)] {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// recordAlerts stores the sent alerts as fired, together.
func (s *Server) recordAlerts(ctx context.Context, now time.Time, prices []firedPrice, theses []firedThesis) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	at := now.UnixMilli()
	for _, a := range prices {
		if _, err := tx.ExecContext(ctx, `UPDATE stock_price_alerts SET armed = 0, fired_at = ?, fired_price = ? WHERE id = ?`,
			at, a.price, a.id); err != nil {
			return err
		}
	}
	for _, t := range theses {
		if _, err := tx.ExecContext(ctx, `INSERT INTO discord_thesis_alerts (thesis_id, armed, fired_at) VALUES (?, 0, ?)
			ON CONFLICT (thesis_id) DO UPDATE SET armed = 0, fired_at = excluded.fired_at`, t.id, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- the message ----

// alertMessage is the Discord message of one check: an embed of the price alerts and one of the
// theses near their targets, whichever fired.
func alertMessage(now time.Time, link string, prices []firedPrice, theses []firedThesis) discordMessage {
	var out discordMessage
	out.AllowedMentions.Parse = []string{}
	if len(prices) > 0 {
		lines := make([]string, 0, len(prices))
		for _, a := range prices {
			lines = append(lines, priceAlertLine(a))
		}
		out.Embeds = append(out.Embeds, discordEmbed{
			Title:       fmt.Sprintf("가격 알림 %d건", len(prices)),
			Description: fitLines(nil, lines, alertPricesBudget, "건"),
			Color:       0xf59e0b,
		})
	}
	if len(theses) > 0 {
		lines := make([]string, 0, len(theses))
		for _, t := range theses {
			lines = append(lines, thesisAlertLine(t))
		}
		out.Embeds = append(out.Embeds, discordEmbed{
			Title:       fmt.Sprintf("가설 목표 근접 %d건", len(theses)),
			Description: fitLines(nil, lines, alertThesesBudget, "건"),
			Color:       0x10b981,
			Footer:      &discordFooter{Text: "장중 시세 기준 · 가설 판정은 종가로 합니다"},
		})
	}
	if len(out.Embeds) > 0 {
		out.Embeds[0].URL = link
		out.Embeds[len(out.Embeds)-1].Timestamp = now.UTC().Format(time.RFC3339)
	}
	return out
}

func priceAlertLine(a firedPrice) string {
	crossed := "상향 돌파"
	if a.direction == "below" {
		crossed = "하향 이탈"
	}
	return fmt.Sprintf("**%s** %s — %s %s", discordText(a.name, morningNameMax), priceText(&a.price, a.currency),
		priceText(&a.level, a.currency), crossed)
}

func thesisAlertLine(t firedThesis) string {
	direction, beyond := "상승", "넘음"
	if t.terms.direction == "down" {
		direction, beyond = "하락", "밑돎"
	}
	where := fmt.Sprintf("까지 %.1f%%", t.distance*100)
	if t.distance <= 0 {
		where = " " + beyond
	}
	return fmt.Sprintf("**%s** %s 목표 %s%s (지금 %s)", discordText(t.name, morningNameMax), direction,
		priceText(&t.terms.target, t.currency), where, priceText(&t.price, t.currency))
}
