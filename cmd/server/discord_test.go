package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stocks/internal/stocks"

	"github.com/coder/websocket"
)

func TestDiscordJobsAreOffUnlessFullyConfigured(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	t.Setenv("DART_API_KEY", "")
	s, db := newTestServer(t, "")
	// Made-up values.
	const token, channel = "test-bot-token.not-real", "100000000000000001"
	for _, tc := range []struct{ name, token, channel, want string }{
		{"nothing set", "", "", "STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty"},
		{"no channel", token, "", "STOCKS_DISCORD_CHANNEL_ID is empty"},
		{"no token", "", channel, "STOCKS_DISCORD_BOT_TOKEN is empty"},
		{"bad channel", token, "general", "STOCKS_DISCORD_CHANNEL_ID is not a channel ID"},
	} {
		logged.Reset()
		t.Setenv("STOCKS_DISCORD_BOT_TOKEN", tc.token)
		t.Setenv("STOCKS_DISCORD_CHANNEL_ID", tc.channel)
		t.Setenv("STOCKS_DISCORD_SUMMARY_TIME", "")
		if jobs := discordJobs(s.stocks, testOrigin); len(jobs) != 0 {
			t.Errorf("%s: %d jobs on", tc.name, len(jobs))
		}
		out := logged.String()
		if !strings.Contains(out, tc.want) || !strings.Contains(out, "the Discord morning summary and alerts are off") {
			t.Errorf("%s logged %q, want %q", tc.name, out, tc.want)
		}
		if strings.Contains(out, token) || strings.Contains(out, channel) {
			t.Errorf("%s logged a value: %q", tc.name, out)
		}
	}

	// A bad time turns the summary off; without Toss quotes the price alerts are off too, without KIS
	// the news alerts, and the filing alerts run from EDGAR alone without a DART key.
	logged.Reset()
	t.Setenv("STOCKS_DISCORD_BOT_TOKEN", token)
	t.Setenv("STOCKS_DISCORD_CHANNEL_ID", channel)
	t.Setenv("STOCKS_DISCORD_SUMMARY_TIME", "8 am")
	if jobs := discordJobs(s.stocks, testOrigin); len(jobs) != 1 {
		t.Fatalf("%d jobs on, want the filing alerts: %q", len(jobs), logged.String())
	}
	out := logged.String()
	if !strings.Contains(out, "STOCKS_DISCORD_SUMMARY_TIME is not HH:MM: the Discord morning summary is off") ||
		!strings.Contains(out, "TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: the Discord alerts are off") ||
		!strings.Contains(out, "DART_API_KEY is empty: Discord alerts of important watchlist filings from EDGAR only") ||
		!strings.Contains(out, "KIS_APP_KEY or KIS_APP_SECRET is empty: the Discord breaking-news alerts are off") ||
		strings.Contains(out, "8 am") || strings.Contains(out, token) || strings.Contains(out, channel) {
		t.Fatalf("logged %q", out)
	}

	// The summary needs no quotes; the price alerts start with them.
	logged.Reset()
	t.Setenv("STOCKS_DISCORD_SUMMARY_TIME", "")
	if jobs := discordJobs(s.stocks, testOrigin); len(jobs) != 2 {
		t.Fatalf("%d jobs without Toss, want the summary and the filing alerts: %q", len(jobs), logged.String())
	}
	if out := logged.String(); !strings.Contains(out, "at 08:30 (Seoul)") || strings.Contains(out, token) || strings.Contains(out, channel) {
		t.Fatalf("logged %q", out)
	}
	t.Setenv("TOSS_CLIENT_ID", "test-id")
	t.Setenv("TOSS_CLIENT_SECRET", "test-secret")
	const dartKey = "test-dart-key.not-real"
	t.Setenv("DART_API_KEY", dartKey)
	market := stocks.New(db, newBrokerClients().market())
	logged.Reset()
	if jobs := discordJobs(market, testOrigin); len(jobs) != 3 {
		t.Fatalf("%d jobs with Toss, want 3: %q", len(jobs), logged.String())
	}
	if out := logged.String(); !strings.Contains(out, "Discord price and thesis alerts during the KRX and US regular sessions") ||
		!strings.Contains(out, "Discord alerts of important watchlist filings from DART and EDGAR") || strings.Contains(out, dartKey) {
		t.Fatalf("logged %q", out)
	}

	// KIS headlines start the breaking-news alerts.
	const kisKey = "test-kis-key.not-real"
	t.Setenv("KIS_APP_KEY", kisKey)
	t.Setenv("KIS_APP_SECRET", "test-kis-secret")
	logged.Reset()
	if jobs := discordJobs(stocks.New(db, newBrokerClients().market()), testOrigin); len(jobs) != 4 {
		t.Fatalf("%d jobs with KIS, want 4: %q", len(jobs), logged.String())
	}
	if out := logged.String(); !strings.Contains(out, "Discord alerts of breaking watchlist news from KIS headlines") || strings.Contains(out, kisKey) {
		t.Fatalf("logged %q", out)
	}
}

// lockedBuffer is a log output read while a background registration may still write to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// fakeGateway is a Discord gateway that sends each interaction pushed to its channel to the bot
// connected to it last. It signals each connection that identified.
func fakeGateway(t *testing.T) (chan<- string, <-chan struct{}) {
	t.Helper()
	interactions, connected := make(chan string, 4), make(chan struct{}, 4)
	var latest atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		write := func(p string) error { return conn.Write(ctx, websocket.MessageText, []byte(p)) }
		_ = write(`{"op":10,"d":{"heartbeat_interval":45000}}`)
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		gen := latest.Add(1)
		ctx = conn.CloseRead(ctx)
		_ = write(`{"op":0,"t":"READY","s":1,"d":{"session_id":"made-up-session","resume_gateway_url":"ws://127.0.0.1:1"}}`)
		connected <- struct{}{}
		for seq := 2; ; seq++ {
			select {
			case in := <-interactions:
				// A connection the bot has left gives the interaction back.
				if gen != latest.Load() || write(`{"op":0,"t":"INTERACTION_CREATE","s":`+strconv.Itoa(seq)+`,"d":`+in+`}`) != nil {
					interactions <- in
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("DISCORD_GATEWAY_URL", srv.URL)
	return interactions, connected
}

func TestDiscordCommandsOnTheGateway(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// Made-up values.
	const token, channel, owner, app, guild, id = "test-bot-token.not-real", "100000000000000001", "200000000000000002",
		"300000000000000003", "400000000000000004", "500000000000000005"
	s, _ := newTestServer(t, "")

	// Off without the bot.
	t.Setenv("STOCKS_DISCORD_BOT_TOKEN", "")
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", "")
	if cmds := discordCommands(context.Background(), s.trading.Chat("")); cmds != nil ||
		!strings.Contains(logged.String(), "STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_TRADE_CHANNEL_ID are empty: the Discord commands are off") {
		t.Fatalf("commands without a bot: %v, logged %q", cmds, logged.String())
	}

	answers, replies := make(chan string, 4), make(chan string, 4)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "GET /applications/@me":
			_, _ = io.WriteString(w, `{"id":"`+app+`"}`)
		case "PATCH /applications/@me":
			_, _ = io.WriteString(w, `{"id":"`+app+`"}`)
		case "GET /channels/" + channel:
			_, _ = io.WriteString(w, `{"id":"`+channel+`","guild_id":"`+guild+`"}`)
		case "PUT /applications/" + app + "/guilds/" + guild + "/commands":
			_, _ = io.WriteString(w, `[]`)
		case "POST /interactions/" + id + "/made-up-token/callback":
			answers <- string(body)
			w.WriteHeader(http.StatusNoContent)
		case "PATCH /webhooks/" + app + "/made-up-token/messages/@original":
			replies <- string(body)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	interactions, connected := fakeGateway(t)
	t.Setenv("DISCORD_BASE_URL", fake.URL)
	t.Setenv("STOCKS_DISCORD_BOT_TOKEN", token)
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", channel)
	t.Setenv("STOCKS_DISCORD_OWNER_ID", "not an id")
	command := func(user, name string) string {
		return `{"id":"` + id + `","type":2,"application_id":"` + app + `","token":"made-up-token","member":{"user":{"id":"` + user +
			`"}},"data":{"name":"` + name + `"}}`
	}
	answer := func() string {
		t.Helper()
		select {
		case a := <-answers:
			return a
		case <-time.After(10 * time.Second):
			t.Fatalf("no answer: %s", logged.String())
			return ""
		}
	}
	run := func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		cmds := discordCommands(ctx, s.trading.Chat(tradingLink(testOrigin+"/")))
		if cmds == nil {
			t.Fatalf("commands off: %q", logged.String())
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			cmds.Run(ctx)
		}()
		select {
		case <-connected:
		case <-time.After(10 * time.Second):
			t.Fatalf("no gateway connection: %s", logged.String())
		}
		return func() {
			cancel()
			<-done
		}
	}

	logged.Reset()
	stop := run()
	if out := logged.String(); !strings.Contains(out, "STOCKS_DISCORD_OWNER_ID is empty or not a user ID: the Discord commands refuse everyone") {
		t.Fatalf("logged %q", out)
	}
	interactions <- command(owner, "정지")
	if got := answer(); !strings.Contains(got, "소유자만") {
		t.Fatalf("a command without an owner set = %s", got)
	}
	// The answer reached Discord; the server may stop.
	stop()

	t.Setenv("STOCKS_DISCORD_OWNER_ID", owner)
	stop = run()
	t.Cleanup(stop)
	interactions <- command(owner, "상태")
	if got := answer(); !strings.Contains(got, `"type":5`) {
		t.Fatalf("status = %s", got)
	}
	select {
	case reply := <-replies:
		// Trading is off in the test server and a fresh ledger is halted: the reply points to the web.
		if !strings.Contains(reply, "모드: 꺼짐") || !strings.Contains(reply, "재개는 웹에서만 합니다(확인창에 사유를 적고 확인): "+testOrigin+"/#trading") {
			t.Fatalf("reply = %s", reply)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reply")
	}
	if out := logged.String(); strings.Contains(out, token) || strings.Contains(out, owner) || strings.Contains(out, "made-up-token") {
		t.Fatalf("logged a value: %q", out)
	}
}
