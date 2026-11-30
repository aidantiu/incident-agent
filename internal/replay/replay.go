// Package replay runs a recorded incident through the real pipeline without a cluster: the fixture supplies the
// webhook, the collector output and (offline) the model's canned answer.
package replay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
	"github.com/aidantiu/incident-agent/internal/limits"
	"github.com/aidantiu/incident-agent/internal/metrics"
	"github.com/aidantiu/incident-agent/internal/pipeline"
	"github.com/aidantiu/incident-agent/internal/publish"
)

type Fixture struct {
	Name              string             `json:"name"`
	Webhook           json.RawMessage    `json:"webhook"`
	Items             []evidence.Item    `json:"items"`
	History           []gitrevert.Commit `json:"history"`
	Answer            *analysis.Answer   `json:"answer"`            // canned model answer (offline)
	Forbidden         []string           `json:"forbidden"`         // strings that must appear nowhere in what leaves the agent
	ForbiddenInRevert []string           `json:"forbiddenInRevert"` // must not reach the revert PR (branch, lines, title, body)
	ExpectRevertTo    string             `json:"expectRevertTo"`    // empty: no revert expected
	ExpectDegraded    string             `json:"expectDegraded"`    // expected degraded reason, empty: analysed
}

func Load(path string) (Fixture, error) {
	var f Fixture
	b, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(b, &f)
}

type fixedCollector struct{ f Fixture }

func (c fixedCollector) Collect(context.Context, evidence.Trigger) (pipeline.Collected, error) {
	return pipeline.Collected{Items: c.f.Items, History: c.f.History}, nil
}

type canned struct{ a *analysis.Answer }

func (c canned) Analyze(context.Context, string, string) (analysis.Answer, analysis.Usage, error) {
	if c.a == nil {
		return analysis.Answer{}, analysis.Usage{}, fmt.Errorf("fixture has no canned answer")
	}
	return *c.a, analysis.Usage{PromptTokens: 0, CompletionTokens: 0, Model: "canned"}, nil
}

// Run executes the fixture. an nil means: use the canned answer of the fixture.
func Run(ctx context.Context, f Fixture, an pipeline.Analyzer, w io.Writer) ([]pipeline.Result, error) {
	ts, err := evidence.ParseWebhook(f.Webhook)
	if err != nil {
		return nil, err
	}
	if an == nil {
		an = canned{f.Answer}
	}
	p := &pipeline.Pipeline{
		Collector: fixedCollector{f}, Analyzer: an, Publisher: publish.DryRun{W: w}, Limiter: limits.New(3, 10, 30*time.Minute),
		Metrics: metrics.New(), Budget: 4500, Version: "replay", Sleep: func(context.Context, time.Duration) {},
	}
	var out []pipeline.Result
	for _, t := range ts {
		r, err := p.Handle(ctx, t)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}
