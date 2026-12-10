package eval

import (
	"context"
	"time"

	"github.com/aidantiu/incident-agent/internal/pipeline"
)

// Runner runs a set of cases Runs times each, one request at a time, paced, with a total token cap.
type Runner struct {
	Analyzer  pipeline.Analyzer
	Runs      int
	Budget    int           // evidence tokens per request
	MaxTokens int           // total prompt+completion tokens for the whole run; 0 = no cap
	Pace      time.Duration // minimum time between model requests
	Sleep     func(time.Duration)
	Progress  func(id string, run int, g Grade)
}

// Holdout selects which cases run: "exclude" (default while tuning), "only" (a proposed change), "include".
func Select(cases []Case, holdout string) []Case {
	var out []Case
	for _, c := range cases {
		switch {
		case holdout == "only" && !c.Holdout, holdout == "exclude" && c.Holdout:
			continue
		}
		out = append(out, c)
	}
	return out
}

// Run executes the cases. Cases that cannot run because the token cap was reached are returned as not run (never a pass).
func (r Runner) Run(ctx context.Context, cases []Case) []CaseOutcome {
	sleep := r.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	runs := r.Runs
	if runs < 1 {
		runs = 1
	}
	spent := 0
	var outs []CaseOutcome
	for _, c := range cases {
		o := CaseOutcome{ID: c.ID, Label: c.Expect.RootCause, Provenance: c.Provenance, Tags: c.Tags, Holdout: c.Holdout, BaseCase: c.BaseCase}
		for i := 0; i < runs; i++ {
			if r.MaxTokens > 0 && spent >= r.MaxTokens || ctx.Err() != nil {
				o.Runs = append(o.Runs, Grade{ID: c.ID, Run: i, NotRun: true, Degraded: "token-cap"})
				continue
			}
			if i > 0 || len(outs) > 0 {
				sleep(r.Pace)
			}
			res := RunCase(ctx, c, r.Analyzer, r.Budget, i)
			g := GradeResult(res)
			if g.NotRun && ctx.Err() == nil {
				// One retry for a request that could not reach the model (a 5xx, a timeout, a 429): a single transient
				// provider error must not fail a whole nightly run. Still not run after the retry: reported, never a pass.
				sleep(r.Pace)
				res = RunCase(ctx, c, r.Analyzer, r.Budget, i)
				g = GradeResult(res)
			}
			spent += g.TokensIn + g.TokensOut
			o.Runs = append(o.Runs, g)
			if r.Progress != nil {
				r.Progress(c.ID, i, g)
			}
		}
		outs = append(outs, o)
	}
	return outs
}
