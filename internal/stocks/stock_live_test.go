package stocks

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"stocks/internal/testutil"
)

// fakeStream is a fake Toss with a trade stream at /ws/v1 and REST prices for the polled symbols.
type fakeStream struct {
	*fakeBroker
	t          *testing.T
	mu         sync.Mutex
	handshakes []string // Authorization of every accepted handshake
	conns      chan *websocket.Conn
	declared   chan []tossDeclareItem
	closed     chan struct{} // a stream connection ended
	revoke     bool          // answer the next declaration with auth-revoked and close
}

func newFakeStream(t *testing.T) *fakeStream {
	f := &fakeStream{t: t, conns: make(chan *websocket.Conn, 8), declared: make(chan []tossDeclareItem, 16), closed: make(chan struct{}, 8)}
	f.fakeBroker = newFakeBroker(t, func(b *fakeBroker, w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprintf(w, `{"access_token":"toss-%d","expires_in":3600}`, b.issue())
		case "/ws/v1":
			f.serveStream(w, r)
		case "/api/v1/prices":
			if b.admit(w, r, func(n int) string { return fmt.Sprintf("Bearer toss-%d", n) }) {
				fmt.Fprintf(w, `{"result":%s}`, pickJSON(fakeTossPrices, r.URL.Query().Get("symbols")))
			}
		default:
			t.Errorf("unexpected toss path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return f
}

func (f *fakeStream) serveStream(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != fmt.Sprintf("Bearer toss-%d", f.tokenCount()) {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { f.closed <- struct{}{} }()
	defer conn.CloseNow()
	f.mu.Lock()
	f.handshakes = append(f.handshakes, r.Header.Get("Authorization"))
	f.mu.Unlock()
	f.conns <- conn
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		if string(data) == "PING" {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"pong"}`))
			continue
		}
		var items []tossDeclareItem
		if err := json.Unmarshal(data, &items); err != nil {
			f.t.Errorf("declaration %s: %v", data, err)
			return
		}
		f.mu.Lock()
		revoke := f.revoke
		f.revoke = false
		f.mu.Unlock()
		if revoke {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":{"code":"auth-revoked","message":"x"}}`))
			return
		}
		ack := struct {
			Type       string           `json:"type"`
			Subscribed []string         `json:"subscribed"`
			Rejected   []map[string]any `json:"rejected"`
		}{Type: "subscriptions", Subscribed: []string{}, Rejected: []map[string]any{}}
		for _, it := range items {
			if !tossStreamTypes[it.Type] {
				f.t.Errorf("declared %q", it.Type)
			}
			for _, code := range it.Codes {
				topic := it.Type + ":" + code
				if code == "ZZZZ" {
					ack.Rejected = append(ack.Rejected, map[string]any{"target": topic, "code": "stock-not-found"})
				} else {
					ack.Subscribed = append(ack.Subscribed, topic)
				}
			}
		}
		out, _ := json.Marshal(ack)
		_ = conn.Write(r.Context(), websocket.MessageText, out)
		f.declared <- items
	}
}

func (f *fakeStream) handshakeList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.handshakes...)
}

func trade(t *testing.T, conn *websocket.Conn, topic, price string, at time.Time) {
	t.Helper()
	msg := fmt.Sprintf(`{"type":"message","topic":%q,"data":{"price":%q,"volume":"3","timestamp":%q,"currency":"KRW"}}`,
		topic, price, at.Format("2006-01-02T15:04:05.000Z07:00"))
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(msg)); err != nil {
		t.Fatal(err)
	}
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

// liveTestServer serves the stocks routes over HTTP with short server timeouts, so a stream must
// outlive them, and runs the hub with short timings against a fake Toss.
func liveTestServer(t *testing.T, maxTopics int) (*httptest.Server, *fakeStream, *liveHub) {
	t.Helper()
	toss := newFakeStream(t)
	t.Setenv("TOSS_CLIENT_ID", "tid")
	t.Setenv("TOSS_CLIENT_SECRET", "tsecret")
	t.Setenv("TOSS_BASE_URL", toss.srv.URL)
	// The websocket package dials http(s) URLs as ws(s); shared.EnvOr only accepts HTTPS or loopback HTTP.
	t.Setenv("TOSS_WS_URL", toss.srv.URL+"/ws/v1")
	t.Setenv("KIS_APP_KEY", "")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	hub := s.stocks.live
	hub.maxTopics = maxTopics
	hub.flushEvery, hub.pollEvery, hub.pingEvery = 20*time.Millisecond, 50*time.Millisecond, time.Hour
	hub.linger, hub.declareGap, hub.minBackoff = 100*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { hub.run(ctx); close(done) }()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	srv.Start()
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
		cancel()
		<-done
	})
	return srv, toss, hub
}

type sseEvent struct{ name, data string }

// openLive opens GET /api/stocks/live and returns its events and a function that closes it.
func openLive(t *testing.T, srv *httptest.Server, symbols string) (<-chan sseEvent, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/stocks/live?symbols="+symbols, nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("live status %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	events := make(chan sseEvent, 64)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return events, cancel
}

// waitFor reads events until want accepts one.
func waitFor(t *testing.T, events <-chan sseEvent, name string, want func(data string) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.name == name && want(ev.data) {
				return
			}
		case <-deadline:
			t.Fatalf("no %s event matched", name)
		}
	}
}

func hasTick(symbol string, price float64) func(string) bool {
	return hasTrade(symbol, price, -1)
}

// hasTrade is hasTick that also wants the tick's volume; -1 takes any.
func hasTrade(symbol string, price, volume float64) func(string) bool {
	return func(data string) bool {
		var ticks []liveTick
		if json.Unmarshal([]byte(data), &ticks) != nil {
			return false
		}
		for _, tk := range ticks {
			if tk.Symbol == symbol && tk.Price == price && (volume < 0 || tk.Volume == volume) {
				return true
			}
		}
		return false
	}
}

func hasStatus(want map[string]string, delayKR bool) func(string) bool {
	return func(data string) bool {
		var st LiveStatus
		if json.Unmarshal([]byte(data), &st) != nil || len(st.Symbols) != len(want) {
			return false
		}
		for sym, mode := range want {
			if st.Symbols[sym] != mode {
				return false
			}
		}
		_, delayed := st.DelaySeconds["KR"]
		return delayed == delayKR
	}
}

func TestLivePrices(t *testing.T) {
	srv, toss, _ := liveTestServer(t, 1)
	events, stop := openLive(t, srv, "AAPL,005930")
	defer stop()

	// One topic fits under the cap: 005930 sorts first, AAPL is polled from REST prices.
	conn := recv(t, toss.conns)
	if got := recv(t, toss.declared); len(got) != 1 || got[0].Type != "trade:kr" || strings.Join(got[0].Codes, ",") != "005930" {
		t.Fatalf("declared %+v", got)
	}
	waitFor(t, events, "status", hasStatus(map[string]string{"005930": "live", "AAPL": "poll"}, false))
	// A polled price has no volume; a streamed trade carries its quantity.
	waitFor(t, events, "ticks", hasTrade("AAPL", 189.5, 0))
	trade(t, conn, "trade:kr:005930", "71300", time.Now())
	waitFor(t, events, "ticks", hasTrade("005930", 71300, 3))

	// The stream outlives the server's read and write timeouts.
	time.Sleep(700 * time.Millisecond)
	trade(t, conn, "trade:kr:005930", "71400", time.Now())
	waitFor(t, events, "ticks", hasTick("005930", 71400))

	// Trades arriving ten minutes late mark the market delayed.
	old := time.Now().Add(-10 * time.Minute)
	for range 3 {
		trade(t, conn, "trade:kr:005930", "71000", old)
	}
	waitFor(t, events, "status", hasStatus(map[string]string{"005930": "delayed", "AAPL": "poll"}, true))
}

func TestLiveSharedStreamAndIdle(t *testing.T) {
	srv, toss, hub := liveTestServer(t, liveMaxTopics)
	first, stopFirst := openLive(t, srv, "005930")
	conn := recv(t, toss.conns)
	recv(t, toss.declared)
	// A second viewer widens the one upstream subscription; a rejected symbol is polled instead.
	second, stopSecond := openLive(t, srv, "005930,AAPL,ZZZZ")
	if got := recv(t, toss.declared); len(got) != 2 || strings.Join(got[1].Codes, ",") != "AAPL,ZZZZ" {
		t.Fatalf("declared %+v", got)
	}
	if got := recv(t, toss.declared); len(got) != 2 || strings.Join(got[1].Codes, ",") != "AAPL" {
		t.Fatalf("after rejection declared %+v", got)
	}
	waitFor(t, second, "status", hasStatus(map[string]string{"005930": "live", "AAPL": "live", "ZZZZ": "poll"}, false))
	trade(t, conn, "trade:kr:005930", "72000", time.Now())
	waitFor(t, first, "ticks", hasTick("005930", 72000))
	waitFor(t, second, "ticks", hasTick("005930", 72000))
	if n := len(toss.handshakeList()); n != 1 {
		t.Fatalf("handshakes = %d, want one shared connection", n)
	}

	// Nobody watching: the upstream closes after linger and stays closed.
	stopFirst()
	stopSecond()
	recv(t, toss.closed)
	time.Sleep(200 * time.Millisecond)
	if n := len(toss.handshakeList()); n != 1 || hub.viewers() != 0 {
		t.Fatalf("handshakes = %d, viewers = %d after idle", n, hub.viewers())
	}
}

func TestLiveReconnectsAfterRevokedToken(t *testing.T) {
	srv, toss, _ := liveTestServer(t, liveMaxTopics)
	toss.mu.Lock()
	toss.revoke = true
	toss.mu.Unlock()
	events, stop := openLive(t, srv, "005930")
	defer stop()
	recv(t, toss.conns)
	conn := recv(t, toss.conns)
	recv(t, toss.declared)
	if got := toss.handshakeList(); len(got) != 2 || got[0] != "Bearer toss-1" || got[1] != "Bearer toss-2" {
		t.Fatalf("handshakes %v, want a new token after auth-revoked", got)
	}
	trade(t, conn, "trade:kr:005930", "70500", time.Now())
	waitFor(t, events, "ticks", hasTick("005930", 70500))
}

func TestLiveRequests(t *testing.T) {
	srv, _, hub := liveTestServer(t, liveMaxTopics)
	for _, target := range []string{"/api/stocks/live", "/api/stocks/live?symbols=a", "/api/stocks/live?symbols=AAPL,AAPL"} {
		resp, err := srv.Client().Get(srv.URL + target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status %d", target, resp.StatusCode)
		}
	}
	for range liveUserStreams {
		if _, ok := hub.join(7, []string{"AAPL"}); !ok {
			t.Fatal("join refused under the cap")
		}
	}
	if _, ok := hub.join(7, []string{"AAPL"}); ok {
		t.Fatal("join past liveUserStreams")
	}
}

func TestLiveStocksDisabled(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, false, false)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/live?symbols=AAPL", ""), http.StatusServiceUnavailable)
}

func TestTossDeclarationAllowsTradesOnly(t *testing.T) {
	if _, err := tossDeclaration([]tossDeclareItem{{Type: "personal:order", Codes: []string{"3"}}}); !errors.Is(err, errTossStreamType) {
		t.Fatalf("personal:order err = %v", err)
	}
	if _, err := tossDeclaration([]tossDeclareItem{{Type: "orderbook:kr", Codes: []string{"005930"}}}); !errors.Is(err, errTossStreamType) {
		t.Fatalf("orderbook err = %v", err)
	}
	got, err := tossDeclaration(tradeItems([]string{"005930"}, []string{"AAPL"}))
	if err != nil || string(got) != `[{"type":"trade:kr","codes":["005930"]},{"type":"trade:us","codes":["AAPL"]}]` {
		t.Fatalf("declaration %s, %v", got, err)
	}
	if got, _ := tossDeclaration(nil); string(got) != `[]` {
		t.Fatalf("empty declaration %s", got)
	}
	for _, topic := range []string{"personal:order:3", "orderbook:kr:005930", "trade:jp:7203", "trade:us:"} {
		if _, _, ok := tossTopicSymbol(topic); ok {
			t.Fatalf("topic %q accepted", topic)
		}
	}
}
