package discord

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Made-up values: no real token or channel.
const (
	testToken   = "test-bot-token.not-real"
	testChannel = "100000000000000001"
)

// fakeDiscord answers each POST with the next of answers (the last one repeats) and counts them.
func fakeDiscord(t *testing.T, answers ...func(http.ResponseWriter)) (*Client, *atomic.Int32, *[]*http.Request, *[]string) {
	t.Helper()
	var calls atomic.Int32
	var reqs []*http.Request
	var bodies []string
	var mu sync.Mutex // the handler runs on the server's goroutine
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs, bodies = append(reqs, r), append(bodies, string(data))
		mu.Unlock()
		answers[min(n, len(answers))-1](w)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("DISCORD_BASE_URL", srv.URL)
	c, err := New(testToken, testChannel)
	if err != nil || c == nil {
		t.Fatalf("New = %v, %v", c, err)
	}
	c.gap = 0
	return c, &calls, &reqs, &bodies
}

func status(code int, body string, header ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func TestSendPostsToTheChannelWithTheBotToken(t *testing.T) {
	c, calls, reqs, bodies := fakeDiscord(t, status(http.StatusOK, `{"id":"1"}`))
	if err := c.Send(context.Background(), []byte(`{"embeds":[]}`)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
	r := (*reqs)[0]
	if r.Method != http.MethodPost || r.URL.Path != "/channels/"+testChannel+"/messages" {
		t.Fatalf("request = %s %s", r.Method, r.URL.Path)
	}
	if r.Header.Get("Authorization") != "Bot "+testToken || r.Header.Get("Content-Type") != "application/json" ||
		!strings.HasPrefix(r.Header.Get("User-Agent"), "DiscordBot (") {
		t.Fatalf("headers = %v", r.Header)
	}
	if (*bodies)[0] != `{"embeds":[]}` {
		t.Fatalf("body = %s", (*bodies)[0])
	}
}

func TestSendRetriesRateLimitsAndServerErrorsBriefly(t *testing.T) {
	c, calls, _, _ := fakeDiscord(t,
		status(http.StatusTooManyRequests, `{"message":"You are being rate limited.","retry_after":0.01,"global":false}`, "Retry-After", "0"),
		status(http.StatusBadGateway, `upstream`),
		status(http.StatusOK, `{}`))
	if err := c.Send(context.Background(), []byte(`{}`)); err != nil {
		t.Fatalf("429, 502, 200 = %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}

	c, calls, _, _ = fakeDiscord(t, status(http.StatusServiceUnavailable, `{"code":0}`))
	err := c.Send(context.Background(), []byte(`{}`))
	if err == nil || calls.Load() != attempts || !strings.Contains(err.Error(), "503") {
		t.Fatalf("5xx every time = %v after %d calls, want an error after %d", err, calls.Load(), attempts)
	}
}

func TestSendStopsOnAnswersAnotherTryWillNotChange(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter){
		// Missing Send Messages or Embed Links in the channel.
		"missing permissions": status(http.StatusForbidden, `{"message":"Missing Permissions","code":50013}`),
		"bad token":           status(http.StatusUnauthorized, `{"message":"401: Unauthorized","code":0}`),
		"bad body":            status(http.StatusBadRequest, `{"message":"Invalid Form Body","code":50035}`),
		// A wait longer than maxRetryAfter is not waited out.
		"long rate limit": status(http.StatusTooManyRequests, `{"retry_after":120}`, "Retry-After", "120"),
	} {
		c, calls, _, _ := fakeDiscord(t, answer)
		err := c.Send(context.Background(), []byte(`{}`))
		if err == nil || calls.Load() != 1 {
			t.Errorf("%s = %v after %d calls, want an error after 1", name, err, calls.Load())
			continue
		}
		// Status and code only: neither the token nor Discord's text.
		if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "Missing") || strings.Contains(err.Error(), "Unauthorized") {
			t.Errorf("%s error = %q", name, err)
		}
	}
	c, _, _, _ := fakeDiscord(t, status(http.StatusForbidden, `{"code":50013}`))
	if err := c.Send(context.Background(), []byte(`{}`)); err == nil || err.Error() != "discord: status 403 (code 50013)" {
		t.Fatalf("403 error = %v", err)
	}
}

func TestSendFailedConnectionNamesNoSecret(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens there now
	t.Setenv("DISCORD_BASE_URL", srv.URL)
	c, _ := New(testToken, testChannel)
	c.gap = 0
	err := c.Send(context.Background(), []byte(`{}`))
	if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), testChannel) {
		t.Fatalf("closed server = %v", err)
	}
}

func TestNewIsOffWithoutBothValuesAndNamesOnlyTheVariable(t *testing.T) {
	if c, err := New("", " "); c != nil || err != nil {
		t.Fatalf("both empty = %v, %v, want off without an error", c, err)
	}
	for _, tc := range []struct{ token, channel, want string }{
		{testToken, "", "STOCKS_DISCORD_CHANNEL_ID is empty"},
		{"", testChannel, "STOCKS_DISCORD_BOT_TOKEN is empty"},
		{testToken, "#stocks", "STOCKS_DISCORD_CHANNEL_ID is not a channel ID"},
		{testToken, "https://discord.com/channels/1/2", "STOCKS_DISCORD_CHANNEL_ID is not a channel ID"},
		{"Bot " + testToken, testChannel, "STOCKS_DISCORD_BOT_TOKEN is malformed"},
	} {
		c, err := New(tc.token, tc.channel)
		if c != nil || err == nil || err.Error() != tc.want {
			t.Errorf("New(%q, %q) = %v, %v, want %q", tc.token, tc.channel, c, err, tc.want)
		}
	}
	// Surrounding spaces of a pasted value do not matter.
	if c, err := New(" "+testToken+"\n", " "+testChannel+" "); c == nil || err != nil || c.token != testToken || c.channel != testChannel {
		t.Fatalf("padded values = %v, %v", c, err)
	}
	// Another channel's errors name its own variable.
	if _, err := NewChannel(testToken, "#trades", "STOCKS_DISCORD_TRADE_CHANNEL_ID"); err == nil ||
		err.Error() != "STOCKS_DISCORD_TRADE_CHANNEL_ID is not a channel ID" {
		t.Fatalf("trading channel error = %v", err)
	}
}
