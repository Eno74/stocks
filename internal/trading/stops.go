package trading

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

// BrokerStop is the stop loss the live engine keeps at its broker (docs/trading.md 15): for each
// holding of a sleeve one stop that sells the whole holding once the symbol trades Width (a fraction)
// below the holding's average price, standing at the broker whether this server runs or not. A symbol a
// stop sold is not bought again for Reentry. Off unless On; only a broker that keeps stops (Stopper,
// Toss in live mode) has any, so the paper books never do.
type BrokerStop struct {
	On      bool
	Width   float64
	Reentry time.Duration
}

const (
	// stopReentryDays is the default of STOCKS_TRADING_BROKER_STOP_REENTRY_DAYS.
	stopReentryDays = 30
	// stopLife is how far ahead a stop's expiry date is set (Toss takes up to a year), stopRenew how near
	// its expiry a stop is replaced by one that lasts stopLife again.
	stopLife  = 180 * 24 * time.Hour
	stopRenew = 30 * 24 * time.Hour
	// rejectUnplaced is the code of a stop whose placing never got an answer and that the broker does
	// not show once its key no longer answers for it.
	rejectUnplaced = "local-unplaced"
	// lateKey ends the client order id of the row that follows such a stop after all (Engine.lateStop).
	lateKey = "-late"
	// lateReach is how long after its placing such a stop is looked for among the ended ones too: it may
	// arrive, sell and end between two checks.
	lateReach = 30 * 24 * time.Hour
)

// BrokerStopFromEnv reads the broker stop: STOCKS_TRADING_BROKER_STOP (on; off or empty: off),
// STOCKS_TRADING_BROKER_STOP_WIDTH (the fall below the average price that sells, a fraction from 0.01
// to 0.9; it has no default, so the stop stays off without it) and
// STOCKS_TRADING_BROKER_STOP_REENTRY_DAYS (0 to 365 days a sold symbol is not bought again, default
// stopReentryDays). A value that does not read is a problem, named by variable only.
func BrokerStopFromEnv() (BrokerStop, []string) {
	var problems []string
	stop := BrokerStop{Reentry: stopReentryDays * 24 * time.Hour}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("STOCKS_TRADING_BROKER_STOP"))); v {
	case "", "off":
		return BrokerStop{}, nil
	case "on":
	default:
		return BrokerStop{}, []string{"STOCKS_TRADING_BROKER_STOP is neither on nor off: the broker stop is off"}
	}
	if days, ok := envInt("STOCKS_TRADING_BROKER_STOP_REENTRY_DAYS", stopReentryDays, 0, 365); ok {
		stop.Reentry = time.Duration(days) * 24 * time.Hour
	} else {
		problems = append(problems, fmt.Sprintf("STOCKS_TRADING_BROKER_STOP_REENTRY_DAYS is not 0 to 365: %d days are used", stopReentryDays))
	}
	width, ok := envFloat("STOCKS_TRADING_BROKER_STOP_WIDTH", 0, 0.01, 0.9)
	if !ok || width == 0 {
		return BrokerStop{}, append(problems, "STOCKS_TRADING_BROKER_STOP_WIDTH is empty or not a fraction from 0.01 to 0.9: the broker stop is off")
	}
	stop.On, stop.Width = true, width
	return stop, problems
}

// StopStage is where a stop of the ledger stands (trade_stops.state).
type StopStage string

const (
	StagePlacing   StopStage = "placing"   // written, its placing not settled yet
	StageWatching  StopStage = "watching"  // the broker has it
	StageCanceling StopStage = "canceling" // a cancel is asked, its outcome not settled yet
	StageCanceled  StopStage = "canceled"  // by the engine
	StageRejected  StopStage = "rejected"  // the broker refused it
	StageExpired   StopStage = "expired"
	StageGone      StopStage = "gone"      // the broker shows it no more and it placed no order
	StageTriggered StopStage = "triggered" // it placed its order
)

// Stop is one stop of the ledger (trade_stops): the sale of Quantity shares of a sleeve's Symbol once it
// trades at Trigger, AvgPrice less Width, at LimitPrice (0: at the market), until Expire. While it is watching or
// canceling UpdatedAt is the last check the broker is known to have had it waiting for its trigger. BrokerID is
// the broker's id of it, OrderID the order its trigger placed and IntentID the intent that books that
// order ("" and 0 before).
type Stop struct {
	ID            int64
	ClientOrderID string
	Broker        Broker
	Sleeve        string
	Symbol        string
	Market        string
	Currency      string
	Quantity      float64
	AvgPrice      float64
	Width         float64
	Trigger       float64
	LimitPrice    float64
	Expire        string
	Stage         StopStage
	BrokerID      string
	OrderID       string
	IntentID      int64
	ErrorCode     string
	RequestID     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	TriggeredAt   time.Time
}

// besideLate reports whether s follows a stop the ledger had given up (Engine.lateStop), or stood beside one that
// sold: another sale may have been made in its place.
func (l *Ledger) besideLate(ctx context.Context, s Stop) (late bool, err error) {
	if strings.HasSuffix(s.ClientOrderID, lateKey) {
		return true, nil
	}
	err = l.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM trade_stops WHERE book = ? AND broker = ? AND sleeve = ? AND symbol = ?
		AND triggered_at >= ? AND client_order_id LIKE '%' || ?)`, l.book, s.Broker, s.Sleeve, s.Symbol, s.CreatedAt.UnixMilli(), lateKey).Scan(&late)
	return late, err
}

const stopColumns = `id, client_order_id, broker, sleeve, symbol, market, currency, quantity, avg_price, width, trigger_price,
	limit_price, expire_date, state, broker_stop_id, order_id, intent_id, error_code, request_id, created_at, updated_at,
	triggered_at`

// stopOpen are the stops the engine still has to settle: standing ones and triggered ones whose order
// is not booked.
const stopOpen = `(state IN ('placing', 'watching', 'canceling') OR (state = 'triggered' AND intent_id IS NULL))`

func (l *Ledger) stops(ctx context.Context, where string, args ...any) ([]Stop, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+stopColumns+` FROM trade_stops WHERE book = ? AND `+where+` ORDER BY id`,
		append([]any{l.book}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stop
	for rows.Next() {
		var s Stop
		var limit sql.NullFloat64
		var brokerID, orderID, code, requestID sql.NullString
		var intent, triggered sql.NullInt64
		var created, updated int64
		if err := rows.Scan(&s.ID, &s.ClientOrderID, &s.Broker, &s.Sleeve, &s.Symbol, &s.Market, &s.Currency, &s.Quantity, &s.AvgPrice,
			&s.Width, &s.Trigger, &limit, &s.Expire, &s.Stage, &brokerID, &orderID, &intent, &code, &requestID, &created, &updated,
			&triggered); err != nil {
			return nil, err
		}
		s.LimitPrice, s.BrokerID, s.OrderID, s.IntentID = limit.Float64, brokerID.String, orderID.String, intent.Int64
		s.ErrorCode, s.RequestID = code.String, requestID.String
		s.CreatedAt, s.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		if triggered.Valid {
			s.TriggeredAt = time.UnixMilli(triggered.Int64)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Stops reads the stops created in [from, to), oldest first.
func (l *Ledger) Stops(ctx context.Context, from, to time.Time) ([]Stop, error) {
	return l.stops(ctx, `created_at >= ? AND created_at < ?`, from.UnixMilli(), to.UnixMilli())
}

// givenUp reads broker's stops the ledger gave up as never placed (rejectUnplaced, final) and that no later row
// follows (lateKey), of symbol or of all with "", oldest first.
func (l *Ledger) givenUp(ctx context.Context, broker Broker, symbol string) ([]Stop, error) {
	return l.stops(ctx, `broker = ? AND (? = '' OR symbol = ?) AND state = 'rejected' AND error_code = ? AND NOT EXISTS
		(SELECT 1 FROM trade_stops n WHERE n.client_order_id = trade_stops.client_order_id || ?)`, broker, symbol, symbol, rejectUnplaced, lateKey)
}

// openStops are broker's stops the engine still has to settle (stopOpen), oldest first.
func (l *Ledger) openStops(ctx context.Context, broker Broker) ([]Stop, error) {
	return l.stops(ctx, `broker = ? AND `+stopOpen, broker)
}

// recordStop writes a stop before it is sent, placing, and returns its id. A sleeve's symbol has one
// standing stop at a time (trade_stops_standing). One that came late may have triggered by then (TriggeredAt): it is
// written with the order it placed, beside the standing one.
func (l *Ledger) recordStop(ctx context.Context, s Stop) (int64, error) {
	stage, updated := StagePlacing, s.CreatedAt
	var triggered sql.NullInt64
	if !s.TriggeredAt.IsZero() {
		stage, updated, triggered = StageTriggered, s.TriggeredAt, sql.NullInt64{Int64: s.TriggeredAt.UnixMilli(), Valid: true}
	}
	res, err := l.db.ExecContext(ctx, `INSERT INTO trade_stops (book, broker, sleeve, symbol, market, currency, client_order_id,
			quantity, avg_price, width, trigger_price, limit_price, expire_date, state, created_at, updated_at, triggered_at,
			broker_stop_id, order_id)
		SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?17, ?18, ?19
		WHERE NOT EXISTS (SELECT 1 FROM trade_stops WHERE book = ?1 AND broker = ?2 AND broker_stop_id = ?18)`,
		l.book, s.Broker, s.Sleeve, s.Symbol, s.Market, s.Currency, s.ClientOrderID, s.Quantity, s.AvgPrice, s.Width, s.Trigger,
		sql.NullFloat64{Float64: s.LimitPrice, Valid: s.LimitPrice != 0}, s.Expire, stage, s.CreatedAt.UnixMilli(),
		updated.UnixMilli(), triggered, nullString(s.BrokerID), nullString(s.OrderID))
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, cmp.Or(err, errStopTaken)
	}
	return res.LastInsertId()
}

// stopChange is what a stop's row becomes: its stage and what the change learned of it ("" and 0: as
// it was).
type stopChange struct {
	stage             StopStage
	brokerID, orderID string
	code, requestID   string
}

// errStopTaken is a stop of the broker's that another row of the ledger has: it guards the shares of one.
var errStopTaken = errors.New("trading: another row of the ledger has the broker's stop")

// moveStop moves the stop id to c at at; its first move to triggered stamps triggered_at. A broker's stop
// that another row has is errStopTaken, and nothing changes: a row gets its id here and in recordStop only.
func (l *Ledger) moveStop(ctx context.Context, id int64, c stopChange, at time.Time) error {
	var triggered sql.NullInt64
	if c.stage == StageTriggered {
		triggered = sql.NullInt64{Int64: at.UnixMilli(), Valid: true}
	}
	res, err := l.db.ExecContext(ctx, `UPDATE trade_stops SET state = ?1, broker_stop_id = coalesce(broker_stop_id, ?2),
			order_id = coalesce(order_id, ?3), error_code = coalesce(?4, error_code), request_id = coalesce(?5, request_id),
			triggered_at = coalesce(triggered_at, ?6), updated_at = ?7
		WHERE book = ?8 AND id = ?9 AND NOT EXISTS (SELECT 1 FROM trade_stops o
			WHERE o.book = ?8 AND o.broker = trade_stops.broker AND o.broker_stop_id = ?2 AND o.id <> ?9)`,
		c.stage, nullString(c.brokerID), nullString(c.orderID), nullString(c.code), nullString(c.requestID), triggered, at.UnixMilli(), l.book, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, errStopTaken)
	}
	return nil
}

// errStopBooked is the order of a stop the ledger has already: the owner booked it as a sale of his own.
var errStopBooked = errors.New("trading: the stop's order is booked already")

// bookStopOrder books the order the triggered stop s placed as an intent of its sleeve, in one
// transaction: the intent in, accepted with that order's id (never submitting: nothing of it is the
// engine's to send), its accepted event, and the stop's intent. ErrInFlight while its broker and
// symbol have another intent in flight. An order an intent has already is booked no more: the stop gets that
// intent, with errStopBooked.
func (l *Ledger) bookStopOrder(ctx context.Context, s Stop, in Intent, at time.Time) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var known int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id), 0) FROM trade_intents WHERE book = ? AND broker = ? AND broker_order_id = ?`,
		l.book, in.Broker, s.OrderID).Scan(&known); err != nil {
		return 0, err
	}
	if known != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE trade_stops SET intent_id = ?, updated_at = ? WHERE book = ? AND id = ?`,
			known, at.UnixMilli(), l.book, s.ID); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return known, errStopBooked
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM trade_intents WHERE book = ? AND broker = ? AND symbol = ?
		AND state IN `+inFlight, l.book, in.Broker, in.Symbol).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, ErrInFlight
	}
	id, err := insertPlaced(ctx, tx, l.book, in, at)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trade_order_events (intent_id, sleeve, at, kind, broker_order_id, book)
		VALUES (?, ?, ?, ?, ?, ?)`, id, in.Sleeve, at.UnixMilli(), EventAccepted, s.OrderID, l.book); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trade_stops SET intent_id = ?, updated_at = ? WHERE book = ? AND id = ?`,
		id, at.UnixMilli(), l.book, s.ID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// insertPlaced writes in, an order the engine did not send itself, accepted under its broker order id, and
// returns its id.
func insertPlaced(ctx context.Context, tx *sql.Tx, book BookID, in Intent, at time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_intents (client_order_id, sleeve, signal_id, broker, mode, symbol, market,
			currency, side, order_type, quantity, limit_price, expected_amount, risk_passed, risk, state, broker_order_id, created_at,
			updated_at, book)
		VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
		in.ClientOrderID, in.Sleeve, in.Broker, in.Mode, in.Symbol, in.Market, in.Currency, in.Side, in.OrderType, in.Quantity,
		sql.NullFloat64{Float64: in.LimitPrice, Valid: in.LimitPrice != 0}, in.ExpectedAmount, string(in.Risk), StateAccepted,
		in.BrokerOrderID, in.CreatedAt.UnixMilli(), at.UnixMilli(), book)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// stopsFired are the symbols a stop of broker sold since since, and when the latest of each triggered.
func (l *Ledger) stopsFired(ctx context.Context, broker Broker, since time.Time) (map[string]time.Time, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT symbol, max(triggered_at) FROM trade_stops
		WHERE book = ? AND broker = ? AND state = 'triggered' AND triggered_at >= ? GROUP BY symbol`, l.book, broker, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var symbol string
		var at int64
		if err := rows.Scan(&symbol, &at); err != nil {
			return nil, err
		}
		out[symbol] = time.UnixMilli(at)
	}
	return out, rows.Err()
}

// stopRefusals are the sleeves' symbols whose stop the broker refused since since.
func (l *Ledger) stopRefusals(ctx context.Context, broker Broker, since time.Time) (map[sleeveSymbol]bool, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT sleeve, symbol FROM trade_stops
		WHERE book = ? AND broker = ? AND state = 'rejected' AND created_at >= ?`, l.book, broker, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[sleeveSymbol]bool{}
	for rows.Next() {
		var key sleeveSymbol
		if err := rows.Scan(&key.sleeve, &key.symbol); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// stopIntents are the intents in flight that book a stop's order.
func (l *Ledger) stopIntents(ctx context.Context, broker Broker) (map[int64]bool, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT s.intent_id FROM trade_stops s JOIN trade_intents i ON i.id = s.intent_id
		WHERE s.book = ? AND s.broker = ? AND i.state IN `+inFlight, l.book, broker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// stopsKnown reports which of the broker's stop ids are stops of the ledger's, in any state.
func (l *Ledger) stopsKnown(ctx context.Context, broker Broker, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT broker_stop_id FROM trade_stops
		WHERE book = ? AND broker = ? AND broker_stop_id IN (SELECT value FROM json_each(?))`, l.book, broker, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ordersKnown reports which of the broker order ids the ledger knows: an intent's order, the order of a
// triggered stop, or one that a released order went on as after a change in the app (releaseDetail.Parts).
func (l *Ledger) ordersKnown(ctx context.Context, broker Broker, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT broker_order_id FROM trade_intents
			WHERE book = ?1 AND broker = ?2 AND broker_order_id IN (SELECT value FROM json_each(?3))
		UNION SELECT order_id FROM trade_stops
			WHERE book = ?1 AND broker = ?2 AND order_id IN (SELECT value FROM json_each(?3))
		UNION SELECT part.value FROM trading_audit a, json_each(a.detail, '$.parts') part
			WHERE a.book = ?1 AND a.action = 'release' AND ?2 = json_extract(a.detail, '$.broker')
				AND part.value IN (SELECT value FROM json_each(?3))`, l.book, broker, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// StopRecord marks, in the risk verdict kept with an intent, the order a broker stop placed: the
// broker sent it when its trigger was touched, so no risk check ran on it then.
type StopRecord struct {
	ID         int64   `json:"id"`
	AvgPrice   float64 `json:"avgPrice"`
	Width      float64 `json:"width"`
	Trigger    float64 `json:"trigger"`
	LimitPrice float64 `json:"limitPrice,omitempty"`
	Late       bool    `json:"late,omitempty"` // Ledger.besideLate: it may have sold what another sale had sold already
}

// stopOf is the broker stop that placed in, nil for any other order.
func stopOf(in Intent) *StopRecord {
	var v struct{ Stop *StopRecord }
	if json.Unmarshal(in.Risk, &v) != nil {
		return nil
	}
	return v.Stop
}

// soldLate reports whether in is the order of a stop of a pair of which one came late (StopRecord.Late).
func soldLate(in Intent) bool {
	s := stopOf(in)
	return s != nil && s.Late
}

// stopVerdict is the verdict kept with the intent of stop s's order: passed, with no check. late is besideLate.
func stopVerdict(s Stop, late bool) RiskVerdict {
	passed := RiskResult{Outcome: RiskPass, Quantity: s.Quantity, Checks: []RiskCheck{}}
	return RiskVerdict{Outcome: RiskPass, Quantity: s.Quantity, Sleeve: passed, Account: passed,
		Stop: &StopRecord{ID: s.ID, AvgPrice: s.AvgPrice, Width: s.Width, Trigger: s.Trigger, LimitPrice: s.LimitPrice, Late: late}}
}

// errStopMismatch is a stop, or a sell order around one, at the broker that the ledger cannot follow:
// the engine halts as on any mismatch with the broker.
var errStopMismatch = errors.New("trading: the broker's stops do not match the ledger")

// The reasons a holding's stop does not stand (Engine.stopNotes).
const (
	stopBelow    = "below"  // the symbol trades at or below the stop's trigger already
	stopNoLimits = "limits" // neither market orders nor a price band is set: the stop's order has no terms
)

// stopper is the engine's broker as the keeper of its stops: nil for a broker that keeps none (the
// paper broker) and before a live engine is armed.
func (e *Engine) stopper() Stopper {
	s, _ := e.broker.(Stopper)
	return s
}

// floorTick is price on its market's tick, rounded down.
func floorTick(price float64, market string, etf bool) float64 {
	tick := tickSize(market, price, etf)
	if !(tick > 0) || !(price > 0) {
		return 0
	}
	return round(math.Floor(price/tick+1e-9)*tick, 4)
}

// stopTerms are the trigger and the limit price of the stop of a holding at the average price avg of
// a symbol quoted q: the trigger width below avg, down on the tick. Its order is a market order when
// the account allows them (market_orders), else a limit order the account's price band below the
// trigger, down on the tick: the order the risk check would let the engine itself send at that price.
// ok is false while neither limit is set, or the prices do not come out above 0.
func stopTerms(avg, width float64, q Quote, account Limits) (trigger, limit float64, ok bool) {
	trigger = floorTick(avg*(1-width), q.Market, q.ETF)
	if !(trigger > 0) {
		return 0, 0, false
	}
	if account[LimitMarketOrders] >= 1 {
		return trigger, 0, true
	}
	band, has := account[LimitPriceBand]
	if !has {
		return 0, 0, false
	}
	limit = floorTick(trigger*(1-band), q.Market, q.ETF)
	return trigger, limit, limit > 0
}

func samePrice(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// sameStop reports whether the broker's stop s has the terms of the ledger's stop r: a single sell of
// its symbol, shares, trigger and limit price.
func sameStop(s StopStatus, r Stop) bool {
	return s.Single && s.Symbol == r.Symbol && s.Quantity == r.Quantity && samePrice(s.Trigger, r.Trigger) &&
		samePrice(s.LimitPrice, r.LimitPrice)
}

// moveStop moves row in the ledger and in place.
func (e *Engine) moveStop(ctx context.Context, row *Stop, c stopChange, now time.Time) error {
	if err := e.ledger.moveStop(ctx, row.ID, c, now); err != nil {
		return err
	}
	row.Stage, row.UpdatedAt = c.stage, now
	if row.BrokerID == "" {
		row.BrokerID = c.brokerID
	}
	if row.OrderID == "" {
		row.OrderID = c.orderID
	}
	if c.stage == StageTriggered && row.TriggeredAt.IsZero() {
		row.TriggeredAt = now
	}
	return nil
}

// placedAs reports whether the broker's stop s is the one the engine sent as r: its terms, its last day, and
// placed while r was being sent. The owner's own in the app differ in one of them, and one the broker does not
// time is not taken for the engine's.
func placedAs(s StopStatus, r Stop) bool {
	return sameStop(s, r) && s.Expire == r.Expire && !s.CreatedAt.Before(r.CreatedAt.Add(-releaseSlack)) &&
		!s.CreatedAt.After(r.CreatedAt.Add(resubmitWindow+releaseSlack))
}

// pairStops are the broker's stops of list that are the ones rows were sent as (placedAs), by row: each is one
// row's. Rows and stops go oldest to oldest, so when several have the same terms no row takes one that only another
// may have been sent as and leaves its own to nobody.
func pairStops(rows []Stop, list []StopStatus) map[int64]StopStatus {
	rows, list = slices.Clone(rows), slices.Clone(list)
	slices.SortStableFunc(rows, func(a, b Stop) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID)) })
	slices.SortStableFunc(list, func(a, b StopStatus) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := map[int64]StopStatus{}
	for _, r := range rows {
		if i := slices.IndexFunc(list, func(s StopStatus) bool { return placedAs(s, r) }); i >= 0 {
			out[r.ID] = list[i]
			list = slices.Delete(list, i, i+1)
		}
	}
	return out
}

// pairs is pairStops of the stops whose placing is not settled, open ones or given up, with the ones of list, the
// broker's, that no row has.
func (e *Engine) pairs(ctx context.Context, list []StopStatus) (map[int64]StopStatus, error) {
	open, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return nil, err
	}
	given, err := e.ledger.givenUp(ctx, e.name, "")
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, s := range list {
		ids[i] = s.ID
	}
	known, err := e.ledger.stopsKnown(ctx, e.name, ids)
	if err != nil {
		return nil, err
	}
	open = slices.DeleteFunc(open, func(r Stop) bool { return r.Stage != StagePlacing })
	list = slices.DeleteFunc(slices.Clone(list), func(s StopStatus) bool { return known[s.ID] })
	return pairStops(append(given, open...), list), nil
}

// followStops settles the ledger's open stops with the broker (docs/trading.md 15), before anything
// is compared or decided: a stop whose placing did not settle becomes the broker's when it has it
// (settlePlacing); a standing one that triggered has its order booked as its sleeve's intent (stopFired); one
// that expired or is gone is ended, after a look for the order it may have placed first (stopLeft). A stop
// at the broker that the ledger does not know, but for one it had given up (lateStop) or still sends, or one it
// cannot follow, is errStopMismatch. One given up is looked for among the ended ones too (lateReach). Nothing is
// read while the broker stop is off and the ledger has neither. firing becomes the symbols whose stop triggered
// and whose order is not booked yet, and those with a stop whose row is not settled yet; named the orders the
// broker's stops name, by the stop.
func (e *Engine) followStops(ctx context.Context, now time.Time, usdkrw float64) error {
	e.firing, e.named = nil, map[string]string{}
	sp := e.stopper()
	if sp == nil {
		return nil
	}
	rows, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return err
	}
	given, err := e.ledger.givenUp(ctx, e.name, "")
	if err != nil {
		return err
	}
	var late []string // the symbols one may have arrived and ended for unseen
	for _, r := range slices.Concat(given, rows) {
		if (r.Stage == StagePlacing && !keyed(r, now) || r.Stage == StageRejected && now.Sub(r.CreatedAt) <= lateReach) &&
			!slices.Contains(late, r.Symbol) {
			late = append(late, r.Symbol)
		}
	}
	if !e.cfg.Stop.On && len(rows) == 0 && len(late) == 0 {
		return nil
	}
	listed, err := sp.OpenStops(ctx)
	if err != nil {
		return err
	}
	var ended []StopStatus
	for _, symbol := range late {
		list, err := sp.EndedStops(ctx, symbol)
		if err != nil {
			return err
		}
		ended = append(ended, list...)
	}
	at := map[string]StopStatus{}
	for _, s := range listed {
		at[s.ID] = s
	}
	// One that ended between the two reads is in both: the later one tells.
	all := append(slices.DeleteFunc(slices.Clone(listed), func(s StopStatus) bool {
		return slices.ContainsFunc(ended, func(x StopStatus) bool { return x.ID == s.ID })
	}), ended...)
	for _, s := range all {
		if s.OrderID != "" {
			e.named[s.OrderID] = s.ID
		}
	}
	var apart error
	for i := range rows {
		row := &rows[i]
		err = nil
		switch {
		case row.Stage == StagePlacing:
			err = e.settlePlacing(ctx, now, sp, row, rows, given, all, usdkrw)
		case row.Stage == StageTriggered && row.OrderID != "":
			err = e.bookStop(ctx, now, row, usdkrw)
		default:
			st, ok := at[row.BrokerID]
			if !ok {
				st, err = sp.Stop(ctx, row.BrokerID)
			}
			switch {
			case errors.Is(err, ErrNoStop):
				_, err = e.stopLeft(ctx, now, row, usdkrw)
			case err == nil:
				err = e.stopSeen(ctx, now, sp, row, st, usdkrw)
			}
		}
		if errors.Is(err, errStopMismatch) {
			// The others are settled all the same: a sale of theirs may be what this one is told apart by.
			apart = err
		} else if err != nil {
			return err
		}
	}
	// An open stop at the broker that is no stop of the ledger's is the owner's, or one the ledger gave up.
	// A triggered stop whose order is booked stays open at the broker until that order ends.
	var ids []string
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	known, err := e.ledger.stopsKnown(ctx, e.name, ids)
	if err != nil {
		return err
	}
	fire := func(symbol string) {
		if e.firing == nil {
			e.firing = map[string]bool{}
		}
		e.firing[symbol] = true
	}
	for i, s := range all {
		if known[s.ID] {
			continue
		}
		if slices.ContainsFunc(rows, func(r Stop) bool { return r.Stage == StagePlacing && placedAs(s, r) }) {
			fire(s.Symbol) // one of those: a later check tells which (settlePlacing)
			continue
		}
		late, ours, err := e.lateStop(ctx, now, sp, s, all, usdkrw)
		if i >= len(all)-len(ended) && err == nil && !ours {
			continue // the owner's, and over
		}
		if errors.Is(err, errStopMismatch) || err == nil && !ours {
			log.Print("trading: the broker has a stop the ledger does not know or cannot follow")
			apart = errStopMismatch
		} else if err != nil {
			return err
		} else if late.ID == 0 {
			fire(s.Symbol)
		}
		if late.ID != 0 {
			known[s.ID] = true
			rows = append(rows, late)
		}
	}
	for _, r := range rows {
		if r.Stage == StageTriggered && r.IntentID == 0 {
			fire(r.Symbol)
		}
	}
	return apart
}

// keyed reports whether the broker still answers r's key with the stop it was first sent as.
func keyed(r Stop, now time.Time) bool { return now.Sub(r.CreatedAt) <= resubmitWindow }

// settlePlacing settles row, one of rows, the open stops, whose placing got no answer. The broker's own stops tell
// first: the one row was placed as is row's, whatever became of it since, and is followed at once. Without one row
// is sent again with its key within resubmitWindow, and also when the one there may as well be another row's, of a
// sleeve that holds the same at the same price: the broker shows no key, but it answers row's with row's own stop.
// After it the key no longer answers for the first request, and a stop in all, the open and the ended ones, for no
// row was never placed. One that may be another row's then waits until that one's key told; what is left after that
// goes by age (pairStops), as stops of the same terms are the same to the sleeves.
func (e *Engine) settlePlacing(ctx context.Context, now time.Time, sp Stopper, row *Stop, rows, given []Stop, all []StopStatus, usdkrw float64) error {
	pairs, err := e.pairs(ctx, all)
	if err != nil {
		return err
	}
	st, found := pairs[row.ID]
	twin := func(r Stop) bool { return r.ID != row.ID && r.Stage == StagePlacing && placedAs(st, r) }
	if keyed(*row, now) && (!found || slices.ContainsFunc(rows, twin) || slices.ContainsFunc(given, func(r Stop) bool { return placedAs(st, r) })) {
		if err := e.placeStop(ctx, now, sp, row); err != nil || row.Stage != StageWatching {
			return err
		}
		st, err := sp.Stop(ctx, row.BrokerID)
		if errors.Is(err, ErrNoStop) {
			return nil // canceled since: the next check looks for its order
		} else if err != nil {
			return err
		}
		return e.stopSeen(ctx, now, sp, row, st, usdkrw)
	}
	if !found {
		log.Printf("trading: stop %d was never placed", row.ID)
		if err := e.moveStop(ctx, row, stopChange{stage: StageRejected, code: rejectUnplaced}, now); err != nil {
			return err
		}
		e.cfg.Alerts.stopUnplaced(*row, now)
		return nil
	}
	if slices.ContainsFunc(rows, func(r Stop) bool { return twin(r) && keyed(r, now) }) {
		return nil
	}
	log.Printf("trading: stop %d is at the broker, its answer lost", row.ID)
	if err := e.moveStop(ctx, row, stopChange{stage: StageWatching, brokerID: st.ID}, row.CreatedAt); err != nil {
		return err
	}
	return e.stopSeen(ctx, now, sp, row, st, usdkrw)
}

// lateStop takes st, one of all, the broker's, that the ledger does not know, back when it is one the ledger gave
// up as never placed (givenUp): ours reports so, and late is its new row, followed at once. The
// stop its sleeve has by now is taken down first, as the two could sell more than it holds: until that has
// settled there is no row (late.ID 0) and the next check goes on. One that has placed its order gets its row at
// once, so that order is known. What both sold the ledger counts (fill.late), and tellOversold tells.
func (e *Engine) lateStop(ctx context.Context, now time.Time, sp Stopper, st StopStatus, all []StopStatus, usdkrw float64) (late Stop, ours bool, err error) {
	given, err := e.ledger.givenUp(ctx, e.name, st.Symbol)
	if err != nil {
		return late, false, err
	}
	pairs, err := e.pairs(ctx, all)
	if err != nil {
		return late, false, err
	}
	i := slices.IndexFunc(given, func(r Stop) bool { return pairs[r.ID].ID == st.ID })
	if i < 0 {
		return late, false, nil
	}
	next := given[i]
	fired := st.State == StopOrdered && st.OrderID != ""
	open, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return late, true, err
	}
	for j := range open {
		row := &open[j]
		if row.Sleeve != next.Sleeve || row.Symbol != next.Symbol || row.Stage == StageTriggered {
			continue
		}
		if row.Stage == StageWatching {
			if gone, err := e.cancelStop(ctx, now, sp, row, usdkrw); err != nil {
				return late, true, err
			} else if gone {
				continue
			}
		}
		if !fired {
			return late, true, nil
		}
	}
	next.ClientOrderID += lateKey
	if fired {
		next.BrokerID, next.OrderID, next.TriggeredAt = st.ID, st.OrderID, now
	}
	if next.ID, err = e.ledger.recordStop(ctx, next); err != nil {
		return late, true, err
	}
	next.Stage, next.ErrorCode = StagePlacing, ""
	log.Printf("trading: stop %d was given up as never placed and is at the broker: it is stop %d", given[i].ID, next.ID)
	if fired {
		next.Stage = StageTriggered
		log.Printf("trading: stop %d triggered", next.ID)
		e.cfg.Alerts.stopFired(next, now)
		return next, true, e.bookStop(ctx, now, &next, usdkrw)
	}
	if err := e.moveStop(ctx, &next, stopChange{stage: StageWatching, brokerID: st.ID}, next.CreatedAt); err != nil {
		return late, true, err
	}
	err = e.stopSeen(ctx, now, sp, &next, st, usdkrw)
	return next, true, err
}

// stopSeen takes row to what the broker reports of it, st.
func (e *Engine) stopSeen(ctx context.Context, now time.Time, sp Stopper, row *Stop, st StopStatus, usdkrw float64) error {
	fired := row.Stage == StageTriggered
	if st.State == StopWatching && !fired {
		if err := e.moveStop(ctx, row, stopChange{stage: row.Stage}, now); err != nil {
			return err
		}
	}
	if st.Symbol != row.Symbol || st.Quantity != row.Quantity || !st.Single {
		log.Printf("trading: stop %d: the broker reports a stop the ledger cannot follow", row.ID)
		return errStopMismatch
	}
	switch {
	case st.State == StopOrdering:
		return e.stopFired(ctx, now, row, "", usdkrw)
	case st.State == StopOrdered:
		return e.stopFired(ctx, now, row, st.OrderID, usdkrw)
	case st.State == StopEnded:
		// The broker ended it and names no order: it may still have placed one.
		_, err := e.stopLeft(ctx, now, row, usdkrw)
		return err
	case st.State == StopWatching && row.Stage == StageCanceling:
		_, err := e.cancelStop(ctx, now, sp, row, usdkrw)
		return err
	case st.State == StopWatching && !fired:
		return nil
	case st.State == StopExpired && !fired:
		log.Printf("trading: stop %d expired", row.ID)
		return e.moveStop(ctx, row, stopChange{stage: StageExpired}, now)
	}
	log.Printf("trading: stop %d: the broker reports a state the ledger cannot follow (%s)", row.ID, st.State)
	return errStopMismatch
}

// stopFired books that row triggered, with the order it placed once the broker names it (orderID, ""
// before), alerts it once, and books that order (bookStop).
func (e *Engine) stopFired(ctx context.Context, now time.Time, row *Stop, orderID string, usdkrw float64) error {
	first := row.Stage != StageTriggered
	if first || row.OrderID == "" && orderID != "" {
		if err := e.moveStop(ctx, row, stopChange{stage: StageTriggered, orderID: orderID}, now); err != nil {
			return err
		}
	}
	if first {
		log.Printf("trading: stop %d triggered", row.ID)
		e.cfg.Alerts.stopFired(*row, now)
	}
	if row.OrderID == "" {
		return nil
	}
	return e.bookStop(ctx, now, row, usdkrw)
}

// bookStop books the order the triggered stop row placed as an intent of its sleeve, accepted, and
// reads the order at once, so its fills are in the ledger before the holdings are compared or a sleeve
// decides. While another intent of the symbol is in flight the order waits to be booked: that intent's
// order is asked to be canceled (an order a stop placed aside), and the symbol takes no order meanwhile
// (Engine.firing).
func (e *Engine) bookStop(ctx context.Context, now time.Time, row *Stop, usdkrw float64) error {
	late, err := e.ledger.besideLate(ctx, *row)
	if err != nil {
		return err
	}
	risk, err := json.Marshal(stopVerdict(*row, late))
	if err != nil {
		return err
	}
	in := Intent{ClientOrderID: row.ClientOrderID, Sleeve: row.Sleeve, Broker: e.name, Mode: e.mode, Symbol: row.Symbol,
		Market: row.Market, Currency: row.Currency, Side: SideSell, OrderType: OrderMarket, Quantity: row.Quantity,
		ExpectedAmount: row.Quantity * row.Trigger, RiskPassed: true, Risk: risk, State: StateAccepted, BrokerOrderID: row.OrderID,
		CreatedAt: now, UpdatedAt: now}
	if row.LimitPrice > 0 {
		in.OrderType, in.LimitPrice = OrderLimit, row.LimitPrice
	}
	// The day the order went out tells which shares it sold, and it may be read days later: a split between
	// the two need not be known yet.
	st, err := e.broker.Order(ctx, row.OrderID)
	if err != nil && !errors.Is(err, ErrNoOrder) {
		return err
	}
	if err == nil && !st.OrderedAt.IsZero() && st.OrderedAt.Before(now) {
		in.CreatedAt = st.OrderedAt
	}
	if err == nil && st.Quantity > 0 && st.Quantity < row.Quantity {
		// The broker sells no more than there is.
		in.Quantity, in.ExpectedAmount = st.Quantity, st.Quantity*row.Trigger
	}
	in.ID, err = e.ledger.bookStopOrder(ctx, *row, in, now)
	if errors.Is(err, errStopBooked) {
		row.IntentID = in.ID
		log.Printf("trading: stop %d: its order is intent %d already", row.ID, in.ID)
		return nil
	}
	if errors.Is(err, ErrInFlight) {
		open, err := e.openIntents(ctx)
		if err != nil {
			return err
		}
		born, err := e.ledger.stopIntents(ctx, e.name)
		if err != nil {
			return err
		}
		for _, other := range open {
			if other.Symbol == row.Symbol && !born[other.ID] {
				if err := e.cancelOpen(ctx, []Intent{other}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	row.IntentID = in.ID
	log.Printf("trading: stop %d: its order is intent %d", row.ID, in.ID)
	if err := e.measureSplit(ctx, row.Symbol, in.CreatedAt); err != nil {
		return err
	}
	agree, err := e.follow(ctx, now, []Intent{in}, usdkrw, false)
	if err == nil && !agree {
		err = errStopMismatch
	}
	return err
}

// stopLeft settles a stop the broker no longer has open and names no order of: canceled by the engine
// (row is canceling) or gone by other hands. Toss cancels a stop that had placed its order like any
// other and shows a canceled one no more, so the account's sell orders of the symbol since the stop
// was written tell (stopOrder): the one the ledger does not know of the stop's shares is the stop's order, and
// the stop triggered (false); without one the stop ends as canceled or gone (true). Sales the ledger does not
// know that are no such order are the owner's: errStopMismatch while one stands, and until he booked the ones
// of the ledger's shares (hands.go), which the account is short of. Those of his own shares are none of the
// ledger's.
// While an intent of the symbol is in flight without its order's id, or was changed in the app, that order
// cannot be told from the stop's: the stop waits (false).
func (e *Engine) stopLeft(ctx context.Context, now time.Time, row *Stop, usdkrw float64) (bool, error) {
	open, err := e.openIntents(ctx)
	if err != nil {
		return false, err
	}
	for _, in := range open {
		if in.Symbol == row.Symbol && (in.BrokerOrderID == "" || in.State == StateStuck) {
			return false, nil
		}
	}
	orders, err := e.ordersSince(ctx, row.Symbol, row.CreatedAt)
	if err != nil {
		return false, err
	}
	ids := make([]string, len(orders))
	for i, o := range orders {
		ids[i] = o.ID
	}
	known, err := e.ledger.ordersKnown(ctx, e.name, ids)
	if err != nil {
		return false, err
	}
	for _, o := range orders {
		if stop := e.named[o.ID]; stop != "" && stop != row.BrokerID {
			known[o.ID] = true // another stop's
		}
	}
	books, err := e.books(ctx)
	if err != nil {
		return false, err
	}
	splits, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return false, err
	}
	id, strays := stopOrder(*row, orders, known, books, splits)
	if id != "" {
		return false, e.stopFired(ctx, now, row, id, usdkrw)
	}
	if len(strays) > 0 {
		held, err := e.heldNow(ctx, row.Symbol)
		if err != nil {
			return false, err
		}
		waiting, err := e.soldWaiting(ctx, row.Symbol)
		if err != nil {
			return false, err
		}
		if held.Quantity+waiting < heldBy(books, row.Symbol) || slices.ContainsFunc(strays, func(o OrderStatus) bool { return o.State == OrderOpen }) {
			log.Printf("trading: stop %d: the broker has sell orders of its symbol the ledger does not know", row.ID)
			return false, errStopMismatch
		}
	}
	stage := StageGone
	if row.Stage == StageCanceling {
		stage = StageCanceled
	}
	if err := e.moveStop(ctx, row, stopChange{stage: stage}, now); err != nil {
		return false, err
	}
	if stage == StageGone {
		log.Printf("trading: stop %d is gone from the broker without an order", row.ID)
		e.cfg.Alerts.stopGone(*row, now)
	} else {
		log.Printf("trading: stop %d canceled", row.ID)
	}
	return true, nil
}

// soldWaiting is the shares of symbol sold by orders of triggered stops that wait to be booked (bookStop): gone from
// the account and not from the ledger yet.
func (e *Engine) soldWaiting(ctx context.Context, symbol string) (sum float64, err error) {
	open, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return 0, err
	}
	for _, s := range open {
		if s.Symbol != symbol || s.OrderID == "" {
			continue
		}
		o, err := e.broker.Order(ctx, s.OrderID)
		if err != nil && !errors.Is(err, ErrNoOrder) {
			return 0, err
		}
		sum += o.FilledQuantity
	}
	return sum, nil
}

// stopOrder is the order the stop s, which the broker shows no more, is taken to have placed: the one sell
// order of its shares among orders, its symbol's, since s was written that known does not have, "" when its
// sleeve holds fewer by books: the owner booked a sale of those since. An order that went out before
// the broker last had s waiting for its trigger (Stop.UpdatedAt) is none of s's. The shares are those of the order's day,
// and books count the ones after splits. strays are all sell orders known does not have, whatever their shares.
func stopOrder(s Stop, orders []OrderStatus, known map[string]bool, books map[string]*positions, splits []BookedSplit) (id string, strays []OrderStatus) {
	alike, shares := 0, s.Quantity
	for _, o := range orders {
		if o.Side != SideSell || known[o.ID] || !o.OrderedAt.IsZero() && o.OrderedAt.Before(s.CreatedAt) {
			continue
		}
		strays = append(strays, o)
		if o.Quantity == s.Quantity && !o.part && (o.OrderedAt.IsZero() || !o.OrderedAt.Before(s.UpdatedAt.Add(-releaseSlack))) {
			id = o.ID
			alike++
			for _, x := range splits {
				if x.Symbol == s.Symbol && !o.OrderedAt.IsZero() && x.Effective > tradingDay(o.OrderedAt) {
					shares = math.Floor(shares*x.ratio() + 1e-9)
				}
			}
		}
	}
	if alike != 1 || books[s.Sleeve].held(s.Symbol) < shares {
		id = ""
	}
	return id, strays
}

// cancelStop takes the standing stop row down at the broker and reports whether it is gone without
// having placed an order (stopLeft). It is written canceling first: a cancel that does not settle, or
// that the broker refuses while the stop triggers, is read again at the next check (followStops).
func (e *Engine) cancelStop(ctx context.Context, now time.Time, sp Stopper, row *Stop, usdkrw float64) (bool, error) {
	if row.Stage != StageCanceling {
		if err := e.moveStop(ctx, row, stopChange{stage: StageCanceling}, now); err != nil {
			return false, err
		}
	}
	err := sp.CancelStop(ctx, row.BrokerID)
	var rejection *Rejection
	switch {
	case err == nil, errors.Is(err, ErrNoStop):
		return e.stopLeft(ctx, now, row, usdkrw)
	case errors.As(err, &rejection):
		log.Printf("trading: stop %d: the broker refused its cancel (%s)", row.ID, rejection.Code)
	default:
		log.Printf("trading: stop %d: its cancel did not settle: %v", row.ID, err)
	}
	return false, nil
}

// placeStop sends row, a stop written placing, with its key and books the answer: watching with the
// broker's id, rejected with its code (alerted when the sleeve's symbol was not refused for it
// before), or still placing when the outcome is unknown.
func (e *Engine) placeStop(ctx context.Context, now time.Time, sp Stopper, row *Stop) error {
	id, err := sp.PlaceStop(ctx, StopOrder{Symbol: row.Symbol, Market: row.Market, Currency: row.Currency, Quantity: row.Quantity,
		Trigger: row.Trigger, LimitPrice: row.LimitPrice, Expire: row.Expire}, row.ClientOrderID)
	var rejection *Rejection
	switch {
	case err == nil:
		// The answer may be to the first of several sendings: since then nobody saw it wait.
		err := e.moveStop(ctx, row, stopChange{stage: StageWatching, brokerID: id}, row.CreatedAt)
		if errors.Is(err, errStopTaken) {
			log.Printf("trading: stop %d: the broker answers with another row's stop", row.ID)
			return nil
		}
		if err == nil {
			log.Printf("trading: stop %d placed", row.ID)
		}
		return err
	case errors.As(err, &rejection):
		log.Printf("trading: stop %d rejected (%s)", row.ID, rejection.Code)
		if key, note := (sleeveSymbol{row.Sleeve, row.Symbol}), "refused "+rejection.Code; e.stopNotes[key] != note {
			e.stopNotes[key] = note
			e.cfg.Alerts.stopRefused(*row, rejection.Code, now)
		}
		return e.moveStop(ctx, row, stopChange{stage: StageRejected, code: rejection.Code, requestID: rejection.RequestID}, now)
	}
	log.Printf("trading: stop %d: placing did not settle: %v", row.ID, err)
	return nil
}

// clearStop takes sleeve's stop of symbol down before the sleeve's own sale of it is sent
// (docs/trading.md 15): the stop and that order together could sell more than the sleeve holds. It
// reports whether no stop of the sleeve's symbol stands any more: false while one is being placed or
// canceled, has triggered, or could not be canceled now. The sale then waits for the next check.
func (e *Engine) clearStop(ctx context.Context, now time.Time, sleeve, symbol string, usdkrw float64) (bool, error) {
	sp := e.stopper()
	if sp == nil {
		return true, nil
	}
	rows, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return false, err
	}
	for i := range rows {
		row := &rows[i]
		if row.Sleeve != sleeve || row.Symbol != symbol {
			continue
		}
		if row.Stage != StageWatching {
			return false, nil
		}
		if gone, err := e.cancelStop(ctx, now, sp, row, usdkrw); err != nil || !gone {
			return false, err
		}
	}
	return true, nil
}

// noteStop keeps why the stop of a sleeve's symbol does not stand ("" when it does or nothing is to
// guard), logging and alerting a new reason once.
func (e *Engine) noteStop(now time.Time, key sleeveSymbol, why string) {
	if e.stopNotes[key] == why {
		return
	}
	if why == "" {
		delete(e.stopNotes, key)
		return
	}
	e.stopNotes[key] = why
	switch why {
	case stopBelow:
		log.Printf("trading: sleeve %s: a holding trades at or below its stop's trigger: no stop stands for it", key.sleeve)
		e.cfg.Alerts.stopBelow(key.sleeve, key.symbol, now)
	case stopNoLimits:
		log.Print("trading: neither market orders nor a price band is set (STOCKS_TRADING_MAX_MARKET_ORDERS, " +
			"STOCKS_TRADING_MAX_PRICE_BAND): no broker stop can be placed")
	}
}

// stopHeld is why a stop of the sleeve's symbol with this trigger cannot be placed now, "" when it can
// (docs/trading.md 15): the engine is halted, the symbol's order window or the broker's hours are
// closed, its quote is no fresh trade or it is suspended, the market checks stop its sells, the broker
// refused the sleeve's stop of it within retryRejected, or it trades at or below the trigger already
// (stopBelow): Toss would refuse such a stop, or watch for the price to come back up to it.
func (e *Engine) stopHeld(ctx context.Context, now time.Time, halt Halt, key sleeveSymbol, q Quote, trigger float64,
	account Limits, refused map[sleeveSymbol]bool) string {
	w, ok := OrderWindow(q.Market, now, account)
	age, fresh := account[LimitQuoteAgeSec]
	switch {
	case halt == HaltHalted:
		return "halted"
	case !ok || !w.Contains(now) || !e.brokerOpen(ctx, q.Market, now):
		return "window"
	case q.At.IsZero() || !(q.Price > 0) || q.Suspended || !fresh || math.Abs(now.Sub(q.At).Seconds()) > age:
		return "quote"
	case e.stops(key.symbol, q.Market, SideSell):
		return "stopped"
	case refused[key]:
		return "refused"
	case q.Price <= trigger:
		return stopBelow
	}
	return ""
}

// keepStops makes the stops at the broker what the holdings call for (docs/trading.md 15), after the
// sleeves decided: each sleeve's holding of whole shares has one stop of those shares at the terms of
// its average price (stopTerms), unless the sleeve has a sale of the symbol in flight. A standing stop
// of other terms, or near its expiry, is canceled and placed anew, but only once its successor can be
// placed at this check (stopHeld); a stop of more shares than the holding, of a holding that is sold,
// of a broker stop that is off, or placed before a split of its symbol, is canceled at once. A stop is written to the ledger before it is
// sent. Nothing is placed while the engine is halted.
func (e *Engine) keepStops(ctx context.Context, now time.Time, mkt market, account Limits) error {
	sp := e.stopper()
	if sp == nil {
		return nil
	}
	rows, err := e.ledger.openStops(ctx, e.name)
	if err != nil || !e.cfg.Stop.On && len(rows) == 0 {
		return err
	}
	// Read again: this check may have found that a stop sold (clearStop).
	books, err := e.books(ctx)
	if err != nil {
		return err
	}
	st, err := e.ledger.State(ctx)
	if err != nil {
		return err
	}
	open, err := e.openIntents(ctx)
	if err != nil {
		return err
	}
	refused, err := e.ledger.stopRefusals(ctx, e.name, now.Add(-retryRejected))
	if err != nil {
		return err
	}
	selling, settling := map[sleeveSymbol]bool{}, map[sleeveSymbol]bool{}
	for _, in := range open {
		if in.Side == SideSell {
			selling[sleeveSymbol{in.Sleeve, in.Symbol}] = true
		}
	}
	standing, held := map[sleeveSymbol]*Stop{}, map[sleeveSymbol]*lot{}
	var keys []sleeveSymbol
	for i := range rows {
		key := sleeveSymbol{rows[i].Sleeve, rows[i].Symbol}
		if rows[i].Stage == StageTriggered {
			settling[key] = true
		} else {
			standing[key] = &rows[i]
		}
		keys = append(keys, key)
	}
	if e.cfg.Stop.On {
		for sleeve, p := range books {
			for symbol, l := range p.lots {
				if key := (sleeveSymbol{sleeve, symbol}); l.qty >= 1 && !selling[key] {
					held[key] = l
					keys = append(keys, key)
				}
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].sleeve < keys[j].sleeve || keys[i].sleeve == keys[j].sleeve && keys[i].symbol < keys[j].symbol
	})
	for key := range e.stopNotes {
		if held[key] == nil {
			delete(e.stopNotes, key)
		}
	}
	var last sleeveSymbol
	for _, key := range keys {
		if key == last || settling[key] {
			continue
		}
		last = key
		row, l := standing[key], held[key]
		if row != nil && row.Stage != StageWatching {
			continue
		}
		if row != nil && row.CreatedAt.Before(e.splits.cut[key.symbol]) {
			// Placed for the shares and price before a split: standing, it could sell at the open.
			if gone, err := e.cancelStop(ctx, now, sp, row, mkt.usdkrw); err != nil || !gone {
				if err != nil {
					return err
				}
				continue
			}
			row = nil
		}
		if l == nil {
			if row != nil {
				if _, err := e.cancelStop(ctx, now, sp, row, mkt.usdkrw); err != nil {
					return err
				}
			}
			continue
		}
		q, ok := mkt.quotes[key.symbol]
		if !ok {
			continue
		}
		qty := math.Floor(l.qty)
		trigger, limit, ok := stopTerms(l.avg(), e.cfg.Stop.Width, q, account)
		if !ok {
			e.noteStop(now, key, stopNoLimits)
			continue
		}
		expire := now.Add(stopLife).In(shared.Seoul).Format(shared.DateLayout)
		if row != nil && row.Quantity == qty && samePrice(row.Trigger, trigger) && samePrice(row.LimitPrice, limit) &&
			row.Expire >= now.Add(stopRenew).In(shared.Seoul).Format(shared.DateLayout) {
			e.noteStop(now, key, "")
			continue
		}
		why := e.stopHeld(ctx, now, st.Halt, key, q, trigger, account, refused)
		if row != nil {
			if why != "" && row.Quantity <= qty {
				continue
			}
			if gone, err := e.cancelStop(ctx, now, sp, row, mkt.usdkrw); err != nil || !gone {
				if err != nil {
					return err
				}
				continue
			}
		}
		if why != "" {
			if why == stopBelow {
				e.noteStop(now, key, why)
			}
			continue
		}
		next := Stop{ClientOrderID: e.newID(), Broker: e.name, Sleeve: key.sleeve, Symbol: key.symbol, Market: q.Market,
			Currency: q.Currency, Quantity: qty, AvgPrice: l.avg(), Width: e.cfg.Stop.Width, Trigger: trigger, LimitPrice: limit,
			Expire: expire, Stage: StagePlacing, CreatedAt: now, UpdatedAt: now}
		if next.ID, err = e.ledger.recordStop(ctx, next); err != nil {
			return err
		}
		if err := e.placeStop(ctx, now, sp, &next); err != nil {
			return err
		}
		if next.Stage == StageWatching {
			e.noteStop(now, key, "")
		}
	}
	return nil
}

// holdReentries sets cooling, the symbols a stop sold within Config.Stop.Reentry: their buys are held
// (Engine.stops), so a sleeve does not buy back at once what its stop just sold.
func (e *Engine) holdReentries(ctx context.Context, now time.Time) error {
	e.cooling = nil
	if e.stopper() == nil || !e.cfg.Stop.On || e.cfg.Stop.Reentry <= 0 {
		return nil
	}
	fired, err := e.ledger.stopsFired(ctx, e.name, now.Add(-e.cfg.Stop.Reentry))
	if err != nil {
		return err
	}
	for symbol := range fired {
		if e.cooling == nil {
			e.cooling = map[string]bool{}
		}
		e.cooling[symbol] = true
	}
	return nil
}

// tellOversold halts and alerts, once, when the bot sold more shares of a symbol than its sleeves held
// (positions.beyond): a stop that came late sold beside the sale made in its place, and the account had shares
// that were none of the bot's. The ledger counts the bot's own as sold and is right; the owner looks at the
// account and resumes. A server that starts tells what was booked since the last such halt or resume. Nothing is
// read before the ledger's first stop.
func (e *Engine) tellOversold(ctx context.Context, now time.Time) error {
	if e.stopper() == nil {
		return nil
	}
	var kept bool
	var told int64
	if err := e.ledger.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM trade_stops WHERE book = ?1 AND broker = ?2),
			coalesce((SELECT max(at) FROM trading_audit WHERE book = ?1 AND (action = 'resume' OR action = 'halt'
				AND json_extract(detail, '$.to.reason') = ?3)), 0)`, e.ledger.book, e.name, TriggerOversold).Scan(&kept, &told); err != nil || !kept {
		return err
	}
	books, err := e.books(ctx)
	if err != nil {
		return err
	}
	over, at := map[string]float64{}, map[string]time.Time{}
	for _, p := range books {
		for symbol, q := range p.beyond {
			over[symbol] += q
			if p.beyondAt[symbol].After(at[symbol]) {
				at[symbol] = p.beyondAt[symbol]
			}
		}
	}
	for symbol, q := range over {
		if e.splits.holds[symbol] != "" {
			continue // counted before a split the ledger does not know yet
		}
		before, seen := e.oversold[symbol]
		if e.oversold[symbol] = q; q <= before || !seen && at[symbol].UnixMilli() <= told {
			continue
		}
		log.Printf("trading: the bot sold more shares of a symbol than it held")
		e.cfg.Alerts.oversold(symbol, q-before, now)
		if err := e.autoHalt(ctx, now, TriggerOversold); err != nil {
			delete(e.oversold, symbol)
			return err
		}
	}
	// The same replay tells which fresh stop fills sold another sleeve's shares but no
	// shares outside the bot. A split in doubt can still change that attribution.
	for id, key := range e.stopFills {
		if e.splits.holds[key.symbol] != "" {
			continue
		}
		if q := books[key.sleeve].covered[id]; q > 0 {
			e.cfg.Alerts.stopSpill(key, q, now)
		}
		delete(e.stopFills, id)
	}
	return nil
}

// stopsDisagree handles err of a step that settles or keeps the stops: errStopMismatch is a mismatch
// with the broker, which halts and reconciles again (nil, or the halt's error); any other error is
// returned.
func (e *Engine) stopsDisagree(ctx context.Context, now time.Time, err error) error {
	if !errors.Is(err, errStopMismatch) {
		return err
	}
	e.reconciled.Store(false)
	e.mismatched(now)
	return e.autoHalt(ctx, now, TriggerMismatch)
}
