package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"stocks/internal/shared"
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

// newDeepseekClient is the client of STOCKS_DEEPSEEK_API_KEY and STOCKS_DEEPSEEK_MODEL (default
// digestDefaultModel) at DEEPSEEK_BASE_URL; nil without a key.
func newDeepseekClient() *deepseekClient {
	key := strings.TrimSpace(os.Getenv("STOCKS_DEEPSEEK_API_KEY"))
	if key == "" {
		return nil
	}
	model := strings.TrimSpace(os.Getenv("STOCKS_DEEPSEEK_MODEL"))
	if model == "" {
		model = digestDefaultModel
	}
	return &deepseekClient{base: shared.EnvOr("DEEPSEEK_BASE_URL", "https://api.deepseek.com"), key: key, model: model}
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
	// the max_tokens of the answer. A server that thinks anyway bills the hidden tokens against
	// max_tokens, so the callers leave room for them.
	Thinking struct {
		Type string `json:"type"`
	} `json:"thinking"`
}

type deepseekResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage deepseekUsage `json:"usage"`
}

// deepseekUsage is the token usage the API reports for one call; zero when it reports none.
type deepseekUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// complete asks the model for one answer of at most maxTokens tokens, with the usage the API reports.
// An answer the limit cut off (finish_reason "length") is an error: its last sentence has no end.
func (c *deepseekClient) complete(ctx context.Context, system, user string, maxTokens int) (answer string, usage deepseekUsage, err error) {
	req := deepseekRequest{
		Model:       c.model,
		Messages:    []deepseekMessage{{Role: "system", Content: system}, {Role: "user", Content: user}},
		MaxTokens:   maxTokens,
		Temperature: 0.3,
	}
	req.Thinking.Type = "disabled"
	body, err := json.Marshal(req)
	if err != nil {
		return "", deepseekUsage{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", deepseekUsage{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := deepseekHTTP.Do(httpReq)
	if err != nil {
		return "", deepseekUsage{}, fmt.Errorf("deepseek: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, deepseekBodyLimit))
		return "", deepseekUsage{}, fmt.Errorf("deepseek: status %d", resp.StatusCode)
	}
	var out deepseekResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, deepseekBodyLimit)).Decode(&out); err != nil {
		return "", deepseekUsage{}, errors.New("deepseek: malformed answer")
	}
	if len(out.Choices) == 0 {
		return "", out.Usage, errors.New("deepseek: no answer")
	}
	if out.Choices[0].FinishReason == "length" {
		return "", out.Usage, errors.New("deepseek: answer cut off at max_tokens")
	}
	return out.Choices[0].Message.Content, out.Usage, nil
}
