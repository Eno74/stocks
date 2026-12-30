package toss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi"
	"stocks/internal/brokerapi/toss/tosstest"
)

// A stop goes out once as a single conditional order that sells, with its idempotency key and nothing
// that confirms a high-value order; the same key and stop again is the first stop.
func TestPlaceStopSendsOneSingleSellWithItsKey(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	market := NewStop{ClientOrderID: "0b9d4c1e-7a53-4f0e-9c5e-2f6a1d3b8e70", Symbol: "A000001", Quantity: "3", Trigger: "8500", Expire: "2027-06-19"}
	id, err := tr.PlaceStop(ctx, market)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := tr.PlaceStop(ctx, market); err != nil || again != id || len(fake.Stops()) != 1 {
		t.Fatalf("the same key and stop again: %q, %v, %d stops, want the first stop %q", again, err, len(fake.Stops()), id)
	}
	if _, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: "key-2", Symbol: "ZZZZ", Quantity: "2", Trigger: "85.5", Price: "83.79", Expire: "2027-06-19"}); err != nil {
		t.Fatal(err)
	}
	var bodies []map[string]any
	for _, r := range fake.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/v1/conditional-orders" {
			var body map[string]any
			if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
		}
	}
	first := map[string]any{"symbol": "A000001", "type": "SINGLE", "quantity": "3", "orderType": "MARKET", "clientOrderId": market.ClientOrderID,
		"expireDate": "2027-06-19", "first": map[string]any{"orderSide": "SELL", "triggerPrice": "8500"}}
	want := []map[string]any{first, first,
		{"symbol": "ZZZZ", "type": "SINGLE", "quantity": "2", "orderType": "LIMIT", "clientOrderId": "key-2", "expireDate": "2027-06-19",
			"first": map[string]any{"orderSide": "SELL", "triggerPrice": "85.5", "orderPrice": "83.79"}},
	}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("stop bodies = %v", bodies)
	}

	// The same key with another stop is Toss's conflict, with its code and request id.
	other := market
	other.Quantity = "4"
	var refused *APIError
	if _, err := tr.PlaceStop(ctx, other); !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity ||
		refused.Code != "idempotency-key-conflict" || refused.RequestID == "" {
		t.Fatalf("another stop with the same key: %v", err)
	}
	// A trigger the price has met already is Toss's refusal.
	fake.SetLast("A000002", 8_000)
	if _, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: "key-3", Symbol: "A000002", Quantity: "1", Trigger: "8000", Expire: "2027-06-19"}); !errors.As(err, &refused) ||
		refused.Code != "condition-already-met" {
		t.Fatalf("a trigger already met: %v", err)
	}

	// A stop without a key, or one that does not read, is never sent.
	sent := len(fake.Requests())
	for _, s := range []NewStop{
		{Symbol: "A000001", Quantity: "1", Trigger: "100", Expire: "2027-06-19"},
		{ClientOrderID: strings.Repeat("k", 37), Symbol: "A000001", Quantity: "1", Trigger: "100", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A0/..", Quantity: "1", Trigger: "100", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "-1", Trigger: "100", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "1", Trigger: "", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "1", Trigger: "1e3", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "1", Trigger: "100", Price: "x", Expire: "2027-06-19"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "1", Trigger: "100", Expire: "next year"},
		{ClientOrderID: "key-4", Symbol: "A000001", Quantity: "1", Trigger: "100"},
	} {
		if _, err := tr.PlaceStop(ctx, s); !errors.Is(err, ErrOrder) {
			t.Errorf("PlaceStop(%+v): err = %v, want ErrOrder", s, err)
		}
	}
	if len(fake.Requests()) != sent {
		t.Fatal("a malformed stop was sent")
	}
}

// A stop's placing and its cancel are sent once whatever the failure: the caller decides. A read is
// sent again after a rejected token and after a 429.
func TestStopRequestsAreSentOnce(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	id, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: "key-1", Symbol: "A000001", Quantity: "3", Trigger: "8500", Expire: "2027-06-19"})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		failed := map[string]int{}
		fake.Answer(func(r tosstest.Request) (int, string) {
			key := r.Method + " " + r.Path
			failed[key]++
			if failed[key] == 1 {
				return status, "made-up-failure"
			}
			return 0, ""
		})
		posts, deletes := fake.Count("POST", "/api/v1/conditional-orders"), fake.Count("DELETE", "/api/v1/conditional-orders/"+id)
		var refused *APIError
		if _, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: fmt.Sprint("key-", status), Symbol: "A000002", Quantity: "1", Trigger: "400",
			Expire: "2027-06-19"}); !errors.As(err, &refused) || refused.Status != status || refused.Code != "made-up-failure" {
			t.Fatalf("status %d on a stop: err = %v", status, err)
		}
		if err := tr.CancelConditional(ctx, id); !errors.As(err, &refused) || refused.Status != status {
			t.Fatalf("status %d on a cancel: err = %v", status, err)
		}
		if a, b := fake.Count("POST", "/api/v1/conditional-orders")-posts, fake.Count("DELETE", "/api/v1/conditional-orders/"+id)-deletes; a != 1 || b != 1 {
			t.Fatalf("status %d: the stop was sent %d times and its cancel %d times", status, a, b)
		}
		reads := fake.Count("GET", "/api/v1/conditional-orders/"+id)
		o, err := tr.Conditional(ctx, id)
		if sentAgain := status != http.StatusInternalServerError; (err == nil) != sentAgain ||
			sentAgain && (o.ID != id || fake.Count("GET", "/api/v1/conditional-orders/"+id)-reads != 2) {
			t.Fatalf("status %d on a read: %+v, err %v", status, o, err)
		}
	}
	if got := fake.Standing(); len(got) != 1 || got[0].ID != id {
		t.Fatalf("stops at the broker = %+v", fake.Stops())
	}

	// An answer lost after Toss placed the stop: the same key again is that stop.
	fake.Answer(nil)
	fake.LoseStopAnswers(1)
	lost := NewStop{ClientOrderID: "key-lost", Symbol: "A000003", Quantity: "2", Trigger: "900", Expire: "2027-06-19"}
	var refused *APIError
	if _, err := tr.PlaceStop(ctx, lost); !errors.As(err, &refused) || refused.Status != http.StatusInternalServerError {
		t.Fatalf("a lost answer: %v", err)
	}
	again, err := tr.PlaceStop(ctx, lost)
	if got := fake.Standing(); err != nil || len(got) != 2 || got[1].ID != again {
		t.Fatalf("the lost stop again: %q, %v, standing %+v", again, err, got)
	}
}

func TestTraderReadsAndCancelsConditionalOrders(t *testing.T) {
	fake, _, tr := fakeAccount(t)
	ctx := context.Background()
	id, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: "key-1", Symbol: "A000001", Quantity: "3", Trigger: "8500", Price: "8330", Expire: "2027-06-19"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := tr.Conditional(ctx, id)
	want := ConditionalOrder{ID: id, Type: "SINGLE", Status: ConditionWatching, Symbol: "A000001", Quantity: 3, OrderType: "LIMIT",
		Expire: "2027-06-19", First: Condition{Status: ConditionWatching, Side: "SELL", Trigger: 8_500, Price: 8_330}}
	placed := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	if want.CreatedAt = o.CreatedAt; err != nil || !o.CreatedAt.Equal(placed) || !reflect.DeepEqual(o, want) {
		t.Fatalf("conditional order = %+v, %v", o, err)
	}

	// The trigger places an order of its own, which the order calls read; its fill completes the stop.
	order := fake.Trigger(id)
	if o, err = tr.Conditional(ctx, id); err != nil || o.Status != ConditionOrdered || o.First.OrderID != order {
		t.Fatalf("triggered = %+v, %v", o, err)
	}
	if got, err := tr.Order(ctx, order); err != nil || got.Side != "SELL" || got.Quantity != 3 || got.Price != 8_330 {
		t.Fatalf("the order it placed = %+v, %v", got, err)
	}
	fake.Fill(order, 3, 8_400)
	closed, err := tr.Conditionals(ctx, ConditionalQuery{Status: "CLOSED", Symbol: "A000001"})
	if err != nil || len(closed.Orders) != 1 || closed.Orders[0].Status != ConditionCompleted || closed.Orders[0].First.OrderID != order {
		t.Fatalf("closed = %+v, %v", closed, err)
	}

	// The open list comes in pages, the owner's own conditional orders among them.
	for i := range 24 {
		if _, err := tr.PlaceStop(ctx, NewStop{ClientOrderID: fmt.Sprint("page-", i), Symbol: "A000002", Quantity: "1", Trigger: "400",
			Expire: "2027-06-19"}); err != nil {
			t.Fatal(err)
		}
	}
	app := fake.PlaceStopInTheApp("OCO", "A000009", "5", "700")
	page, err := tr.Conditionals(ctx, ConditionalQuery{Status: "OPEN"})
	if err != nil || len(page.Orders) != 20 || !page.More || page.Cursor == "" {
		t.Fatalf("first page = %d orders, more %v, cursor %q, %v", len(page.Orders), page.More, page.Cursor, err)
	}
	rest, err := tr.Conditionals(ctx, ConditionalQuery{Status: "OPEN", Cursor: page.Cursor, Limit: 100})
	if err != nil || len(rest.Orders) != 5 || rest.More || rest.Orders[4].ID != app || rest.Orders[4].Type != "OCO" {
		t.Fatalf("second page = %+v, %v", rest, err)
	}
	if q := fake.Requests()[len(fake.Requests())-1].Query; q != "cursor=20&limit=100&status=OPEN" {
		t.Fatalf("query = %q", q)
	}
	for _, q := range []ConditionalQuery{{}, {Status: "ALL"}, {Status: "OPEN", Symbol: "a b"}, {Status: "OPEN", Limit: 101},
		{Status: "OPEN", Cursor: "a b"}} {
		if _, err := tr.Conditionals(ctx, q); !errors.Is(err, ErrOrder) {
			t.Errorf("Conditionals(%+v): err = %v", q, err)
		}
	}

	// A cancel is a DELETE without a body; no read shows a canceled conditional order again.
	first := page.Orders[0].ID
	if err := tr.CancelConditional(ctx, first); err != nil {
		t.Fatal(err)
	}
	if last := fake.Requests()[len(fake.Requests())-1]; last.Method != http.MethodDelete || last.Body != "" || last.Account != tosstest.Account {
		t.Fatalf("the cancel = %+v", last)
	}
	var refused *APIError
	if _, err := tr.Conditional(ctx, first); !errors.As(err, &refused) || refused.Status != http.StatusNotFound ||
		refused.Code != "conditional-order-not-found" {
		t.Fatalf("a canceled conditional order: %v", err)
	}
	if err := tr.CancelConditional(ctx, first); !errors.As(err, &refused) || refused.Code != "conditional-order-not-found" {
		t.Fatalf("canceling twice: %v", err)
	}
	fake.SetStopStatus(page.Orders[1].ID, ConditionOrdering)
	if err := tr.CancelConditional(ctx, page.Orders[1].ID); !errors.As(err, &refused) || refused.Status != http.StatusConflict ||
		refused.Code != "already-processing" {
		t.Fatalf("canceling a triggering one: %v", err)
	}

	// An answer that does not read is no conditional order.
	fake.SetStopStatus(page.Orders[2].ID, "")
	if _, err := tr.Conditional(ctx, page.Orders[2].ID); !errors.Is(err, brokerapi.ErrUpstream) {
		t.Fatalf("a malformed conditional order: %v", err)
	}
	if _, err := tr.Conditionals(ctx, ConditionalQuery{Status: "CLOSED"}); !errors.Is(err, brokerapi.ErrUpstream) {
		t.Fatalf("a list with a malformed conditional order: %v", err)
	}
}
