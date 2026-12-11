package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aidantiu/incident-agent/internal/status"
)

const (
	pushEvery  = 60 * time.Second
	pushMaxGap = 10 * time.Minute
)

// statusPushCmd builds the public homelab snapshot from Prometheus every minute and POSTs it to the portfolio.
// With -dry-run it prints one snapshot and exits.
func statusPushCmd(args []string) error {
	fs := flag.NewFlagSet("status-push", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "print one snapshot as JSON and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	hc := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	b := &status.Builder{BaseURL: env("PROMETHEUS_URL", "http://kube-prometheus-stack-prometheus.monitoring.svc:9090"), HC: hc}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *dry {
		body, err := status.Marshal(b.Snapshot(ctx))
		if err != nil {
			return err
		}
		fmt.Println(string(body))
		return nil
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	url := env("STATUS_INGEST_URL", "https://ymnwri.com/api/homelab/ingest")
	tokenFile := env("STATUS_TOKEN_FILE", "/etc/homelab-status/ingest-token")
	log.Info("status-push started", "version", version, "every", pushEvery.String())
	gap := pushEvery
	for {
		code, err := pushOnce(ctx, hc, b, url, tokenFile)
		switch {
		case err != nil:
			log.Warn("status push failed", "error", err.Error())
		default:
			log.Info("status push", "status", code)
		}
		if err == nil && code/100 == 2 {
			gap = pushEvery
		} else if gap *= 2; gap > pushMaxGap {
			gap = pushMaxGap
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(gap):
		}
	}
}

func pushOnce(ctx context.Context, hc *http.Client, b *status.Builder, url, tokenFile string) (int, error) {
	raw, err := os.ReadFile(tokenFile) // read every time: a rotated Secret is picked up without a restart
	token := strings.TrimSpace(string(raw))
	if err != nil || token == "" {
		return 0, fmt.Errorf("no ingest token at %s", tokenFile)
	}
	body, err := status.Marshal(b.Snapshot(ctx))
	if err != nil {
		return 0, err
	}
	return status.Push(ctx, hc, url, token, body)
}
