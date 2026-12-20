// Package discord posts messages to one Discord channel through the REST API with a bot token
// (POST /channels/{id}/messages) and answers the owner's slash commands that Discord delivers to the
// interactions endpoint (commands.go). There is no gateway connection. Of an answer to a send only its
// status and Discord's numeric error code are read. The token is never logged or put in an error.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

const (
	defaultBase = "https://discord.com/api/v10"
	// userAgent is the form Discord asks bots to send.
	userAgent = "DiscordBot (https://github.com/Eno74/stocks, 1)"
	// attempts bounds one Send: a 429, a 5xx or a failed connection is tried again up to this many times in all.
	attempts = 3
	// retryGap is the wait before the second attempt after a 5xx or a failed connection, doubled after that.
	retryGap = 2 * time.Second
	// maxRetryAfter is the longest 429 wait honoured; a longer one ends the Send.
	maxRetryAfter = 30 * time.Second
	maxBody       = 64 << 10
)

// snowflakeRe is a Discord ID: a channel, a user, an application.
var snowflakeRe = regexp.MustCompile(`^[0-9]{17,20}$`)

// Client sends to one channel.
type Client struct {
	base, token, channel string
	http                 *http.Client
	gap                  time.Duration // retryGap; tests set 0
}

// New is the client of channel (STOCKS_DISCORD_CHANNEL_ID) with the bot token, or nil without both:
// the feature is off. A missing or malformed value is an error that names the variable, never its
// value.
func New(token, channel string) (*Client, error) {
	return NewChannel(token, channel, "STOCKS_DISCORD_CHANNEL_ID")
}

// NewChannel is New for the channel set in the variable channelVar, which its errors name (the
// trading channel's STOCKS_DISCORD_TRADE_CHANNEL_ID).
func NewChannel(token, channel, channelVar string) (*Client, error) {
	token, channel = strings.TrimSpace(token), strings.TrimSpace(channel)
	switch {
	case token == "" && channel == "":
		return nil, nil
	case token == "":
		return nil, errors.New("STOCKS_DISCORD_BOT_TOKEN is empty")
	case channel == "":
		return nil, errors.New(channelVar + " is empty")
	case strings.ContainsAny(token, " \t\r\n"):
		return nil, errors.New("STOCKS_DISCORD_BOT_TOKEN is malformed")
	case !snowflakeRe.MatchString(channel):
		return nil, errors.New(channelVar + " is not a channel ID")
	}
	return &Client{
		base:    shared.EnvOr("DISCORD_BASE_URL", defaultBase),
		token:   token,
		channel: channel,
		http:    &http.Client{Timeout: 15 * time.Second},
		gap:     retryGap,
	}, nil
}

// Send posts one message: body is the JSON of Discord's create-message request. A 429 waits as
// long as Discord asks (up to maxRetryAfter), a 5xx or a failed connection waits gap, 2×gap; any
// other answer than 2xx ends it. The error carries the HTTP status and Discord's error code only.
func (c *Client) Send(ctx context.Context, body []byte) error {
	_, err := c.call(ctx, http.MethodPost, "/channels/"+c.channel+"/messages", body, true)
	return err
}

// call sends one request to path under the API base, retried as Send describes, and returns the body
// of its 2xx answer. bot adds the bot token; the interaction webhooks take none. Neither the token nor
// the path (an interaction webhook's holds its token) gets into the error.
func (c *Client) call(ctx context.Context, method, path string, body []byte, bot bool) ([]byte, error) {
	wait := c.gap
	for attempt := 1; ; attempt++ {
		data, retryAfter, err := c.once(ctx, method, c.base+path, body, bot)
		if err == nil {
			return data, nil
		}
		var final finalError
		if errors.As(err, &final) || attempt == attempts {
			return nil, err
		}
		if retryAfter < 0 {
			retryAfter, wait = wait, wait*2
		} else if retryAfter > maxRetryAfter {
			return nil, err
		}
		if sleep(ctx, retryAfter) != nil {
			return nil, errors.Join(err, ctx.Err())
		}
	}
}

// finalError is an answer that another attempt will not change (a 4xx other than 429).
type finalError struct{ error }

// once sends once. retryAfter is Discord's wait for a 429 and -1 for any other failure.
func (c *Client) once(ctx context.Context, method, target string, body []byte, bot bool) (data []byte, retryAfter time.Duration, err error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, -1, finalError{errors.New("discord: bad request")}
	}
	if bot {
		req.Header.Set("Authorization", "Bot "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL of an interaction webhook holds its token: keep the request error only.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, -1, fmt.Errorf("discord: %w", err)
	}
	defer resp.Body.Close()
	data, _ = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode/100 == 2 {
		return data, 0, nil
	}
	var answer struct {
		Code       int     `json:"code"`
		RetryAfter float64 `json:"retry_after"`
	}
	_ = json.Unmarshal(data, &answer)
	err = fmt.Errorf("discord: status %d (code %d)", resp.StatusCode, answer.Code)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		seconds := answer.RetryAfter
		if v, perr := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); perr == nil && v > seconds {
			seconds = v
		}
		return nil, time.Duration(seconds * float64(time.Second)), err
	case resp.StatusCode >= 500:
		return nil, -1, err
	default:
		return nil, -1, finalError{err}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
