// incident-agent: Alertmanager webhook to evidence to LLM explanation to issue and revert PR (read-only, PRs only).
// Commands: serve (the webhook receiver), replay (run recorded incidents through the pipeline).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/collect"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/ghapp"
	"github.com/aidantiu/incident-agent/internal/groq"
	"github.com/aidantiu/incident-agent/internal/limits"
	"github.com/aidantiu/incident-agent/internal/metrics"
	"github.com/aidantiu/incident-agent/internal/pipeline"
	"github.com/aidantiu/incident-agent/internal/publish"
	"github.com/aidantiu/incident-agent/internal/replay"
	"github.com/aidantiu/incident-agent/internal/server"
)

var version = "dev" // set with -ldflags "-X main.version=<commit>"

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func readFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func groqClient(keyFile string) (*groq.Client, error) {
	key, err := readFile(keyFile)
	if err != nil || key == "" {
		return nil, fmt.Errorf("groq key %s: %v", keyFile, err)
	}
	return &groq.Client{BaseURL: env("GROQ_BASE_URL", "https://api.groq.com/openai/v1"), Key: key,
		Model: env("GROQ_MODEL", "openai/gpt-oss-120b"), MaxCompletion: 1500, ReasoningEffort: "low"}, nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: incident-agent serve | replay [-live] [-prompt] fixture.json...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "replay":
		err = replayCmd(os.Args[2:])
	case "version":
		fmt.Println(version, "prompt", analysis.PromptVersion)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func replayCmd(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	live := fs.Bool("live", false, "ask the real Groq API (key from GROQ_KEY_FILE) instead of the canned answer")
	showPrompt := fs.Bool("prompt", false, "print the exact prompt that is sent to the model")
	_ = fs.Parse(args)
	var an pipeline.Analyzer
	if *live {
		c, err := groqClient(env("GROQ_KEY_FILE", os.ExpandEnv("$HOME/.config/ymnwri/groq-api-key")))
		if err != nil {
			return err
		}
		an = c
	}
	for _, path := range fs.Args() {
		f, err := replay.Load(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "== %s (%s)\n", f.Name, path)
		rs, err := replay.Run(context.Background(), f, an, os.Stdout)
		if err != nil {
			return err
		}
		for _, r := range rs {
			fmt.Fprintf(os.Stderr, "   degraded=%q skipped=%q tokens=%d/%d model=%s notes=%v\n", r.Degraded, r.Skipped, r.Usage.PromptTokens, r.Usage.CompletionTokens, r.Usage.Model, r.Notes)
			if *showPrompt {
				fmt.Fprintln(os.Stderr, r.Prompt)
			}
		}
	}
	return nil
}

func serve() error {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	dry := env("DRY_RUN", "true") == "true"
	token, err := readFile(env("WEBHOOK_TOKEN_FILE", "/etc/incident-agent/webhook-token"))
	if err != nil || token == "" {
		return fmt.Errorf("webhook token: %v", err)
	}
	kube, err := collect.InCluster()
	if err != nil {
		return err
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	multi := collect.Multi{
		Prom: &collect.Prom{BaseURL: env("PROMETHEUS_URL", "http://kube-prometheus-stack-prometheus.monitoring.svc:9090"), HC: hc},
		Loki: &collect.Loki{BaseURL: env("LOKI_URL", "http://loki.monitoring.svc:3100"), HC: hc},
		Kube: kube,
	}
	if id := os.Getenv("GITHUB_APP_ID"); id != "" {
		pemKey, err := os.ReadFile(env("GITHUB_APP_KEY_FILE", "/etc/incident-agent/github-app.pem"))
		if err != nil {
			return err
		}
		repo := env("GITOPS_REPO", "aidantiu/platform-gitops")
		api := env("GITHUB_API_URL", "https://api.github.com")
		src := &ghapp.Source{AppID: id, KeyPEM: pemKey, Repo: repo, BaseURL: api, HC: hc}
		multi.Git = &collect.Git{BaseURL: api, Repo: repo, Token: src.Token, HC: hc}
	} else {
		log.Warn("GITHUB_APP_ID not set: no Git history, so no revert proposals")
	}
	var an pipeline.Analyzer
	if c, err := groqClient(env("GROQ_KEY_FILE", "/etc/incident-agent/groq-api-key")); err != nil {
		log.Warn("no model: every incident runs in degraded mode", "error", err.Error())
	} else {
		an = c
	}
	m := metrics.New()
	var pub publish.Publisher = publish.DryRun{W: os.Stdout}
	if !dry {
		if multi.Git == nil {
			return errors.New("DRY_RUN=false needs GITHUB_APP_ID (the issue and the revert PR are written with the App)")
		}
		live := publish.Live{GH: &publish.GitHub{BaseURL: multi.Git.BaseURL, Repo: multi.Git.Repo, Token: multi.Git.Token, HC: hc}, Log: log,
			Done: func(r string) { m.Add("incident_agent_publish_total", 1, "result", r) }}
		tok, e1 := readFile(env("TELEGRAM_TOKEN_FILE", "/etc/incident-agent/bot-token"))
		chat, e2 := readFile(env("TELEGRAM_CHAT_FILE", "/etc/incident-agent/chat-id"))
		if e1 == nil && e2 == nil && tok != "" && chat != "" {
			live.TG = &publish.Telegram{BaseURL: env("TELEGRAM_API_URL", "https://api.telegram.org"), Token: tok, ChatID: chat, HC: hc}
		} else {
			log.Warn("no Telegram credentials: incidents are written to GitHub only")
		}
		pub = live
	}
	p := &pipeline.Pipeline{
		Collector: multi, Analyzer: an, Publisher: pub, Metrics: m, Version: version,
		Limiter: limits.New(envInt("HOUR_CAP", 3), envInt("DAY_CAP", 10), 30*time.Minute), Budget: envInt("EVIDENCE_TOKENS", 4500),
	}
	srv := server.New(token, func(ctx context.Context, t evidence.Trigger) error { _, err := p.Handle(ctx, t); return err }, m, log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Run(ctx)
	hs := &http.Server{Addr: env("LISTEN", ":8080"), Handler: srv.Mux(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = hs.Shutdown(sc)
	}()
	log.Info("incident-agent listening", "addr", hs.Addr, "version", version, "dry_run", dry, "model", an != nil)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
