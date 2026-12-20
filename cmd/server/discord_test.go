package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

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
