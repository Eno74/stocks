package toss

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"stocks/internal/brokerapi"
)

// The stops of an account are Toss's conditional orders (docs/trading.md 15, OpenAPI 1.2.32): Toss
// watches a symbol's price and places an order of its own when the price touches the trigger, whether
// this server runs or not. Trader places one kind only, a single condition that sells (PlaceStop), and
// reads and cancels the account's conditional orders. It reaches POST and GET /api/v1/conditional-orders
// and GET and DELETE /api/v1/conditional-orders/{id}. The change of one
// (POST /api/v1/conditional-orders/{id}/modify) is outside the allowlist: Toss replaces the order under
// a new id and the request has no idempotency key, so a stop is changed by canceling it and placing
// another.
const conditionalsPath = "/api/v1/conditional-orders"

var conditionalPathRe = regexp.MustCompile(`^` + conditionalsPath + `/` + orderID + `$`)

// The states of a conditional order (ConditionalOrder.Status) and of its conditions. Toss may add others.
const (
	ConditionWatching  = "WATCHING"
	ConditionPaused    = "PAUSED"
	ConditionOrdering  = "ORDERING" // triggered: its order is being placed
	ConditionOrdered   = "ORDERED"  // triggered: its order is placed (Condition.OrderID)
	ConditionCompleted = "COMPLETED"
	ConditionExpired   = "EXPIRED"
)

// Condition is one watched condition of a conditional order: when the symbol trades at Trigger, Toss
// places a Side order at the limit Price (0: at the market). OrderID is the order it placed ("" before),
// which the order calls read.
type Condition struct {
	Status  string
	Side    string // "BUY" or "SELL"
	Trigger float64
	Price   float64
	OrderID string
}

// ConditionalOrder is one conditional order of the account as Toss reports it, the owner's own in the
// app among them: Type "SINGLE" (First only), "OCO" or "OTO" (Second too), Quantity shares and the
// Expire date (YYYY-MM-DD) it lapses after. CreatedAt is when it was placed, zero when Toss gives no time
// that reads. A canceled one is gone from every read.
type ConditionalOrder struct {
	ID        string
	Type      string
	Status    string
	Symbol    string
	Quantity  float64
	OrderType string // "LIMIT" or "MARKET"
	Expire    string
	CreatedAt time.Time
	First     Condition
	Second    *Condition
}

type conditionJSON struct {
	Status    string  `json:"status"`
	OrderSide string  `json:"orderSide"`
	Trigger   *string `json:"triggerPrice"`
	Price     *string `json:"orderPrice"`
	OrderID   *string `json:"triggeredOrderId"`
}

func (j conditionJSON) condition() (Condition, error) {
	c := Condition{Status: j.Status, Side: j.OrderSide}
	if c.Status == "" || c.Side != "BUY" && c.Side != "SELL" {
		return Condition{}, errMalformed
	}
	var err error
	if c.Trigger, err = decimal(j.Trigger); err != nil {
		return Condition{}, err
	}
	if c.Price, err = decimal(j.Price); err != nil {
		return Condition{}, err
	}
	if j.OrderID != nil && *j.OrderID != "" {
		if !orderIDRe.MatchString(*j.OrderID) {
			return Condition{}, errMalformed
		}
		c.OrderID = *j.OrderID
	}
	return c, nil
}

type conditionalJSON struct {
	ID        string         `json:"conditionalOrderId"`
	Type      string         `json:"type"`
	Status    string         `json:"status"`
	Symbol    string         `json:"symbol"`
	Quantity  string         `json:"quantity"`
	OrderType string         `json:"orderType"`
	Expire    string         `json:"expireDate"`
	CreatedAt string         `json:"createdAt"`
	First     *conditionJSON `json:"first"`
	Second    *conditionJSON `json:"second"`
}

func (j conditionalJSON) order() (ConditionalOrder, error) {
	o := ConditionalOrder{ID: j.ID, Type: j.Type, Status: j.Status, Symbol: j.Symbol, OrderType: j.OrderType, Expire: j.Expire}
	if !orderIDRe.MatchString(o.ID) || o.Symbol == "" || o.Status == "" || o.Type == "" || j.First == nil {
		return ConditionalOrder{}, errMalformed
	}
	if t, err := time.Parse(time.RFC3339, j.CreatedAt); err == nil {
		o.CreatedAt = t
	}
	var err error
	if o.Quantity, err = decimal(&j.Quantity); err != nil {
		return ConditionalOrder{}, err
	}
	if o.First, err = j.First.condition(); err != nil {
		return ConditionalOrder{}, err
	}
	if j.Second != nil {
		second, err := j.Second.condition()
		if err != nil {
			return ConditionalOrder{}, err
		}
		o.Second = &second
	}
	return o, nil
}

// NewStop is a stop to place: once Symbol trades at Trigger, Toss sells Quantity shares at the limit
// Price, or at the market when Price is "". The decimals are as Toss takes them (a KRW price whole won
// on the tick). Expire is the date (YYYY-MM-DD, within a year) the stop lapses after unless it
// triggered. ClientOrderID is the idempotency key and is required: Toss treats it as an order's.
type NewStop struct {
	ClientOrderID string
	Symbol        string
	Quantity      string
	Trigger       string
	Price         string
	Expire        string
}

// PlaceStop places one stop (POST /api/v1/conditional-orders, a SINGLE conditional order that sells)
// and returns Toss's id of it. It is sent once and carries nothing that confirms a high-value order. An
// *APIError is Toss's refusal; any other error leaves the outcome unknown: the caller sends the same
// stop with the same key again.
func (t *Trader) PlaceStop(ctx context.Context, s NewStop) (string, error) {
	if !clientOrderIDRe.MatchString(s.ClientOrderID) || !symbolRe.MatchString(s.Symbol) || !decimalRe.MatchString(s.Quantity) ||
		!decimalRe.MatchString(s.Trigger) || s.Price != "" && !decimalRe.MatchString(s.Price) || !dateRe.MatchString(s.Expire) {
		return "", ErrOrder
	}
	type condition struct {
		OrderSide    string `json:"orderSide"`
		TriggerPrice string `json:"triggerPrice"`
		OrderPrice   string `json:"orderPrice,omitempty"`
	}
	body := struct {
		Symbol        string    `json:"symbol"`
		Type          string    `json:"type"`
		Quantity      string    `json:"quantity"`
		OrderType     string    `json:"orderType"`
		ClientOrderID string    `json:"clientOrderId"`
		ExpireDate    string    `json:"expireDate"`
		First         condition `json:"first"`
	}{s.Symbol, "SINGLE", s.Quantity, orderType(s.Price), s.ClientOrderID, s.Expire, condition{"SELL", s.Trigger, s.Price}}
	var res struct {
		ID            string  `json:"conditionalOrderId"`
		ClientOrderID *string `json:"clientOrderId"`
	}
	if err := t.do(ctx, http.MethodPost, conditionalsPath, conditionalsPath, nil, body, &res); err != nil {
		return "", err
	}
	if !orderIDRe.MatchString(res.ID) || res.ClientOrderID != nil && *res.ClientOrderID != s.ClientOrderID {
		log.Print("toss POST " + conditionalsPath + ": the answer is not this stop's")
		return "", brokerapi.ErrUpstream
	}
	return res.ID, nil
}

// CancelConditional cancels a conditional order (DELETE /api/v1/conditional-orders/{id}). It is sent
// once. Toss cancels one whose order is placed already without canceling that order, and no read shows
// a canceled one again: the caller reads the account's orders to tell whether it had placed one.
func (t *Trader) CancelConditional(ctx context.Context, id string) error {
	if !orderIDRe.MatchString(id) {
		return ErrPathNotAllowed
	}
	return t.do(ctx, http.MethodDelete, conditionalsPath+"/"+id, conditionalsPath+"/{id}", nil, nil, nil)
}

// Conditional reads one conditional order, open or closed (GET /api/v1/conditional-orders/{id}); a
// canceled one is a 404 (conditional-order-not-found).
func (t *Trader) Conditional(ctx context.Context, id string) (ConditionalOrder, error) {
	if !orderIDRe.MatchString(id) {
		return ConditionalOrder{}, ErrPathNotAllowed
	}
	var j conditionalJSON
	if err := t.do(ctx, http.MethodGet, conditionalsPath+"/"+id, conditionalsPath+"/{id}", nil, nil, &j); err != nil {
		return ConditionalOrder{}, err
	}
	o, err := j.order()
	if err != nil {
		log.Print("toss GET " + conditionalsPath + "/{id}: malformed conditional order")
		return ConditionalOrder{}, brokerapi.ErrUpstream
	}
	return o, nil
}

// ConditionalQuery selects conditional orders of the account: Status "OPEN" (watching, paused or with
// their order being placed or placed) or "CLOSED" (completed or expired), of Symbol when set, Limit 1
// to 100 a page (20 when 0), continued with Cursor.
type ConditionalQuery struct {
	Status string
	Symbol string
	Cursor string
	Limit  int
}

// ConditionalPage is one page of conditional orders; Cursor continues the list when More.
type ConditionalPage struct {
	Orders []ConditionalOrder
	Cursor string
	More   bool
}

var cursorRe = regexp.MustCompile(`^[0-9A-Za-z_\-]{1,512}$`)

// Conditionals lists conditional orders (GET /api/v1/conditional-orders), those placed in the app
// among them.
func (t *Trader) Conditionals(ctx context.Context, q ConditionalQuery) (ConditionalPage, error) {
	if q.Status != "OPEN" && q.Status != "CLOSED" || q.Symbol != "" && !symbolRe.MatchString(q.Symbol) ||
		q.Cursor != "" && !cursorRe.MatchString(q.Cursor) || q.Limit < 0 || q.Limit > 100 {
		return ConditionalPage{}, ErrOrder
	}
	v := url.Values{"status": {q.Status}}
	if q.Symbol != "" {
		v.Set("symbol", q.Symbol)
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var res struct {
		Orders     []conditionalJSON `json:"conditionalOrders"`
		NextCursor *string           `json:"nextCursor"`
		HasNext    bool              `json:"hasNext"`
	}
	if err := t.do(ctx, http.MethodGet, conditionalsPath, conditionalsPath, v, nil, &res); err != nil {
		return ConditionalPage{}, err
	}
	page := ConditionalPage{Orders: make([]ConditionalOrder, 0, len(res.Orders)), More: res.HasNext}
	if res.NextCursor != nil {
		page.Cursor = *res.NextCursor
	}
	for _, j := range res.Orders {
		o, err := j.order()
		if err != nil {
			log.Print("toss GET " + conditionalsPath + ": malformed conditional order")
			return ConditionalPage{}, brokerapi.ErrUpstream
		}
		page.Orders = append(page.Orders, o)
	}
	return page, nil
}
