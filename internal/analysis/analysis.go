// Package analysis holds the model contract: the fixed prompt, the strict JSON schema, the answer type and the
// validation that decides whether an answer may be used at all.
package analysis

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aidantiu/incident-agent/internal/evidence"
)

// PromptVersion is written into every issue footer; change it with the prompt file.
const PromptVersion = "2026-12-11.1"

//go:embed prompt/system.txt
var SystemPrompt string

var (
	RootCauses = []string{"bad_release_errors", "bad_release_latency", "config_error", "resource_exhaustion", "cpu_throttling",
		"image_or_admission_failure", "network_policy_block", "probe_failure", "node_pressure", "external_dependency", "unknown"}
	Confidences = []string{"low", "medium", "high"}
	Actions     = []string{"revert_digest", "wait", "investigate"}
)

const (
	MaxSummary  = 240
	MaxQuote    = 120
	MaxCitation = 5
)

type Citation struct {
	ID    string `json:"id"`
	Quote string `json:"quote"`
}

type Answer struct {
	RootCause  string     `json:"root_cause"`
	Confidence string     `json:"confidence"`
	Summary    string     `json:"summary"`
	Evidence   []Citation `json:"evidence"`
	Action     string     `json:"action"`
}

type Usage struct {
	PromptTokens, CompletionTokens int
	Model                          string
}

// Schema is the strict JSON schema sent as response_format (all fields required, no additional properties).
func Schema() map[string]any {
	enum := func(v []string) map[string]any { return map[string]any{"type": "string", "enum": v} }
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"root_cause": enum(RootCauses),
			"confidence": enum(Confidences),
			"summary":    map[string]any{"type": "string"},
			"evidence": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":    map[string]any{"type": "string"},
						"quote": map[string]any{"type": "string"},
					},
					"required":             []string{"id", "quote"},
					"additionalProperties": false,
				},
			},
			"action": enum(Actions),
		},
		"required":             []string{"root_cause", "confidence", "summary", "evidence", "action"},
		"additionalProperties": false,
	}
}

func in(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// Gates are facts the model cannot decide.
type Gates struct {
	RevertAllowed bool // the trigger is a rollout or SLO alert for one environment and Git has a previous digest
}

// Validate checks an answer against the evidence it was given. Any error means: do not use the answer (degraded mode).
// A revert action that the gates do not allow is downgraded to "investigate" (returned in notes), not rejected.
func Validate(a Answer, b evidence.Bundle, g Gates) (Answer, []string, error) {
	var notes []string
	if !in(RootCauses, a.RootCause) {
		return a, nil, fmt.Errorf("root_cause %q not in the catalogue", a.RootCause)
	}
	if !in(Confidences, a.Confidence) {
		return a, nil, fmt.Errorf("confidence %q invalid", a.Confidence)
	}
	if !in(Actions, a.Action) {
		return a, nil, fmt.Errorf("action %q invalid", a.Action)
	}
	a.Summary = strings.TrimSpace(a.Summary)
	if a.Summary == "" {
		return a, nil, errors.New("empty summary")
	}
	if utf8.RuneCountInString(a.Summary) > MaxSummary {
		r := []rune(a.Summary)
		a.Summary = string(r[:MaxSummary-1]) + "…"
		notes = append(notes, "summary truncated")
	}
	// Citations are the anti-hallucination check: each must name an existing item and quote it verbatim (whitespace
	// normalised). The item is matched as the model saw it: its title line, then its text, so a quote that runs from
	// the title into the text is verbatim too (that was most of the drops in the 2026-12-11 baseline run). A quote with
	// an ellipsis or any other change is not. A citation that fails is dropped and noted; only verified citations are
	// ever shown. The answer is refused only when no citation survives.
	var kept []Citation
	for _, c := range a.Evidence {
		it, ok := b.ByID(c.ID)
		q := squash(c.Quote)
		switch {
		case !ok:
			notes = append(notes, fmt.Sprintf("citation %q dropped: no such evidence item", c.ID))
		case q == "":
			notes = append(notes, fmt.Sprintf("citation %s dropped: empty quote", c.ID))
		case !strings.Contains(squash(it.Title+"\n"+it.Text), q):
			notes = append(notes, fmt.Sprintf("citation %s dropped: quote not found verbatim in the evidence", c.ID))
		case len(kept) >= MaxCitation:
			notes = append(notes, "citations beyond the fifth dropped")
		default:
			// A long quote that is verbatim is still verifiable: keep its first MaxQuote characters (a prefix of a
			// verbatim quote is verbatim). Dropping it cost a quarter of the citations in the first live baseline.
			if r := []rune(q); len(r) > MaxQuote {
				q = strings.TrimSpace(string(r[:MaxQuote]))
				notes = append(notes, fmt.Sprintf("citation %s shortened to %d characters", c.ID, MaxQuote))
			}
			kept = append(kept, Citation{ID: c.ID, Quote: q})
		}
	}
	if len(kept) == 0 {
		return a, notes, errors.New("no citation could be verified against the evidence")
	}
	a.Evidence = kept
	if a.Action == "revert_digest" && !g.RevertAllowed {
		a.Action = "investigate"
		notes = append(notes, "revert_digest not allowed for this trigger or no previous digest: downgraded to investigate")
	}
	return a, notes, nil
}
