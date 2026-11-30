package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/metrics"
)

const payload = `{"version":"4","groupKey":"g","alerts":[{"status":"firing","labels":{"alertname":"PodinfoRolloutAborted","exported_namespace":"podinfo-prod"},"annotations":{},"startsAt":"2026-11-30T10:00:00Z"}]}`

func TestAuthSizeAndHandling(t *testing.T) {
	var mu sync.Mutex
	var got []string
	s := New("secret", func(_ context.Context, tr evidence.Trigger) error {
		mu.Lock()
		got = append(got, tr.Key())
		mu.Unlock()
		return nil
	}, metrics.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	srv := httptest.NewServer(s.Mux())
	defer srv.Close()

	do := func(method, path, tok, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := do("POST", "/alert", "", payload); c != 401 {
		t.Errorf("no token: %d", c)
	}
	if c := do("POST", "/alert", "wrong", payload); c != 401 {
		t.Errorf("wrong token: %d", c)
	}
	if c := do("GET", "/alert", "secret", ""); c != 405 {
		t.Errorf("GET: %d", c)
	}
	if c := do("POST", "/alert", "secret", "{not json"); c != 400 {
		t.Errorf("bad json: %d", c)
	}
	if c := do("POST", "/alert", "secret", strings.Repeat("x", maxBody+10)); c != 413 {
		t.Errorf("large: %d", c)
	}
	if c := do("POST", "/alert", "secret", payload); c != 202 {
		t.Errorf("good: %d", c)
	}
	if c := do("GET", "/healthz", "", ""); c != 200 {
		t.Errorf("healthz: %d", c)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "prod/rollout" {
		t.Fatalf("handled %v", got)
	}
}

func TestEmptyConfiguredTokenRejectsEverything(t *testing.T) {
	s := New("", func(context.Context, evidence.Trigger) error { return nil }, metrics.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(s.Mux())
	defer srv.Close()
	resp, _ := http.Post(srv.URL+"/alert", "application/json", strings.NewReader(payload))
	if resp.StatusCode != 401 {
		t.Fatalf("empty token must never authenticate: %d", resp.StatusCode)
	}
}
