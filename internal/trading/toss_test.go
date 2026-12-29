package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

// fakeToss is the live adapter of the made-up Toss API's one account.
func fakeToss(t *testing.T) (*tosstest.Server, *TossBroker) {
	t.Helper()
	fake := tosstest.New(t)
	tr, err := toss.New("made-up-id", "made-up-secret", fake.URL).Trader(tosstest.Account)
	if err != nil {
		t.Fatal(err)
	}
	return fake, NewTossBroker(tr, fake.WS)
}

var (
	krBuy  = Order{Symbol: "A000001", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 20, LimitPrice: 10_000}
	usSell = Order{Symbol: "ZZZZ", Market: "US", Currency: "USD", Side: SideSell, OrderType: OrderLimit, Quantity: 3, LimitPrice: 189.45}
)

func lastBody(t *testing.T, fake *tosstest.Server) map[string]any {
	t.Helper()
	reqs := fake.Requests()
	var body map[string]any
	if err := json.Unmarshal([]byte(reqs[len(reqs)-1].Body), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// An order goes to Toss as whole shares at a price on Toss's grid, with the ledger's key; anything else
// is refused by the adapter and never sent.
func TestTossBrokerSubmitsOnlyOrdersTossTakesAsTheyAre(t *testing.T) {
	fake, b := fakeToss(t)
	ctx := context.Background()
	if b.Broker() != BrokerToss {
		t.Fatalf("broker = %s", b.Broker())
	}
	id, err := b.Submit(ctx, krBuy, "key-1")
	if err != nil || id != fake.OrderIDs()[0] {
		t.Fatalf("submit = %q, %v", id, err)
	}
	if body := lastBody(t, fake); fmt.Sprint(body) != fmt.Sprint(map[string]any{"clientOrderId": "key-1", "symbol": "A000001", "side": "BUY",
		"orderType": "LIMIT", "timeInForce": "DAY", "quantity": "20", "price": "10000"}) {
		t.Fatalf("order body = %v", body)
	}
	if again, err := b.Submit(ctx, krBuy, "key-1"); err != nil || again != id || len(fake.OrderIDs()) != 1 {
		t.Fatalf("the same key again = %q, %v, %d orders", again, err, len(fake.OrderIDs()))
	}
	if _, err := b.Submit(ctx, usSell, "key-2"); err != nil {
		t.Fatal(err)
	}
	if body := lastBody(t, fake); body["price"] != "189.45" || body["side"] != "SELL" || body["quantity"] != "3" {
		t.Fatalf("dollar order body = %v", body)
	}
	market := Order{Symbol: "A000002", Market: "KR", Currency: "KRW", Side: SideSell, OrderType: OrderMarket, Quantity: 1}
	if _, err := b.Submit(ctx, market, "key-3"); err != nil {
		t.Fatal(err)
	}
	if body := lastBody(t, fake); body["orderType"] != "MARKET" || body["price"] != nil {
		t.Fatalf("market order body = %v", body)
	}

	sent := len(fake.Requests())
	change := func(o Order, f func(*Order)) Order { f(&o); return o }
	for name, o := range map[string]Order{
		"a won price with a fraction": change(krBuy, func(o *Order) { o.LimitPrice = 10_000.5 }),
		"a dollar price off the cent": change(usSell, func(o *Order) { o.LimitPrice = 189.456 }),
		"a part of a share":           change(krBuy, func(o *Order) { o.Quantity = 1.5 }),
		"no shares":                   change(krBuy, func(o *Order) { o.Quantity = 0 }),
		"a limit order without price": change(krBuy, func(o *Order) { o.LimitPrice = 0 }),
		"a market order with a price": change(market, func(o *Order) { o.LimitPrice = 100 }),
		"won for a US symbol":         change(usSell, func(o *Order) { o.Currency = "KRW" }),
		"an unknown side":             change(krBuy, func(o *Order) { o.Side = "short" }),
	} {
		var rejection *Rejection
		if _, err := b.Submit(ctx, o, "key-4"); !errors.As(err, &rejection) || rejection.Code != rejectUnsupported {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	var rejection *Rejection
	if _, err := b.Submit(ctx, krBuy, ""); !errors.As(err, &rejection) || rejection.Code != rejectUnsupported {
		t.Errorf("an order without a key: err = %v", err)
	}
	if len(fake.Requests()) != sent {
		t.Fatal("an unsupported order was sent")
	}
	if p, ok := tossPrice(0.1234, "USD"); !ok || p != "0.1234" {
		t.Errorf("a price below a dollar = %q, %v", p, ok)
	}
	if _, ok := tossPrice(0.12345, "USD"); ok {
		t.Error("a price below a dollar may have four decimals at most")
	}
}

// Toss's answer to an order is a definite rejection only when it says the order was not placed.
func TestTossBrokerTellsARejectionFromAnUnknownOutcome(t *testing.T) {
	fake, b := fakeToss(t)
	ctx := context.Background()
	for _, tc := range []struct {
		status   int
		code     string
		rejected bool
	}{
		{http.StatusUnprocessableEntity, "insufficient-buying-power", true},
		{http.StatusUnprocessableEntity, "order-hours-closed", true},
		{http.StatusUnprocessableEntity, "price-out-of-range", true},
		{http.StatusBadRequest, "confirm-high-value-required", true},
		{http.StatusBadRequest, "invalid-request", true},
		{http.StatusConflict, "opposite-pending-order-exists", true},
		{http.StatusForbidden, "ip-not-allowed", true},
		{http.StatusNotFound, "account-not-found", true},
		{http.StatusConflict, "request-in-progress", false},
		{http.StatusUnprocessableEntity, "idempotency-key-conflict", false},
		{http.StatusUnauthorized, "token-revoked", false},
		{http.StatusTooManyRequests, "rate-limit-exceeded", false},
		{http.StatusInternalServerError, "internal-error", false},
		{http.StatusInternalServerError, "maintenance", false},
		{http.StatusBadGateway, "", false},
		{http.StatusBadRequest, "", false},
	} {
		fake.Answer(func(r tosstest.Request) (int, string) { return tc.status, tc.code })
		_, err := b.Submit(ctx, krBuy, "key-1")
		var rejection *Rejection
		if got := errors.As(err, &rejection); err == nil || got != tc.rejected || got && (rejection.Code != tc.code || rejection.RequestID == "") {
			t.Errorf("%d %s: err = %v (%+v), rejected want %v", tc.status, tc.code, err, rejection, tc.rejected)
		}
	}
	if n := len(fake.OrderIDs()); n != 0 {
		t.Fatalf("%d orders at the broker", n)
	}
}

func TestTossBrokerReadsOrderStates(t *testing.T) {
	fake, b := fakeToss(t)
	ctx := context.Background()
	id, err := b.Submit(ctx, krBuy, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	expect := func(what string, want OrderStatus) {
		t.Helper()
		if got, err := b.Order(ctx, id); err != nil || got != want {
			t.Fatalf("%s: order = %+v, %v, want %+v", what, got, err, want)
		}
	}
	ordered, err := b.Order(ctx, id)
	if err != nil || !ordered.OrderedAt.Equal(time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("ordered at %v, %v", ordered.OrderedAt, err)
	}
	base := OrderStatus{ID: id, Symbol: "A000001", Side: SideBuy, Quantity: 20, State: OrderOpen, OrderedAt: ordered.OrderedAt}
	expect("placed", base)
	fake.SetStatus(id, toss.StatusPendingCancel, true)
	expect("being canceled", base)
	fake.SetStatus(id, toss.StatusPending, true)
	fake.Fill(id, 5, 9_990)
	part := base
	part.FilledQuantity, part.AvgPrice, part.FilledAt = 5, 9_990, ordered.OrderedAt
	expect("filled in part", part)
	open, err := b.OpenOrders(ctx)
	if err != nil || len(open) != 1 || open[0] != part {
		t.Fatalf("open orders = %+v, %v", open, err)
	}

	// The day ended with the rest unfilled: Toss still says PARTIAL_FILLED, but the order is not open.
	fake.Expire(id)
	ended := part
	ended.State = OrderCanceled
	expect("ended with a part filled", ended)
	if open, err := b.OpenOrders(ctx); err != nil || len(open) != 0 {
		t.Fatalf("open orders after the end = %+v, %v", open, err)
	}
	if held, err := b.Holdings(ctx); err != nil || len(held) != 1 || held[0] != (Holding{Symbol: "A000001", Currency: "KRW", Quantity: 5, AvgPrice: 1}) {
		t.Fatalf("holdings = %+v, %v", held, err)
	}

	for status, want := range map[string]OrderState{
		toss.StatusCanceled: OrderCanceled, toss.StatusFilled: OrderFilled,
		// A rejection after fills is an order that ended; one the owner modified, or in a state this
		// build does not know, is no state of the ledger's.
		toss.StatusRejected: OrderCanceled, toss.StatusReplaced: "replaced", "SOMETHING_NEW": "something_new",
	} {
		fake.SetStatus(id, status, false)
		if got, err := b.Order(ctx, id); err != nil || got.State != want {
			t.Errorf("%s: state = %q, %v, want %q", status, got.State, err, want)
		}
	}
	other, err := b.Submit(ctx, usSell, "key-2")
	if err != nil {
		t.Fatal(err)
	}
	fake.SetStatus(other, toss.StatusRejected, false)
	if got, err := b.Order(ctx, other); err != nil || got.State != OrderRejected || got.Side != SideSell {
		t.Fatalf("a rejected order = %+v, %v", got, err)
	}
	if _, err := b.Order(ctx, "ord_404"); !errors.Is(err, ErrNoOrder) {
		t.Fatalf("an unknown order: %v", err)
	}
}

func TestTossBrokerCancel(t *testing.T) {
	fake, b := fakeToss(t)
	ctx := context.Background()
	id, err := b.Submit(ctx, krBuy, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Order(ctx, id); err != nil || got.State != OrderCanceled {
		t.Fatalf("the canceled order = %+v, %v", got, err)
	}
	var rejection *Rejection
	if err := b.Cancel(ctx, id); !errors.As(err, &rejection) || rejection.Code != "already-canceled" {
		t.Fatalf("cancel of a canceled order: %v", err)
	}
	if err := b.Cancel(ctx, "ord_404"); !errors.Is(err, ErrNoOrder) {
		t.Fatalf("cancel of an unknown order: %v", err)
	}
	fake.Answer(func(tosstest.Request) (int, string) { return http.StatusInternalServerError, "internal-error" })
	if err := b.Cancel(ctx, id); err == nil || errors.As(err, &rejection) || errors.Is(err, ErrNoOrder) {
		t.Fatalf("a cancel Toss did not answer: %v", err)
	}
}

// TossCalendar reads the day's regular session, for KRX up to the closing auction, and has a day Toss
// does not show a regular session for closed.
func TestTossCalendar(t *testing.T) {
	answers := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
			return
		}
		if r.Header.Get("X-Tossinvest-Account") != "" {
			t.Error("the market hours were read with an account")
		}
		fmt.Fprint(w, answers[r.URL.Path+"?"+r.URL.RawQuery])
	}))
	t.Cleanup(srv.Close)
	read := TossCalendar(toss.New("made-up-id", "made-up-secret", srv.URL).Market())
	ctx := context.Background()
	seoul := func(s string) time.Time { return at(t, shared.Seoul, s) }

	answers["/api/v1/market-calendar/KR?date=2026-12-21"] = `{"result":{"today":{"date":"2026-12-21","integrated":{
		"preMarket":{"startTime":"2026-12-21T08:00:00+09:00","endTime":"2026-12-21T08:50:00+09:00"},
		"regularMarket":{"startTime":"2026-12-21T09:00:00+09:00","singlePriceAuctionStartTime":"2026-12-21T15:20:00+09:00","endTime":"2026-12-21T15:30:00+09:00"},
		"afterMarket":{"startTime":"2026-12-21T15:40:00+09:00","endTime":"2026-12-21T20:00:00+09:00"}}},
		"previousBusinessDay":{"date":"2026-12-18","integrated":null},"nextBusinessDay":{"date":"2026-12-22","integrated":null}}}`
	s, ok, err := read(ctx, "KR", seoul("2026-12-21 10:00:00"))
	if err != nil || !ok || !s.Open.Equal(seoul("2026-12-21 09:00:00")) || !s.Close.Equal(seoul("2026-12-21 15:20:00")) {
		t.Fatalf("KR session = %+v, %v, %v", s, ok, err)
	}
	// The New York date of a Seoul night, and no closing auction to leave out.
	answers["/api/v1/market-calendar/US?date=2026-12-21"] = `{"result":{"today":{"date":"2026-12-21","dayMarket":null,"preMarket":null,
		"regularMarket":{"startTime":"2026-12-21T23:30:00+09:00","endTime":"2026-12-22T06:00:00+09:00"},"afterMarket":null}}}`
	s, ok, err = read(ctx, "US", seoul("2026-12-22 01:00:00"))
	if err != nil || !ok || !s.Open.Equal(seoul("2026-12-21 23:30:00")) || !s.Close.Equal(seoul("2026-12-22 06:00:00")) {
		t.Fatalf("US session = %+v, %v, %v", s, ok, err)
	}
	for name, answer := range map[string]string{
		"a holiday":              `{"result":{"today":{"date":"2026-12-25","integrated":null}}}`,
		"only NXT after-market":  `{"result":{"today":{"date":"2026-12-25","integrated":{"regularMarket":null}}}}`,
		"another day's calendar": `{"result":{"today":{"date":"2026-12-24","integrated":{"regularMarket":{"startTime":"2026-12-24T09:00:00+09:00","endTime":"2026-12-24T15:30:00+09:00"}}}}}`,
	} {
		answers["/api/v1/market-calendar/KR?date=2026-12-25"] = answer
		if s, ok, err := read(ctx, "KR", seoul("2026-12-25 10:00:00")); err != nil || ok {
			t.Errorf("%s: session = %+v, %v, %v", name, s, ok, err)
		}
	}
	for name, answer := range map[string]string{
		"times that do not read":               `{"result":{"today":{"date":"2026-12-25","integrated":{"regularMarket":{"startTime":"nine","endTime":"2026-12-25T15:30:00+09:00"}}}}}`,
		"a session that ends before it starts": `{"result":{"today":{"date":"2026-12-25","integrated":{"regularMarket":{"startTime":"2026-12-25T15:30:00+09:00","endTime":"2026-12-25T09:00:00+09:00"}}}}}`,
		"no answer":                            ``,
	} {
		answers["/api/v1/market-calendar/KR?date=2026-12-25"] = answer
		if _, ok, err := read(ctx, "KR", seoul("2026-12-25 10:00:00")); err == nil || ok {
			t.Errorf("%s: ok %v, err %v", name, ok, err)
		}
	}
	if _, ok, err := read(ctx, "JP", seoul("2026-12-21 10:00:00")); ok || err != nil {
		t.Errorf("an unknown market: ok %v, err %v", ok, err)
	}
}
