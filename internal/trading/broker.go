package trading

import (
	"context"
	"errors"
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
)

// OrderStatus is one order as the broker reports it. FilledQuantity and AvgPrice are its cumulative
// fills, 0 for none.
type OrderStatus struct {
	ID             string
	Symbol         string
	Side           string
	Quantity       float64
	State          OrderState
	FilledQuantity float64
	AvgPrice       float64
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

// Rejection is a broker's definite refusal of an order or a cancel. Code is its error code (Toss
// error.code) and RequestID the broker's id of the refused request ("" for none), both kept with the
// intent's event.
type Rejection struct{ Code, RequestID string }

func (r *Rejection) Error() string { return "trading: the broker refused: " + r.Code }

// ErrNoOrder is an order id the broker does not know.
var ErrNoOrder = errors.New("trading: the broker has no such order")
