package tosstest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
)

// stop is one conditional order of the account: key and body are the clientOrderId and request it was
// placed with, orderID the order its trigger placed, gone whether it was canceled (no read shows it).
type stop struct {
	id, key, body         string
	typ, symbol, quantity string
	orderType, expire     string
	trigger, price        string
	status                string
	orderID               string
	gone                  bool
	at                    string // when it was placed
}

// Stop is one conditional order as a test sees it.
type Stop struct {
	ID, Key                   string
	Type, Symbol              string
	Quantity, Trigger, Price  string
	OrderType, Expire, Status string
	OrderID                   string
	Gone                      bool
}

func (c *stop) open() bool {
	switch c.status {
	case "WATCHING", "PAUSED", "ORDERING", "ORDERED":
		return true
	}
	return false
}

func (c *stop) json() map[string]any {
	var price, orderID any
	if c.price != "" {
		price = c.price
	}
	if c.orderID != "" {
		orderID = c.orderID
	}
	return map[string]any{"conditionalOrderId": c.id, "type": c.typ, "status": c.status, "symbol": c.symbol,
		"market": market(c.symbol), "quantity": c.quantity, "orderType": c.orderType, "expireDate": c.expire,
		"first": map[string]any{"type": "STOP", "status": c.status, "orderSide": "SELL", "triggerPrice": c.trigger,
			"targetProfitRate": nil, "orderPrice": price, "triggeredOrderId": orderID},
		"second": nil, "createdAt": c.at}
}

func (s *Server) findStop(id string) *stop {
	for _, c := range s.stops {
		if c.id == id && !c.gone {
			return c
		}
	}
	return nil
}

// conditional answers the conditional order endpoints: POST and GET /api/v1/conditional-orders, and GET
// and DELETE of one. The caller holds the lock.
func (s *Server) conditional(w http.ResponseWriter, r *http.Request, req Request, id, requestID string) {
	switch {
	case id == "" && r.Method == http.MethodPost:
		s.placeStop(w, req, requestID)
	case id == "" && r.Method == http.MethodGet:
		q := r.URL.Query()
		status := q.Get("status")
		if status != "OPEN" && status != "CLOSED" {
			fail(w, http.StatusBadRequest, "invalid-request", requestID)
			return
		}
		var all []*stop
		for _, c := range s.stops {
			if !c.gone && c.open() == (status == "OPEN") && (q.Get("symbol") == "" || q.Get("symbol") == c.symbol) {
				all = append(all, c)
			}
		}
		// The cursor is the offset of the next page.
		from, _ := strconv.Atoi(q.Get("cursor"))
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil {
			limit = 20
		}
		from = min(max(from, 0), len(all))
		to := min(from+limit, len(all))
		list := []any{}
		for _, c := range all[from:to] {
			list = append(list, c.json())
		}
		var next any
		if to < len(all) {
			next = strconv.Itoa(to)
		}
		result(w, map[string]any{"conditionalOrders": list, "nextCursor": next, "hasNext": to < len(all)})
	case r.Method == http.MethodGet:
		if c := s.findStop(id); c != nil {
			result(w, c.json())
		} else {
			fail(w, http.StatusNotFound, "conditional-order-not-found", requestID)
		}
	case r.Method == http.MethodDelete:
		c := s.findStop(id)
		switch {
		case c == nil:
			fail(w, http.StatusNotFound, "conditional-order-not-found", requestID)
		case c.status == "ORDERING" || !c.open():
			fail(w, http.StatusConflict, "already-processing", requestID)
		default:
			// A conditional order whose order is placed is canceled too; that order stays.
			c.gone = true
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		s.t.Errorf("tosstest: unexpected %s %s", r.Method, r.URL.Path)
		fail(w, http.StatusNotFound, "edge-blocked", requestID)
	}
}

// placeStop answers POST /api/v1/conditional-orders with the idempotency of an order: the same
// clientOrderId with the same body is the first conditional order again, with another body a conflict.
// A sell whose trigger is not below the symbol's latest trade (SetLast) is refused as already met.
func (s *Server) placeStop(w http.ResponseWriter, req Request, requestID string) {
	var in struct {
		Symbol        string `json:"symbol"`
		Type          string `json:"type"`
		Quantity      string `json:"quantity"`
		OrderType     string `json:"orderType"`
		ClientOrderID string `json:"clientOrderId"`
		ExpireDate    string `json:"expireDate"`
		First         *struct {
			OrderSide    string  `json:"orderSide"`
			TriggerPrice string  `json:"triggerPrice"`
			OrderPrice   *string `json:"orderPrice"`
		} `json:"first"`
		Second json.RawMessage `json:"second"`
	}
	if json.Unmarshal([]byte(req.Body), &in) != nil || in.Symbol == "" || in.Quantity == "" || in.ExpireDate == "" ||
		in.Type != "SINGLE" || len(in.Second) > 0 || in.First == nil || in.First.OrderSide != "SELL" || in.First.TriggerPrice == "" ||
		in.OrderType == "LIMIT" != (in.First.OrderPrice != nil) || in.OrderType != "LIMIT" && in.OrderType != "MARKET" {
		fail(w, http.StatusBadRequest, "invalid-request", requestID)
		return
	}
	for _, c := range s.stops {
		if in.ClientOrderID != "" && c.key == in.ClientOrderID {
			if c.body != req.Body {
				fail(w, http.StatusUnprocessableEntity, "idempotency-key-conflict", requestID)
				return
			}
			result(w, map[string]any{"conditionalOrderId": c.id, "clientOrderId": c.key})
			return
		}
	}
	trigger, _ := strconv.ParseFloat(in.First.TriggerPrice, 64)
	if last, ok := s.last[in.Symbol]; ok && trigger >= last {
		fail(w, http.StatusUnprocessableEntity, "condition-already-met", requestID)
		return
	}
	c := &stop{id: s.nextID("cond"), key: in.ClientOrderID, body: req.Body, typ: in.Type, symbol: in.Symbol, quantity: in.Quantity,
		orderType: in.OrderType, expire: in.ExpireDate, trigger: in.First.TriggerPrice, status: "WATCHING", at: s.now()}
	if in.First.OrderPrice != nil {
		c.price = *in.First.OrderPrice
	}
	if s.holdStops {
		if !slices.ContainsFunc(s.heldBack, func(x *stop) bool { return x.key == c.key }) {
			s.heldBack = append(s.heldBack, c)
		}
		fail(w, http.StatusInternalServerError, "internal-error", requestID)
		return
	}
	s.stops = append(s.stops, c)
	if s.loseStops > 0 {
		s.loseStops--
		fail(w, http.StatusInternalServerError, "internal-error", requestID)
		return
	}
	var key any
	if c.key != "" {
		key = c.key
	}
	result(w, map[string]any{"conditionalOrderId": c.id, "clientOrderId": key})
}

// completeStop closes the conditional order whose order id ended; the caller holds the lock.
func (s *Server) completeStop(orderID string) {
	for _, c := range s.stops {
		if c.orderID == orderID && c.status == "ORDERED" {
			c.status = "COMPLETED"
		}
	}
}

// ---- what the made-up exchange and the owner do with conditional orders ----

// LoseStopAnswers makes the server place the next n new conditional orders and then answer 500.
func (s *Server) LoseStopAnswers(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseStops = n
}

// HoldStops says whether new conditional orders are answered with a 500 and kept back until ReleaseStops:
// requests that arrive after the client gave them up.
func (s *Server) HoldStops(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdStops = on
}

// ReleaseStops places the conditional orders kept back, as of when they were sent, and returns how many.
func (s *Server) ReleaseStops() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.heldBack)
	s.stops = append(s.stops, s.heldBack...)
	s.heldBack = nil
	return n
}

// SetLast sets the latest trade of symbol: a stop whose trigger is not below it is refused as already met.
func (s *Server) SetLast(symbol string, price float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = map[string]float64{}
	}
	s.last[symbol] = price
}

// Stops are the conditional orders the server ever held, canceled ones among them, in the order they
// were placed.
func (s *Server) Stops() []Stop {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Stop, len(s.stops))
	for i, c := range s.stops {
		out[i] = Stop{ID: c.id, Key: c.key, Type: c.typ, Symbol: c.symbol, Quantity: c.quantity, Trigger: c.trigger, Price: c.price,
			OrderType: c.orderType, Expire: c.expire, Status: c.status, OrderID: c.orderID, Gone: c.gone}
	}
	return out
}

// Standing are the conditional orders that still watch their trigger.
func (s *Server) Standing() []Stop {
	var out []Stop
	for _, c := range s.Stops() {
		if !c.Gone && c.Status == "WATCHING" {
			out = append(out, c)
		}
	}
	return out
}

// Trigger fires the watching conditional order id as its price being touched does: Toss places its
// sell order, open until a test fills or expires it, and the conditional order is ORDERED. It returns
// the order's id.
func (s *Server) Trigger(id string) string { return s.TriggerFor(id, "") }

// TriggerFor is Trigger with an order of quantity shares, fewer than the conditional order's ("": as many): a
// broker that sells what the account has.
func (s *Server) TriggerFor(id, quantity string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.findStop(id)
	if c == nil || c.status != "WATCHING" && c.status != "ORDERING" {
		s.t.Fatalf("tosstest: no watching conditional order %s to trigger", id)
	}
	if quantity == "" {
		quantity = c.quantity
	}
	o := &order{id: s.nextID("ord"), symbol: c.symbol, side: "SELL", typ: c.orderType, status: "PENDING", quantity: quantity,
		price: c.price, open: true, at: s.now()}
	s.orders = append(s.orders, o)
	c.status, c.orderID = "ORDERED", o.id
	s.emit("PENDING", o)
	return o.id
}

// SetStopStatus sets the status of the conditional order id as it is.
func (s *Server) SetStopStatus(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.findStop(id)
	if c == nil {
		s.t.Fatalf("tosstest: no conditional order %s", id)
	}
	c.status = status
}

// CancelStopInTheApp cancels the conditional order id as the owner does in the app: no read shows it again.
func (s *Server) CancelStopInTheApp(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.findStop(id)
	if c == nil {
		s.t.Fatalf("tosstest: no conditional order %s", id)
	}
	c.gone = true
}

// PlaceStopLikeInTheApp opens one of the terms of like that lapses after expire, as the owner may in the app.
func (s *Server) PlaceStopLikeInTheApp(like Stop, expire string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &stop{id: s.nextID("appcond"), typ: like.Type, symbol: like.Symbol, quantity: like.Quantity, orderType: like.OrderType,
		expire: expire, trigger: like.Trigger, price: like.Price, status: "WATCHING", at: s.now()}
	s.stops = append(s.stops, c)
	return c.id
}

// PlaceStopInTheApp opens a conditional order the API client did not place, as the owner does in the app.
func (s *Server) PlaceStopInTheApp(typ, symbol, quantity, trigger string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &stop{id: s.nextID("appcond"), typ: typ, symbol: symbol, quantity: quantity, orderType: "MARKET", expire: "2027-06-30",
		trigger: trigger, status: "WATCHING", at: s.now()}
	s.stops = append(s.stops, c)
	return c.id
}
