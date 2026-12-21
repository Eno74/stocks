package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/auth"
	"stocks/internal/stocks"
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

// discordPost posts body to the interactions route as Discord's servers do: no Origin, signed by priv.
func discordPost(h http.Handler, priv ed25519.PrivateKey, body string) *httptest.ResponseRecorder {
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, auth.DiscordPath, strings.NewReader(body))
	req.Header.Set("X-Signature-Timestamp", stamp)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(stamp+body))))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDiscordCommandsRoute(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// Made-up values.
	const token, channel, owner, app, guild = "test-bot-token.not-real", "100000000000000001", "200000000000000002",
		"300000000000000003", "400000000000000004"
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, db := newTestServer(t, "")

	// Off without the application's key: 503, neither a cross-origin refusal nor a login check.
	if rec := discordPost(s.localRoutes(), priv, `{"type":1}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a key = %d", rec.Code)
	}
	if s.discord = discordCommands(context.Background(), s.auth, s.trading.Chat(""), nil); s.discord != nil ||
		!strings.Contains(logged.String(), "STOCKS_DISCORD_PUBLIC_KEY is empty or not a public key: the Discord commands are off") {
		t.Fatalf("commands without a key: %v, logged %q", s.discord, logged.String())
	}

	replies := make(chan string, 4)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "GET /applications/@me":
			_, _ = io.WriteString(w, `{"id":"`+app+`"}`)
		case "GET /channels/" + channel:
			_, _ = io.WriteString(w, `{"id":"`+channel+`","guild_id":"`+guild+`"}`)
		case "PUT /applications/" + app + "/guilds/" + guild + "/commands":
			_, _ = io.WriteString(w, `[]`)
		case "PATCH /webhooks/" + app + "/made-up-token/messages/@original":
			replies <- string(body)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	t.Setenv("DISCORD_BASE_URL", fake.URL)
	t.Setenv("STOCKS_DISCORD_BOT_TOKEN", token)
	t.Setenv("STOCKS_DISCORD_TRADE_CHANNEL_ID", channel)
	t.Setenv("STOCKS_DISCORD_OWNER_ID", "not an id")
	signIn, err := auth.New(db, auth.Config{PublicURL: testOrigin, Login: testLogin, Account: "a@example.com",
		DiscordPublicKey: hex.EncodeToString(pub)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.auth = signIn
	logged.Reset()
	s.discord = discordCommands(ctx, signIn, s.trading.Chat(tradingLink(testOrigin+"/")), nil)
	h := s.localRoutes()
	if out := logged.String(); !strings.Contains(out, "STOCKS_DISCORD_OWNER_ID is empty or not a user ID: the Discord commands refuse everyone") {
		t.Fatalf("logged %q", out)
	}
	command := func(user, name string) string {
		return `{"type":2,"application_id":"` + app + `","token":"made-up-token","member":{"user":{"id":"` + user + `"}},"data":{"name":"` + name + `"}}`
	}
	if rec := discordPost(h, priv, command(owner, "정지")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "소유자만") {
		t.Fatalf("a command without an owner set = %d %s", rec.Code, rec.Body.String())
	}

	t.Setenv("STOCKS_DISCORD_OWNER_ID", owner)
	s.discord = discordCommands(ctx, signIn, s.trading.Chat(tradingLink(testOrigin+"/")), nil)
	h = s.localRoutes()
	if rec := discordPost(h, priv, `{"type":1}`); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"type":1}` {
		t.Fatalf("ping = %d %s", rec.Code, rec.Body.String())
	}
	if rec := discordPost(h, priv, command(owner, "상태")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":5`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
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
	// Through the tunnel, as Discord's posts arrive: the same answer.
	req := httptest.NewRequest(http.MethodPost, auth.DiscordPath, strings.NewReader(`{"type":1}`))
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-Signature-Timestamp", stamp)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(stamp+`{"type":1}`))))
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("CF-Ray", "made-up-ray")
	// A tailnet login header changes nothing here: the route never reads it.
	req.Header.Set(auth.LoginHeader, testLogin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"type":1}` {
		t.Fatalf("ping through the tunnel = %d %s", rec.Code, rec.Body.String())
	}
	unsigned := httptest.NewRequest(http.MethodPost, auth.DiscordPath, strings.NewReader(`{"type":1}`))
	unsigned.Header.Set(auth.LoginHeader, testLogin)
	unsigned.Header.Set("CF-Ray", "made-up-ray")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, unsigned)
	expect(t, rec, http.StatusUnauthorized)
	if out := logged.String(); strings.Contains(out, token) || strings.Contains(out, owner) || strings.Contains(out, "made-up-token") {
		t.Fatalf("logged a value: %q", out)
	}
}
