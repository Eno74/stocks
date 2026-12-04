package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// The DeepSeek chat completions client of the AI filing summaries (filing_digest.go). It sends
// one system and one user message, non-streaming, with thinking mode off, and reads the answer and
// its token usage. The key travels in the Authorization header only; errors carry the HTTP status,
// never the key, the prompt or the answer body.

const deepseekBodyLimit = 1 << 20

// deepseekHTTP refuses redirects: the key must not follow a 3xx to another host or to plain HTTP.
var deepseekHTTP = &http.Client{
	Timeout:       90 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type deepseekClient struct {
	base, key, model string
}

type deepseekMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type deepseekRequest struct {
	Model       string            `json:"model"`
	Messages    []deepseekMessage `json:"messages"`
	MaxTokens   int               `json:"max_tokens"`
	Temperature float64           `json:"temperature"`
	Stream      bool              `json:"stream"`
	// Thinking off: a summary of a few titles needs no chain of thought, which would also spend
	// the max_tokens of the answer.
	Thinking struct {
		Type string `json:"type"`
	} `json:"thinking"`
}

type deepseekResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}

// complete asks the model for one answer of at most maxTokens tokens. tokens is the usage the API
// reports (prompt and answer), 0 when it reports none.
func (c *deepseekClient) complete(ctx context.Context, system, user string, maxTokens int) (answer string, tokens int, err error) {
	req := deepseekRequest{
		Model:       c.model,
		Messages:    []deepseekMessage{{Role: "system", Content: system}, {Role: "user", Content: user}},
		MaxTokens:   maxTokens,
		Temperature: 0.3,
	}
	req.Thinking.Type = "disabled"
	body, err := json.Marshal(req)
	if err != nil {
		return "", 0, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := deepseekHTTP.Do(httpReq)
	if err != nil {
		return "", 0, fmt.Errorf("deepseek: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, deepseekBodyLimit))
		return "", 0, fmt.Errorf("deepseek: status %d", resp.StatusCode)
	}
	var out deepseekResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, deepseekBodyLimit)).Decode(&out); err != nil {
		return "", 0, errors.New("deepseek: malformed answer")
	}
	if len(out.Choices) == 0 {
		return "", out.Usage.TotalTokens, errors.New("deepseek: no answer")
	}
	return out.Choices[0].Message.Content, out.Usage.TotalTokens, nil
}
