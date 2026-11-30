// Package collect holds the fixed evidence collectors: Prometheus, Loki, Kubernetes (read-only REST) and GitHub.
// Queries and paths are constants; only validated values (environment, namespace) are substituted. A failing collector
// never stops an incident: its error becomes a note in the issue.
package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/pipeline"
)

func namespace(env string) (string, error) {
	if env != "staging" && env != "prod" {
		return "", fmt.Errorf("unknown environment %q", env)
	}
	return "podinfo-" + env, nil
}

func getJSON(ctx context.Context, hc *http.Client, url string, hdr map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, strings.SplitN(url, "?", 2)[0])
	}
	return json.Unmarshal(b, out)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Multi runs all collectors concurrently, each with its own timeout.
type Multi struct {
	Prom    *Prom
	Loki    *Loki
	Kube    *Kube
	Git     *Git
	Timeout time.Duration
}

func (m Multi) Collect(ctx context.Context, t evidence.Trigger) (pipeline.Collected, error) {
	if _, err := namespace(t.Env); err != nil {
		return pipeline.Collected{}, err
	}
	to := m.Timeout
	if to == 0 {
		to = 10 * time.Second
	}
	var (
		mu  sync.Mutex
		out pipeline.Collected
		wg  sync.WaitGroup
	)
	add := func(name string, f func(context.Context) ([]evidence.Item, error)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, to)
			defer cancel()
			items, err := f(c)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				out.Errors = append(out.Errors, name+": "+err.Error())
			}
			out.Items = append(out.Items, items...)
		}()
	}
	if m.Prom != nil {
		add("prometheus", func(c context.Context) ([]evidence.Item, error) { return one(m.Prom.Collect(c, t)) })
	}
	if m.Loki != nil {
		add("loki", func(c context.Context) ([]evidence.Item, error) { return one(m.Loki.Collect(c, t)) })
	}
	if m.Kube != nil {
		add("kubernetes", func(c context.Context) ([]evidence.Item, error) { return m.Kube.Collect(c, t) })
	}
	if m.Git != nil {
		add("github", func(c context.Context) ([]evidence.Item, error) {
			it, hist, err := m.Git.Collect(c, t)
			mu.Lock()
			out.History = hist
			mu.Unlock()
			return one(it, err)
		})
	}
	wg.Wait()
	return out, nil
}

func one(it evidence.Item, err error) ([]evidence.Item, error) {
	if err != nil {
		return nil, err
	}
	return []evidence.Item{it}, nil
}
