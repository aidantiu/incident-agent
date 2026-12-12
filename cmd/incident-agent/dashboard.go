package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aidantiu/incident-agent/evals"
	"github.com/aidantiu/incident-agent/internal/dashboard"
)

// dashboardCmd serves the private operations dashboard (gitops.ymnwri.com, behind Cloudflare Access).
// With -dry-run it prints one snapshot and exits (for checking queries through kubectl proxy).
func dashboardCmd(args []string) error {
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "print one snapshot as JSON and exit")
	local := fs.Int("local", 0, "preview on http://127.0.0.1:<port> without Cloudflare Access (loopback only; for the owner's machine)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	b := &dashboard.Builder{BaseURL: env("PROMETHEUS_URL", "http://kube-prometheus-stack-prometheus.monitoring.svc:9090"),
		HC: &http.Client{Timeout: 15 * time.Second}, LokiURL: env("LOKI_URL", "http://loki.monitoring.svc:3100"), NodeName: env("NODE_LABEL", "ymnwri-pi"), Evals: baseline(),
		CI: &dashboard.GitHub{BaseURL: env("GITHUB_API_URL", "https://api.github.com"), Repos: []string{"aidantiu/incident-agent", "aidantiu/podinfo"},
			HC: &http.Client{Timeout: 10 * time.Second}}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *dry {
		return json.NewEncoder(os.Stdout).Encode(b.Snapshot(ctx))
	}
	var emails []string
	for _, e := range strings.Split(os.Getenv("ACCESS_EMAILS"), ",") {
		if e = strings.TrimSpace(e); e != "" {
			emails = append(emails, e)
		}
	}
	acc := &dashboard.Access{TeamDomain: os.Getenv("ACCESS_TEAM_DOMAIN"), AUD: os.Getenv("ACCESS_AUD"), Emails: emails}
	if !acc.Configured() && *local == 0 {
		log.Warn("Cloudflare Access is not configured: every request is refused until ACCESS_TEAM_DOMAIN, ACCESS_AUD and ACCESS_EMAILS are set")
	}
	srv := &dashboard.Server{Data: b, Access: acc, Log: log}
	addr := env("LISTEN", ":8080")
	if *local > 0 {
		// Preview: no Access check, so bind to loopback only (the server also refuses non-loopback clients).
		srv.Local, addr = true, fmt.Sprintf("127.0.0.1:%d", *local)
		log.Warn("LOCAL PREVIEW: Cloudflare Access is skipped for loopback clients", "url", "http://"+addr)
	}
	hs := &http.Server{Addr: addr, Handler: srv.Mux(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = hs.Shutdown(sc)
	}()
	log.Info("dashboard listening", "addr", hs.Addr, "version", version, "access", acc.Configured())
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// baseline reads the embedded evals/baseline.json; nil when it cannot be read.
func baseline() *dashboard.Evals {
	var b struct {
		Date   string  `json:"date"`
		Model  string  `json:"model"`
		Prompt string  `json:"prompt_version"`
		Cases  int     `json:"cases"`
		Strict float64 `json:"strict_top1_pct"`
		Cites  float64 `json:"verified_citations_pct"`
	}
	if err := json.Unmarshal(evals.Baseline, &b); err != nil || b.Cases == 0 {
		fmt.Fprintln(os.Stderr, "no eval baseline embedded")
		return nil
	}
	return &dashboard.Evals{StrictTop1Pct: round1(b.Strict), CitationsPct: round1(b.Cites), Cases: b.Cases, Date: b.Date, PromptVersion: b.Prompt, Model: b.Model}
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
