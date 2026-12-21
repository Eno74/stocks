package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"stocks/internal/shared"
)

// The stocks bot's gateway connection: Discord sends the owner's slash commands on it
// (INTERACTION_CREATE), which need no intent, and the bot answers them through the REST API
// (commands.go). Nothing else is read. The connection keeps the heartbeat, resumes the session after a
// drop and reconnects with backoff. The log has state changes only: no message, no token.

const (
	defaultGateway = "wss://gateway.discord.gg/?v=10&encoding=json"
	// maxGatewayMessage bounds one gateway event; with no intent the bot gets little besides READY.
	maxGatewayMessage = 1 << 20
	// maxInteractions is how many interactions are being answered at once; more are dropped.
	maxInteractions = 8
	helloWait       = 20 * time.Second
	// identifyLimit is how many new sessions the bot starts in 24 hours before it stops trying; Discord
	// allows 1000 and resets the bot's token past that.
	identifyLimit = 900

	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatAck   = 11
)

// gatewayStops are the close codes after which another connection cannot help.
var gatewayStops = map[websocket.StatusCode]string{
	4004: "the bot token was refused", 4010: "invalid shard", 4011: "sharding required",
	4012: "invalid API version", 4013: "invalid intents", 4014: "disallowed intents",
}

var (
	errReconnect      = errors.New("Discord asked for a reconnect")
	errInvalidSession = errors.New("invalid session")
	errHeartbeat      = errors.New("no heartbeat acknowledgement")
)

type gatewayPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

type gateway struct {
	c   *Commands
	url string
	// The session to resume after a drop; empty: identify anew.
	sessionID, resumeURL string
	seq                  atomic.Int64 // the last dispatch's sequence number; -1 before any
	acked                atomic.Bool  // the last heartbeat was acknowledged
	identifies           []time.Time
	slots                chan struct{} // one per interaction being answered
	// Waits before reconnecting: minBackoff after a session that stayed up stableAfter, doubling with
	// each failure in a row up to maxBackoff.
	minBackoff, maxBackoff, stableAfter time.Duration
}

// Run receives the commands on the bot's gateway connection until ctx ends. It first removes the
// application's Interactions Endpoint URL: while one is set Discord posts the commands there (the
// service's former public address) instead of sending them on the gateway.
func (c *Commands) Run(ctx context.Context) {
	if err := c.client.receiveOnGateway(ctx); err != nil {
		log.Printf("discord gateway: Interactions Endpoint URL not removed (%v): clear it in the Developer Portal, or the commands stay unanswered", err)
	}
	g := &gateway{c: c, url: shared.EnvOr("DISCORD_GATEWAY_URL", defaultGateway), slots: make(chan struct{}, maxInteractions),
		minBackoff: time.Second, maxBackoff: 2 * time.Minute, stableAfter: time.Minute}
	g.seq.Store(-1)
	g.run(ctx)
	c.wg.Wait()
}

// receiveOnGateway clears the application's Interactions Endpoint URL (PATCH /applications/@me).
func (c *Client) receiveOnGateway(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := c.call(ctx, http.MethodPatch, "/applications/@me", []byte(`{"interactions_endpoint_url":null}`), true)
	return err
}

// run keeps a session until ctx ends or Discord refuses the bot.
func (g *gateway) run(ctx context.Context) {
	backoff := g.minBackoff
	for {
		readyAt, err := g.session(ctx)
		if ctx.Err() != nil {
			log.Print("discord gateway: stopped")
			return
		}
		if code := websocket.CloseStatus(err); code != -1 {
			if reason, ok := gatewayStops[code]; ok {
				log.Printf("discord gateway: stopped: closed with %d (%s)", code, reason)
				return
			}
			if code == 4007 || code == 4009 { // invalid sequence, session timed out
				g.sessionID, g.resumeURL = "", ""
			}
		}
		if errors.Is(err, errInvalidSession) && g.sessionID == "" {
			// Discord asks for a random wait of 1 to 5 seconds before identifying again.
			backoff = time.Second + rand.N(4*time.Second)
		} else if !readyAt.IsZero() && time.Since(readyAt) >= g.stableAfter {
			backoff = g.minBackoff
		}
		if len(g.recentIdentifies(time.Now())) >= identifyLimit {
			log.Printf("discord gateway: stopped: %d new sessions in 24 hours; restart the server to try again", identifyLimit)
			return
		}
		log.Printf("discord gateway: disconnected: %v; reconnecting in %s", err, backoff.Round(time.Millisecond))
		if sleep(ctx, backoff) != nil {
			log.Print("discord gateway: stopped")
			return
		}
		backoff = min(backoff*2, g.maxBackoff)
	}
}

// recentIdentifies drops the identifies older than 24 hours and returns the rest.
func (g *gateway) recentIdentifies(now time.Time) []time.Time {
	kept := g.identifies[:0]
	for _, at := range g.identifies {
		if now.Sub(at) < 24*time.Hour {
			kept = append(kept, at)
		}
	}
	g.identifies = kept
	return kept
}

// session runs one connection: hello, identify or resume, then events until the connection ends. It
// returns when the session was ready (zero if never) and why it ended.
func (g *gateway) session(ctx context.Context) (readyAt time.Time, err error) {
	target, resuming := g.url, g.sessionID != "" && g.resumeURL != ""
	if resuming {
		target = g.resumeURL + "/?v=10&encoding=json"
	}
	dctx, cancel := context.WithTimeout(ctx, helloWait)
	conn, _, err := websocket.Dial(dctx, target, &websocket.DialOptions{HTTPHeader: http.Header{"User-Agent": {userAgent}}})
	cancel()
	if err != nil {
		return readyAt, errors.New("connection failed")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxGatewayMessage)

	hctx, cancel := context.WithTimeout(ctx, helloWait)
	hello, err := read(hctx, conn)
	cancel()
	if err != nil {
		return readyAt, err
	}
	var h struct {
		Interval int64 `json:"heartbeat_interval"`
	}
	if hello.Op != opHello || json.Unmarshal(hello.D, &h) != nil || h.Interval <= 0 {
		return readyAt, errors.New("no hello")
	}
	interval := time.Duration(h.Interval) * time.Millisecond

	sctx, stop := context.WithCancel(ctx)
	defer stop()
	g.acked.Store(true)
	beats := make(chan error, 1)
	go func() { beats <- g.heartbeat(sctx, conn, interval) }()

	if resuming {
		err = g.send(sctx, conn, opResume, map[string]any{"token": g.c.client.token, "session_id": g.sessionID, "seq": g.seq.Load()})
	} else {
		g.identifies = append(g.identifies, time.Now())
		g.seq.Store(-1)
		err = g.send(sctx, conn, opIdentify, map[string]any{"token": g.c.client.token, "intents": 0,
			"properties": map[string]string{"os": "linux", "browser": "stocks", "device": "stocks"}})
	}
	if err != nil {
		return readyAt, err
	}
	log.Printf("discord gateway: connected (resume %t)", resuming)
	for {
		// Discord answers every heartbeat, so a silent connection is a dead one.
		rctx, cancel := context.WithTimeout(sctx, 2*interval+10*time.Second)
		p, err := read(rctx, conn)
		cancel()
		if err != nil {
			select {
			case beatErr := <-beats:
				if beatErr != nil {
					return readyAt, beatErr
				}
			default:
			}
			return readyAt, err
		}
		if p.S != nil {
			g.seq.Store(*p.S)
		}
		switch p.Op {
		case opDispatch:
			switch p.T {
			case "READY":
				var r struct {
					SessionID string `json:"session_id"`
					ResumeURL string `json:"resume_gateway_url"`
				}
				if json.Unmarshal(p.D, &r) != nil || r.SessionID == "" || !strings.HasPrefix(r.ResumeURL, "ws") {
					return readyAt, errors.New("unreadable READY")
				}
				g.sessionID, g.resumeURL, readyAt = r.SessionID, strings.TrimRight(r.ResumeURL, "/"), time.Now()
				log.Print("discord gateway: ready")
			case "RESUMED":
				readyAt = time.Now()
				log.Print("discord gateway: resumed")
			case "INTERACTION_CREATE":
				g.interact(p.D)
			}
		case opHeartbeat:
			if err := g.beat(sctx, conn); err != nil {
				return readyAt, err
			}
		case opHeartbeatAck:
			g.acked.Store(true)
		case opReconnect:
			_ = conn.Close(4000, "reconnect")
			return readyAt, errReconnect
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(p.D, &resumable)
			if !resumable {
				g.sessionID, g.resumeURL = "", ""
			}
			_ = conn.Close(4000, "invalid session")
			return readyAt, errInvalidSession
		}
	}
}

// interact answers an interaction off the read loop: the answer goes through the REST API, and
// Discord wants it within 3 seconds.
func (g *gateway) interact(raw json.RawMessage) {
	select {
	case g.slots <- struct{}{}:
	default:
		log.Printf("discord gateway: interaction dropped: %d are being answered", maxInteractions)
		return
	}
	data := append(json.RawMessage(nil), raw...)
	g.c.wg.Go(func() {
		defer func() { <-g.slots }()
		g.c.interact(data)
	})
}

// heartbeat sends op 1 every interval, the first after a random part of it. A beat whose
// acknowledgement has not come by the next one ends the connection.
func (g *gateway) heartbeat(ctx context.Context, conn *websocket.Conn, interval time.Duration) error {
	wait := time.Duration(rand.Int64N(int64(interval)))
	for {
		if sleep(ctx, wait) != nil {
			return nil
		}
		if !g.acked.Swap(false) {
			_ = conn.Close(4000, "heartbeat")
			return errHeartbeat
		}
		if err := g.beat(ctx, conn); err != nil {
			return err
		}
		wait = interval
	}
}

func (g *gateway) beat(ctx context.Context, conn *websocket.Conn) error {
	var seq any
	if s := g.seq.Load(); s >= 0 {
		seq = s
	}
	return g.send(ctx, conn, opHeartbeat, seq)
}

func (g *gateway) send(ctx context.Context, conn *websocket.Conn, op int, d any) error {
	data, err := json.Marshal(map[string]any{"op": op, "d": d})
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.Write(wctx, websocket.MessageText, data); err != nil {
		return fmt.Errorf("send failed (op %d)", op)
	}
	return nil
}

// read is the next payload. A close from Discord keeps its status for CloseStatus; other errors name
// no content.
func read(ctx context.Context, conn *websocket.Conn) (gatewayPayload, error) {
	var p gatewayPayload
	typ, data, err := conn.Read(ctx)
	if err != nil {
		if code := websocket.CloseStatus(err); code != -1 {
			return p, err
		}
		return p, errors.New("read failed")
	}
	if typ != websocket.MessageText || json.Unmarshal(data, &p) != nil {
		return p, errors.New("unreadable payload")
	}
	return p, nil
}
