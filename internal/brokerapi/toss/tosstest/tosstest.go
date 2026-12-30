// Package tosstest is a made-up Toss Securities Open API for tests: the token endpoint, the order, order
// history, conditional order and asset endpoints of one account and its personal:order stream, kept in
// memory. It answers as the public documentation (openapi.json 1.2.32, asyncapi.json) describes them;
// nothing in it reaches Toss, and every account, order and amount in it is made up.
package tosstest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Account is the one account the server knows.
const Account = "7"

// Request is one request the server received.
type Request struct {
	Method  string
	Path    string
	Query   string
	Auth    string // the Authorization header
	Account string // the X-Tossinvest-Account header
	Body    string
}

// order is one order of the account: key and body are the clientOrderId and request it was placed
// with, filled and amount its cumulative fills, open whether the open list has it, at when it was
// ordered and filledAt when it last filled (the server's clock then).
type order struct {
	id, key, body             string
	symbol, side, typ, status string
	quantity, price           string
	filled, amount            float64
	open                      bool
	at, filledAt              string
}

// orderedAt is when an order was ordered unless a test set the clock (At).
const orderedAt = "2026-12-21T10:00:00+09:00"

// Server is the made-up API. Its methods are safe to call while a client talks to it.
type Server struct {
	URL string // the REST base URL
	WS  string // the stream URL

	t      testing.TB
	mu     sync.Mutex
	seq    int
	tokens int
	orders []*order
	reqs   []Request
	held   map[string]float64
	answer func(Request) (int, string)
	lose   int // order placements still to answer with a 500 after placing the order
	clock  string
	// The conditional orders (conditional.go): loseStops placements still to answer with a 500 after
	// placing, last the latest trade of a symbol when a test set one.
	stops     []*stop
	loseStops int
	// holdStops answers new placements with a 500 and keeps them in held back until ReleaseStops.
	holdStops bool
	heldBack  []*stop
	last      map[string]float64
	cash      map[string]string // the buying power by currency, when a test set one
	streams   map[*websocket.Conn]bool
	dials     int
	frames    []string // text frames the clients sent, declarations and pings
}

// New starts the server; it stops with the test.
func New(t testing.TB) *Server {
	s := &Server{t: t, held: map[string]float64{}, cash: map[string]string{}, streams: map[*websocket.Conn]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	s.URL, s.WS = srv.URL, srv.URL+"/ws/v1"
	return s
}

// Answer makes the server refuse the requests f picks: a status other than 0 is answered instead, with
// code as the error's code. nil answers everything normally again.
func (s *Server) Answer(f func(Request) (status int, code string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// LoseAnswers makes the server place the next n new orders and then answer 500, as a lost answer does.
func (s *Server) LoseAnswers(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lose = n
}

// Requests are the requests received so far, the token requests among them.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Count is how many requests of method to path were received.
func (s *Server) Count(method, path string) int {
	n := 0
	for _, r := range s.Requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// Cash sets the buying power the account has in currency ("KRW" or "USD"), a decimal as Toss writes
// it. Without one every currency has 1234567.
func (s *Server) Cash(currency, amount string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cash[currency] = amount
}

// Tokens is how many access tokens were issued.
func (s *Server) Tokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokens
}

func fail(w http.ResponseWriter, status int, code, requestID string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"requestId": requestID, "code": code, "message": "made-up"}})
}

func result(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": v})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws/v1" {
		s.stream(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"),
		Account: r.Header.Get("X-Tossinvest-Account"), Body: string(body)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, req)
	requestID := fmt.Sprintf("req-%d", len(s.reqs))
	if r.URL.Path == "/oauth2/token" {
		s.tokens++
		fmt.Fprintf(w, `{"access_token":"made-up-token-%d","expires_in":3600}`, s.tokens)
		return
	}
	if s.answer != nil {
		if status, code := s.answer(req); status != 0 {
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "0")
			}
			fail(w, status, code, requestID)
			return
		}
	}
	switch {
	case req.Auth != fmt.Sprintf("Bearer made-up-token-%d", s.tokens):
		fail(w, http.StatusUnauthorized, "token-revoked", requestID)
		return
	case req.Account == "":
		fail(w, http.StatusBadRequest, "account-header-required", requestID)
		return
	case req.Account != Account:
		fail(w, http.StatusNotFound, "account-not-found", requestID)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/conditional-orders"); ok && (rest == "" || rest[0] == '/') {
		s.conditional(w, r, req, strings.TrimPrefix(rest, "/"), requestID)
		return
	}
	id, action := "", ""
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/orders/"); ok {
		id, action, _ = strings.Cut(rest, "/")
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orders":
		s.place(w, req, requestID)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/orders":
		q := r.URL.Query()
		list := []any{}
		for _, o := range s.orders {
			if o.open == (q.Get("status") == "OPEN") && (q.Get("symbol") == "" || q.Get("symbol") == o.symbol) {
				list = append(list, o.json())
			}
		}
		result(w, map[string]any{"orders": list, "nextCursor": nil, "hasNext": false})
	case r.Method == http.MethodGet && id != "" && action == "":
		if o := s.find(id); o != nil {
			result(w, o.json())
		} else {
			fail(w, http.StatusNotFound, "order-not-found", requestID)
		}
	case r.Method == http.MethodPost && (action == "cancel" || action == "modify"):
		s.operate(w, id, action, req, requestID)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/holdings":
		held := map[string]float64{}
		for symbol, n := range s.held {
			held[symbol] += n
		}
		for _, o := range s.orders {
			if o.side == "BUY" {
				held[o.symbol] += o.filled
			} else {
				held[o.symbol] -= o.filled
			}
		}
		items := []any{}
		for symbol, n := range held {
			if n > 0 {
				items = append(items, map[string]any{"symbol": symbol, "name": "made-up", "marketCountry": market(symbol),
					"currency": currency(symbol), "quantity": num(n), "lastPrice": "1", "averagePurchasePrice": "1"})
			}
		}
		result(w, map[string]any{"items": items})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/buying-power":
		of := r.URL.Query().Get("currency")
		cash, ok := s.cash[of]
		if !ok {
			cash = "1234567"
		}
		result(w, map[string]any{"currency": of, "cashBuyingPower": cash})
	default:
		s.t.Errorf("tosstest: unexpected %s %s", r.Method, r.URL.Path)
		fail(w, http.StatusNotFound, "edge-blocked", requestID)
	}
}

func currency(symbol string) string {
	if symbol != "" && symbol[0] >= '0' && symbol[0] <= '9' || strings.HasPrefix(symbol, "A0") {
		return "KRW"
	}
	return "USD"
}

func market(symbol string) string {
	if currency(symbol) == "KRW" {
		return "KR"
	}
	return "US"
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func (s *Server) find(id string) *order {
	for _, o := range s.orders {
		if o.id == id {
			return o
		}
	}
	return nil
}

func (s *Server) nextID(kind string) string {
	s.seq++
	return fmt.Sprintf("%s_%d-made-up", kind, s.seq)
}

// At sets the server's clock: the orders placed from now on are ordered at t.
func (s *Server) At(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock = t.Format(time.RFC3339)
}

// now is the server's clock; the caller holds the lock.
func (s *Server) now() string {
	if s.clock == "" {
		return orderedAt
	}
	return s.clock
}

// place answers POST /api/v1/orders with Toss's idempotency: the same clientOrderId with the same body
// is the first order again, with another body a conflict.
func (s *Server) place(w http.ResponseWriter, req Request, requestID string) {
	var in struct {
		ClientOrderID string  `json:"clientOrderId"`
		Symbol        string  `json:"symbol"`
		Side          string  `json:"side"`
		OrderType     string  `json:"orderType"`
		TimeInForce   string  `json:"timeInForce"`
		Quantity      string  `json:"quantity"`
		Price         *string `json:"price"`
	}
	if json.Unmarshal([]byte(req.Body), &in) != nil || in.Symbol == "" || in.Quantity == "" ||
		in.Side != "BUY" && in.Side != "SELL" || in.OrderType == "LIMIT" != (in.Price != nil) {
		fail(w, http.StatusBadRequest, "invalid-request", requestID)
		return
	}
	for _, o := range s.orders {
		if in.ClientOrderID != "" && o.key == in.ClientOrderID {
			if o.body != req.Body {
				fail(w, http.StatusUnprocessableEntity, "idempotency-key-conflict", requestID)
				return
			}
			result(w, map[string]any{"orderId": o.id, "clientOrderId": o.key})
			return
		}
	}
	o := &order{id: s.nextID("ord"), key: in.ClientOrderID, body: req.Body, symbol: in.Symbol, side: in.Side, typ: in.OrderType,
		status: "PENDING", quantity: in.Quantity, open: true, at: s.now()}
	if in.Price != nil {
		o.price = *in.Price
	}
	s.orders = append(s.orders, o)
	s.emit("PENDING", o)
	if s.lose > 0 {
		s.lose--
		fail(w, http.StatusInternalServerError, "internal-error", requestID)
		return
	}
	var key any
	if o.key != "" {
		key = o.key
	}
	result(w, map[string]any{"orderId": o.id, "clientOrderId": key})
}

func (s *Server) operate(w http.ResponseWriter, id, action string, req Request, requestID string) {
	o := s.find(id)
	switch {
	case o == nil:
		fail(w, http.StatusNotFound, "order-not-found", requestID)
		return
	case o.status == "FILLED":
		fail(w, http.StatusConflict, "already-filled", requestID)
		return
	case !o.open:
		fail(w, http.StatusConflict, "already-canceled", requestID)
		return
	}
	operation := s.nextID("op")
	if action == "cancel" {
		o.status, o.open = "CANCELED", false
		s.emit("CANCELED", o)
		result(w, map[string]any{"orderId": operation})
		return
	}
	var in struct {
		Quantity string  `json:"quantity"`
		Price    *string `json:"price"`
	}
	_ = json.Unmarshal([]byte(req.Body), &in)
	s.replace(o, operation, in.Quantity, in.Price)
	result(w, map[string]any{"orderId": operation})
}

// replace ends the open order o as REPLACED: it goes on as the order id, of quantity and price where given.
// The caller holds the lock.
func (s *Server) replace(o *order, id, quantity string, price *string) {
	o.status, o.open = "REPLACED", false
	next := &order{id: id, symbol: o.symbol, side: o.side, typ: o.typ, status: "PENDING", quantity: o.quantity, price: o.price,
		open: true, at: s.now()}
	if quantity != "" {
		next.quantity = quantity
	}
	if price != nil {
		next.price = *price
	}
	s.orders = append(s.orders, next)
	s.emit("REPLACED", o)
}

func (o *order) json() map[string]any {
	var price, avg, filledAt any
	if o.price != "" {
		price = o.price
	}
	if o.filled > 0 {
		avg, filledAt = num(o.amount/o.filled), o.filledAt
	}
	return map[string]any{"orderId": o.id, "symbol": o.symbol, "side": o.side, "orderType": o.typ, "timeInForce": "DAY",
		"status": o.status, "price": price, "quantity": o.quantity, "orderAmount": nil, "currency": currency(o.symbol),
		"orderedAt": o.at, "canceledAt": nil,
		"execution": map[string]any{"filledQuantity": num(o.filled), "averageFilledPrice": avg, "filledAmount": num(o.amount),
			"commission": "0", "tax": "0", "filledAt": filledAt, "settlementDate": nil}}
}

// ---- what the made-up exchange and the owner do ----

// OrderIDs are the ids of the orders the server holds, in the order they were placed.
func (s *Server) OrderIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.orders))
	for i, o := range s.orders {
		out[i] = o.id
	}
	return out
}

// Order is one order as a test sees it: Key is the clientOrderId of one the API client placed, "" for the
// owner's and a stop's.
type Order struct {
	ID, Key, Symbol, Side, Status string
	Quantity, Price               string
	Filled, Amount                float64
	Open                          bool
}

// Orders are the orders the server holds, in the order they were placed.
func (s *Server) Orders() []Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Order, len(s.orders))
	for i, o := range s.orders {
		out[i] = Order{ID: o.id, Key: o.key, Symbol: o.symbol, Side: o.side, Status: o.status, Quantity: o.quantity, Price: o.price,
			Filled: o.filled, Amount: o.amount, Open: o.open}
	}
	return out
}

// Fill fills quantity more shares of the order id at price and sends the event.
func (s *Server) Fill(id string, quantity, price float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.find(id)
	if o == nil || !o.open {
		s.t.Fatalf("tosstest: no open order %s to fill", id)
	}
	o.filled += quantity
	o.filledAt = s.now()
	o.amount += quantity * price
	total, _ := strconv.ParseFloat(o.quantity, 64)
	if o.filled >= total {
		o.status, o.open = "FILLED", false
		s.completeStop(o.id)
		s.emit("FILL", o)
		return
	}
	o.status = "PARTIAL_FILLED"
	s.emit("PARTIAL_FILL", o)
}

// Expire ends the open order id as the end of its day does: canceled, or still PARTIAL_FILLED when a
// part of it filled, and no longer among the open orders.
func (s *Server) Expire(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.find(id)
	if o == nil || !o.open {
		s.t.Fatalf("tosstest: no open order %s to expire", id)
	}
	o.open = false
	if o.filled == 0 {
		o.status = "CANCELED"
	}
	s.completeStop(o.id)
	s.emit("CANCELED", o)
}

// SetStatus sets the status of the order id as it is, closing the order unless it stays open.
func (s *Server) SetStatus(id, status string, open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.find(id)
	if o == nil {
		s.t.Fatalf("tosstest: no order %s", id)
	}
	o.status, o.open = status, open
}

// PlaceInTheApp opens an order the API client did not place, as the owner does in the app.
func (s *Server) PlaceInTheApp(symbol, side, quantity, price string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := &order{id: s.nextID("app"), symbol: symbol, side: side, typ: "LIMIT", status: "PENDING", quantity: quantity, price: price,
		open: true, at: s.now()}
	s.orders = append(s.orders, o)
	return o.id
}

// ChangeInTheApp changes the open order id as the owner does in the app, to quantity shares at price, and
// returns the order it goes on as.
func (s *Server) ChangeInTheApp(id, quantity, price string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.find(id)
	if o == nil || !o.open {
		s.t.Fatalf("tosstest: no open order %s to change", id)
	}
	next := s.nextID("app")
	s.replace(o, next, quantity, &price)
	return next
}

// Hold makes the account hold quantity more shares of symbol than its orders filled (negative: fewer).
func (s *Server) Hold(symbol string, quantity float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held[symbol] += quantity
}

// ---- the stream ----

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.dials++
	ok := r.Header.Get("Authorization") == fmt.Sprintf("Bearer made-up-token-%d", s.tokens)
	s.mu.Unlock()
	if !ok {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	defer func() {
		s.mu.Lock()
		delete(s.streams, conn)
		s.mu.Unlock()
	}()
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		s.mu.Lock()
		s.frames = append(s.frames, string(data))
		s.mu.Unlock()
		if string(data) == "PING" {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"pong"}`))
			continue
		}
		var items []struct {
			Type  string   `json:"type"`
			Codes []string `json:"codes"`
		}
		if json.Unmarshal(data, &items) != nil {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":{"code":"wrong-format"}}`))
			continue
		}
		subscribed, rejected := []string{}, []any{}
		for _, it := range items {
			for _, code := range it.Codes {
				if it.Type == "personal:order" && code == Account {
					subscribed = append(subscribed, it.Type+":"+code)
				} else {
					rejected = append(rejected, map[string]string{"target": it.Type + ":" + code, "code": "account-not-found"})
				}
			}
		}
		ack, _ := json.Marshal(map[string]any{"type": "subscriptions", "subscribed": subscribed, "rejected": rejected})
		s.mu.Lock()
		s.streams[conn] = len(subscribed) > 0
		_ = conn.Write(r.Context(), websocket.MessageText, ack)
		s.mu.Unlock()
	}
}

// emit sends the order event to the subscribed streams; the caller holds the lock.
func (s *Server) emit(event string, o *order) {
	frame, _ := json.Marshal(map[string]any{"type": "message", "topic": "personal:order:" + Account,
		"data": map[string]any{"event": event, "accountSeq": Account, "order": o.json()}})
	s.send(string(frame))
}

func (s *Server) send(frame string) {
	for conn, subscribed := range s.streams {
		if subscribed {
			_ = conn.Write(context.Background(), websocket.MessageText, []byte(frame))
		}
	}
}

// Send sends a raw text frame to the subscribed streams.
func (s *Server) Send(frame string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.send(frame)
}

// DropStreams closes every open stream, as a lost connection does.
func (s *Server) DropStreams() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.streams {
		_ = conn.CloseNow()
		delete(s.streams, conn)
	}
}

// Streams is how many stream handshakes were received and how many streams are subscribed now.
func (s *Server) Streams() (dials, subscribed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ok := range s.streams {
		if ok {
			subscribed++
		}
	}
	return s.dials, subscribed
}

// Frames are the text frames the stream clients sent: declarations and pings.
func (s *Server) Frames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.frames...)
}
