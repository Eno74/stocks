package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func TestMorningSummaryIsOffUnlessFullyConfigured(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, _ := newTestServer(t, "")
	// Made-up values.
	const token, channel = "test-bot-token.not-real", "100000000000000001"
	for _, tc := range []struct{ name, token, channel, at, want string }{
		{"nothing set", "", "", "", "STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty"},
		{"no channel", token, "", "", "STOCKS_DISCORD_CHANNEL_ID is empty"},
		{"no token", "", channel, "", "STOCKS_DISCORD_BOT_TOKEN is empty"},
		{"bad channel", token, "general", "", "STOCKS_DISCORD_CHANNEL_ID is not a channel ID"},
		{"bad time", token, channel, "8 am", "STOCKS_DISCORD_SUMMARY_TIME is not HH:MM"},
	} {
		logged.Reset()
		t.Setenv("STOCKS_DISCORD_BOT_TOKEN", tc.token)
		t.Setenv("STOCKS_DISCORD_CHANNEL_ID", tc.channel)
		t.Setenv("STOCKS_DISCORD_SUMMARY_TIME", tc.at)
		if morningSummary(s.stocks, testOrigin) != nil {
			t.Errorf("%s: the summary is on", tc.name)
		}
		out := logged.String()
		if !strings.Contains(out, tc.want) || !strings.Contains(out, "the Discord morning summary is off") {
			t.Errorf("%s logged %q, want %q", tc.name, out, tc.want)
		}
		if strings.Contains(out, token) || strings.Contains(out, channel) || strings.Contains(out, "8 am") {
			t.Errorf("%s logged a value: %q", tc.name, out)
		}
	}

	logged.Reset()
	t.Setenv("STOCKS_DISCORD_BOT_TOKEN", token)
	t.Setenv("STOCKS_DISCORD_CHANNEL_ID", channel)
	t.Setenv("STOCKS_DISCORD_SUMMARY_TIME", "")
	if morningSummary(s.stocks, testOrigin) == nil {
		t.Fatalf("configured summary is off: %q", logged.String())
	}
	if out := logged.String(); !strings.Contains(out, "at 08:30 (Seoul)") || strings.Contains(out, token) || strings.Contains(out, channel) {
		t.Fatalf("logged %q", out)
	}
}
