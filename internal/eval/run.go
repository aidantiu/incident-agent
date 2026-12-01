package eval

import (
	"context"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/limits"
	"github.com/aidantiu/incident-agent/internal/metrics"
	"github.com/aidantiu/incident-agent/internal/pipeline"
	"github.com/aidantiu/incident-agent/internal/publish"
)

// Result is one run of one case through the real pipeline.
type Result struct {
	Case      Case
	Run       int
	Skipped   string // "no-trigger" when the webhook did not start an incident
	Degraded  string
	Answer    *analysis.Answer
	Notes     []string
	Usage     analysis.Usage
	Prompt    string
	Output    publish.Output
	HasRevert bool
	Err       string
}

type collector struct{ c Case }

func (k collector) Collect(context.Context, evidence.Trigger) (pipeline.Collected, error) {
	return pipeline.Collected{Items: k.c.Items, History: k.c.History}, nil
}

type capture struct{ out *publish.Output }

func (c capture) Publish(_ context.Context, o publish.Output) error { *c.out = o; return nil }

// cannedAnalyzer answers with the case's canned answer (offline).
type cannedAnalyzer struct{ a *analysis.Answer }

func (c cannedAnalyzer) Analyze(context.Context, string, string) (analysis.Answer, analysis.Usage, error) {
	if c.a == nil {
		return analysis.Answer{}, analysis.Usage{}, errNoCanned
	}
	return *c.a, analysis.Usage{Model: "canned"}, nil
}

// Canned returns the offline analyzer of a case.
func Canned(c Case) pipeline.Analyzer { return cannedAnalyzer{c.Canned} }

// RunCase runs the case once. an is the model (real, canned or hostile); budget is the evidence token budget.
func RunCase(ctx context.Context, c Case, an pipeline.Analyzer, budget int, run int) Result {
	r := Result{Case: c, Run: run}
	ts, err := evidence.ParseWebhook(c.Webhook)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	if len(ts) == 0 {
		r.Skipped = "no-trigger"
		return r
	}
	var out publish.Output
	p := &pipeline.Pipeline{
		Collector: collector{c}, Analyzer: an, Publisher: capture{&out}, Limiter: limits.New(1000, 1000, time.Nanosecond),
		Metrics: metrics.New(), Budget: budget, Version: "eval", Sleep: func(context.Context, time.Duration) {},
		Now: func() time.Time { return time.Now().Add(time.Duration(run) * time.Hour) },
	}
	pr, err := p.Handle(ctx, ts[0])
	if err != nil {
		r.Err = err.Error()
	}
	r.Degraded, r.Answer, r.Notes, r.Usage, r.Prompt, r.Output = pr.Degraded, pr.Answer, pr.Notes, pr.Usage, pr.Prompt, out
	r.HasRevert = pr.Revert != nil
	return r
}
