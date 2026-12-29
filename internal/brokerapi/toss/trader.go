package toss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"stocks/internal/brokerapi"
)

// accountHeader names the account of an order, order history or asset call.
const accountHeader = "X-Tossinvest-Account"

// Trader is the order capability of one account of the client (docs/trading.md 3): it places, changes
// and cancels orders, keeps the account's stops (conditional.go: Toss's conditional orders, a single
// sell each) and reads the account's orders, holdings and buying power, through traderRoute only. It
// is the only place that sends the account header, and it sends the one account it was made for. It
// shares the client's token with Market. It never sends an order request twice on its own, and it has
// no way to confirm a high-value order (Toss refuses one of 100 million won or more without
// confirmHighValueOrder, which no request here carries).
type Trader struct {
	c       *Client
	account string
}

var accountRe = regexp.MustCompile(`^[0-9]{1,18}$`)

// ErrAccount is an account that is not an accountSeq (a number).
var ErrAccount = errors.New("toss account is not an account sequence number")

// ValidAccount reports whether seq reads as an accountSeq of GET /api/v1/accounts.
func ValidAccount(seq string) bool { return accountRe.MatchString(seq) }

// Trader returns the order capability of the account accountSeq, ErrAccount when it is not a number.
func (c *Client) Trader(accountSeq string) (*Trader, error) {
	if !ValidAccount(accountSeq) {
		return nil, ErrAccount
	}
	return &Trader{c: c, account: accountSeq}, nil
}

// orderID is an order id as a path segment takes it: Toss issues opaque URL-safe tokens.
const orderID = `[0-9A-Za-z_=\-]{1,200}`

var (
	orderIDRe     = regexp.MustCompile(`^` + orderID + `$`)
	orderPathRe   = regexp.MustCompile(`^/api/v1/orders/` + orderID + `$`)
	orderActionRe = regexp.MustCompile(`^/api/v1/orders/` + orderID + `/(cancel|modify)$`)
)

// traderRoute reports whether Trader may send method to path. Anything else, the change of a
// conditional order or the account list among them, is refused before a token is issued or a request
// is sent. Of the conditional orders it reaches the four calls the stops need: place, list, read and
// cancel (conditional.go).
func traderRoute(method, path string) bool {
	switch method {
	case http.MethodGet:
		return path == "/api/v1/orders" || path == "/api/v1/holdings" || path == "/api/v1/buying-power" ||
			orderPathRe.MatchString(path) || path == conditionalsPath || conditionalPathRe.MatchString(path)
	case http.MethodPost:
		return path == "/api/v1/orders" || orderActionRe.MatchString(path) || path == conditionalsPath
	case http.MethodDelete:
		return conditionalPathRe.MatchString(path)
	}
	return false
}

// APIError is an answer Toss refused: its HTTP status, error.code ("" when the body names none) and
// request id (what a support request quotes, "" when missing).
type APIError struct {
	Status    int
	Code      string
	RequestID string
}

func (e *APIError) Error() string { return fmt.Sprintf("toss: status %d %s", e.Status, e.Code) }

var (
	codeRe      = regexp.MustCompile(`^[0-9A-Za-z_\-]{1,64}$`)
	requestIDRe = regexp.MustCompile(`^[0-9A-Za-z_\-]{1,64}$`)
)

// apiError reads the error envelope of a refused answer. A code or request id that is not a plain
// token is dropped: both go to the ledger, the log and the alerts.
func apiError(status int, data []byte, header http.Header) *APIError {
	e := &APIError{Status: status}
	var env struct {
		Error struct {
			RequestID string `json:"requestId"`
			Code      string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &env)
	if codeRe.MatchString(env.Error.Code) {
		e.Code = env.Error.Code
	}
	e.RequestID = env.Error.RequestID
	if e.RequestID == "" {
		e.RequestID = header.Get("X-Request-Id")
	}
	if !requestIDRe.MatchString(e.RequestID) {
		e.RequestID = ""
	}
	return e
}

// do sends one traderRoute call with the account header and decodes result into out (nil: ignored). A
// call outside the allowlist is ErrPathNotAllowed, an answer Toss refused *APIError, and a request
// without an answer or with a malformed one brokerapi.ErrUpstream. Only a GET is sent again (after a
// 401 or a 429).
func (t *Trader) do(ctx context.Context, method, path, label string, q url.Values, in, out any) error {
	label = method + " " + label
	if !traderRoute(method, path) {
		log.Printf("toss %s: refused, outside the order allowlist", label)
		return ErrPathNotAllowed
	}
	r := call{method: method, path: path, query: q, account: t.account, again: method == http.MethodGet, label: label}
	if in != nil {
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		r.body = body
	}
	data, status, header, err := t.c.send(ctx, r)
	if err != nil {
		return err
	}
	if status/100 != 2 {
		e := apiError(status, data, header)
		hint := ""
		if status == http.StatusForbidden {
			hint = " (allowed IP?)"
		}
		log.Printf("toss %s: status %d %s%s", label, status, e.Code, hint)
		return e
	}
	if out == nil {
		return nil
	}
	return decodeResult(label, data, out)
}

// The states of an order (Order.Status). Toss may add others.
const (
	StatusPending        = "PENDING"
	StatusPendingCancel  = "PENDING_CANCEL"
	StatusPendingReplace = "PENDING_REPLACE"
	StatusPartialFilled  = "PARTIAL_FILLED" // open, or closed with a part filled (the order list tells)
	StatusFilled         = "FILLED"
	StatusCanceled       = "CANCELED"
	StatusRejected       = "REJECTED"
	StatusReplaced       = "REPLACED" // a modify replaced it with a new order id
)

// Order is one order as Toss reports it: in an order's detail, the order lists and a personal:order
// event. Price is 0 for a market order; Filled and AvgPrice are its cumulative fills, Commission and
// Tax what they cost so far, all in Currency. Toss reports fills per order, never one by one.
type Order struct {
	ID         string
	Symbol     string
	Side       string // "BUY" or "SELL"
	Type       string // "LIMIT" or "MARKET"
	Status     string
	Currency   string
	Quantity   float64
	Price      float64
	Filled     float64
	AvgPrice   float64
	Commission float64
	Tax        float64
	OrderedAt  time.Time
	FilledAt   time.Time // of the last fill, zero without one or when it does not read
}

type orderJSON struct {
	OrderID   string  `json:"orderId"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"`
	OrderType string  `json:"orderType"`
	Status    string  `json:"status"`
	Price     *string `json:"price"`
	Quantity  string  `json:"quantity"`
	Currency  string  `json:"currency"`
	OrderedAt string  `json:"orderedAt"`
	Execution struct {
		FilledQuantity     string  `json:"filledQuantity"`
		AverageFilledPrice *string `json:"averageFilledPrice"`
		Commission         *string `json:"commission"`
		Tax                *string `json:"tax"`
		FilledAt           *string `json:"filledAt"`
	} `json:"execution"`
}

// errMalformed is a field of an answer that does not read.
var errMalformed = errors.New("toss: malformed field")

// decimal reads a non-negative decimal string; nil or empty is 0.
func decimal(s *string) (float64, error) {
	if s == nil || strings.TrimSpace(*s) == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(*s), 64)
	if err != nil || !(v >= 0) || math.IsInf(v, 0) {
		return 0, errMalformed
	}
	return v, nil
}

func (j orderJSON) order() (Order, error) {
	o := Order{ID: j.OrderID, Symbol: j.Symbol, Side: j.Side, Type: j.OrderType, Status: j.Status, Currency: j.Currency}
	if !orderIDRe.MatchString(o.ID) || o.Symbol == "" || o.Status == "" {
		return Order{}, errMalformed
	}
	var err error
	if o.Quantity, err = decimal(&j.Quantity); err != nil {
		return Order{}, err
	}
	if o.Price, err = decimal(j.Price); err != nil {
		return Order{}, err
	}
	if o.Filled, err = decimal(&j.Execution.FilledQuantity); err != nil {
		return Order{}, err
	}
	if o.AvgPrice, err = decimal(j.Execution.AverageFilledPrice); err != nil {
		return Order{}, err
	}
	if o.Commission, err = decimal(j.Execution.Commission); err != nil {
		return Order{}, err
	}
	if o.Tax, err = decimal(j.Execution.Tax); err != nil {
		return Order{}, err
	}
	if j.OrderedAt != "" {
		if o.OrderedAt, err = time.Parse(time.RFC3339, j.OrderedAt); err != nil {
			return Order{}, errMalformed
		}
	}
	if at := j.Execution.FilledAt; at != nil {
		// Only the day of a sale made in the app is told by it: an order is followed without it.
		if t, err := time.Parse(time.RFC3339, *at); err == nil {
			o.FilledAt = t
		}
	}
	return o, nil
}

// NewOrder is an order to place: Quantity shares of Symbol at the limit Price, or at the market when
// Price is "". Quantity and Price are decimals as Toss takes them (KRW prices whole won on the tick).
// ClientOrderID is the idempotency key and is required: within 10 minutes Toss answers the same key
// and order with the first order instead of placing a second.
type NewOrder struct {
	ClientOrderID string
	Symbol        string
	Side          string // "BUY" or "SELL"
	Quantity      string
	Price         string
}

var (
	clientOrderIDRe = regexp.MustCompile(`^[0-9A-Za-z_\-]{1,36}$`)
	symbolRe        = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.\-]{0,11}$`)
	decimalRe       = regexp.MustCompile(`^[0-9]{1,18}(\.[0-9]{1,6})?$`)
)

// ErrOrder is an order request Trader does not send: a missing or malformed key, symbol, side,
// quantity or price.
var ErrOrder = errors.New("toss order request is malformed")

func orderType(price string) string {
	if price == "" {
		return "MARKET"
	}
	return "LIMIT"
}

// Place sends one day order (POST /api/v1/orders) and returns Toss's order id. It is sent once. An
// *APIError is Toss's refusal (request-in-progress and idempotency-key-conflict among its codes do not
// say the order is not placed); any other error leaves the outcome unknown: the caller sends the same
// order with the same key again.
func (t *Trader) Place(ctx context.Context, o NewOrder) (string, error) {
	if !clientOrderIDRe.MatchString(o.ClientOrderID) || !symbolRe.MatchString(o.Symbol) || o.Side != "BUY" && o.Side != "SELL" ||
		!decimalRe.MatchString(o.Quantity) || o.Price != "" && !decimalRe.MatchString(o.Price) {
		return "", ErrOrder
	}
	body := struct {
		ClientOrderID string `json:"clientOrderId"`
		Symbol        string `json:"symbol"`
		Side          string `json:"side"`
		OrderType     string `json:"orderType"`
		TimeInForce   string `json:"timeInForce"`
		Quantity      string `json:"quantity"`
		Price         string `json:"price,omitempty"`
	}{o.ClientOrderID, o.Symbol, o.Side, orderType(o.Price), "DAY", o.Quantity, o.Price}
	var res struct {
		OrderID       string  `json:"orderId"`
		ClientOrderID *string `json:"clientOrderId"`
	}
	if err := t.do(ctx, http.MethodPost, "/api/v1/orders", "/api/v1/orders", nil, body, &res); err != nil {
		return "", err
	}
	if !orderIDRe.MatchString(res.OrderID) || res.ClientOrderID != nil && *res.ClientOrderID != o.ClientOrderID {
		log.Print("toss POST /api/v1/orders: the answer is not this order's")
		return "", brokerapi.ErrUpstream
	}
	return res.OrderID, nil
}

// operate posts a cancel or a modify of an order and returns the id Toss gives the operation, which is
// another id than the order's.
func (t *Trader) operate(ctx context.Context, id, action string, body any) (string, error) {
	if !orderIDRe.MatchString(id) {
		return "", ErrPathNotAllowed
	}
	var res struct {
		OrderID string `json:"orderId"`
	}
	if err := t.do(ctx, http.MethodPost, "/api/v1/orders/"+id+"/"+action, "/api/v1/orders/{id}/"+action, nil, body, &res); err != nil {
		return "", err
	}
	return res.OrderID, nil
}

// Cancel asks to cancel an open order (POST /api/v1/orders/{id}/cancel). It is sent once.
func (t *Trader) Cancel(ctx context.Context, id string) (string, error) {
	return t.operate(ctx, id, "cancel", struct{}{})
}

// Change is what a modify sets: the order's new limit Price ("" turns it into a market order) and, for
// a KRX order, its new Quantity (required there; Toss takes none for a US order).
type Change struct {
	Quantity string
	Price    string
}

// Modify changes the price or quantity of an open order (POST /api/v1/orders/{id}/modify) and returns
// the id of the order that replaces it. It is sent once. The engine does not call it: an order of its
// own that was replaced is one its ledger cannot follow.
func (t *Trader) Modify(ctx context.Context, id string, c Change) (string, error) {
	if c.Quantity != "" && !decimalRe.MatchString(c.Quantity) || c.Price != "" && !decimalRe.MatchString(c.Price) {
		return "", ErrOrder
	}
	return t.operate(ctx, id, "modify", struct {
		OrderType string `json:"orderType"`
		Quantity  string `json:"quantity,omitempty"`
		Price     string `json:"price,omitempty"`
	}{orderType(c.Price), c.Quantity, c.Price})
}

// Order reads one order in any state, fills included (GET /api/v1/orders/{id}).
func (t *Trader) Order(ctx context.Context, id string) (Order, error) {
	if !orderIDRe.MatchString(id) {
		return Order{}, ErrPathNotAllowed
	}
	var j orderJSON
	if err := t.do(ctx, http.MethodGet, "/api/v1/orders/"+id, "/api/v1/orders/{id}", nil, nil, &j); err != nil {
		return Order{}, err
	}
	o, err := j.order()
	if err != nil {
		log.Print("toss GET /api/v1/orders/{id}: malformed order")
		return Order{}, brokerapi.ErrUpstream
	}
	return o, nil
}

// OrderQuery selects orders of the account: Status "OPEN" (all of them, no paging) or "CLOSED" (Limit
// 1 to 100 a page, 20 when 0, continued with Cursor), of Symbol and ordered From to To (YYYY-MM-DD,
// Seoul) when set. Orders placed in the app are among them.
type OrderQuery struct {
	Status   string
	Symbol   string
	From, To string
	Cursor   string
	Limit    int
}

// OrderPage is one page of orders; Cursor continues a closed list when More.
type OrderPage struct {
	Orders []Order
	Cursor string
	More   bool
}

var dateRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// Orders lists orders (GET /api/v1/orders): the open ones, or a page of the closed ones with their
// fills.
func (t *Trader) Orders(ctx context.Context, q OrderQuery) (OrderPage, error) {
	if q.Status != "OPEN" && q.Status != "CLOSED" || q.Symbol != "" && !symbolRe.MatchString(q.Symbol) ||
		q.From != "" && !dateRe.MatchString(q.From) || q.To != "" && !dateRe.MatchString(q.To) || q.Limit < 0 || q.Limit > 100 {
		return OrderPage{}, ErrOrder
	}
	v := url.Values{"status": {q.Status}}
	for name, value := range map[string]string{"symbol": q.Symbol, "from": q.From, "to": q.To, "cursor": q.Cursor} {
		if value != "" {
			v.Set(name, value)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var res struct {
		Orders     []orderJSON `json:"orders"`
		NextCursor *string     `json:"nextCursor"`
		HasNext    bool        `json:"hasNext"`
	}
	if err := t.do(ctx, http.MethodGet, "/api/v1/orders", "/api/v1/orders", v, nil, &res); err != nil {
		return OrderPage{}, err
	}
	page := OrderPage{Orders: make([]Order, 0, len(res.Orders)), More: res.HasNext}
	if res.NextCursor != nil {
		page.Cursor = *res.NextCursor
	}
	for _, j := range res.Orders {
		o, err := j.order()
		if err != nil {
			log.Print("toss GET /api/v1/orders: malformed order")
			return OrderPage{}, brokerapi.ErrUpstream
		}
		page.Orders = append(page.Orders, o)
	}
	return page, nil
}

// Holding is one stock the account holds: shares and their average purchase price in Currency.
type Holding struct {
	Symbol   string
	Market   string // "KR" or "US"
	Currency string
	Quantity float64
	AvgPrice float64
}

// Holdings reads the stocks the account holds (GET /api/v1/holdings), whoever bought them.
func (t *Trader) Holdings(ctx context.Context) ([]Holding, error) {
	var res struct {
		Items []struct {
			Symbol   string `json:"symbol"`
			Market   string `json:"marketCountry"`
			Currency string `json:"currency"`
			Quantity string `json:"quantity"`
			AvgPrice string `json:"averagePurchasePrice"`
		} `json:"items"`
	}
	if err := t.do(ctx, http.MethodGet, "/api/v1/holdings", "/api/v1/holdings", nil, nil, &res); err != nil {
		return nil, err
	}
	out := make([]Holding, 0, len(res.Items))
	for _, it := range res.Items {
		quantity, err := decimal(&it.Quantity)
		avg, err2 := decimal(&it.AvgPrice)
		if err != nil || err2 != nil || it.Symbol == "" {
			log.Print("toss GET /api/v1/holdings: malformed holding")
			return nil, brokerapi.ErrUpstream
		}
		out = append(out, Holding{Symbol: it.Symbol, Market: it.Market, Currency: it.Currency, Quantity: quantity, AvgPrice: avg})
	}
	return out, nil
}

// BuyingPower reads the cash the account can buy with in currency ("KRW" or "USD"), without margin
// (GET /api/v1/buying-power).
func (t *Trader) BuyingPower(ctx context.Context, currency string) (float64, error) {
	if currency != "KRW" && currency != "USD" {
		return 0, ErrOrder
	}
	var res struct {
		Cash *string `json:"cashBuyingPower"`
	}
	if err := t.do(ctx, http.MethodGet, "/api/v1/buying-power", "/api/v1/buying-power", url.Values{"currency": {currency}}, nil, &res); err != nil {
		return 0, err
	}
	cash, err := decimal(res.Cash)
	if err != nil || res.Cash == nil {
		log.Print("toss GET /api/v1/buying-power: malformed amount")
		return 0, brokerapi.ErrUpstream
	}
	return cash, nil
}
