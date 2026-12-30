package trading

import (
	"context"
	"errors"
	"time"
)

// Adapter is one account at one broker, or the paper simulator (docs/trading.md 4). It never retries
// an order on its own: the executor decides from the ledger. Submit answers the broker's order id, a
// *Rejection when the broker definitely refused the order, or any other error, which leaves the outcome
// unknown.
type Adapter interface {
	// Broker is the ledger's name of the broker; the intents sent to it carry it.
	Broker() Broker
	// Submit sends one order. clientOrderID is the ledger's key: sent again with the same order, it
	// answers the first order instead of placing a second.
	Submit(ctx context.Context, o Order, clientOrderID string) (string, error)
	// Cancel asks to cancel an open order: a *Rejection when it is no longer open, ErrNoOrder when the
	// broker has no such order.
	Cancel(ctx context.Context, id string) error
	// Order reads one order; ErrNoOrder when the broker has no such order.
	Order(ctx context.Context, id string) (OrderStatus, error)
	// OpenOrders reads the orders still open.
	OpenOrders(ctx context.Context) ([]OrderStatus, error)
	// OrdersSince reads the account's orders of symbol ordered since since, by whomever: the ones still
	// open (OrderOpen) and the ended ones.
	OrdersSince(ctx context.Context, symbol string, since time.Time) ([]OrderStatus, error)
	// Holdings reads what the account holds, by symbol.
	Holdings(ctx context.Context) ([]Holding, error)
}

// OrderState is an order's state at the broker.
type OrderState string

const (
	OrderOpen     OrderState = "open"
	OrderFilled   OrderState = "filled"
	OrderCanceled OrderState = "canceled" // by the owner, the executor or the end of the session
	OrderRejected OrderState = "rejected" // refused after the broker took it

	// orderReplaced is Toss's REPLACED (tossStatus): changed in the app, the order went on under another
	// id. The ledger cannot follow it; only a release looks for it.
	orderReplaced OrderState = "replaced"
)

// OrderStatus is one order as the broker reports it. FilledQuantity and AvgPrice are its cumulative
// fills, 0 for none; OrderedAt is when it was ordered and FilledAt when its last share filled, zero when
// the broker does not say.
type OrderStatus struct {
	ID             string
	Symbol         string
	Side           string
	Quantity       float64
	State          OrderState
	FilledQuantity float64
	AvgPrice       float64
	OrderedAt      time.Time
	FilledAt       time.Time
	part           bool // a release counts some of its shares already, FilledQuantity are the others (Engine.ordersSince)
}

// Holding is one symbol an account holds: shares and their average cost.
type Holding struct {
	Symbol   string
	Currency string
	Quantity float64
	AvgPrice float64
}

// Notifier is an Adapter whose broker reports order changes as they happen (Toss personal:order).
type Notifier interface {
	// Events runs until ctx ends. It calls changed with each order the broker reports, in order, and
	// resync whenever changes may have been missed (its stream connected, for the first time or again):
	// the engine then reads its orders in flight from the broker.
	Events(ctx context.Context, changed func(OrderStatus), resync func())
}

// Stopper is an Adapter whose broker keeps stops itself (Toss's conditional orders; docs/trading.md
// 15): the broker watches the price and places the stop's sell order when it touches the trigger,
// whether this server runs or not. Like an order, a stop is never placed or canceled twice by the
// adapter on its own.
type Stopper interface {
	// PlaceStop places one stop. clientOrderID is the ledger's key: sent again with the same stop, it
	// answers the first stop. It answers the broker's id of the stop, a *Rejection when the broker
	// definitely refused it, or any other error, which leaves the outcome unknown.
	PlaceStop(ctx context.Context, s StopOrder, clientOrderID string) (string, error)
	// CancelStop cancels a stop: nil when the broker canceled it, ErrNoStop when it has none with this
	// id (canceled before, by whomever), a *Rejection when it refused (the stop is triggering), and any
	// other error when the outcome is unknown. A stop that had placed its order already is canceled
	// like any other and its order stays: after a cancel the caller looks for that order
	// (Adapter.OrdersSince).
	CancelStop(ctx context.Context, id string) error
	// Stop reads one stop; ErrNoStop when the broker shows none with this id (a canceled one).
	Stop(ctx context.Context, id string) (StopStatus, error)
	// OpenStops reads every stop of the account that has not ended, the owner's own among them.
	OpenStops(ctx context.Context) ([]StopStatus, error)
	// EndedStops reads the stops of symbol that lapsed or whose order ended; a canceled one is in no read.
	EndedStops(ctx context.Context, symbol string) ([]StopStatus, error)
}

// StopOrder is a stop to place: once Symbol trades at Trigger the broker sells Quantity shares, at the
// limit LimitPrice or at the market when that is 0. Expire is the Seoul date (YYYY-MM-DD) the stop
// lapses after.
type StopOrder struct {
	Symbol     string
	Market     string
	Currency   string
	Quantity   float64
	Trigger    float64
	LimitPrice float64
	Expire     string
}

// StopState is a stop's state at the broker.
type StopState string

const (
	StopWatching StopState = "watching" // waits for its trigger
	StopOrdering StopState = "ordering" // triggered: its order is being placed
	StopOrdered  StopState = "ordered"  // triggered: OrderID is the order it placed
	StopExpired  StopState = "expired"  // lapsed without a trigger
	StopEnded    StopState = "ended"    // ended without an order the broker names
)

// StopStatus is one stop as the broker reports it. Single is false for anything but one condition that
// sells (the owner's OCO in the app): the engine places no such stop. OrderID is the order its trigger
// placed, "" before. Expire is the date it lapses after and CreatedAt when it was placed, zero when the broker
// does not say.
type StopStatus struct {
	ID         string
	Symbol     string
	Single     bool
	Quantity   float64
	Trigger    float64
	LimitPrice float64
	State      StopState
	OrderID    string
	Expire     string
	CreatedAt  time.Time
}

// ErrNoStop is a stop id the broker does not show.
var ErrNoStop = errors.New("trading: the broker has no such stop")

// Rejection is a broker's definite refusal of an order or a cancel. Code is its error code (Toss
// error.code) and RequestID the broker's id of the refused request ("" for none), both kept with the
// intent's event.
type Rejection struct{ Code, RequestID string }

func (r *Rejection) Error() string { return "trading: the broker refused: " + r.Code }

// ErrNoOrder is an order id the broker does not know.
var ErrNoOrder = errors.New("trading: the broker has no such order")
