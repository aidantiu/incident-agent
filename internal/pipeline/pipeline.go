// Package pipeline runs one incident: dedupe, collect, redact, budget, ask the model, validate, decide the revert,
// render and publish. Every failure on the model side ends in degraded mode, never in silence.
package pipeline

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/aidantiu/incident-agent/internal/redact"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
	"github.com/aidantiu/incident-agent/internal/groq"
	"github.com/aidantiu/incident-agent/internal/limits"
	"github.com/aidantiu/incident-agent/internal/metrics"
	"github.com/aidantiu/incident-agent/internal/publish"
	"github.com/aidantiu/incident-agent/internal/render"
)

type Collected struct {
	Items   []evidence.Item
	History []gitrevert.Commit // newest first
	Errors  []string           // collectors that failed, for the issue notes
}

type Collector interface {
	Collect(ctx context.Context, t evidence.Trigger) (Collected, error)
}

type Analyzer interface {
	Analyze(ctx context.Context, system, user string) (analysis.Answer, analysis.Usage, error)
}

type Pipeline struct {
	Collector Collector
	Analyzer  Analyzer // nil: degraded mode "no-analyzer"
	Publisher publish.Publisher
	Limiter   *limits.Limiter
	Metrics   *metrics.Registry
	Now       func() time.Time
	Sleep     func(ctx context.Context, d time.Duration)
	Budget    int // evidence tokens
	Version   string
}

type Result struct {
	Skipped  string // "duplicate" when set
	Degraded string // reason, empty when analysed
	Answer   *analysis.Answer
	Bundle   evidence.Bundle
	Revert   *gitrevert.Target
	Notes    []string
	Output   publish.Output
	Prompt   string // exactly what was sent (or would have been sent) to the model
	Usage    analysis.Usage
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (p *Pipeline) Handle(ctx context.Context, t evidence.Trigger) (Result, error) {
	var r Result
	if !p.Limiter.Open(t.Key(), p.now()) {
		r.Skipped = "duplicate"
		p.Metrics.Add("incident_agent_skipped_total", 1, "reason", "duplicate")
		return r, nil
	}
	col, err := p.Collector.Collect(ctx, t)
	if err != nil {
		p.Limiter.Forget(t.Key())
		return r, err
	}
	items := append([]evidence.Item{evidence.AlertItem(t)}, col.Items...)
	r.Bundle = evidence.Build(t, items, p.Budget)
	r.Notes = append(r.Notes, col.Errors...)
	for _, id := range r.Bundle.Dropped {
		r.Notes = append(r.Notes, "evidence "+id+" dropped to fit the token budget")
	}
	for _, e := range col.Errors {
		p.Metrics.Add("incident_agent_collector_errors_total", 1, "detail", firstWord(e))
	}
	revertKind := t.Kind == "rollout" || t.Kind == "slo"
	if revertKind {
		if tg, err := gitrevert.Compute(t.Env, col.History); err == nil {
			r.Revert = tg
		} else {
			r.Notes = append(r.Notes, "no revert target: "+err.Error())
		}
	}
	// An aborted-rollout alert can arrive late (Alertmanager re-sends a firing alert when the agent restarts or a group
	// changes). If the cluster says the rollout is no longer aborted, someone already fixed it: the "previous digest"
	// of the history may then even be the bad one. Found by drill 2c of phase 6 wave F: a revert PR in the wrong direction.
	if t.Kind == "rollout" && r.Revert != nil {
		if st := RolloutState(col.Items); st != "Degraded" {
			r.Notes = append(r.Notes, "no revert: the alert says the rollout was aborted but the cluster reports "+stateOrUnknown(st)+" now (already handled, or the alert is stale)")
			r.Revert = nil
			revertKind = false
		} else if why := RevertDirectionProblem(col.Items, r.Revert); why != "" {
			// Git may already be reverted while the controller still reports the abort (Argo CD takes minutes to apply
			// a merge): then Git's "running" digest is the good one and the "previous" digest is the bad one.
			r.Notes = append(r.Notes, "no revert: "+why)
			r.Revert = nil
			revertKind = false
		}
	}
	r.Prompt = r.Bundle.Prompt()
	r.Degraded = p.ask(ctx, &r, revertKind && r.Revert != nil)
	if r.Degraded != "" {
		p.Metrics.Add("incident_agent_degraded_total", 1, "reason", r.Degraded)
		r.Notes = append(r.Notes, "degraded mode: "+r.Degraded)
		// Without a model, only the deterministic trigger "rollout" proposes a revert: the controller already aborted it.
		if t.Kind != "rollout" {
			r.Revert = nil
		}
	} else if r.Answer.Action != "revert_digest" {
		r.Revert = nil
	}
	in := render.Input{Bundle: r.Bundle, Answer: r.Answer, Usage: r.Usage, Notes: r.Notes, Degraded: r.Degraded, Revert: r.Revert, AgentVer: p.Version}
	r.Output = publish.Output{Key: t.Key(), IssueTitle: render.Title(in), IssueBody: render.Issue(in), TelegramText: render.Telegram(in), Revert: r.Revert}
	if r.Revert != nil {
		r.Output.RevertTitle, r.Output.RevertBody = render.RevertTitle(r.Revert), render.RevertBody(r.Revert)
	}
	mode := "analysed"
	if r.Degraded != "" {
		mode = "degraded"
	}
	p.Metrics.Add("incident_agent_incidents_total", 1, "mode", mode, "kind", t.Kind, "env", t.Env)
	rootCause := "none"
	if r.Degraded == "" && r.Answer != nil {
		rootCause = r.Answer.RootCause
	}
	p.Metrics.SetOnly("incident_agent_last_incident_timestamp_seconds", float64(time.Now().Unix()), "env", t.Env, "kind", t.Kind, "root_cause", rootCause)
	if err := p.Publisher.Publish(ctx, r.Output); err != nil {
		p.Metrics.Add("incident_agent_publish_errors_total", 1)
		return r, err
	}
	return r, nil
}

func firstWord(s string) string {
	for i, c := range s {
		if c == ' ' || c == ':' {
			return s[:i]
		}
	}
	return s
}

// ask returns the degraded reason, or "" when r.Answer holds a validated answer.
func (p *Pipeline) ask(ctx context.Context, r *Result, revertAllowed bool) string {
	if p.Analyzer == nil {
		return "no-analyzer"
	}
	if r.Bundle.Residue() {
		return "residue"
	}
	if ok, why := p.Limiter.Model(p.now()); !ok {
		return "limit-" + why
	}
	sl := p.Sleep
	if sl == nil {
		sl = sleep
	}
	var (
		ans analysis.Answer
		use analysis.Usage
		err error
	)
	for attempt := 0; attempt < 2; attempt++ {
		ans, use, err = p.Analyzer.Analyze(ctx, analysis.SystemPrompt, r.Prompt)
		var rl groq.RateLimited
		if errors.As(err, &rl) && attempt == 0 && rl.RetryAfter <= 10*time.Second {
			sl(ctx, rl.RetryAfter)
			continue
		}
		break
	}
	r.Usage = use
	p.Metrics.Add("incident_agent_tokens_total", float64(use.PromptTokens), "kind", "prompt")
	p.Metrics.Add("incident_agent_tokens_total", float64(use.CompletionTokens), "kind", "completion")
	var rl groq.RateLimited
	switch {
	case errors.As(err, &rl):
		return "rate-limited"
	case errors.Is(err, groq.ErrBlocked):
		return "blocked"
	case err != nil:
		return "provider-error"
	}
	v, notes, verr := analysis.Validate(ans, r.Bundle, analysis.Gates{RevertAllowed: revertAllowed})
	if verr != nil {
		r.Notes = append(r.Notes, "answer discarded: "+verr.Error())
		return "invalid-answer"
	}
	// The model's own text is untrusted output: redact it like evidence before it reaches an issue or Telegram.
	red := 0
	v.Summary, red = redactText(v.Summary, red)
	for i := range v.Evidence {
		v.Evidence[i].Quote, red = redactText(v.Evidence[i].Quote, red)
	}
	if red > 0 {
		notes = append(notes, "secret-looking text in the model's answer was redacted ("+itoa(red)+" spans)")
		p.Metrics.Add("incident_agent_model_output_redactions_total", float64(red))
	}
	// Without any evidence beyond the alert and Git history, no answer can be more than a guess: cap the confidence.
	if r.Bundle.Usable() == 0 && v.Confidence != "low" {
		notes = append(notes, "confidence lowered to low: no evidence beyond the alert and Git history was available")
		v.Confidence = "low"
	}
	r.Answer = &v
	r.Notes = append(r.Notes, notes...)
	return ""
}

func redactText(s string, n int) (string, int) {
	out, counts := redact.Text(s)
	for _, c := range counts {
		n += c
	}
	return out, n
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

var rolloutPhaseRe = regexp.MustCompile(`(?m)^rollout \S+: phase (\w+)`)

// RolloutState reads the phase of the Rollout from the Kubernetes evidence item (E2). Empty when it is not there.
func RolloutState(items []evidence.Item) string {
	for _, it := range items {
		if it.N == evidence.ItemRollout {
			if m := rolloutPhaseRe.FindStringSubmatch(it.Text); m != nil {
				return m[1]
			}
		}
	}
	return ""
}

func stateOrUnknown(s string) string {
	if s == "" {
		return "no rollout status"
	}
	return s
}

var rsImageRe = regexp.MustCompile(`(?m)^update replicaset \S+ image \S+?:(sha-[0-9a-f]{8}@sha256:[0-9a-f]{64})`)

// RevertDirectionProblem checks that the digest Git says is running (the one a revert would undo) is the digest of the
// ReplicaSet of the current update, the one the aborted rollout was trying to deliver (the line "update replicaset"). It returns the reason when it is not or cannot
// be checked, "" when the revert goes the right way.
func RevertDirectionProblem(items []evidence.Item, t *gitrevert.Target) string {
	for _, it := range items {
		if it.N != evidence.ItemRollout {
			continue
		}
		m := rsImageRe.FindStringSubmatch(it.Text)
		if m == nil {
			return "the Rollout evidence does not name the ReplicaSet of the current update, so the direction of the revert cannot be checked"
		}
		if m[1] != t.From {
			return "the aborted update runs " + m[1][:12] + " but Git's running digest is " + t.From[:12] + ": Git was already changed, a revert would go the wrong way"
		}
		return ""
	}
	return "no Rollout evidence, so the direction of the revert cannot be checked"
}
