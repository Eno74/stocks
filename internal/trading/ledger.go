// Package trading is the auto-trading engine (docs/trading.md): the ledger (the saved mode and halt
// state, risk limits, strategy signals, order intents and their events, daily position and profit
// snapshots, and the audit of state changes), the risk check, the halt state machine, the order
// sessions, the strategy interface, the paper broker and the engine loop. It reads market data through
// the Toss market-data capability only and sends no order to a real broker.
package trading

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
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
	AuditMode   AuditAction = "mode"
	AuditLimit  AuditAction = "limit"
	AuditHalt   AuditAction = "halt"
	AuditReduce AuditAction = "reduce"
	AuditResume AuditAction = "resume"
	// AuditRelease is a stuck symbol cleared, or a sale made in the app booked, by the owner, or a doubt
	// whether a symbol split ended by the bot (doubts.go: ActorAuto, by "bot" in the detail).
	AuditRelease AuditAction = "release"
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

// BookID names a paper book (docs/trading.md 14): BookA runs the rules in use, BookB a trial
// configuration beside it on the same inputs. Every ledger row names its book and a Ledger reads and
// writes one book's rows only.
type BookID string

const (
	BookA BookID = "A"
	BookB BookID = "B"
)

// Ledger reads and writes one book's rows of the trading tables of the stocks database.
type Ledger struct {
	db   *sql.DB
	book BookID
	// since is when the round a running book is in began (rounds.go; Unix ms, 0: the book's beginning):
	// the ledger reads the signals, intents, fills, distributions, daily rows and audit from it on.
	since atomic.Int64
}

// NewLedger is the ledger of book A, the only book of a database without a trial.
func NewLedger(db *sql.DB) *Ledger { return NewBookLedger(db, BookA) }

// NewBookLedger is the ledger of book.
func NewBookLedger(db *sql.DB, book BookID) *Ledger { return &Ledger{db: db, book: book} }

// Book is the book l reads and writes.
func (l *Ledger) Book() BookID { return l.book }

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
	Session []byte // IdentityRef of the web identity (trading_audit.session)
}

// IdentityRef is what the audit keeps of the web identity a change came from: the SHA-256 of its
// tailnet login. Rows from before the tailnet (the Google sign-in) hold the SHA-256 of their session's
// token hash instead.
func IdentityRef(login string) []byte {
	sum := sha256.Sum256([]byte("tailnet login\n" + login))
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

// Limit is one risk limit the owner set, for the whole account (Sleeve "") or one sleeve.
type Limit struct {
	Sleeve    string    `json:"sleeve,omitempty"`
	Key       string    `json:"key"`
	Value     float64   `json:"value"`
	ChangedAt time.Time `json:"changedAt"`
}

// Signal is one target a sleeve's strategy run produced.
type Signal struct {
	ID         int64
	Sleeve     string
	Strategy   string
	Version    int
	Mode       Mode
	AsOf       time.Time
	Symbol     string
	TargetKind TargetKind
	Target     float64
	Evidence   json.RawMessage
	CreatedAt  time.Time
	// Note is what the engine saw around the order it made of the target (SignalNote JSON), nil for
	// none: a signal of a backtest or written before notes were kept.
	Note json.RawMessage
}

// SignalNote is what the engine saw around the order it made of a signal's target, kept with the
// signal so the chart can tell why a fill happened after the decision ledger is pruned: Rest is the
// strategy's reason to hold still in whole or part that check (a veto of other picks, the credit rule),
// Held the sleeve's shares, Want the shares the target asks, Shares those after the adjustment of new
// buys, Order the order's shares before the risk check (cut to the order amount limit), and Multiplier
// and Source the adjustment when it cut new buys.
type SignalNote struct {
	Rest       string  `json:"rest,omitempty"`
	Held       float64 `json:"held"`
	Want       float64 `json:"want"`
	Shares     float64 `json:"shares"`
	Order      float64 `json:"order"`
	Multiplier float64 `json:"multiplier,omitempty"`
	Source     string  `json:"source,omitempty"`
	// Reprice is how many orders before it the day left unfilled, which it takes the place of, and First
	// the limit price of the first of them (reprice.go).
	Reprice int     `json:"reprice,omitempty"`
	First   float64 `json:"first,omitempty"`
}

// Intent is one order the executor decided for a sleeve.
type Intent struct {
	ID             int64
	ClientOrderID  string
	Sleeve         string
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

// OrderEvent is one thing that happened to an intent. Sleeve is the intent's: AppendEvent writes it and
// ignores the field.
type OrderEvent struct {
	ID       int64
	IntentID int64
	Sleeve   string
	At       time.Time
	Kind     EventKind
	// FilledQuantity and AvgPrice are the intent's cumulative fills as of the event; 0 when it reports
	// none. FX is the won per unit of the intent's currency its fills are booked at (1 for KRW), 0 with
	// no fills.
	FilledQuantity float64
	AvgPrice       float64
	FX             float64
	BrokerOrderID  string
	RequestID      string
	ErrorCode      string
}

// Position is one symbol of a sleeve's holdings at the end of a trading day: AvgPrice and Close in its
// currency, Cost in won and FX the won per unit of the currency at Close.
type Position struct {
	Date     string
	Broker   Broker
	Sleeve   string
	Symbol   string
	Currency string
	Quantity float64
	AvgPrice float64
	Cost     float64
	Close    float64
	FX       float64
}

// DailyPnL is one trading day's profit and loss of a sleeve at a broker, in won.
type DailyPnL struct {
	Date       string
	Broker     Broker
	Sleeve     string
	Realized   float64
	Unrealized float64
	Fees       float64
	Taxes      float64
	Capital    float64
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// started is when the trading state was first saved (its first mode audit row), zero when it never was.
func (l *Ledger) started(ctx context.Context) (time.Time, error) {
	var at sql.NullInt64
	if err := l.db.QueryRowContext(ctx, `SELECT MIN(at) FROM trading_audit WHERE book = ? AND action = ? AND at >= ?`, l.book, AuditMode,
		l.since.Load()).Scan(&at); err != nil {
		return time.Time{}, err
	}
	if !at.Valid {
		return time.Time{}, nil
	}
	return time.UnixMilli(at.Int64), nil
}

// State reads the saved trading state: mode off and halted when none was saved.
func (l *Ledger) State(ctx context.Context) (State, error) { return stateOf(ctx, l.db, l.book) }

func stateOf(ctx context.Context, db rowQueryer, book BookID) (State, error) {
	st := State{Mode: ModeOff, Halt: HaltHalted}
	var at int64
	err := db.QueryRowContext(ctx, `SELECT mode, halt, reason, changed_at, changed_by FROM trading_state WHERE book = ?`, book).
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
	prev, err := stateOf(ctx, tx, l.book)
	if err != nil {
		return err
	}
	if err := writeState(ctx, tx, l.book, prev, next, actor, action, at); err != nil {
		return err
	}
	return tx.Commit()
}

// allowLive saves the mode live, halted, as changed by actor at at with its mode audit row: the web
// half of the live lock (Engine.AllowLive). A saved mode already live stays as it is. It returns the
// state after and whether it changed.
func (l *Ledger) allowLive(ctx context.Context, actor Actor, reason string, at time.Time) (State, bool, error) {
	return l.setMode(ctx, func(prev State) (State, bool) {
		return State{Mode: ModeLive, Halt: HaltHalted, Reason: reason, ChangedAt: at, ChangedBy: actor.Kind}, prev.Mode != ModeLive
	}, actor, at)
}

// RevokeLive takes a saved live mode back to paper, halted (auto, a mode audit row): a process that
// does not start in live mode calls it, so every start in live mode after it needs the owner's
// AllowLive again. It reports whether the saved mode was live.
func (l *Ledger) RevokeLive(ctx context.Context, at time.Time) (bool, error) {
	actor := Actor{Kind: ActorAuto}
	_, changed, err := l.setMode(ctx, func(prev State) (State, bool) {
		return State{Mode: ModePaper, Halt: HaltHalted, Reason: "STOCKS_TRADING_MODE", ChangedAt: at, ChangedBy: actor.Kind}, prev.Mode == ModeLive
	}, actor, at)
	return changed, err
}

// setMode saves what next makes of the saved state when it says so, with a mode audit row, in one
// transaction.
func (l *Ledger) setMode(ctx context.Context, next func(State) (State, bool), actor Actor, at time.Time) (State, bool, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, false, err
	}
	defer tx.Rollback()
	prev, err := stateOf(ctx, tx, l.book)
	if err != nil {
		return State{}, false, err
	}
	st, change := next(prev)
	if !change {
		return prev, false, nil
	}
	if err := writeState(ctx, tx, l.book, prev, st, actor, AuditMode, at); err != nil {
		return State{}, false, err
	}
	return st, true, tx.Commit()
}

// writeState saves book's state next over prev and appends the audit row of the change, inside tx.
func writeState(ctx context.Context, tx *sql.Tx, book BookID, prev, next State, actor Actor, action AuditAction, at time.Time) error {
	// A resume and a stuck event can share a millisecond. Record their order under the same
	// transaction as the resume, so a restart can honor it without reviving an earlier resume.
	var through *int64
	if next.Mode == ModeLive && actor.Kind == ActorWeb && action == AuditResume {
		var last int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM trade_order_events WHERE book = ?`, book).Scan(&last); err != nil {
			return err
		}
		through = &last
	}
	detail, err := json.Marshal(struct {
		From         stateDetail `json:"from"`
		To           stateDetail `json:"to"`
		ThroughEvent *int64      `json:"throughEvent,omitempty"`
	}{stateDetail{prev.Mode, prev.Halt, prev.Reason}, stateDetail{next.Mode, next.Halt, next.Reason}, through})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_state (book, mode, halt, reason, changed_at, changed_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (book) DO UPDATE SET mode = excluded.mode, halt = excluded.halt, reason = excluded.reason,
			changed_at = excluded.changed_at, changed_by = excluded.changed_by`,
		book, next.Mode, next.Halt, next.Reason, at.UnixMilli(), actor.Kind); err != nil {
		return err
	}
	_, err = appendAudit(ctx, tx, book, AuditEntry{At: at, Actor: actor, Action: action, Detail: detail})
	return err
}

// Limits reads the risk limits the owner set, the account's first, by sleeve and key.
func (l *Ledger) Limits(ctx context.Context) ([]Limit, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT sleeve, key, value, changed_at FROM trading_limits WHERE book = ?
		ORDER BY sleeve, key`, l.book)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Limit
	for rows.Next() {
		var lim Limit
		var at int64
		if err := rows.Scan(&lim.Sleeve, &lim.Key, &lim.Value, &at); err != nil {
			return nil, err
		}
		lim.ChangedAt = time.UnixMilli(at)
		out = append(out, lim)
	}
	return out, rows.Err()
}

// SetLimit saves one limit of the account (sleeve "") or a sleeve as changed by actor at at, and
// appends its audit row ({"sleeve": … (a sleeve's only), "key": …, "from": previous value or null,
// "to": …}) in the same transaction. The caller checks the value (CheckLimit).
func (l *Ledger) SetLimit(ctx context.Context, sleeve, key string, value float64, actor Actor, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev *float64
	if err := tx.QueryRowContext(ctx, `SELECT value FROM trading_limits WHERE book = ? AND sleeve = ? AND key = ?`,
		l.book, sleeve, key).Scan(&prev); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	detail, err := json.Marshal(struct {
		Sleeve string   `json:"sleeve,omitempty"`
		Key    string   `json:"key"`
		From   *float64 `json:"from"`
		To     float64  `json:"to"`
	}{sleeve, key, prev, value})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_limits (book, sleeve, key, value, changed_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (book, sleeve, key) DO UPDATE SET value = excluded.value, changed_at = excluded.changed_at`,
		l.book, sleeve, key, value, at.UnixMilli()); err != nil {
		return err
	}
	if _, err := appendAudit(ctx, tx, l.book, AuditEntry{At: at, Actor: actor, Action: AuditLimit, Detail: detail}); err != nil {
		return err
	}
	return tx.Commit()
}

func appendAudit(ctx context.Context, db execer, book BookID, e AuditEntry) (int64, error) {
	var uid sql.NullInt64
	var session []byte
	if e.Actor.Kind == ActorWeb {
		uid = sql.NullInt64{Int64: e.Actor.UserID, Valid: true}
		session = e.Actor.Session
	}
	res, err := db.ExecContext(ctx, `INSERT INTO trading_audit (at, actor, action, user_id, session, detail, book)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, e.At.UnixMilli(), e.Actor.Kind, e.Action, uid, session, string(e.Detail), book)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Audit reads the newest n audit rows, newest first.
func (l *Ledger) Audit(ctx context.Context, n int) ([]AuditEntry, error) {
	return l.audit(ctx, `ORDER BY id DESC LIMIT ?`, n)
}

// AuditBetween reads the audit rows written in [from, to), newest first.
func (l *Ledger) AuditBetween(ctx context.Context, from, to time.Time) ([]AuditEntry, error) {
	return l.audit(ctx, `AND at >= ? AND at < ? ORDER BY id DESC`, from.UnixMilli(), to.UnixMilli())
}

func (l *Ledger) audit(ctx context.Context, tail string, args ...any) ([]AuditEntry, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, at, actor, action, user_id, session, detail FROM trading_audit
		WHERE book = ? AND at >= ? `+tail, append([]any{l.book, l.since.Load()}, args...)...)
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
	var note sql.NullString
	if len(s.Note) > 0 {
		note = sql.NullString{String: string(s.Note), Valid: true}
	}
	res, err := l.db.ExecContext(ctx, `INSERT INTO trade_signals (sleeve, strategy, version, mode, as_of, symbol, target_kind, target,
			evidence, created_at, book, note)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Sleeve, s.Strategy, s.Version, s.Mode, s.AsOf.UnixMilli(), s.Symbol, s.TargetKind, s.Target, string(s.Evidence),
		s.CreatedAt.UnixMilli(), l.book, note)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Signals reads the signals created in [from, to), oldest first.
func (l *Ledger) Signals(ctx context.Context, from, to time.Time) ([]Signal, error) {
	return l.signals(ctx, `created_at >= ? AND created_at < ? ORDER BY created_at, id`, from.UnixMilli(), to.UnixMilli())
}

// signals reads the signals of l's book that match where (after "WHERE book = ? AND ").
func (l *Ledger) signals(ctx context.Context, where string, args ...any) ([]Signal, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, sleeve, strategy, version, mode, as_of, symbol, target_kind, target, evidence,
		created_at, note FROM trade_signals WHERE book = ? AND created_at >= ? AND `+where, append([]any{l.book, l.since.Load()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		var s Signal
		var asOf, created int64
		var evidence []byte
		var note sql.NullString
		if err := rows.Scan(&s.ID, &s.Sleeve, &s.Strategy, &s.Version, &s.Mode, &asOf, &s.Symbol, &s.TargetKind, &s.Target,
			&evidence, &created, &note); err != nil {
			return nil, err
		}
		s.AsOf, s.CreatedAt, s.Evidence = time.UnixMilli(asOf), time.UnixMilli(created), evidence
		if note.Valid {
			s.Note = json.RawMessage(note.String)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RecordIntent writes an intent before anything is sent and returns its id. Its state is submitting
// when the risk check passed and rejected (never sent) when it failed; State, BrokerOrderID and
// UpdatedAt are not read. A passed intent while its broker and symbol have one in flight, of any sleeve,
// is ErrInFlight.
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
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM trade_intents WHERE book = ? AND broker = ? AND symbol = ?
			AND state IN `+inFlight, l.book, in.Broker, in.Symbol).Scan(&n); err != nil {
			return 0, err
		}
		if n > 0 {
			return 0, ErrInFlight
		}
	}
	signal := sql.NullInt64{Int64: in.SignalID, Valid: in.SignalID != 0}
	limit := sql.NullFloat64{Float64: in.LimitPrice, Valid: in.LimitPrice != 0}
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_intents (client_order_id, sleeve, signal_id, broker, mode, symbol, market,
			currency, side, order_type, quantity, limit_price, expected_amount, risk_passed, risk, state, created_at, updated_at,
			book)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ClientOrderID, in.Sleeve, signal, in.Broker, in.Mode, in.Symbol, in.Market, in.Currency, in.Side, in.OrderType,
		in.Quantity, limit, in.ExpectedAmount, in.RiskPassed, string(in.Risk), state, in.CreatedAt.UnixMilli(), in.CreatedAt.UnixMilli(),
		l.book)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

const intentColumns = `id, client_order_id, sleeve, signal_id, broker, mode, symbol, market, currency, side, order_type,
	quantity, limit_price, expected_amount, risk_passed, risk, state, broker_order_id, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanIntent(row scanner) (Intent, error) {
	var in Intent
	var signal sql.NullInt64
	var limit sql.NullFloat64
	var risk []byte
	var brokerOrderID sql.NullString
	var created, updated int64
	if err := row.Scan(&in.ID, &in.ClientOrderID, &in.Sleeve, &signal, &in.Broker, &in.Mode, &in.Symbol, &in.Market, &in.Currency,
		&in.Side, &in.OrderType, &in.Quantity, &limit, &in.ExpectedAmount, &in.RiskPassed, &risk, &in.State,
		&brokerOrderID, &created, &updated); err != nil {
		return Intent{}, err
	}
	in.SignalID, in.LimitPrice, in.Risk, in.BrokerOrderID = signal.Int64, limit.Float64, risk, brokerOrderID.String
	in.CreatedAt, in.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return in, nil
}

func (l *Ledger) intents(ctx context.Context, where string, args ...any) ([]Intent, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+intentColumns+` FROM trade_intents WHERE book = ? AND created_at >= ? AND `+where+
		` ORDER BY created_at, id`, append([]any{l.book, l.since.Load()}, args...)...)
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
	return scanIntent(l.db.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM trade_intents WHERE book = ? AND id = ?`, l.book, id))
}

// Intents reads the intents created in [from, to), oldest first.
func (l *Ledger) Intents(ctx context.Context, from, to time.Time) ([]Intent, error) {
	return l.intents(ctx, `created_at >= ? AND created_at < ?`, from.UnixMilli(), to.UnixMilli())
}

// BrokerIntents reads broker's intents created in [from, to), oldest first.
func (l *Ledger) BrokerIntents(ctx context.Context, broker Broker, from, to time.Time) ([]Intent, error) {
	return l.intents(ctx, `broker = ? AND created_at >= ? AND created_at < ?`, broker, from.UnixMilli(), to.UnixMilli())
}

// RecentIntents reads the newest n intents, newest first.
func (l *Ledger) RecentIntents(ctx context.Context, n int) ([]Intent, error) {
	out, err := l.intents(ctx, `id IN (SELECT id FROM trade_intents WHERE book = ? ORDER BY created_at DESC, id DESC LIMIT ?)`,
		l.book, n)
	slices.Reverse(out)
	return out, err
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
// partially_filled or filled event, fills without an exchange rate (1 for KRW) or a rate without fills,
// and a broker order id other than the intent's, are ErrEvent.
func (l *Ledger) AppendEvent(ctx context.Context, e OrderEvent) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := appendEvent(ctx, tx, l.book, e)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// appendEvent is AppendEvent on an intent of book, inside tx.
func appendEvent(ctx context.Context, tx *sql.Tx, book BookID, e OrderEvent) (int64, error) {
	var state IntentState
	var sleeve, currency string
	var quantity, filled float64
	var brokerOrderID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT state, sleeve, currency, quantity, broker_order_id,
			(SELECT coalesce(max(filled_quantity), 0) FROM trade_order_events WHERE intent_id = i.id)
		FROM trade_intents i WHERE book = ? AND id = ?`, book, e.IntentID).
		Scan(&state, &sleeve, &currency, &quantity, &brokerOrderID, &filled); err != nil {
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
	if e.FilledQuantity == 0 && e.FX != 0 ||
		e.FilledQuantity != 0 && !(currency == "KRW" && e.FX == 1 || currency == "USD" && e.FX > 0) {
		return 0, fmt.Errorf("%w: exchange rate %g for %s fills %g", ErrEvent, e.FX, currency, e.FilledQuantity)
	}
	if e.BrokerOrderID != "" && brokerOrderID.Valid && e.BrokerOrderID != brokerOrderID.String {
		return 0, fmt.Errorf("%w: another broker order id", ErrEvent)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO trade_order_events (intent_id, sleeve, at, kind, filled_quantity, avg_price, fx,
			broker_order_id, request_id, error_code, book)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.IntentID, sleeve, e.At.UnixMilli(), e.Kind, sql.NullFloat64{Float64: e.FilledQuantity, Valid: e.FilledQuantity != 0},
		sql.NullFloat64{Float64: e.AvgPrice, Valid: e.AvgPrice != 0}, sql.NullFloat64{Float64: e.FX, Valid: e.FX != 0},
		nullString(e.BrokerOrderID), nullString(e.RequestID), nullString(e.ErrorCode), book)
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
	return id, nil
}

// Events reads the events of one intent in order.
func (l *Ledger) Events(ctx context.Context, intentID int64) ([]OrderEvent, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, intent_id, sleeve, at, kind, filled_quantity, avg_price, fx, broker_order_id,
			request_id, error_code
		FROM trade_order_events WHERE book = ? AND intent_id = ? ORDER BY id`, l.book, intentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrderEvent
	for rows.Next() {
		var e OrderEvent
		var at int64
		var filled, price, fx sql.NullFloat64
		var brokerOrderID, requestID, errorCode sql.NullString
		if err := rows.Scan(&e.ID, &e.IntentID, &e.Sleeve, &at, &e.Kind, &filled, &price, &fx, &brokerOrderID, &requestID, &errorCode); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		e.FilledQuantity, e.AvgPrice, e.FX = filled.Float64, price.Float64, fx.Float64
		e.BrokerOrderID, e.RequestID, e.ErrorCode = brokerOrderID.String, requestID.String, errorCode.String
		out = append(out, e)
	}
	return out, rows.Err()
}

// filledOf is an intent's cumulative fills as its events report them.
func (l *Ledger) filledOf(ctx context.Context, intentID int64) (float64, error) {
	var filled float64
	err := l.db.QueryRowContext(ctx, `SELECT coalesce(max(filled_quantity), 0) FROM trade_order_events
		WHERE book = ? AND intent_id = ?`, l.book, intentID).Scan(&filled)
	return filled, err
}

// fills reads the fills of broker's intents in the order their events were recorded: an event that
// raised its intent's cumulative fills adds the shares it raised them by, at the price that moves the
// average to the event's and the event's exchange rate. Every order is a day order, so its shares are
// those of the trading day it went out, even when the fill was booked after that day. A sale the owner made
// in the app takes its place at the time of the sale (inOrder).
func (l *Ledger) fills(ctx context.Context, broker Broker) ([]fill, error) {
	return l.fillsOf(ctx, l.db, broker)
}

func (l *Ledger) fillsOf(ctx context.Context, q queryer, broker Broker) ([]fill, error) {
	rows, err := q.QueryContext(ctx, `SELECT e.id, e.intent_id, e.sleeve, e.at, e.filled_quantity, e.avg_price, e.fx, i.symbol,
			i.currency, i.side, i.created_at, coalesce(i.broker_order_id, ''), json_extract(i.risk, '$.hand') IS NOT NULL,
			json_extract(i.risk, '$.hand.placed'), json_extract(i.risk, '$.stop.late') IS NOT NULL,
			EXISTS (SELECT 1 FROM trade_order_events s WHERE s.intent_id = i.id AND s.kind = 'stuck')
		FROM trade_order_events e JOIN trade_intents i ON i.id = e.intent_id
		WHERE i.book = ? AND i.broker = ? AND i.created_at >= ? AND e.filled_quantity > 0 ORDER BY e.id`, l.book, broker, l.since.Load())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type cumulative struct{ qty, avg float64 }
	prev := map[int64]cumulative{}
	var out []fill
	for rows.Next() {
		var f fill
		var at, created int64
		var stuck bool
		var placed sql.NullInt64
		var now cumulative
		if err := rows.Scan(&f.eventID, &f.intentID, &f.sleeve, &at, &now.qty, &now.avg, &f.fx, &f.symbol, &f.currency, &f.side, &created, &f.order,
			&f.hand, &placed, &f.late, &stuck); err != nil {
			return nil, err
		}
		before := prev[f.intentID]
		if now.qty <= before.qty {
			continue
		}
		f.quantity = now.qty - before.qty
		f.price = (now.qty*now.avg - before.qty*before.avg) / f.quantity
		f.at, f.ordered = time.UnixMilli(at), time.UnixMilli(created)
		f.day = tradingDay(f.ordered)
		switch f.placed = f.at; {
		case stuck:
			// Booked when the owner released it, long after it filled.
			f.placed = afterRead(f.ordered)
		case placed.Valid:
			f.placed = time.UnixMilli(placed.Int64)
		}
		prev[f.intentID] = now
		out = append(out, f)
	}
	return inOrder(out), rows.Err()
}

// lastIntent is when the latest intent of a sleeve and symbol that passed the risk check, and its
// latest one that the check rejected, were decided (zero for none), the owner's own sales aside.
type lastIntent struct{ passed, rejected time.Time }

// sleeveSymbol keys what is kept per sleeve and symbol.
type sleeveSymbol struct{ sleeve, symbol string }

func (l *Ledger) lastIntents(ctx context.Context, broker Broker) (map[sleeveSymbol]lastIntent, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT sleeve, symbol, max(CASE WHEN risk_passed = 1 THEN created_at END),
			max(CASE WHEN risk_passed = 0 THEN created_at END)
		FROM trade_intents WHERE book = ? AND broker = ? AND created_at >= ? AND json_extract(risk, '$.hand') IS NULL
		GROUP BY sleeve, symbol`, l.book, broker, l.since.Load())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[sleeveSymbol]lastIntent{}
	for rows.Next() {
		var key sleeveSymbol
		var passed, rejected sql.NullInt64
		if err := rows.Scan(&key.sleeve, &key.symbol, &passed, &rejected); err != nil {
			return nil, err
		}
		var last lastIntent
		if passed.Valid {
			last.passed = time.UnixMilli(passed.Int64)
		}
		if rejected.Valid {
			last.rejected = time.UnixMilli(rejected.Int64)
		}
		out[key] = last
	}
	return out, rows.Err()
}

// passedSince counts broker's intents that passed the risk check from since on, by sleeve: the orders the
// bot decided and the ones its stops placed, not the owner's own sales.
func (l *Ledger) passedSince(ctx context.Context, broker Broker, since time.Time) (map[string]int, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT sleeve, count(*) FROM trade_intents
		WHERE book = ? AND broker = ? AND risk_passed = 1 AND created_at >= ? AND json_extract(risk, '$.hand') IS NULL
		GROUP BY sleeve`, l.book, broker,
		max(since.UnixMilli(), l.since.Load()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var sleeve string
		var n int
		if err := rows.Scan(&sleeve, &n); err != nil {
			return nil, err
		}
		out[sleeve] = n
	}
	return out, rows.Err()
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// RecordPositions replaces the holdings snapshot of one trading day, broker and sleeve with ps, whose
// Date, Broker and Sleeve must be those.
func (l *Ledger) RecordPositions(ctx context.Context, date string, broker Broker, sleeve string, ps []Position) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM trade_positions_daily WHERE date = ? AND book = ? AND broker = ? AND sleeve = ?`,
		date, l.book, broker, sleeve); err != nil {
		return err
	}
	for _, p := range ps {
		if p.Date != date || p.Broker != broker || p.Sleeve != sleeve {
			return fmt.Errorf("trading: position %s is not of %s %s %s", p.Symbol, date, broker, sleeve)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO trade_positions_daily (date, book, broker, sleeve, symbol, currency, quantity,
				avg_price, cost, close, fx)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.Date, l.book, p.Broker, p.Sleeve, p.Symbol, p.Currency, p.Quantity, p.AvgPrice,
			p.Cost, p.Close, p.FX); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Positions reads one broker's holdings snapshot of a day, by sleeve and symbol.
func (l *Ledger) Positions(ctx context.Context, date string, broker Broker) ([]Position, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT date, broker, sleeve, symbol, currency, quantity, avg_price, cost, close, fx
		FROM trade_positions_daily WHERE date = ? AND book = ? AND broker = ? ORDER BY sleeve, symbol`, date, l.book, broker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Position
	for rows.Next() {
		var p Position
		if err := rows.Scan(&p.Date, &p.Broker, &p.Sleeve, &p.Symbol, &p.Currency, &p.Quantity, &p.AvgPrice, &p.Cost, &p.Close, &p.FX); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RecordPnL writes one day's profit and loss of a sleeve, replacing an earlier computation of the same day.
func (l *Ledger) RecordPnL(ctx context.Context, p DailyPnL) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO trade_pnl_daily (date, book, broker, sleeve, realized, unrealized, fees, taxes, capital)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (date, book, broker, sleeve) DO UPDATE SET realized = excluded.realized, unrealized = excluded.unrealized,
			fees = excluded.fees, taxes = excluded.taxes, capital = excluded.capital`,
		p.Date, l.book, p.Broker, p.Sleeve, p.Realized, p.Unrealized, p.Fees, p.Taxes, p.Capital)
	return err
}

// PnL reads one broker's daily profit and loss of every sleeve from date from to date to (inclusive),
// oldest first.
func (l *Ledger) PnL(ctx context.Context, broker Broker, from, to string) ([]DailyPnL, error) {
	from = max(from, l.firstDay())
	rows, err := l.db.QueryContext(ctx, `SELECT date, broker, sleeve, realized, unrealized, fees, taxes, capital
		FROM trade_pnl_daily WHERE book = ? AND broker = ? AND date >= ? AND date <= ? ORDER BY date, sleeve`, l.book, broker, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyPnL
	for rows.Next() {
		var p DailyPnL
		if err := rows.Scan(&p.Date, &p.Broker, &p.Sleeve, &p.Realized, &p.Unrealized, &p.Fees, &p.Taxes, &p.Capital); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
