package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"stocks/internal/shared"
)

// Live prices: one Toss trade stream shared by every viewer, relayed to browsers as server-sent
// events (GET /api/stocks/live). The stream subscribes the union of the symbols the open streams
// ask for, most wanted first and at most liveMaxTopics (Toss's per-connection cap); the rest, and
// every symbol while the stream is down, are polled from REST prices every livePollEvery. A market
// whose trades arrive liveDelayedLag or more after their timestamp is reported delayed. With no
// viewer the stream closes after liveLinger, and reconnects back off from liveMinBackoff to
// liveMaxBackoff, so closed markets and outages never cause a reconnect storm.

const (
	liveMaxTopics   = 100
	liveFlushEvery  = 500 * time.Millisecond // ticks are coalesced per symbol between flushes
	livePollEvery   = 10 * time.Second
	livePingEvery   = 60 * time.Second // Toss closes a connection that sends nothing for 180 s
	liveLinger      = time.Minute
	liveDeclareGap  = 300 * time.Millisecond // declarations coalesce; Toss allows 5 a second
	liveDelayedLag  = 30 * time.Second
	liveLagSamples  = 15 // newest arrival lags kept per market
	liveMinBackoff  = time.Second
	liveMaxBackoff  = 2 * time.Minute
	liveStableAfter = time.Minute // a connection that lasted this long resets the backoff
	liveRejectFor   = time.Hour   // a symbol Toss rejected is polled, not declared, this long
	liveHeartbeat   = 25 * time.Second
	liveWriteWait   = 15 * time.Second
	liveUserStreams = 6 // open streams per account (tabs and devices)
	liveRetryMillis = 5000
)

var errLiveIdle = errors.New("no viewers")

// liveTick is the newest trade (or polled price) of one symbol. Volume is that one trade's quantity;
// a polled price has none and leaves it out.
type liveTick struct {
	Symbol string  `json:"symbol"`
	Price  float64 `json:"price"`
	Volume float64 `json:"volume,omitempty"`
	At     string  `json:"at"` // RFC 3339
	at     time.Time
}

// LiveStatus tells a stream how each of its symbols is updated: "live" (trade stream), "delayed"
// (trade stream of a market whose trades arrive late) or "poll" (REST prices every livePollEvery).
// DelaySeconds is the median arrival lag of each delayed market ("KR", "US").
type LiveStatus struct {
	Symbols      map[string]string `json:"symbols"`
	DelaySeconds map[string]int    `json:"delaySeconds"`
}

// liveClient is one open browser stream.
type liveClient struct {
	uid     int64
	symbols []string
	out     chan []byte // rendered events; a full channel drops the batch and sets full
	full    bool        // the next batch carries every known tick of symbols, not only changed ones
	status  string      // last status sent
}

// liveHub owns the Toss trade stream and the open browser streams.
type liveHub struct {
	toss      *tossClient
	wsURL     string
	maxTopics int
	// Timings, shortened by tests.
	flushEvery, pollEvery, pingEvery, linger, declareGap, minBackoff time.Duration

	mu       sync.Mutex
	clients  map[*liveClient]bool
	streams  map[int64]int // open streams per account
	latest   map[string]liveTick
	changed  map[string]bool
	streamed map[string]bool            // symbols the open connection's last ack confirmed
	rejected map[string]time.Time       // symbols Toss refused, until then
	lags     map[string][]time.Duration // newest arrival lags per market
	wake     chan struct{}              // the wanted symbols changed
}

func newLiveHub(toss *tossClient, wsURL string) *liveHub {
	return &liveHub{
		toss: toss, wsURL: wsURL, maxTopics: liveMaxTopics,
		flushEvery: liveFlushEvery, pollEvery: livePollEvery, pingEvery: livePingEvery,
		linger: liveLinger, declareGap: liveDeclareGap, minBackoff: liveMinBackoff,
		clients: map[*liveClient]bool{}, streams: map[int64]int{}, latest: map[string]liveTick{},
		changed: map[string]bool{}, streamed: map[string]bool{}, rejected: map[string]time.Time{},
		lags: map[string][]time.Duration{}, wake: make(chan struct{}, 1),
	}
}

func (h *liveHub) signal() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// join registers a browser stream; false when the account already has liveUserStreams open.
func (h *liveHub) join(uid int64, symbols []string) (*liveClient, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streams[uid] >= liveUserStreams {
		return nil, false
	}
	c := &liveClient{uid: uid, symbols: symbols, out: make(chan []byte, 8), full: true}
	h.clients[c] = true
	h.streams[uid]++
	h.signal()
	return c, true
}

// leave unregisters c and forgets the ticks of symbols nobody asks for any more.
func (h *liveHub) leave(c *liveClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	if h.streams[c.uid]--; h.streams[c.uid] <= 0 {
		delete(h.streams, c.uid)
	}
	wanted := h.wantedLocked()
	for sym := range h.latest {
		if !slices.Contains(wanted, sym) {
			delete(h.latest, sym)
			delete(h.changed, sym)
		}
	}
	h.signal()
}

func (h *liveHub) viewers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// wantedLocked is every symbol an open stream asks for, most asked first, then by symbol.
func (h *liveHub) wantedLocked() []string {
	count := map[string]int{}
	for c := range h.clients {
		for _, sym := range c.symbols {
			count[sym]++
		}
	}
	out := make([]string, 0, len(count))
	for sym := range count {
		out = append(out, sym)
	}
	sort.Slice(out, func(i, j int) bool {
		if count[out[i]] != count[out[j]] {
			return count[out[i]] > count[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// streamSet is the symbols to declare: the wanted ones Toss has not rejected, at most maxTopics,
// split into domestic and US codes (each sorted, so an unchanged set gives the same declaration).
func (h *liveHub) streamSet() (kr, us []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	n := 0
	for _, sym := range h.wantedLocked() {
		if until, ok := h.rejected[sym]; ok {
			if now.Before(until) {
				continue
			}
			delete(h.rejected, sym)
		}
		if n == h.maxTopics {
			break
		}
		n++
		if stockMarketOf(sym) == "KR" {
			kr = append(kr, sym)
		} else {
			us = append(us, sym)
		}
	}
	slices.Sort(kr)
	slices.Sort(us)
	return kr, us
}

// pollSet is the wanted symbols the stream does not carry.
func (h *liveHub) pollSet() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, sym := range h.wantedLocked() {
		if !h.streamed[sym] {
			out = append(out, sym)
		}
	}
	return out
}

// offerLocked keeps t when it is newer than, or differs from, the symbol's last tick.
func (h *liveHub) offerLocked(t liveTick) {
	if prev, ok := h.latest[t.Symbol]; ok && (prev.at.After(t.at) || (prev.at.Equal(t.at) && prev.Price == t.Price)) {
		return
	}
	h.latest[t.Symbol] = t
	h.changed[t.Symbol] = true
}

// trade records one streamed trade of volume shares that arrived at recv.
func (h *liveHub) trade(market, symbol string, price, volume float64, at, recv time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	lags := append(h.lags[market], max(0, recv.Sub(at)))
	if len(lags) > liveLagSamples {
		lags = lags[len(lags)-liveLagSamples:]
	}
	h.lags[market] = lags
	h.offerLocked(liveTick{Symbol: symbol, Price: price, Volume: volume, At: at.Format(time.RFC3339), at: at})
}

// ack records a declaration result: the confirmed topics replace the streamed set.
func (h *liveHub) ack(f tossFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streamed = map[string]bool{}
	for _, topic := range f.Subscribed {
		if _, sym, ok := tossTopicSymbol(topic); ok {
			h.streamed[sym] = true
		}
	}
	until := time.Now().Add(liveRejectFor)
	for _, r := range f.Rejected {
		if _, sym, ok := tossTopicSymbol(r.Target); ok {
			h.rejected[sym] = until
		}
	}
	if len(f.Rejected) > 0 {
		// Rejected symbols leave room under the cap for others.
		h.signal()
	}
}

// setConnected resets the per-connection state: nothing is streamed until an ack confirms it.
func (h *liveHub) setConnected() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streamed = map[string]bool{}
	h.lags = map[string][]time.Duration{}
}

// delayLocked is the median arrival lag of market when it is liveDelayedLag or more (three trades
// at least); ok is false for a market that looks real-time or has too few trades to tell.
func (h *liveHub) delayLocked(market string) (time.Duration, bool) {
	lags := h.lags[market]
	if len(lags) < 3 {
		return 0, false
	}
	sorted := slices.Clone(lags)
	slices.Sort(sorted)
	median := sorted[len(sorted)/2]
	return median, median >= liveDelayedLag
}

func (h *liveHub) statusLocked(c *liveClient) LiveStatus {
	st := LiveStatus{Symbols: make(map[string]string, len(c.symbols)), DelaySeconds: map[string]int{}}
	for _, sym := range c.symbols {
		mode := "poll"
		if h.streamed[sym] {
			mode = "live"
			market := stockMarketOf(sym)
			if lag, delayed := h.delayLocked(market); delayed {
				mode = "delayed"
				st.DelaySeconds[market] = int(lag.Seconds())
			}
		}
		st.Symbols[sym] = mode
	}
	return st
}

// flush sends every stream its status when it changed and the ticks of its symbols that changed.
func (h *liveHub) flush() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		status, err := json.Marshal(h.statusLocked(c))
		if err != nil {
			continue
		}
		var ticks []liveTick
		for _, sym := range c.symbols {
			if t, ok := h.latest[sym]; ok && (c.full || h.changed[sym]) {
				ticks = append(ticks, t)
			}
		}
		statusChanged := string(status) != c.status
		if !statusChanged && len(ticks) == 0 {
			continue
		}
		var msg bytes.Buffer
		if statusChanged {
			fmt.Fprintf(&msg, "event: status\ndata: %s\n\n", status)
		}
		if len(ticks) > 0 {
			data, err := json.Marshal(ticks)
			if err != nil {
				continue
			}
			fmt.Fprintf(&msg, "event: ticks\ndata: %s\n\n", data)
		}
		select {
		case c.out <- msg.Bytes():
			c.full, c.status = false, string(status)
		default:
			// A slow browser misses this batch; the next one carries everything again.
			c.full, c.status = true, ""
		}
	}
	clear(h.changed)
}

// poll fetches the REST prices of the symbols the stream does not carry.
func (h *liveHub) poll(ctx context.Context) {
	symbols := h.pollSet()
	if len(symbols) == 0 {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prices, err := h.toss.prices(pctx, symbols)
	if err != nil {
		return // the Toss client logs the failure
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range prices {
		if p.At != nil && p.Price > 0 {
			h.offerLocked(liveTick{Symbol: p.Symbol, Price: p.Price, At: p.At.Format(time.RFC3339), at: *p.At})
		}
	}
}

func every(ctx context.Context, d time.Duration, f func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

// run keeps the trade stream open while anyone watches, until ctx ends.
func (h *liveHub) run(ctx context.Context) {
	go every(ctx, h.flushEvery, h.flush)
	go every(ctx, h.pollEvery, func() { h.poll(ctx) })
	backoff := h.minBackoff
	for {
		for h.viewers() == 0 {
			select {
			case <-ctx.Done():
				return
			case <-h.wake:
			}
		}
		began := time.Now()
		err := h.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errLiveIdle) || time.Since(began) >= liveStableAfter {
			backoff = h.minBackoff
		}
		if errors.Is(err, errLiveIdle) {
			continue
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		log.Printf("stocks live: %v; reconnecting in %s", err, wait.Round(100*time.Millisecond))
		if shared.Sleep(ctx, wait) != nil {
			return
		}
		backoff = min(backoff*2, liveMaxBackoff)
	}
}

// session runs one connection: declares the stream set whenever it changes, pings, and returns
// when the connection fails, Toss ends it, or nobody has watched for linger (errLiveIdle).
func (h *liveHub) session(ctx context.Context) error {
	conn, token, err := h.toss.market.DialStream(ctx, h.wsURL)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h.setConnected()
	defer h.setConnected()

	frames := make(chan error, 1)
	redeclare := make(chan struct{}, 1)
	go func() { frames <- h.read(sctx, conn, redeclare) }()
	write := func(msg []byte) error {
		wctx, cancel := context.WithTimeout(sctx, liveWriteWait)
		defer cancel()
		return conn.Write(wctx, websocket.MessageText, msg)
	}

	declared := "" // key of the last declaration; "" before the first
	declareAt := time.NewTimer(0)
	defer declareAt.Stop()
	ping := time.NewTicker(h.pingEvery)
	defer ping.Stop()
	var idle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return ctx.Err()
		case err := <-frames:
			if errors.Is(err, errTossAuthRevoked) {
				h.toss.market.DropToken(token)
			}
			return err
		case <-h.wake:
			declareAt.Reset(h.declareGap)
		case <-redeclare:
			declared = ""
			declareAt.Reset(time.Second)
		case <-declareAt.C:
			kr, us := h.streamSet()
			key := "kr:" + strings.Join(kr, ",") + "|us:" + strings.Join(us, ",")
			if key != declared {
				msg, err := tossDeclaration(tradeItems(kr, us))
				if err != nil {
					return err
				}
				if err := write(msg); err != nil {
					return fmt.Errorf("toss stream declare: %w", err)
				}
				declared = key
			}
			idle = nil
			if len(kr)+len(us) == 0 {
				idle = time.After(h.linger)
			}
		case <-idle:
			idle = nil
			if h.viewers() == 0 {
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return errLiveIdle
			}
		case <-ping.C:
			if err := write([]byte("PING")); err != nil {
				return fmt.Errorf("toss stream ping: %w", err)
			}
		}
	}
}

// read handles the frames of one connection until it fails or Toss ends it.
func (h *liveHub) read(ctx context.Context, conn *websocket.Conn, redeclare chan<- struct{}) error {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("toss stream read: %w", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var f tossFrame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch f.Type {
		case "message":
			market, sym, ok := tossTopicSymbol(f.Topic)
			if !ok {
				continue
			}
			var p numParser
			price := p.num(f.Data.Price)
			at, err := time.Parse(time.RFC3339, f.Data.Timestamp)
			if p.err != nil || err != nil || price <= 0 {
				continue
			}
			// A missing or malformed quantity keeps the price.
			var q numParser
			volume := max(0, q.num(f.Data.Volume))
			h.trade(market, sym, price, volume, at, time.Now())
		case "subscriptions":
			h.ack(f)
		case "error":
			switch f.Error.Code {
			case "auth-revoked":
				return errTossAuthRevoked
			case "server-shutdown":
				return errTossShutdown
			case "rate-limit-exceeded":
				select {
				case redeclare <- struct{}{}:
				default:
				}
			default:
				log.Printf("stocks live: toss stream error %s", f.Error.Code)
			}
		}
	}
}

// getStockLive streams the live prices of 1 to maxStockQuoteSymbols symbols as server-sent events:
// "status" (LiveStatus) on connect and on change, and "ticks" (the changed symbols' newest price).
func (s *Server) getStockLive(w http.ResponseWriter, r *http.Request, uid int64) {
	symbols, ok := quoteSymbols(r.URL.Query().Get("symbols"))
	if !ok {
		http.Error(w, "invalid symbols", http.StatusBadRequest)
		return
	}
	hub := s.stocks.live
	if hub == nil {
		stockMarketError(w, errStockNotConfigured)
		return
	}
	c, ok := hub.join(uid, symbols)
	if !ok {
		http.Error(w, "too many live streams", http.StatusTooManyRequests)
		return
	}
	defer hub.leave(c)
	// The server's read and write timeouts would end the stream: the read deadline would cancel the
	// request context, so it is lifted, and every write sets its own deadline instead.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	send := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(liveWriteWait))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	if !send(fmt.Appendf(nil, "retry: %d\n\n", liveRetryMillis)) {
		return
	}
	beat := time.NewTicker(liveHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-c.out:
			if !send(msg) {
				return
			}
		case <-beat.C:
			if !send([]byte(": keepalive\n\n")) {
				return
			}
		}
	}
}
