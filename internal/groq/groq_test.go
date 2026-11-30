package groq

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const okBody = `{"model":"openai/gpt-oss-120b","choices":[{"finish_reason":"stop","message":{"content":"{\"root_cause\":\"unknown\",\"confidence\":\"low\",\"summary\":\"s\",\"evidence\":[{\"id\":\"E1\",\"quote\":\"q\"}],\"action\":\"wait\"}"}}],"usage":{"prompt_tokens":300,"completion_tokens":160}}`

func client(h http.HandlerFunc) (*Client, func()) {
	s := httptest.NewServer(h)
	return &Client{BaseURL: s.URL, Key: "k", Model: "openai/gpt-oss-120b", MaxCompletion: 1500, ReasoningEffort: "low"}, s.Close
}

func TestAnalyzeSendsStrictSchemaAndParses(t *testing.T) {
	var got map[string]any
	c, stop := client(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" || r.URL.Path != "/chat/completions" {
			t.Errorf("bad request %s %v", r.URL.Path, r.Header)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(okBody))
	})
	defer stop()
	a, u, err := c.Analyze(context.Background(), "sys", "user")
	if err != nil || a.RootCause != "unknown" || u.PromptTokens != 300 || u.CompletionTokens != 160 || u.Model != "openai/gpt-oss-120b" {
		t.Fatalf("%+v %+v %v", a, u, err)
	}
	rf := got["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["strict"] != true || got["max_completion_tokens"].(float64) != 1500 || got["reasoning_effort"] != "low" || got["temperature"].(float64) != 0 {
		t.Fatalf("request: %v", got)
	}
	if _, has := got["tools"]; has {
		t.Fatal("tools must not be sent (not allowed with structured outputs)")
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		hdr    map[string]string
		body   string
		check  func(error) bool
	}{
		{"429", 429, map[string]string{"retry-after": "2"}, `{}`, func(e error) bool { var r RateLimited; return errors.As(e, &r) && r.RetryAfter == 2*time.Second }},
		{"blocked", 400, nil, `{"error":{"code":"blocked_api_access","message":"x"}}`, func(e error) bool { return errors.Is(e, ErrBlocked) }},
		{"401", 401, nil, `{}`, func(e error) bool { return errors.Is(e, ErrBlocked) }},
		{"500", 500, nil, `{"error":{"message":"boom"}}`, func(e error) bool { return e != nil && !errors.Is(e, ErrBlocked) }},
		{"cut by length", 200, nil, `{"choices":[{"finish_reason":"length","message":{"content":"{"}}]}`, func(e error) bool { return e != nil }},
		{"no choices", 200, nil, `{"choices":[]}`, func(e error) bool { return e != nil }},
		{"not the schema", 200, nil, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"root_cause\":\"unknown\",\"extra\":1}"}}]}`, func(e error) bool { return e != nil }},
		{"not json", 200, nil, `{"choices":[{"finish_reason":"stop","message":{"content":"hello"}}]}`, func(e error) bool { return e != nil }},
	}
	for _, c := range cases {
		cl, stop := client(func(w http.ResponseWriter, r *http.Request) {
			for k, v := range c.hdr {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		})
		_, _, err := cl.Analyze(context.Background(), "s", "u")
		stop()
		if !c.check(err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
