package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

func TestCheckBook(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 30, 0, 0, time.UTC)
	g := Guard{}.withDefaults()
	kr := func(side string, qty float64) Order {
		return Order{Symbol: "A000001", Market: "KR", Currency: "KRW", Side: side, OrderType: OrderLimit, Quantity: qty, LimitPrice: 20_000}
	}
	book := func(bid, ask, bidVol, askVol float64) *Orderbook {
		return &Orderbook{At: now.Add(-time.Second), Bid: bid, Ask: ask, BidVolume: bidVol, AskVolume: askVol}
	}
	for _, c := range []struct {
		name    string
		o       Order
		top     *Orderbook
		etf     bool
		final   bool
		state   string
		outcome Outcome
		ticks   float64
		failed  string
	}{
		{"an ETF one tick wide", kr(SideBuy, 10), book(19_995, 20_000, 3_000, 2_000), true, false, BookOK, RiskPass, 1, ""},
		{"an ETF eleven ticks and 27.5bp wide", kr(SideBuy, 10), book(19_945, 20_000, 3_000, 2_000), true, false, BookOK, RiskWait, 11, "spread_bp"},
		{"the same at the window's last check", kr(SideBuy, 10), book(19_945, 20_000, 3_000, 2_000), true, true, BookOK, RiskReject, 11, "spread_bp"},
		{"a stock one tick wide over 20bp", kr(SideBuy, 10), book(20_000, 20_050, 3_000, 2_000), false, false, BookOK, RiskPass, 1, ""},
		{"a stock two ticks wide", kr(SideBuy, 10), book(20_000, 20_100, 3_000, 2_000), false, false, BookOK, RiskWait, 2, "spread_bp"},
		{"a stock across a tick boundary, counted in the bid's ticks", kr(SideBuy, 10), book(19_990, 20_050, 3_000, 2_000), false, false, BookOK, RiskWait, 6, "spread_bp"},
		{"a buy over half the best ask", kr(SideBuy, 1_001), book(19_995, 20_000, 3_000, 2_000), true, false, BookOK, RiskWait, 1, "depth_ratio"},
		{"a sell on a wide and thin book", kr(SideSell, 5_000), book(19_000, 20_000, 3_000, 2_000), true, true, BookOK, RiskPass, 200, ""},
		{"a book that could not be read", kr(SideBuy, 10), nil, true, true, BookNone, RiskPass, 0, ""},
		{"a crossed book (an auction)", kr(SideBuy, 10), book(20_000, 20_000, 3_000, 2_000), true, true, BookInvalid, RiskPass, 0, ""},
		{"a book without asks", kr(SideBuy, 10), book(19_995, 0, 3_000, 0), true, true, BookInvalid, RiskPass, 0, ""},
		{"a book without a time", kr(SideBuy, 10), &Orderbook{Bid: 19_000, Ask: 20_000, BidVolume: 1, AskVolume: 1}, true, true, BookInvalid, RiskPass, 0, ""},
		{"a stale book", kr(SideBuy, 10), &Orderbook{At: now.Add(-2 * time.Minute), Bid: 19_000, Ask: 20_000, BidVolume: 1, AskVolume: 1}, true, true, BookStale, RiskPass, 0, ""},
		{"a US stock a cent wide", Order{Symbol: "ZZZZ", Market: "US", Currency: "USD", Side: SideBuy, OrderType: OrderLimit, Quantity: 1, LimitPrice: 4.12},
			book(4.11, 4.12, 300, 200), false, false, BookOK, RiskPass, 1, ""},
	} {
		b := CheckBook(c.o, c.top, c.etf, now, g, c.final)
		if b.State != c.state || b.Outcome != c.outcome || b.Ticks != c.ticks || failedNames(b.Checks) != c.failed {
			t.Errorf("%s: %+v", c.name, b)
		}
	}
	b := CheckBook(kr(SideBuy, 1_001), book(19_945, 20_000, 3_000, 2_000), true, now, g, false)
	if b.SpreadBp != 27.54 || b.Tick != 5 || b.DepthRatio != 0.5005 || failedNames(b.Checks) != "spread_bp, depth_ratio" {
		t.Fatalf("measures = %+v", b)
	}
	if s := CheckBook(kr(SideSell, 600), book(19_995, 20_000, 3_000, 2_000), true, now, g, false); s.DepthRatio != 0.2 || len(s.Checks) != 0 {
		t.Fatalf("sell = %+v", s)
	}
}

func TestTickSize(t *testing.T) {
	for _, c := range []struct {
		market string
		price  float64
		etf    bool
		want   float64
	}{
		{"KR", 1_999, false, 1}, {"KR", 2_000, false, 5}, {"KR", 19_990, false, 10}, {"KR", 20_000, false, 50},
		{"KR", 105_000, false, 100}, {"KR", 499_500, false, 500}, {"KR", 500_000, false, 1_000},
		{"KR", 1_995, true, 1}, {"KR", 2_000, true, 5}, {"KR", 105_230, true, 5},
		{"US", 0.5, false, 0.0001}, {"US", 41.2, false, 0.01}, {"JP", 100, false, 0},
	} {
		if got := tickSize(c.market, c.price, c.etf); got != c.want {
			t.Errorf("tickSize(%s, %v, %v) = %v, want %v", c.market, c.price, c.etf, got, c.want)
		}
	}
}

// TossOrderbook reads the lowest ask and the highest bid whatever order Toss lists them in.
func TestTossOrderbook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
		case r.URL.Path == "/api/v1/orderbook" && r.URL.Query().Get("symbol") == "A000001":
			fmt.Fprint(w, `{"result":{"timestamp":"2026-12-21T10:00:01.123+09:00","currency":"KRW",
				"asks":[{"price":"20010","volume":"700"},{"price":"20000","volume":"900"},{"price":"0","volume":"0"}],
				"bids":[{"price":"19990","volume":"400"},{"price":"19995","volume":"1200"}]}}`)
		case r.URL.Path == "/api/v1/orderbook" && r.URL.Query().Get("symbol") == "ZZZZ":
			fmt.Fprint(w, `{"result":{"timestamp":null,"currency":"USD","asks":[],"bids":[{"price":"41.19","volume":"30"}]}}`)
		case r.URL.Path == "/api/v1/orderbook" && r.URL.Query().Get("symbol") == "BAD":
			fmt.Fprint(w, `{"result":{"timestamp":null,"currency":"KRW","asks":[{"price":"x","volume":"1"}],"bids":[]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	read := TossOrderbook(toss.New("made-up-id", "made-up-secret", srv.URL).Market())
	ctx := context.Background()
	got, err := read(ctx, "A000001")
	want := Orderbook{At: time.Date(2026, 12, 21, 1, 0, 1, 123_000_000, time.UTC), Bid: 19_995, Ask: 20_000, BidVolume: 1_200, AskVolume: 900}
	if err != nil || !got.At.Equal(want.At) || got.Bid != want.Bid || got.Ask != want.Ask || got.BidVolume != want.BidVolume ||
		got.AskVolume != want.AskVolume {
		t.Fatalf("book = %+v, %v", got, err)
	}
	if got, err := read(ctx, "ZZZZ"); err != nil || !got.At.IsZero() || got.Ask != 0 || got.Bid != 41.19 {
		t.Fatalf("one-sided book = %+v, %v", got, err)
	}
	if _, err := read(ctx, "BAD"); !errors.Is(err, errTossQuote) {
		t.Fatalf("malformed price: err = %v", err)
	}
	if _, err := read(ctx, "GONE"); err == nil {
		t.Fatal("a symbol Toss does not know read")
	}
}

// books is a made-up order book by symbol; a symbol without one fails its read.
type books map[string]Orderbook

func (b books) read(_ context.Context, symbol string) (Orderbook, error) {
	if top, ok := b[symbol]; ok {
		return top, nil
	}
	return Orderbook{}, errors.New("no book")
}

// A buy waits on a wide book and carries its wait when sent, a sell is never held, a buy still held at
// the window's last check is skipped for the day and alerted, and a book that cannot be read holds
// nothing.
func TestBookHoldsWideBuys(t *testing.T) {
	core := hold("A000001", 20)
	r := newRig(t, Sleeve{ID: "core", Weight: 0.5, Strategy: core})
	ob := books{}
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	r.cfg.Orderbook, r.cfg.Alerts = ob.read, alerts
	r.restart()
	// A stock at 10,000 won quotes in 10 won ticks: 50 won is five ticks and about 50bp.
	wide := func() {
		ob["A000001"] = Orderbook{At: r.clock.Add(-time.Second), Bid: 9_950, Ask: 10_000, BidVolume: 5_000, AskVolume: 5_000}
	}
	narrow := func() {
		ob["A000001"] = Orderbook{At: r.clock.Add(-time.Second), Bid: 9_990, Ask: 10_000, BidVolume: 5_000, AskVolume: 5_000}
	}
	step := func(when string, price float64, set func()) {
		r.at(when)
		r.quote("A000001", price, time.Second)
		if set != nil {
			set()
		}
		r.tick()
	}
	verdict := func(in Intent) RiskVerdict {
		t.Helper()
		var v RiskVerdict
		if err := json.Unmarshal(in.Risk, &v); err != nil || v.Book == nil {
			t.Fatalf("risk = %s, %v", in.Risk, err)
		}
		return v
	}

	step("2026-12-21 10:00:00", 10_000, wide)
	r.resume()
	step("2026-12-21 10:01:00", 10_000, wide)
	step("2026-12-21 10:02:00", 10_000, wide)
	if got := r.intents(); len(got) != 0 {
		t.Fatalf("a wide book let a buy through: %+v", got)
	}
	step("2026-12-21 10:03:00", 10_000, narrow)
	got := r.intents()
	if len(got) != 1 || got[0].Side != SideBuy || !got[0].RiskPassed {
		t.Fatalf("intents = %+v", got)
	}
	v := verdict(got[0])
	since := at(t, shared.Seoul, "2026-12-21 10:01:00")
	if b := v.Book; b.State != BookOK || b.Outcome != RiskPass || b.Ticks != 1 || b.SpreadBp != 10.01 || b.DepthRatio != 0.004 ||
		b.Held == nil || !b.Held.Since.Equal(since) || b.Held.Checks != 2 || b.Held.Ask != 10_000 || b.Held.SpreadBp != 50.13 ||
		b.Held.LastPrice != 10_000 {
		t.Fatalf("book = %+v, held %+v", b, b.Held)
	}
	step("2026-12-21 10:04:00", 9_990, nil)

	// A sell goes out on a wide book.
	core.targets[0].Value = 0
	step("2026-12-21 10:40:00", 10_000, wide)
	if got := r.intents(); len(got) != 2 || got[1].Side != SideSell || !got[1].RiskPassed || verdict(got[1]).Book.Outcome != RiskPass {
		t.Fatalf("intents = %+v", got)
	}
	drain(alerts)

	// The next day the buy is held until the window's last check (15:04 for its 15:05 close), then skipped.
	core.targets[0].Value = 40
	step("2026-12-22 15:03:00", 10_000, wide)
	if got := r.intents(); len(got) != 2 {
		t.Fatalf("intents while held = %+v", got)
	}
	step("2026-12-22 15:04:00", 10_000, wide)
	got = r.intents()
	if len(got) != 3 || got[2].RiskPassed || got[2].State != StateRejected || got[2].Side != SideBuy {
		t.Fatalf("intents = %+v", got)
	}
	if b := verdict(got[2]).Book; b.Outcome != RiskReject || b.Held == nil || b.Held.Checks != 1 {
		t.Fatalf("skipped book = %+v", b)
	}
	if msgs := drain(alerts); len(msgs) != 1 || !strings.HasPrefix(msgs[0], "매수 건너뜀(호가): **A000001** 매수 20주 · 묶음 core\n") ||
		!strings.HasSuffix(msgs[0], "걸린 검사: 호가 spread_bp") {
		t.Fatalf("alerts = %q", msgs)
	}

	// A book that cannot be read is recorded and holds nothing.
	delete(ob, "A000001")
	step("2026-12-23 10:00:00", 10_000, nil)
	got = r.intents()
	if len(got) != 4 || !got[3].RiskPassed || verdict(got[3]).Book.State != BookNone {
		t.Fatalf("intents = %+v", got)
	}
}
