package trading

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// TossBroker is the adapter of the live mode (docs/trading.md 4): one account at Toss Securities
// through its order capability. It sends each order once with the ledger's client order id as Toss's
// idempotency key, never confirms a high-value order, and tells a definite refusal (*Rejection) from an
// outcome it does not know (any other error) by Toss's status and error code.
type TossBroker struct {
	t     *toss.Trader
	wsURL string
}

// NewTossBroker is the adapter of t's account; its order events come from the stream at wsURL.
func NewTossBroker(t *toss.Trader, wsURL string) *TossBroker { return &TossBroker{t: t, wsURL: wsURL} }

func (b *TossBroker) Broker() Broker { return BrokerToss }

// rejectUnsupported is the code of an order the adapter refuses itself, before anything is sent: one
// that is not whole shares at a price Toss takes as it is. It never rounds an order into shape.
const rejectUnsupported = "local-unsupported-order"

var tossSide = map[string]string{SideBuy: "BUY", SideSell: "SELL"}

// tossPrice is a limit price as Toss takes it: whole won, or dollars on the cent (on a hundredth of a
// cent below a dollar). ok is false for a price off that grid.
func tossPrice(price float64, currency string) (string, bool) {
	scale := 1.0
	switch {
	case currency == "USD" && price < 1:
		scale = 10_000
	case currency == "USD":
		scale = 100
	}
	units := math.Round(price * scale)
	if units <= 0 || math.Abs(price*scale-units) > 1e-6 || units > 1e15 {
		return "", false
	}
	return strconv.FormatFloat(units/scale, 'f', -1, 64), true
}

// definite reports whether a refusal with this status says the request did nothing: a client error
// Toss answers with an error code. A 401 (the token), a 429 and a 5xx say nothing of the order.
func definite(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// Submit places o as a day order. A *Rejection is Toss's refusal by error code, or the adapter's own of
// an order it does not support. Every other error leaves the outcome unknown, among them
// request-in-progress (the first request with this key is still running) and idempotency-key-conflict
// (the key already carries another order, which may stand): the engine sends the same order with the
// same key again and, when that does not settle it, halts.
func (b *TossBroker) Submit(ctx context.Context, o Order, clientOrderID string) (string, error) {
	n := toss.NewOrder{ClientOrderID: clientOrderID, Symbol: o.Symbol, Side: tossSide[o.Side],
		Quantity: strconv.FormatFloat(o.Quantity, 'f', 0, 64)}
	ok := o.valid() && o.Quantity < 1e12
	if ok && o.OrderType == OrderLimit {
		n.Price, ok = tossPrice(o.LimitPrice, o.Currency)
	}
	if !ok {
		return "", &Rejection{Code: rejectUnsupported}
	}
	id, err := b.t.Place(ctx, n)
	var refused *toss.APIError
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, toss.ErrOrder):
		return "", &Rejection{Code: rejectUnsupported}
	case errors.As(err, &refused) && refused.Code != "" && definite(refused.Status) &&
		refused.Code != "request-in-progress" && refused.Code != "idempotency-key-conflict":
		return "", &Rejection{Code: refused.Code, RequestID: refused.RequestID}
	}
	return "", err
}

// Cancel asks Toss to cancel an open order. The next read of the order tells what became of it.
func (b *TossBroker) Cancel(ctx context.Context, id string) error {
	_, err := b.t.Cancel(ctx, id)
	var refused *toss.APIError
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &refused) || refused.Code == "" || !definite(refused.Status):
		return err
	case refused.Code == "order-not-found":
		return ErrNoOrder
	}
	return &Rejection{Code: refused.Code, RequestID: refused.RequestID}
}

// tossStatus is o as the engine reads an order. A status the ledger has no state for (REPLACED after a
// modify in the app, or one this build does not know) is passed on in lower case: the engine cannot
// follow such an order and halts.
func tossStatus(o toss.Order) OrderStatus {
	st := OrderStatus{ID: o.ID, Symbol: o.Symbol, Quantity: o.Quantity, FilledQuantity: o.Filled, AvgPrice: o.AvgPrice,
		OrderedAt: o.OrderedAt, FilledAt: o.FilledAt}
	switch o.Side {
	case "BUY":
		st.Side = SideBuy
	case "SELL":
		st.Side = SideSell
	}
	switch o.Status {
	case toss.StatusPending, toss.StatusPartialFilled, toss.StatusPendingCancel, toss.StatusPendingReplace:
		st.State = OrderOpen
	case toss.StatusFilled:
		st.State = OrderFilled
	case toss.StatusCanceled:
		st.State = OrderCanceled
	case toss.StatusRejected:
		// Toss may reject the rest of an order that filled in part: to the ledger that order ended.
		st.State = OrderRejected
		if o.Filled > 0 {
			st.State = OrderCanceled
		}
	default:
		st.State = OrderState(strings.ToLower(o.Status))
	}
	return st
}

// Order reads one order. Toss keeps the status PARTIAL_FILLED for an order that filled in part and
// then ended (the rest expired or was canceled) as well as for one still open, so such an order is
// looked up among the open ones: when it is not there, what a second read reports is final.
func (b *TossBroker) Order(ctx context.Context, id string) (OrderStatus, error) {
	o, err := b.read(ctx, id)
	if err != nil || o.Status != toss.StatusPartialFilled {
		return tossStatus(o), err
	}
	open, err := b.t.Orders(ctx, toss.OrderQuery{Status: "OPEN", Symbol: o.Symbol})
	if err != nil {
		return OrderStatus{}, err
	}
	if slices.ContainsFunc(open.Orders, func(x toss.Order) bool { return x.ID == id }) {
		return tossStatus(o), nil
	}
	if o, err = b.read(ctx, id); err != nil {
		return OrderStatus{}, err
	}
	st := tossStatus(o)
	if o.Status == toss.StatusPartialFilled {
		st.State = OrderCanceled
	}
	return st, nil
}

// read reads one order; ErrNoOrder when Toss has none with this id.
func (b *TossBroker) read(ctx context.Context, id string) (toss.Order, error) {
	o, err := b.t.Order(ctx, id)
	var refused *toss.APIError
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound && refused.Code == "order-not-found" {
		return toss.Order{}, ErrNoOrder
	}
	return o, err
}

// OpenOrders reads every open order of the account, the owner's own among them.
func (b *TossBroker) OpenOrders(ctx context.Context) ([]OrderStatus, error) {
	page, err := b.t.Orders(ctx, toss.OrderQuery{Status: "OPEN"})
	if err != nil {
		return nil, err
	}
	out := make([]OrderStatus, len(page.Orders))
	for i, o := range page.Orders {
		out[i] = tossStatus(o)
		out[i].State = OrderOpen
	}
	return out, nil
}

// Holdings reads the stocks the account holds, the owner's own among them.
func (b *TossBroker) Holdings(ctx context.Context) ([]Holding, error) {
	held, err := b.t.Holdings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Holding, len(held))
	for i, h := range held {
		out[i] = Holding{Symbol: h.Symbol, Currency: h.Currency, Quantity: h.Quantity, AvgPrice: h.AvgPrice}
	}
	return out, nil
}

// BuyingPower reads the cash the account can buy with in currency, without margin: Toss changes no
// won into dollars for an order of the Open API, so a dollar buy needs this much in dollars.
func (b *TossBroker) BuyingPower(ctx context.Context, currency string) (float64, error) {
	return b.t.BuyingPower(ctx, currency)
}

// refusal is err as the engine reads a call that changes something at Toss: a *Rejection for a client
// error Toss answers with an error code, the two that leave an idempotent request's outcome open aside
// (request-in-progress, idempotency-key-conflict); any other error as it is, the outcome unknown.
func refusal(err error) error {
	var refused *toss.APIError
	if errors.As(err, &refused) && refused.Code != "" && definite(refused.Status) &&
		refused.Code != "request-in-progress" && refused.Code != "idempotency-key-conflict" {
		return &Rejection{Code: refused.Code, RequestID: refused.RequestID}
	}
	return err
}

// PlaceStop places s as a single conditional order that sells (docs/trading.md 15): whole shares, the
// trigger and the limit price as Toss takes them (tossPrice), nothing rounded into shape. A *Rejection
// is Toss's refusal by error code, or the adapter's own of a stop it does not support; every other
// error leaves the outcome unknown, as an order's does.
func (b *TossBroker) PlaceStop(ctx context.Context, s StopOrder, clientOrderID string) (string, error) {
	n := toss.NewStop{ClientOrderID: clientOrderID, Symbol: s.Symbol, Quantity: strconv.FormatFloat(s.Quantity, 'f', 0, 64),
		Expire: s.Expire}
	ok := s.Quantity >= 1 && s.Quantity == math.Trunc(s.Quantity) && s.Quantity < 1e12 &&
		(s.Market == "KR" && s.Currency == "KRW" || s.Market == "US" && s.Currency == "USD")
	if ok {
		n.Trigger, ok = tossPrice(s.Trigger, s.Currency)
	}
	if ok && s.LimitPrice != 0 {
		n.Price, ok = tossPrice(s.LimitPrice, s.Currency)
		ok = ok && s.LimitPrice <= s.Trigger
	}
	if !ok {
		return "", &Rejection{Code: rejectUnsupported}
	}
	id, err := b.t.PlaceStop(ctx, n)
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, toss.ErrOrder):
		return "", &Rejection{Code: rejectUnsupported}
	}
	return "", refusal(err)
}

// noStop reports whether err is Toss's answer that it shows no such conditional order.
func noStop(err error) bool {
	var refused *toss.APIError
	return errors.As(err, &refused) && refused.Status == http.StatusNotFound && refused.Code == "conditional-order-not-found"
}

// CancelStop cancels a conditional order at Toss. Toss also cancels one whose order is placed, and that
// order stays.
func (b *TossBroker) CancelStop(ctx context.Context, id string) error {
	err := b.t.CancelConditional(ctx, id)
	if noStop(err) {
		return ErrNoStop
	}
	return refusal(err)
}

// stopStatus is o as the engine reads a stop. A paused one still waits for its trigger; one Toss
// completed is ordered when it names the order and ended when it names none. A status this build does
// not know is passed on in lower case: the engine cannot follow such a stop and halts.
func stopStatus(o toss.ConditionalOrder) StopStatus {
	st := StopStatus{ID: o.ID, Symbol: o.Symbol, Quantity: o.Quantity, Trigger: o.First.Trigger, LimitPrice: o.First.Price,
		OrderID: o.First.OrderID, Expire: o.Expire, CreatedAt: o.CreatedAt, Single: o.Type == "SINGLE" && o.Second == nil && o.First.Side == "SELL"}
	switch o.Status {
	case toss.ConditionWatching, toss.ConditionPaused:
		st.State = StopWatching
	case toss.ConditionOrdering:
		st.State = StopOrdering
	case toss.ConditionOrdered, toss.ConditionCompleted:
		st.State = StopOrdered
		if st.OrderID == "" {
			st.State = StopOrdering
			if o.Status == toss.ConditionCompleted {
				st.State = StopEnded
			}
		}
	case toss.ConditionExpired:
		st.State = StopExpired
	default:
		st.State = StopState(strings.ToLower(o.Status))
	}
	return st
}

// Stop reads one conditional order; ErrNoStop when Toss shows none with this id.
func (b *TossBroker) Stop(ctx context.Context, id string) (StopStatus, error) {
	o, err := b.t.Conditional(ctx, id)
	if noStop(err) {
		return StopStatus{}, ErrNoStop
	}
	if err != nil {
		return StopStatus{}, err
	}
	return stopStatus(o), nil
}

// stopPages bounds the pages of one list read: 100 a page.
const stopPages = 20

// OpenStops reads every open conditional order of the account, the owner's own among them.
func (b *TossBroker) OpenStops(ctx context.Context) ([]StopStatus, error) {
	return b.stops(ctx, toss.ConditionalQuery{Status: "OPEN", Limit: 100})
}

// EndedStops reads the completed and expired conditional orders of symbol.
func (b *TossBroker) EndedStops(ctx context.Context, symbol string) ([]StopStatus, error) {
	return b.stops(ctx, toss.ConditionalQuery{Status: "CLOSED", Symbol: symbol, Limit: 100})
}

// stops reads every page of the conditional orders q selects.
func (b *TossBroker) stops(ctx context.Context, q toss.ConditionalQuery) ([]StopStatus, error) {
	var out []StopStatus
	for range stopPages {
		page, err := b.t.Conditionals(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Orders {
			out = append(out, stopStatus(o))
		}
		if !page.More || page.Cursor == "" {
			return out, nil
		}
		q.Cursor = page.Cursor
	}
	return nil, errors.New("trading: the conditional orders do not end")
}

// OrdersSince reads the account's orders of symbol ordered since since: the open ones and the closed
// ones Toss lists from that Seoul date on. A closed one still PARTIAL_FILLED ended with a part filled.
// One that closes between the two reads is in both lists and counts as closed.
func (b *TossBroker) OrdersSince(ctx context.Context, symbol string, since time.Time) ([]OrderStatus, error) {
	var out []OrderStatus
	add := func(orders []toss.Order, open bool) {
		for _, o := range orders {
			if !o.OrderedAt.IsZero() && o.OrderedAt.Before(since) {
				continue
			}
			st := tossStatus(o)
			if open {
				st.State = OrderOpen
			} else if st.State == OrderOpen {
				st.State = OrderCanceled
			}
			if i := slices.IndexFunc(out, func(x OrderStatus) bool { return x.ID == st.ID }); i >= 0 {
				out[i] = st
			} else {
				out = append(out, st)
			}
		}
	}
	open, err := b.t.Orders(ctx, toss.OrderQuery{Status: "OPEN", Symbol: symbol})
	if err != nil {
		return nil, err
	}
	add(open.Orders, true)
	q := toss.OrderQuery{Status: "CLOSED", Symbol: symbol, From: since.In(shared.Seoul).Format(shared.DateLayout), Limit: 100}
	for n := 0; ; n++ {
		if n == stopPages {
			return nil, errors.New("trading: the closed orders do not end")
		}
		page, err := b.t.Orders(ctx, q)
		if err != nil {
			return nil, err
		}
		add(page.Orders, false)
		if !page.More || page.Cursor == "" {
			return out, nil
		}
		q.Cursor = page.Cursor
	}
}

// Events hands the engine the account's personal:order events until ctx ends: changed with each order
// as the event shows it, resync when the stream connected and events may have been missed.
func (b *TossBroker) Events(ctx context.Context, changed func(OrderStatus), resync func()) {
	b.t.Watch(ctx, b.wsURL, resync, func(ev toss.OrderEvent) { changed(tossStatus(ev.Order)) })
}
