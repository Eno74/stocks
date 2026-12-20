package toss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/coder/websocket"

	"stocks/internal/shared"
)

// OrderEvent is one personal:order event of the account: what happened (Kind: PENDING, PARTIAL_FILL,
// FILL, CANCELING, CANCELED, REPLACING, REPLACED, REJECTED, CANCEL_REJECTED, REPLACE_REJECTED, or one
// Toss added) and the order after it.
type OrderEvent struct {
	Kind  string
	Order Order
}

const (
	orderStream     = "personal:order"
	watchPing       = time.Minute // Toss closes a connection it heard nothing from for 180 seconds
	watchWrite      = 5 * time.Second
	watchMinBackoff = time.Second
	watchMaxBackoff = time.Minute
	watchStable     = time.Minute // a connection that lasted this long starts the backoff over
	watchQueue      = 256
)

var (
	errAuthRevoked = errors.New("toss order stream: token revoked")
	errNotConsumed = errors.New("toss order stream: events are not consumed")
)

// watchItem is what the reader hands the consumer: an order event, or (ev nil) a confirmed subscription.
type watchItem struct{ ev *OrderEvent }

// watcher keeps one personal:order connection of a Trader's account. Its timings are shortened by tests.
type watcher struct {
	t                            *Trader
	url                          string
	queue                        chan watchItem
	ping, minBackoff, maxBackoff time.Duration
}

// Watch keeps the account's personal:order stream at wsURL open until ctx ends: a connection of its own
// with the client's token (Toss allows an account two connections; the trade stream of Market is the
// other), declaring the account's order topic and nothing else. Every order event goes to event, in
// order. subscribed is called each time Toss confirms the subscription: events before it (the time
// before a first connection, the gap after a lost one) are never delivered, so the caller reads the
// orders again (Order, Orders). It is also called after an event that did not read.
//
// Both are called from one goroutine that is not the reader: Toss ends a connection whose reader stalls
// for 2 seconds, so watchQueue items wait between them. A full queue ends the connection, and the next
// connection's subscribed makes up for what was lost.
func (t *Trader) Watch(ctx context.Context, wsURL string, subscribed func(), event func(OrderEvent)) {
	w := &watcher{t: t, url: wsURL, queue: make(chan watchItem, watchQueue),
		ping: watchPing, minBackoff: watchMinBackoff, maxBackoff: watchMaxBackoff}
	w.run(ctx, subscribed, event)
}

func (w *watcher) run(ctx context.Context, subscribed func(), event func(OrderEvent)) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case it := <-w.queue:
				if it.ev == nil {
					subscribed()
				} else {
					event(*it.ev)
				}
			}
		}
	}()
	backoff := w.minBackoff
	for {
		began := time.Now()
		err := w.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) >= watchStable {
			backoff = w.minBackoff
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		log.Printf("toss order stream: %v; reconnecting in %s", err, wait.Round(100*time.Millisecond))
		if shared.Sleep(ctx, wait) != nil {
			return
		}
		backoff = min(backoff*2, w.maxBackoff)
	}
}

// session runs one connection until it fails, Toss ends it or ctx ends.
func (w *watcher) session(ctx context.Context) error {
	c := w.t.c
	conn, token, err := c.dialStream(ctx, w.url)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	write := func(msg []byte) error {
		wctx, cancel := context.WithTimeout(sctx, watchWrite)
		defer cancel()
		return conn.Write(wctx, websocket.MessageText, msg)
	}
	// The whole subscription of this connection: the order events of the one account.
	declaration, err := json.Marshal([]struct {
		Type  string   `json:"type"`
		Codes []string `json:"codes"`
	}{{orderStream, []string{w.t.account}}})
	if err != nil {
		return err
	}
	if err := write(declaration); err != nil {
		return fmt.Errorf("declare: %w", err)
	}
	frames := make(chan error, 1)
	go func() { frames <- w.read(sctx, conn) }()
	ping := time.NewTicker(w.ping)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return ctx.Err()
		case err := <-frames:
			if errors.Is(err, errAuthRevoked) {
				c.dropToken(token)
			}
			return err
		case <-ping.C:
			if err := write([]byte("PING")); err != nil {
				return fmt.Errorf("ping: %w", err)
			}
		}
	}
}

// push queues it for the consumer; a full queue is errNotConsumed.
func (w *watcher) push(it watchItem) error {
	select {
	case w.queue <- it:
		return nil
	default:
		return errNotConsumed
	}
}

// read handles the frames of one connection until it fails or Toss ends it. Any error frame ends the
// connection: the next one declares again.
func (w *watcher) read(ctx context.Context, conn *websocket.Conn) error {
	topic := orderStream + ":" + w.t.account
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var f struct {
			Type       string          `json:"type"`
			Topic      string          `json:"topic"`
			Data       json.RawMessage `json:"data"`
			Subscribed []string        `json:"subscribed"`
			Rejected   []struct {
				Code string `json:"code"`
			} `json:"rejected"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch f.Type {
		case "subscriptions":
			if !slices.Contains(f.Subscribed, topic) {
				code := ""
				if len(f.Rejected) > 0 && codeRe.MatchString(f.Rejected[0].Code) {
					code = f.Rejected[0].Code
				}
				return fmt.Errorf("the order subscription was refused %s", code)
			}
			if err := w.push(watchItem{}); err != nil {
				return err
			}
		case "message":
			if f.Topic != topic {
				continue
			}
			var d struct {
				Event string    `json:"event"`
				Order orderJSON `json:"order"`
			}
			o, err := Order{}, json.Unmarshal(f.Data, &d)
			if err == nil {
				o, err = d.Order.order()
			}
			it := watchItem{ev: &OrderEvent{Kind: d.Event, Order: o}}
			if err != nil {
				// What happened is unknown: the consumer reads the orders again.
				log.Print("toss order stream: malformed order event")
				it = watchItem{}
			}
			if err := w.push(it); err != nil {
				return err
			}
		case "error":
			if f.Error.Code == "auth-revoked" {
				return errAuthRevoked
			}
			code := ""
			if codeRe.MatchString(f.Error.Code) {
				code = f.Error.Code
			}
			return fmt.Errorf("stream error %s", code)
		}
	}
}
