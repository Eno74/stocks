package toss

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/brokerapi"
	"stocks/internal/brokerapi/toss/tosstest"
)

// fakeAccount is a Trader of the made-up Toss API's one account.
func fakeAccount(t *testing.T) (*tosstest.Server, *Client, *Trader) {
	t.Helper()
	fake := tosstest.New(t)
	c := New("made-up-id", "made-up-secret", fake.URL)
	tr, err := c.Trader(tosstest.Account)
	if err != nil {
		t.Fatal(err)
	}
	return fake, c, tr
}

// Trader reaches only its own calls: anything else is refused before a token is issued or a request sent.
func TestTraderRefusesCallsOutsideItsAllowlist(t *testing.T) {
	fake, c, tr := fakeAccount(t)
	ctx := context.Background()
	for _, call := range [][2]string{
		{"GET", "/api/v1/accounts"}, {"GET", "/api/v1/transactions"}, {"GET", "/api/v1/prices"},
		{"POST", "/api/v1/conditional-orders/x/modify"}, {"GET", "/api/v1/conditional-orders/x/modify"},
		{"PUT", "/api/v1/conditional-orders/x"}, {"POST", "/api/v1/conditional-orders/x"}, {"DELETE", "/api/v1/conditional-orders"},
		{"DELETE", "/api/v1/conditional-orders/a/b"}, {"DELETE", "/api/v1/conditional-orders/"}, {"PATCH", "/api/v1/conditional-orders/x"},
		{"GET", "/api/v1/conditional-orders/../accounts"},
		{"DELETE", "/api/v1/orders/ord_1"}, {"PUT", "/api/v1/orders"}, {"POST", "/api/v1/holdings"}, {"POST", "/api/v1/buying-power"},
		{"POST", "/api/v1/orders/ord_1"}, {"GET", "/api/v1/orders/ord_1/cancel"}, {"POST", "/api/v1/orders/ord_1/confirm"},
		{"GET", "/api/v1/orders/a/b"}, {"POST", "/api/v1/orders/../conditional-orders/cancel"}, {"GET", "/api/v1/orders/"},
		{"POST", "/api/v1/orders/a%2Fb/cancel"}, {"GET", "/api/v1/sellable-quantity"}, {"GET", "/oauth2/token"},
	} {
		if err := tr.do(ctx, call[0], call[1], call[1], nil, nil, nil); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("%s %s: err = %v, want ErrPathNotAllowed", call[0], call[1], err)
		}
	}
	for _, id := range []string{"", "a/b", "../accounts", "a b", "a?x=1", strings.Repeat("a", 201)} {
		if _, err := tr.Order(ctx, id); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Order(%q): err = %v", id, err)
		}
		if _, err := tr.Cancel(ctx, id); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Cancel(%q): err = %v", id, err)
		}
		if _, err := tr.Modify(ctx, id, Change{Quantity: "1", Price: "100"}); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Modify(%q): err = %v", id, err)
		}
		if _, err := tr.Conditional(ctx, id); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("Conditional(%q): err = %v", id, err)
		}
		if err := tr.CancelConditional(ctx, id); !errors.Is(err, ErrPathNotAllowed) {
			t.Errorf("CancelConditional(%q): err = %v", id, err)
		}
	}
	for _, account := range []string{"", " 7", "7a", "-1", "1 OR 1", "7\r\nX-Other: 1", strings.Repeat("9", 19)} {
		if tr, err := c.Trader(account); !errors.Is(err, ErrAccount) || tr != nil {
			t.Errorf("Trader(%q) = %v, %v", account, tr, err)
		}
	}
	if got := fake.Requests(); len(got) != 0 {
		t.Fatalf("refused calls sent %d requests: %+v", len(got), got)
	}
}

// Every call of Trader names its one account, shares the client's one token with Market, and only
// order placement, cancel and modify are POSTs. Market names no account.
func TestTraderSendsItsOneAccountAndSharesTheToken(t *testing.T) {
	fake, c, tr := fakeAccount(t)
	ctx := context.Background()
	id, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-1", Symbol: "A000001", Side: "BUY", Quantity: "3", Price: "10000"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-2", Symbol: "A000002", Side: "BUY", Quantity: "1", Price: "500"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Order(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Orders(ctx, OrderQuery{Status: "OPEN"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Holdings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.BuyingPower(ctx, "KRW"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Modify(ctx, second, Change{Quantity: "1", Price: "490"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	// The market-data capability of the same client: its path is not the fake's, only its headers matter.
	fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Path == "/api/v1/prices" {
			return http.StatusNotFound, "stock-not-found"
		}
		return 0, ""
	})
	var out any
	if err := c.Market().Get(ctx, "/api/v1/prices", nil, &out); !errors.Is(err, brokerapi.ErrNotFound) {
		t.Fatalf("market read: %v", err)
	}

	posts := map[string]bool{"/oauth2/token": true, "/api/v1/orders": true, "/api/v1/orders/" + id + "/cancel": true,
		"/api/v1/orders/" + second + "/modify": true}
	reqs := fake.Requests()
	for _, r := range reqs {
		switch {
		case r.Path == "/oauth2/token":
			if r.Account != "" {
				t.Errorf("the token request names an account")
			}
		case r.Path == "/api/v1/prices":
			if r.Account != "" {
				t.Errorf("Market sent the account header")
			}
		case r.Account != tosstest.Account:
			t.Errorf("%s %s: account header %q", r.Method, r.Path, r.Account)
		}
		if r.Method == http.MethodPost && !posts[r.Path] || r.Method != http.MethodPost && r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s", r.Method, r.Path)
		}
	}
	if fake.Tokens() != 1 {
		t.Fatalf("%d tokens issued, want the one the capabilities share", fake.Tokens())
	}
}

// An order goes out once, as a day order with its idempotency key and nothing that confirms a
// high-value order; the same key and order again is the first order.
func TestPlaceSendsOneDayOrderWithItsKey(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	limit := NewOrder{ClientOrderID: "0b9d4c1e-7a53-4f0e-9c5e-2f6a1d3b8e70", Symbol: "A000001", Side: "BUY", Quantity: "3", Price: "10000"}
	id, err := tr.Place(ctx, limit)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := tr.Place(ctx, limit); err != nil || again != id || len(fake.OrderIDs()) != 1 {
		t.Fatalf("the same key and order again: %q, %v, %d orders, want the first order %q", again, err, len(fake.OrderIDs()), id)
	}
	if _, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-2", Symbol: "ZZZZ", Side: "SELL", Quantity: "2"}); err != nil {
		t.Fatal(err)
	}
	var bodies []map[string]any
	for _, r := range fake.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/v1/orders" {
			var body map[string]any
			if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
		}
	}
	want := []map[string]any{
		{"clientOrderId": limit.ClientOrderID, "symbol": "A000001", "side": "BUY", "orderType": "LIMIT", "timeInForce": "DAY", "quantity": "3", "price": "10000"},
		{"clientOrderId": limit.ClientOrderID, "symbol": "A000001", "side": "BUY", "orderType": "LIMIT", "timeInForce": "DAY", "quantity": "3", "price": "10000"},
		{"clientOrderId": "key-2", "symbol": "ZZZZ", "side": "SELL", "orderType": "MARKET", "timeInForce": "DAY", "quantity": "2"},
	}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("order bodies = %v", bodies)
	}

	// The same key with another order is Toss's conflict, with its code and request id.
	other := limit
	other.Quantity = "4"
	var refused *APIError
	if _, err := tr.Place(ctx, other); !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity ||
		refused.Code != "idempotency-key-conflict" || refused.RequestID == "" {
		t.Fatalf("another order with the same key: %v", err)
	}

	// An order without a key, or one that does not read, is never sent.
	sent := len(fake.Requests())
	for _, o := range []NewOrder{
		{Symbol: "A000001", Side: "BUY", Quantity: "1", Price: "100"},
		{ClientOrderID: strings.Repeat("k", 37), Symbol: "A000001", Side: "BUY", Quantity: "1", Price: "100"},
		{ClientOrderID: "key 3", Symbol: "A000001", Side: "BUY", Quantity: "1", Price: "100"},
		{ClientOrderID: "key-3", Symbol: "A000001", Side: "buy", Quantity: "1", Price: "100"},
		{ClientOrderID: "key-3", Symbol: "A000001", Side: "BUY", Quantity: "-1", Price: "100"},
		{ClientOrderID: "key-3", Symbol: "A000001", Side: "BUY", Quantity: "1", Price: "1e5"},
		{ClientOrderID: "key-3", Symbol: "A0/..", Side: "BUY", Quantity: "1", Price: "100"},
	} {
		if _, err := tr.Place(ctx, o); !errors.Is(err, ErrOrder) {
			t.Errorf("Place(%+v): err = %v, want ErrOrder", o, err)
		}
	}
	if len(fake.Requests()) != sent {
		t.Fatal("a malformed order was sent")
	}
}

// An order request that fails is not sent again by the client, whatever the failure: the caller decides.
// A read is sent again after a rejected token (with a new one) and after a 429.
func TestOnlyReadsAreSentAgain(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	id, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-1", Symbol: "A000001", Side: "BUY", Quantity: "3", Price: "10000"})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		var mu sync.Mutex
		failed := map[string]int{}
		fake.Answer(func(r tosstest.Request) (int, string) {
			mu.Lock()
			defer mu.Unlock()
			key := r.Method + " " + r.Path
			failed[key]++
			if failed[key] == 1 {
				return status, "made-up-failure"
			}
			return 0, ""
		})
		posts := fake.Count("POST", "/api/v1/orders")
		cancels := fake.Count("POST", "/api/v1/orders/"+id+"/cancel")
		var refused *APIError
		if _, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-9", Symbol: "A000002", Side: "BUY", Quantity: "1", Price: "500"}); !errors.As(err, &refused) ||
			refused.Status != status || refused.Code != "made-up-failure" {
			t.Fatalf("status %d on an order: err = %v", status, err)
		}
		if _, err := tr.Cancel(ctx, id); !errors.As(err, &refused) || refused.Status != status {
			t.Fatalf("status %d on a cancel: err = %v", status, err)
		}
		if got := fake.Count("POST", "/api/v1/orders") - posts; got != 1 {
			t.Fatalf("status %d: the order was sent %d times", status, got)
		}
		if got := fake.Count("POST", "/api/v1/orders/"+id+"/cancel") - cancels; got != 1 {
			t.Fatalf("status %d: the cancel was sent %d times", status, got)
		}
		reads := fake.Count("GET", "/api/v1/orders/"+id)
		o, err := tr.Order(ctx, id)
		if sentAgain := status != http.StatusInternalServerError; (err == nil) != sentAgain ||
			sentAgain && (o.ID != id || fake.Count("GET", "/api/v1/orders/"+id)-reads != 2) {
			t.Fatalf("status %d on a read: order %+v, err %v, sent %d times", status, o, err, fake.Count("GET", "/api/v1/orders/"+id)-reads)
		}
	}
	// Each 401 dropped the token: the next request took a new one.
	if fake.Tokens() < 3 {
		t.Fatalf("%d tokens issued", fake.Tokens())
	}
	if len(fake.OrderIDs()) != 1 {
		t.Fatalf("orders at the broker = %v", fake.OrderIDs())
	}
}

func TestTraderReadsOrdersFillsHoldingsAndCash(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	id, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-1", Symbol: "A000001", Side: "BUY", Quantity: "3", Price: "10000"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := tr.Order(ctx, id)
	want := Order{ID: id, Symbol: "A000001", Side: "BUY", Type: "LIMIT", Status: StatusPending, Currency: "KRW", Quantity: 3, Price: 10_000,
		OrderedAt: time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)}
	if o.OrderedAt = o.OrderedAt.UTC(); err != nil || o != want {
		t.Fatalf("order = %+v, %v", o, err)
	}
	fake.Fill(id, 1, 9_990)
	if o, err = tr.Order(ctx, id); err != nil || o.Status != StatusPartialFilled || o.Filled != 1 || o.AvgPrice != 9_990 {
		t.Fatalf("partly filled order = %+v, %v", o, err)
	}
	open, err := tr.Orders(ctx, OrderQuery{Status: "OPEN", Symbol: "A000001"})
	if err != nil || len(open.Orders) != 1 || open.Orders[0].ID != id || open.More {
		t.Fatalf("open orders = %+v, %v", open, err)
	}
	if none, err := tr.Orders(ctx, OrderQuery{Status: "OPEN", Symbol: "A000002"}); err != nil || len(none.Orders) != 0 {
		t.Fatalf("open orders of another symbol = %+v, %v", none, err)
	}
	fake.Fill(id, 2, 10_000)
	closed, err := tr.Orders(ctx, OrderQuery{Status: "CLOSED", From: "2026-12-01", To: "2026-12-31", Limit: 100})
	if err != nil || len(closed.Orders) != 1 || closed.Orders[0].Status != StatusFilled || closed.Orders[0].Filled != 3 {
		t.Fatalf("closed orders = %+v, %v", closed, err)
	}
	if q := fake.Requests()[len(fake.Requests())-1].Query; q != "from=2026-12-01&limit=100&status=CLOSED&to=2026-12-31" {
		t.Fatalf("closed orders query = %q", q)
	}
	held, err := tr.Holdings(ctx)
	if err != nil || !slices.Equal(held, []Holding{{Symbol: "A000001", Market: "KR", Currency: "KRW", Quantity: 3, AvgPrice: 1}}) {
		t.Fatalf("holdings = %+v, %v", held, err)
	}
	if cash, err := tr.BuyingPower(ctx, "KRW"); err != nil || cash != 1_234_567 {
		t.Fatalf("buying power = %v, %v", cash, err)
	}

	var refused *APIError
	if _, err := tr.Cancel(ctx, id); !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "already-filled" {
		t.Fatalf("cancel of a filled order: %v", err)
	}
	if _, err := tr.Order(ctx, "ord_404"); !errors.As(err, &refused) || refused.Status != http.StatusNotFound || refused.Code != "order-not-found" {
		t.Fatalf("an unknown order: %v", err)
	}
	// A modify replaces the order: the answer is the new order's id, and the old one says REPLACED.
	second, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-2", Symbol: "A000002", Side: "SELL", Quantity: "5", Price: "500"})
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := tr.Modify(ctx, second, Change{Quantity: "4", Price: "510"})
	if err != nil || replaced == second {
		t.Fatalf("modify = %q, %v", replaced, err)
	}
	if o, err := tr.Order(ctx, second); err != nil || o.Status != StatusReplaced {
		t.Fatalf("the modified order = %+v, %v", o, err)
	}
	if o, err := tr.Order(ctx, replaced); err != nil || o.Status != StatusPending || o.Quantity != 4 || o.Price != 510 {
		t.Fatalf("the replacing order = %+v, %v", o, err)
	}
	operation, err := tr.Cancel(ctx, replaced)
	if err != nil || operation == replaced {
		t.Fatalf("cancel = %q, %v", operation, err)
	}
	if o, err := tr.Order(ctx, replaced); err != nil || o.Status != StatusCanceled {
		t.Fatalf("the canceled order = %+v, %v", o, err)
	}
	for _, q := range []OrderQuery{{Status: "ALL"}, {Status: "OPEN", Symbol: "A/1"}, {Status: "CLOSED", From: "yesterday"}, {Status: "CLOSED", Limit: 101}} {
		if _, err := tr.Orders(ctx, q); !errors.Is(err, ErrOrder) {
			t.Errorf("Orders(%+v): err = %v", q, err)
		}
	}
	if _, err := tr.BuyingPower(ctx, "JPY"); !errors.Is(err, ErrOrder) {
		t.Errorf("buying power in another currency: %v", err)
	}
}

// collector gathers what a watcher hands its caller.
type collector struct {
	mu         sync.Mutex
	subscribed int
	events     []OrderEvent
}

func (c *collector) onSubscribed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscribed++
}

func (c *collector) onEvent(ev OrderEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *collector) seen() (int, []OrderEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subscribed, slices.Clone(c.events)
}

// eventually waits until ok holds.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The order stream declares the one account's order topic and nothing else, hands over each event in
// order, and after a lost connection or a revoked token connects again and says so.
func TestWatchDeliversOrderEventsAndConnectsAgain(t *testing.T) {
	fake, c, tr := fakeAccount(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := &collector{}
	w := &watcher{t: tr, url: fake.WS, queue: make(chan watchItem, watchQueue), ping: 20 * time.Millisecond,
		minBackoff: time.Millisecond, maxBackoff: 5 * time.Millisecond}
	done := make(chan struct{})
	go func() { w.run(ctx, got.onSubscribed, got.onEvent); close(done) }()
	eventually(t, "the subscription", func() bool { n, _ := got.seen(); return n == 1 })

	id, err := tr.Place(ctx, NewOrder{ClientOrderID: "key-1", Symbol: "A000001", Side: "BUY", Quantity: "3", Price: "10000"})
	if err != nil {
		t.Fatal(err)
	}
	fake.Fill(id, 1, 9_990)
	fake.Fill(id, 2, 10_000)
	eventually(t, "three events", func() bool { _, evs := got.seen(); return len(evs) == 3 })
	_, evs := got.seen()
	for i, want := range []struct {
		kind, status string
		filled       float64
	}{{"PENDING", StatusPending, 0}, {"PARTIAL_FILL", StatusPartialFilled, 1}, {"FILL", StatusFilled, 3}} {
		if ev := evs[i]; ev.Kind != want.kind || ev.Order.ID != id || ev.Order.Status != want.status || ev.Order.Filled != want.filled ||
			ev.Order.Symbol != "A000001" || ev.Order.Side != "BUY" || ev.Order.Quantity != 3 {
			t.Fatalf("event %d = %+v", i, ev)
		}
	}
	eventually(t, "a ping", func() bool { return slices.Contains(fake.Frames(), "PING") })
	if frames := fake.Frames(); frames[0] != `[{"type":"personal:order","codes":["`+tosstest.Account+`"]}]` {
		t.Fatalf("declaration = %s", frames[0])
	}
	for _, frame := range fake.Frames() {
		if frame != "PING" && frame != fake.Frames()[0] {
			t.Fatalf("the stream sent %s", frame)
		}
	}

	// Frames that are not this account's orders are not events. One that does not read asks for a new read.
	fake.Send(`{"type":"message","topic":"trade:kr:A000001","data":{"price":"1"}}`)
	fake.Send(`{"type":"message","topic":"personal:order:8","data":{"event":"FILL","order":{"orderId":"x","symbol":"A000001","status":"FILLED","quantity":"1","execution":{"filledQuantity":"1"}}}}`)
	fake.Send(`{"type":"message","topic":"personal:order:` + tosstest.Account + `","data":{"event":"FILL","order":{"orderId":"x","symbol":"A000001","status":"FILLED","quantity":"many"}}}`)
	eventually(t, "the malformed event's new read", func() bool { n, _ := got.seen(); return n == 2 })

	// A lost connection: connect and declare again.
	fake.DropStreams()
	eventually(t, "the subscription after a lost connection", func() bool { n, _ := got.seen(); return n == 3 })

	// A revoked token: Toss says so and closes; the next connection uses a new token.
	tokens := fake.Tokens()
	fake.Send(`{"type":"error","error":{"code":"auth-revoked","message":"made-up"}}`)
	eventually(t, "the subscription with a new token", func() bool { n, _ := got.seen(); return n == 4 && fake.Tokens() == tokens+1 })
	if _, evs := got.seen(); len(evs) != 3 {
		t.Fatalf("events = %+v", evs)
	}
	// The market-data capability uses the same new token.
	if token, err := c.accessToken(ctx); err != nil || fake.Tokens() != tokens+1 || token == "" {
		t.Fatalf("token after the revocation: %v, %d issued", err, fake.Tokens())
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not stop")
	}
}

// A subscription Toss refuses (another account) ends the connection; nothing is delivered.
func TestWatchOfARefusedAccountDeliversNothing(t *testing.T) {
	fake := tosstest.New(t)
	tr, err := New("made-up-id", "made-up-secret", fake.URL).Trader("8")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := &collector{}
	w := &watcher{t: tr, url: fake.WS, queue: make(chan watchItem, watchQueue), ping: time.Minute,
		minBackoff: time.Millisecond, maxBackoff: 5 * time.Millisecond}
	go w.run(ctx, got.onSubscribed, got.onEvent)
	eventually(t, "a second attempt", func() bool { dials, _ := fake.Streams(); return dials >= 2 })
	if n, evs := got.seen(); n != 0 || len(evs) != 0 {
		t.Fatalf("subscribed %d times, events %+v", n, evs)
	}
	if frames := fake.Frames(); frames[0] != `[{"type":"personal:order","codes":["8"]}]` {
		t.Fatalf("declaration = %s", frames[0])
	}
}

// A consumer that does not keep up ends the connection instead of stalling the reader.
func TestWatchEndsAConnectionWhoseEventsAreNotConsumed(t *testing.T) {
	_, _, tr := fakeAccount(t)
	w := &watcher{t: tr, queue: make(chan watchItem, 1)}
	if err := w.push(watchItem{}); err != nil {
		t.Fatal(err)
	}
	if err := w.push(watchItem{}); !errors.Is(err, errNotConsumed) {
		t.Fatalf("a full queue: err = %v", err)
	}
}
