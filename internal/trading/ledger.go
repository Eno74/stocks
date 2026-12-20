// Package trading holds the auto-trading ledger (docs/trading.md 8): the saved mode and halt state,
// risk limits, strategy signals, order intents and their events, daily position and profit snapshots,
// and the audit of state changes. It places no orders and calls no broker.
package trading

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Mode is where orders go: nowhere, the in-server paper broker, KIS mock trading or the real account.
type Mode string

const (
	ModeOff   Mode = "off"
	ModePaper Mode = "paper"
	ModeMock  Mode = "mock"
	ModeLive  Mode = "live"
)

// Halt is the emergency stop state (docs/trading.md 6).
type Halt string

const (
	HaltActive   Halt = "active"
	HaltReducing Halt = "reducing" // no new buys, only sells and cancels
	HaltHalted   Halt = "halted"   // no orders
)

// Broker is where an intent's order goes; each mode but off has one.
type Broker string

const (
	BrokerPaper   Broker = "paper"
	BrokerKISMock Broker = "kis-mock"
	BrokerToss    Broker = "toss"
)

// IntentState is the state of an order intent.
type IntentState string

const (
	StateSubmitting      IntentState = "submitting"
	StateAccepted        IntentState = "accepted"
	StatePartiallyFilled IntentState = "partially_filled"
	StateFilled          IntentState = "filled"
	StateCanceled        IntentState = "canceled"
	StateRejected        IntentState = "rejected"
	StateUnknown         IntentState = "unknown"
	StateStuck           IntentState = "stuck"
)

// Final states never change again.
func (s IntentState) Final() bool {
	return s == StateFilled || s == StateCanceled || s == StateRejected
}

// inFlight lists the states of trade_intents_in_flight: one such intent per broker and symbol.
const inFlight = `('submitting', 'accepted', 'partially_filled', 'unknown', 'stuck')`

// EventKind is what happened to an intent.
type EventKind string

const (
	EventSent            EventKind = "sent"
	EventAccepted        EventKind = "accepted"
	EventPartiallyFilled EventKind = "partially_filled"
	EventFilled          EventKind = "filled"
	EventRejected        EventKind = "rejected"
	EventCanceled        EventKind = "canceled"
	EventUnknown         EventKind = "unknown"
	EventStuck           EventKind = "stuck"
	EventReconciled      EventKind = "reconciled" // a check against the broker that changed nothing
)

// ActorKind is who changed the trading state or limits.
type ActorKind string

const (
	ActorWeb     ActorKind = "web"
	ActorDiscord ActorKind = "discord"
	ActorAuto    ActorKind = "auto"
)

// AuditAction is the kind of change an audit row records.
type AuditAction string

const (
	AuditMode    AuditAction = "mode"
	AuditLimit   AuditAction = "limit"
	AuditHalt    AuditAction = "halt"
	AuditReduce  AuditAction = "reduce"
	AuditResume  AuditAction = "resume"
	AuditRelease AuditAction = "release" // a stuck symbol cleared by the owner
)

// TargetKind is the unit of a signal's target.
type TargetKind string

const (
	TargetQuantity TargetKind = "quantity" // shares
	TargetWeight   TargetKind = "weight"   // fraction of the trading capital, 0..1
)

const (
	SideBuy  = "buy"
	SideSell = "sell"

	OrderLimit  = "limit"
	OrderMarket = "market"
)

var (
	// ErrInFlight refuses an intent while its broker and symbol have one in flight.
	ErrInFlight = errors.New("trading: an intent for this symbol is in flight")
	// ErrTransition refuses an event that does not follow from its intent's state.
	ErrTransition = errors.New("trading: event does not follow the intent's state")
	// ErrEvent refuses an event whose fills or broker order id contradict its intent.
	ErrEvent = errors.New("trading: event contradicts its intent")
)

// Ledger reads and writes the trading tables of the stocks database.
type Ledger struct{ db *sql.DB }

func NewLedger(db *sql.DB) *Ledger { return &Ledger{db: db} }

// State is the saved trading state.
type State struct {
	Mode      Mode
	Halt      Halt
	Reason    string
	ChangedAt time.Time // zero without a saved state
	ChangedBy ActorKind // "" without a saved state
}

// Actor is who made a change. UserID and Session are set for ActorWeb only.
type Actor struct {
	Kind    ActorKind
	UserID  int64
	Session []byte // SessionRef of the signed-in session
}

// SessionRef is what the audit keeps of a session: the SHA-256 of its token hash (sessions.token_hash).
func SessionRef(tokenHash []byte) []byte {
	sum := sha256.Sum256(tokenHash)
	return sum[:]
}

// AuditEntry is one trading_audit row.
type AuditEntry struct {
	ID     int64
	At     time.Time
	Actor  Actor
	Action AuditAction
	Detail json.RawMessage
}

// Limit is one tightened risk limit.
type Limit struct {
	Key       string
	Value     float64
	ChangedAt time.Time
}

// Signal is one target a strategy run produced.
type Signal struct {
	ID         int64
	Strategy   string
	Version    int
	Mode       Mode
	AsOf       time.Time
	Symbol     string
	TargetKind TargetKind
	Target     float64
	Evidence   json.RawMessage
	CreatedAt  time.Time
}

// Intent is one order the executor decided.
type Intent struct {
	ID             int64
	ClientOrderID  string
	SignalID       int64 // 0: none
	Broker         Broker
	Mode           Mode
	Symbol         string
	Market         string // "KR" or "US"
	Currency       string // "KRW" or "USD"
	Side           string // SideBuy or SideSell
	OrderType      string // OrderLimit or OrderMarket
	Quantity       float64
	LimitPrice     float64 // 0 for a market order
	ExpectedAmount float64
	RiskPassed     bool
	Risk           json.RawMessage
	State          IntentState
	BrokerOrderID  string // "" until known
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// OrderEvent is one thing that happened to an intent.
type OrderEvent struct {
	ID       int64
	IntentID int64
	At       time.Time
	Kind     EventKind
	// FilledQuantity and AvgPrice are the intent's cumulative fills as of the event; 0 when it reports none.
	FilledQuantity float64
	AvgPrice       float64
	BrokerOrderID  string
	RequestID      string
	ErrorCode      string
}

// Position is one symbol of a daily holdings snapshot.
type Position struct {
	Date     string
	Broker   Broker
	Symbol   string
	Currency string
	Quantity float64
	AvgPrice float64
	Close    float64
}

// DailyPnL is one day's profit and loss of a broker in one currency.
type DailyPnL struct {
	Date       string
	Broker     Broker
	Currency   string
	Realized   float64
	Unrealized float64
	Fees       float64
	Taxes      float64
	Capital    float64
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// State reads the saved trading state: mode off and halted when none was saved.
func (l *Ledger) State(ctx context.Context) (State, error) { return stateOf(ctx, l.db) }

func stateOf(ctx context.Context, db rowQueryer) (State, error) {
	st := State{Mode: ModeOff, Halt: HaltHalted}
	var at int64
	err := db.QueryRowContext(ctx, `SELECT mode, halt, reason, changed_at, changed_by FROM trading_state WHERE id = 1`).
		Scan(&st.Mode, &st.Halt, &st.Reason, &at, &st.ChangedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return State{}, err
	}
	st.ChangedAt = time.UnixMilli(at)
	return st, nil
}

type stateDetail struct {
	Mode   Mode   `json:"mode"`
	Halt   Halt   `json:"halt"`
	Reason string `json:"reason"`
}

// SetState saves next's mode, halt and reason as changed by actor at at, and appends its audit row
// ({"from": …, "to": …}) in the same transaction.
func (l *Ledger) SetState(ctx context.Context, next State, actor Actor, action AuditAction, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prev, err := stateOf(ctx, tx)
	if err != nil {
		return err
	}
	if err := writeState(ctx, tx, prev, next, actor, action, at); err != nil {
		return err
	}
	return tx.Commit()
}

// writeState saves next over prev and appends the audit row of the change, inside tx.
func writeState(ctx context.Context, tx *sql.Tx, prev, next State, actor Actor, action AuditAction, at time.Time) error {
	detail, err := json.Marshal(struct {
		From stateDetail `json:"from"`
		To   stateDetail `json:"to"`
	}{stateDetail{prev.Mode, prev.Halt, prev.Reason}, stateDetail{next.Mode, next.Halt, next.Reason}})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_state (id, mode, halt, reason, changed_at, changed_by)
		VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET mode = excluded.mode, halt = excluded.halt, reason = excluded.reason,
			changed_at = excluded.changed_at, changed_by = excluded.changed_by`,
		next.Mode, next.Halt, next.Reason, at.UnixMilli(), actor.Kind); err != nil {
		return err
	}
	_, err = appendAudit(ctx, tx, AuditEntry{At: at, Actor: actor, Action: action, Detail: detail})
	return err
}

// Limits reads the tightened risk limits by key.
func (l *Ledger) Limits(ctx context.Context) ([]Limit, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT key, value, changed_at FROM trading_limits ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Limit
	for rows.Next() {
		var lim Limit
		var at int64
		if err := rows.Scan(&lim.Key, &lim.Value, &at); err != nil {
			return nil, err
		}
		lim.ChangedAt = time.UnixMilli(at)
		out = append(out, lim)
	}
	return out, rows.Err()
}

// SetLimit saves one limit as changed by actor at at, and appends its audit row
// ({"key": …, "from": previous value or null, "to": …}) in the same transaction. The caller keeps the
// value within its STOCKS_TRADING_MAX_* cap.
func (l *Ledger) SetLimit(ctx context.Context, key string, value float64, actor Actor, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev *float64
	if err := tx.QueryRowContext(ctx, `SELECT value FROM trading_limits WHERE key = ?`, key).Scan(&prev); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	detail, err := json.Marshal(struct {
		Key  string   `json:"key"`
		From *float64 `json:"from"`
		To   float64  `json:"to"`
	}{key, prev, value})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_limits (key, value, changed_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, changed_at = excluded.changed_at`,
		key, value, at.UnixMilli()); err != nil {
		return err
	}
	if _, err := appendAudit(ctx, tx, AuditEntry{At: at, Actor: actor, Action: AuditLimit, Detail: detail}); err != nil {
		return err
	}
	return tx.Commit()
}

// AppendAudit records a change SetState and SetLimit do not cover (AuditRelease) and returns its id.
func (l *Ledger) AppendAudit(ctx context.Context, e AuditEntry) (int64, error) {
	return appendAudit(ctx, l.db, e)
}

func appendAudit(ctx context.Context, db execer, e AuditEntry) (int64, error) {
	var uid sql.NullInt64
	var session []byte
	if e.Actor.Kind == ActorWeb {
		uid = sql.NullInt64{Int64: e.Actor.UserID, Valid: true}
		session = e.Actor.Session
	}
	res, err := db.ExecContext(ctx, `INSERT INTO trading_audit (at, actor, action, user_id, session, detail) VALUES (?, ?, ?, ?, ?, ?)`,
		e.At.UnixMilli(), e.Actor.Kind, e.Action, uid, session, string(e.Detail))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Audit reads the newest n audit rows, newest first.
func (l *Ledger) Audit(ctx context.Context, n int) ([]AuditEntry, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, at, actor, action, user_id, session, detail
		FROM trading_audit ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at int64
		var uid sql.NullInt64
		var detail []byte
		if err := rows.Scan(&e.ID, &at, &e.Actor.Kind, &e.Action, &uid, &e.Actor.Session, &detail); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		e.Actor.UserID = uid.Int64
		e.Detail = detail
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecordSignal appends a signal and returns its id.
func (l *Ledger) RecordSignal(ctx context.Context, s Signal) (int64, error) {
	res, err := l.db.ExecContext(ctx, `INSERT INTO trade_signals (strategy, version, mode, as_of, symbol, target_kind, target, evidence, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Strategy, s.Version, s.Mode, s.AsOf.UnixMilli(), s.Symbol, s.TargetKind, s.Target, string(s.Evidence), s.CreatedAt.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Signals reads the signals created in [from, to), oldest first.
func (l *Ledger) Signals(ctx context.Context, from, to time.Time) ([]Signal, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, strategy, version, mode, as_of, symbol, target_kind, target, evidence, created_at
		FROM trade_signals WHERE created_at >= ? AND created_at < ? ORDER BY created_at, id`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		var s Signal
		var asOf, created int64
		var evidence []byte
		if err := rows.Scan(&s.ID, &s.Strategy, &s.Version, &s.Mode, &asOf, &s.Symbol, &s.TargetKind, &s.Target, &evidence, &created); err != nil {
			return nil, err
		}
		s.AsOf, s.CreatedAt, s.Evidence = time.UnixMilli(asOf), time.UnixMilli(created), evidence
		out = append(out, s)
	}
	return out, rows.Err()
}

// RecordIntent writes an intent before anything is sent and returns its id. Its state is submitting
// when the risk check passed and rejected (never sent) when it failed; State, BrokerOrderID and
// UpdatedAt are not read. A passed intent while its broker and symbol have one in flight is ErrInFlight.
func (l *Ledger) RecordIntent(ctx context.Context, in Intent) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	state := StateRejected
	if in.RiskPassed {
		state = StateSubmitting
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM trade_intents WHERE broker = ? AND symbol = ? AND state IN `+inFlight,
			in.Broker, in.Symbol).Scan(&n); err != nil {
			return 0, err
		}
		if n > 0 {
			return 0, ErrInFlight
		}
	}
	signal := sql.NullInt64{Int64: in.SignalID, Valid: in.SignalID != 0}
	limit := sql.NullFloat64{Float64: in.LimitPrice, Valid: in.LimitPrice != 0}
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_intents (client_order_id, signal_id, broker, mode, symbol, market, currency,
			side, order_type, quantity, limit_price, expected_amount, risk_passed, risk, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ClientOrderID, signal, in.Broker, in.Mode, in.Symbol, in.Market, in.Currency, in.Side, in.OrderType,
		in.Quantity, limit, in.ExpectedAmount, in.RiskPassed, string(in.Risk), state, in.CreatedAt.UnixMilli(), in.CreatedAt.UnixMilli())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

const intentColumns = `id, client_order_id, signal_id, broker, mode, symbol, market, currency, side, order_type, quantity,
	limit_price, expected_amount, risk_passed, risk, state, broker_order_id, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanIntent(row scanner) (Intent, error) {
	var in Intent
	var signal sql.NullInt64
	var limit sql.NullFloat64
	var risk []byte
	var brokerOrderID sql.NullString
	var created, updated int64
	if err := row.Scan(&in.ID, &in.ClientOrderID, &signal, &in.Broker, &in.Mode, &in.Symbol, &in.Market, &in.Currency,
		&in.Side, &in.OrderType, &in.Quantity, &limit, &in.ExpectedAmount, &in.RiskPassed, &risk, &in.State,
		&brokerOrderID, &created, &updated); err != nil {
		return Intent{}, err
	}
	in.SignalID, in.LimitPrice, in.Risk, in.BrokerOrderID = signal.Int64, limit.Float64, risk, brokerOrderID.String
	in.CreatedAt, in.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return in, nil
}

func (l *Ledger) intents(ctx context.Context, where string, args ...any) ([]Intent, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+intentColumns+` FROM trade_intents WHERE `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Intent
	for rows.Next() {
		in, err := scanIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// Intent reads one intent; sql.ErrNoRows when there is none.
func (l *Ledger) Intent(ctx context.Context, id int64) (Intent, error) {
	return scanIntent(l.db.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM trade_intents WHERE id = ?`, id))
}

// Intents reads the intents created in [from, to), oldest first.
func (l *Ledger) Intents(ctx context.Context, from, to time.Time) ([]Intent, error) {
	return l.intents(ctx, `created_at >= ? AND created_at < ?`, from.UnixMilli(), to.UnixMilli())
}

// OpenIntents reads the intents in flight (submitting, accepted, partially filled, unknown or stuck),
// the ones a restart reconciles first.
func (l *Ledger) OpenIntents(ctx context.Context) ([]Intent, error) {
	return l.intents(ctx, `state IN `+inFlight)
}

// nextState is the state an event of kind k leaves an intent in, and whether k may follow from.
func nextState(from IntentState, k EventKind) (IntentState, bool) {
	if k == EventReconciled {
		return from, true
	}
	if from.Final() {
		return from, false
	}
	switch k {
	case EventSent:
		return from, from == StateSubmitting || from == StateUnknown
	case EventUnknown:
		return StateUnknown, from == StateSubmitting || from == StateUnknown
	case EventAccepted, EventRejected:
		// Fills already happened: the order was accepted and cannot be rejected any more.
		return IntentState(k), from != StatePartiallyFilled
	case EventPartiallyFilled, EventFilled, EventCanceled, EventStuck:
		return IntentState(k), true
	}
	return from, false
}

// AppendEvent appends an event to its intent and moves the intent to the state the event leaves, in one
// transaction, and returns the event's id. An event that does not follow the intent's state is
// ErrTransition; cumulative fills that shrink, exceed the intent's quantity, or do not match a
// partially_filled or filled event, and a broker order id other than the intent's, are ErrEvent.
func (l *Ledger) AppendEvent(ctx context.Context, e OrderEvent) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var state IntentState
	var quantity, filled float64
	var brokerOrderID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT state, quantity, broker_order_id,
			(SELECT coalesce(max(filled_quantity), 0) FROM trade_order_events WHERE intent_id = i.id)
		FROM trade_intents i WHERE id = ?`, e.IntentID).Scan(&state, &quantity, &brokerOrderID, &filled); err != nil {
		return 0, err
	}
	next, ok := nextState(state, e.Kind)
	if !ok {
		return 0, fmt.Errorf("%w: %s after %s", ErrTransition, e.Kind, state)
	}
	if e.FilledQuantity != 0 && (e.FilledQuantity < filled || e.FilledQuantity > quantity) ||
		e.Kind == EventFilled && e.FilledQuantity != quantity ||
		e.Kind == EventPartiallyFilled && (e.FilledQuantity == 0 || e.FilledQuantity >= quantity) {
		return 0, fmt.Errorf("%w: fills %g of %g after %g", ErrEvent, e.FilledQuantity, quantity, filled)
	}
	if e.BrokerOrderID != "" && brokerOrderID.Valid && e.BrokerOrderID != brokerOrderID.String {
		return 0, fmt.Errorf("%w: another broker order id", ErrEvent)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_order_events (intent_id, at, kind, filled_quantity, avg_price, broker_order_id, request_id, error_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.IntentID, e.At.UnixMilli(), e.Kind, sql.NullFloat64{Float64: e.FilledQuantity, Valid: e.FilledQuantity != 0},
		sql.NullFloat64{Float64: e.AvgPrice, Valid: e.AvgPrice != 0}, nullString(e.BrokerOrderID), nullString(e.RequestID), nullString(e.ErrorCode))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if !state.Final() {
		if _, err := tx.ExecContext(ctx, `UPDATE trade_intents SET state = ?, updated_at = ?, broker_order_id = coalesce(broker_order_id, ?)
			WHERE id = ?`, next, e.At.UnixMilli(), nullString(e.BrokerOrderID), e.IntentID); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// Events reads the events of one intent in order.
func (l *Ledger) Events(ctx context.Context, intentID int64) ([]OrderEvent, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, intent_id, at, kind, filled_quantity, avg_price, broker_order_id, request_id, error_code
		FROM trade_order_events WHERE intent_id = ? ORDER BY id`, intentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrderEvent
	for rows.Next() {
		var e OrderEvent
		var at int64
		var filled, price sql.NullFloat64
		var brokerOrderID, requestID, errorCode sql.NullString
		if err := rows.Scan(&e.ID, &e.IntentID, &at, &e.Kind, &filled, &price, &brokerOrderID, &requestID, &errorCode); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		e.FilledQuantity, e.AvgPrice = filled.Float64, price.Float64
		e.BrokerOrderID, e.RequestID, e.ErrorCode = brokerOrderID.String, requestID.String, errorCode.String
		out = append(out, e)
	}
	return out, rows.Err()
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// RecordPositions replaces the holdings snapshot of one market-local trading day, broker and currency
// with ps, whose Date, Broker and Currency must be those.
func (l *Ledger) RecordPositions(ctx context.Context, date string, broker Broker, currency string, ps []Position) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM trade_positions_daily WHERE date = ? AND broker = ? AND currency = ?`,
		date, broker, currency); err != nil {
		return err
	}
	for _, p := range ps {
		if p.Date != date || p.Broker != broker || p.Currency != currency {
			return fmt.Errorf("trading: position %s is not of %s %s %s", p.Symbol, date, broker, currency)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO trade_positions_daily (date, broker, symbol, currency, quantity, avg_price, close)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, p.Date, p.Broker, p.Symbol, p.Currency, p.Quantity, p.AvgPrice, p.Close); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Positions reads one broker's holdings snapshot of a day, by symbol.
func (l *Ledger) Positions(ctx context.Context, date string, broker Broker) ([]Position, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT date, broker, symbol, currency, quantity, avg_price, close
		FROM trade_positions_daily WHERE date = ? AND broker = ? ORDER BY symbol`, date, broker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Position
	for rows.Next() {
		var p Position
		if err := rows.Scan(&p.Date, &p.Broker, &p.Symbol, &p.Currency, &p.Quantity, &p.AvgPrice, &p.Close); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RecordPnL writes one day's profit and loss, replacing an earlier computation of the same day.
func (l *Ledger) RecordPnL(ctx context.Context, p DailyPnL) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO trade_pnl_daily (date, broker, currency, realized, unrealized, fees, taxes, capital)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (date, broker, currency) DO UPDATE SET realized = excluded.realized, unrealized = excluded.unrealized,
			fees = excluded.fees, taxes = excluded.taxes, capital = excluded.capital`,
		p.Date, p.Broker, p.Currency, p.Realized, p.Unrealized, p.Fees, p.Taxes, p.Capital)
	return err
}

// PnL reads one broker's daily profit and loss from date from to date to (inclusive), oldest first.
func (l *Ledger) PnL(ctx context.Context, broker Broker, from, to string) ([]DailyPnL, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT date, broker, currency, realized, unrealized, fees, taxes, capital
		FROM trade_pnl_daily WHERE broker = ? AND date >= ? AND date <= ? ORDER BY date, currency`, broker, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyPnL
	for rows.Next() {
		var p DailyPnL
		if err := rows.Scan(&p.Date, &p.Broker, &p.Currency, &p.Realized, &p.Unrealized, &p.Fees, &p.Taxes, &p.Capital); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
