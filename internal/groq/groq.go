// Package groq is a small client for Groq's OpenAI-compatible chat completions API with strict JSON-schema output.
package groq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
)

// RateLimited is returned for HTTP 429 (free-tier limits). RetryAfter comes from the retry-after header.
type RateLimited struct{ RetryAfter time.Duration }

func (e RateLimited) Error() string { return fmt.Sprintf("rate limited, retry after %s", e.RetryAfter) }

// Blocked is returned when Groq refuses the call for account reasons (for example blocked_api_access).
var ErrBlocked = errors.New("groq: access blocked")

type Client struct {
	BaseURL         string // https://api.groq.com/openai/v1
	Key             string
	Model           string // openai/gpt-oss-120b
	MaxCompletion   int    // 1500
	ReasoningEffort string // low
	HC              *http.Client
}

type chatReq struct {
	Model           string    `json:"model"`
	Messages        []message `json:"messages"`
	Temperature     float64   `json:"temperature"`
	MaxCompletion   int       `json:"max_completion_tokens"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	ResponseFormat  any       `json:"response_format"`
}
type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type chatResp struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Model string `json:"model"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

// Analyze sends the system prompt and the evidence prompt and parses the strict JSON answer.
func (c *Client) Analyze(ctx context.Context, system, user string) (analysis.Answer, analysis.Usage, error) {
	var a analysis.Answer
	var u analysis.Usage
	body, _ := json.Marshal(chatReq{
		Model: c.Model, Temperature: 0, MaxCompletion: c.MaxCompletion, ReasoningEffort: c.ReasoningEffort,
		Messages: []message{{"system", system}, {"user", user}},
		ResponseFormat: map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "incident", "strict": true, "schema": analysis.Schema()}},
	})
	hc := c.HC
	if hc == nil {
		hc = &http.Client{Timeout: 45 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return a, u, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return a, u, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var cr chatResp
	_ = json.Unmarshal(raw, &cr)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		s, _ := strconv.ParseFloat(resp.Header.Get("retry-after"), 64)
		return a, u, RateLimited{RetryAfter: time.Duration(s * float64(time.Second))}
	case cr.Error != nil && cr.Error.Code == "blocked_api_access", resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return a, u, ErrBlocked
	case resp.StatusCode != http.StatusOK:
		msg := ""
		if cr.Error != nil {
			msg = cr.Error.Message
		}
		return a, u, fmt.Errorf("groq: HTTP %d %s", resp.StatusCode, msg)
	}
	if len(cr.Choices) == 0 || cr.Choices[0].FinishReason == "length" {
		return a, u, errors.New("groq: no usable choice (empty or cut by the token limit)")
	}
	dec := json.NewDecoder(strings.NewReader(cr.Choices[0].Message.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, u, fmt.Errorf("groq: answer is not the schema: %w", err)
	}
	u = analysis.Usage{PromptTokens: cr.Usage.PromptTokens, CompletionTokens: cr.Usage.CompletionTokens, Model: cr.Model}
	return a, u, nil
}
