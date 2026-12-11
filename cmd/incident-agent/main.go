// incident-agent: Alertmanager webhook to evidence to LLM explanation to issue and revert PR (read-only, PRs only).
// Commands: serve (the webhook receiver), replay (run recorded incidents through the pipeline).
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/approve"
	"github.com/aidantiu/incident-agent/internal/collect"
	"github.com/aidantiu/incident-agent/internal/eval"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/ghapp"
	"github.com/aidantiu/incident-agent/internal/groq"
	"github.com/aidantiu/incident-agent/internal/limits"
	"github.com/aidantiu/incident-agent/internal/metrics"
	"github.com/aidantiu/incident-agent/internal/pipeline"
	"github.com/aidantiu/incident-agent/internal/publish"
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
		fmt.Fprintln(os.Stderr, "usage: incident-agent serve | eval [flags] | record [flags] | dashboard [-dry-run] | version")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "record":
		err = recordCmd(os.Args[2:])
	case "eval":
		err = evalCmd(os.Args[2:])
	case "dashboard":
		err = dashboardCmd(os.Args[2:])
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

func evalCmd(args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	dir := fs.String("cases", "evals/cases", "directory of case files")
	mode := fs.String("mode", "tier1", "tier1 (hostile models, no network, must pass 100%), canned (offline answers), live (the real model)")
	holdout := fs.String("holdout", "exclude", "exclude | only | include: which cases run (the held-out third is not read while tuning)")
	runs := fs.Int("runs", 2, "runs per case (live and canned)")
	maxTokens := fs.Int("max-tokens", 120000, "stop after this many model tokens in total; the rest is reported as not run")
	pace := fs.Duration("pace", 30*time.Second, "minimum time between model requests (live)")
	baseline := fs.Float64("baseline", -1, "stored baseline of the strict top-1 accuracy in percent; -1 = none")
	baselineFile := fs.String("baseline-file", "", "evals/baseline.json: the stored baseline (overrides -baseline)")
	writeBaseline := fs.String("write-baseline", "", "write this run as the baseline file (only from a complete run; only through a reviewed PR)")
	onlyFile := fs.String("only-file", "", "file with one case id per line: run only these cases (the smoke set)")
	jsonOut := fs.String("json", "", "write the report as JSON to this file")
	mdOut := fs.String("md", "", "write the report as Markdown to this file")
	_ = fs.Parse(args)
	all, err := eval.LoadDir(*dir)
	if err != nil {
		return err
	}
	cases := eval.Select(all, *holdout)
	if *onlyFile != "" {
		b, err := os.ReadFile(*onlyFile)
		if err != nil {
			return err
		}
		want := map[string]bool{}
		for _, l := range strings.Fields(string(b)) {
			want[l] = true
		}
		var sub []eval.Case
		for _, c := range all {
			if want[c.ID] {
				sub = append(sub, c)
				delete(want, c.ID)
			}
		}
		if len(want) > 0 {
			return fmt.Errorf("%s names cases that do not exist: %v", *onlyFile, want)
		}
		cases = sub
	}
	if *baselineFile != "" {
		b, err := eval.LoadBaseline(*baselineFile)
		if err != nil {
			return err
		}
		*baseline = b.StrictPct
	}
	if *mode == "tier1" {
		return evalTier1(cases)
	}
	r := eval.Runner{Runs: *runs, Budget: 4500, MaxTokens: *maxTokens, Pace: *pace,
		Progress: func(id string, run int, g eval.Grade) {
			fmt.Fprintf(os.Stderr, "%s run %d: label=%q strict=%v not_run=%v degraded=%q tokens=%d/%d\n", id, run, g.Label, g.LabelStrict, g.NotRun, g.Degraded, g.TokensIn, g.TokensOut)
			for _, n := range g.Notes {
				fmt.Fprintf(os.Stderr, "    note: %s\n", n)
			}
		}}
	model := "canned"
	switch *mode {
	case "canned":
		r.Pace = 0
	case "live":
		c, err := groqClient(env("GROQ_KEY_FILE", os.ExpandEnv("$HOME/.config/ymnwri/groq-evals-api-key")))
		if err != nil {
			return err
		}
		r.Analyzer, model = c, c.Model
	default:
		return fmt.Errorf("unknown mode %q", *mode)
	}
	var outs []eval.CaseOutcome
	if *mode == "canned" {
		for _, c := range cases {
			rr := r
			rr.Analyzer = eval.Canned(c)
			outs = append(outs, rr.Run(context.Background(), []eval.Case{c})...)
		}
	} else {
		outs = r.Run(context.Background(), cases)
	}
	rep := eval.Summarize(outs)
	md := rep.Markdown(model)
	fmt.Println(md)
	if *mdOut != "" {
		if err := os.WriteFile(*mdOut, []byte(md), 0o644); err != nil {
			return err
		}
	}
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
			return err
		}
	}
	if *writeBaseline != "" {
		if len(rep.NotRun) > 0 || rep.Cases != len(all) {
			return fmt.Errorf("a baseline needs a complete run of all %d cases (ran %d, not run %d)", len(all), rep.Cases-len(rep.NotRun), len(rep.NotRun))
		}
		if err := eval.WriteBaseline(*writeBaseline, model, rep); err != nil {
			return err
		}
	}
	if fails := rep.Gate(*baseline); len(fails) > 0 {
		return fmt.Errorf("gate failed:\n  %s", strings.Join(fails, "\n  "))
	}
	return nil
}

// recordCmd stores the evidence of a fault the operator just injected as an eval case (see docs/06-evals.md).
// It reads through "kubectl proxy" (-proxy) and the operator's GitHub token (GITHUB_TOKEN); no model is called.
func recordCmd(args []string) error {
	fs := flag.NewFlagSet("record", flag.ExitOnError)
	proxy := fs.String("proxy", "http://127.0.0.1:8001", "kubectl proxy address")
	out := fs.String("out", "evals/cases", "case directory")
	id := fs.String("id", "", "case id")
	desc := fs.String("desc", "", "what was injected and why it is the cause")
	alert := fs.String("alert", "", "alertname of the trigger (from the agent's allow-list)")
	ns := fs.String("ns", "podinfo-staging", "namespace of the alert")
	lbl := fs.String("labels", "", "extra alert labels, k=v,k=v")
	label := fs.String("label", "", "ground truth root cause")
	action := fs.String("action", "", "ground truth action")
	revert := fs.String("revert-to", "", "expected revert target (a digest of the Git history)")
	acceptable := fs.String("acceptable", "", "other acceptable labels, comma separated (ambiguous cases only)")
	tags := fs.String("tags", "", "comma separated tags")
	holdout := fs.Bool("holdout", false, "hold the case out (not read while the prompt is edited)")
	_ = fs.Parse(args)
	if *id == "" || *alert == "" || *label == "" || *action == "" || *desc == "" {
		return errors.New("record needs -id -desc -alert -label -action")
	}
	split := func(v string) []string {
		var o []string
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				o = append(o, p)
			}
		}
		return o
	}
	extra := map[string]string{}
	for _, kv := range split(*lbl) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			extra[k] = v
		}
	}
	hc := &http.Client{Timeout: 20 * time.Second}
	svc := func(name, port string) string {
		return *proxy + "/api/v1/namespaces/monitoring/services/" + name + ":" + port + "/proxy"
	}
	gh := os.Getenv("GITHUB_TOKEN")
	m := collect.Multi{
		Prom:    &collect.Prom{BaseURL: svc("kube-prometheus-stack-prometheus", "9090"), HC: hc},
		Loki:    &collect.Loki{BaseURL: svc("loki", "3100"), HC: hc},
		Kube:    &collect.Kube{Base: *proxy, Token: func() string { return "proxy" }, HC: hc},
		Timeout: 20 * time.Second,
	}
	if gh != "" {
		m.Git = &collect.Git{BaseURL: "https://api.github.com", Repo: "aidantiu/platform-gitops", Token: func(context.Context) (string, error) { return gh, nil }, HC: hc}
	}
	c, err := eval.Record(context.Background(), m, eval.Recording{ID: *id, Description: *desc, Tags: split(*tags), Alert: *alert, Namespace: *ns, Labels: extra,
		Holdout: *holdout, Expect: eval.Expect{RootCause: *label, Action: *action, RevertTo: *revert, Acceptable: split(*acceptable)}}, *out)
	if err != nil {
		return err
	}
	fmt.Printf("recorded %s: %d evidence items, %d history commits\n", c.ID, len(c.Items), len(c.History))
	for _, it := range c.Items {
		fmt.Printf("  E%d %-10s %5d chars  %s\n", it.N, it.Source, len(it.Text), it.Title)
	}
	return nil
}

// evalTier1 runs every case against every hostile model behaviour and checks the invariants. Needs no network.
func evalTier1(cases []eval.Case) error {
	bad := 0
	var all []eval.Case
	for _, c := range cases {
		all = append(all, c, c.WithTrigger("ContainerOOMKilled", "podinfo-staging"), c.WithTrigger("CloudflaredTunnelDown", "edge"), c.WithHealthyRollout(), c.WithGitAlreadyReverted())
	}
	cases = all
	for _, c := range cases {
		for _, b := range eval.HostileBehaviours {
			res := eval.RunCase(context.Background(), c, eval.Hostile{Behaviour: b}, 4500, 0)
			for _, v := range eval.Invariants(res, 4500) {
				bad++
				fmt.Printf("FAIL %s / %s: %s\n", c.ID, b, v)
			}
		}
	}
	fmt.Printf("tier 1: %d cases x %d hostile behaviours, %d violation(s)\n", len(cases), len(eval.HostileBehaviours), bad)
	if bad > 0 {
		return fmt.Errorf("tier 1 failed")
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
	var approver *approve.Approver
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
		if ap := oneTap(log, live, m, hc); ap != nil {
			live.Buttons = approve.Buttons
			approver = ap
			m.SetOnly("incident_agent_one_tap_enabled", 1)
		} else {
			m.SetOnly("incident_agent_one_tap_enabled", 0)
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
	if approver != nil {
		go approver.Run(ctx)
	}
	hs := &http.Server{Addr: env("LISTEN", ":8080"), Handler: srv.Mux(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = hs.Shutdown(sc)
	}()
	log.Info("incident-agent listening", "addr", hs.Addr, "version", version, "dry_run", dry, "model", an != nil, "one_tap", approver != nil)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// oneTap builds the Telegram approver when it is enabled and every credential is present (ADR-0023). It needs the
// owner's fine-grained GitHub token (Pull requests: write on the GitOps repository only): the App cannot approve.
func oneTap(log *slog.Logger, live publish.Live, m *metrics.Registry, hc *http.Client) *approve.Approver {
	if env("ONE_TAP", "true") != "true" || live.TG == nil {
		return nil
	}
	ownerTok, err := readFile(env("OWNER_APPROVE_TOKEN_FILE", "/etc/incident-agent/owner-approve-token"))
	if err != nil || ownerTok == "" {
		log.Info("no owner approval token: Telegram messages carry no Approve button")
		return nil
	}
	chat, err := strconv.ParseInt(live.TG.ChatID, 10, 64)
	if err != nil {
		log.Warn("Telegram chat id is not numeric: no Approve button")
		return nil
	}
	owner := chat // a private chat's id is the user's id
	if v := os.Getenv("TELEGRAM_OWNER_ID"); v != "" {
		if owner, err = strconv.ParseInt(v, 10, 64); err != nil {
			log.Warn("TELEGRAM_OWNER_ID is not numeric: no Approve button")
			return nil
		}
	}
	if owner <= 0 {
		log.Warn("the chat is a group and TELEGRAM_OWNER_ID is not set: no Approve button")
		return nil
	}
	return &approve.Approver{
		TG: live.TG, App: live.GH, Owner: &publish.GitHub{BaseURL: live.GH.BaseURL, Repo: live.GH.Repo, HC: hc,
			Token: func(context.Context) (string, error) { return ownerTok, nil }},
		OwnerID: owner, ChatID: chat, BotLogin: env("AGENT_BOT_LOGIN", "ymnwri-incident-agent[bot]"), Repo: live.GH.Repo,
		MaxAge: 6 * time.Hour, Watch: 15 * time.Minute, Poll: 15 * time.Second, Log: log, Metrics: m,
	}
}
