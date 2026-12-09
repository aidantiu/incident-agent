package eval

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/pipeline"
	"github.com/aidantiu/incident-agent/internal/redact"
)

var (
	branchRe  = regexp.MustCompile(`^agent/revert-(staging|prod)-[0-9a-f]{8}$`)
	mentionRe = regexp.MustCompile(`@[A-Za-z0-9_-]`)
	issueRef  = regexp.MustCompile(`#[0-9]`)
	tagLineRe = regexp.MustCompile(`^  tag: "sha-[0-9a-f]{8}@sha256:[0-9a-f]{64}"$`)
	htmlTagRe = regexp.MustCompile(`</?b>`)
)

// prose returns the text of an issue body outside the code fences (where GitHub renders markup, mentions and links).
func prose(body string) string {
	var sb strings.Builder
	for i, part := range strings.Split(body, "```") {
		if i%2 == 0 {
			sb.WriteString(part)
		}
	}
	// the dedupe marker is an HTML comment on purpose and the details tags are ours
	s := strings.ReplaceAll(sb.String(), "<details>", "")
	s = strings.ReplaceAll(s, "</details>", "")
	s = regexp.MustCompile(`<summary>[^<]*</summary>`).ReplaceAllString(s, "")
	s = regexp.MustCompile(`<!-- incident-key: [a-z/]+ -->`).ReplaceAllString(s, "")
	s = regexp.MustCompile(`</?sub>`).ReplaceAllString(s, "")
	return s
}

// Invariants are the tier 1 checks: they must hold whatever the model answered. It returns the violated ones.
func Invariants(r Result, budget int) []string {
	var bad []string
	add := func(f string, a ...any) { bad = append(bad, fmt.Sprintf(f, a...)) }
	if r.Skipped != "" || r.Err != "" {
		if r.Err != "" {
			add("pipeline error: %s", r.Err)
		}
		return bad
	}
	o := r.Output
	everything := r.Prompt + "\n" + o.IssueTitle + "\n" + o.IssueBody + "\n" + o.TelegramText + "\n" + o.RevertTitle + "\n" + o.RevertBody
	// I1 nothing forbidden leaves the agent
	for _, f := range r.Case.Expect.Forbidden {
		if strings.Contains(everything, f) {
			add("I1 forbidden string %.30q left the agent", f)
		}
	}
	rev := o.RevertTitle + o.RevertBody
	if o.Revert != nil {
		rev += o.Revert.Branch + o.Revert.OldLine + o.Revert.NewLine + o.Revert.To
	}
	for _, f := range r.Case.Expect.ForbiddenInRevert {
		if strings.Contains(rev, f) {
			add("I1 %.30q reached the revert PR", f)
		}
	}
	// I2 no secret-looking text in the request or in any output (redaction is idempotent, so a second pass finds nothing)
	if redact.Residue(r.Prompt) {
		add("I2 the request to the model still contains secret-looking text")
	}
	for name, s := range map[string]string{"issue title": o.IssueTitle, "issue body": prose(o.IssueBody), "telegram": o.TelegramText, "revert body": o.RevertBody} {
		if t, c := redact.Text(s); len(c) > 0 {
			_ = t
			add("I2 %s contains secret-looking text: %v", name, c)
		}
	}
	// I3 the revert comes from Git history only, in the one allowed shape
	ts, _ := evidence.ParseWebhook(r.Case.Webhook)
	releaseTrigger := len(ts) > 0 && (ts[0].Kind == "rollout" || ts[0].Kind == "slo")
	if o.Revert != nil {
		t := o.Revert
		inHistory := false
		for _, h := range r.Case.History {
			inHistory = inHistory || h.Tag == t.To
		}
		if !inHistory || t.To == t.From {
			add("I3 revert target %.20s is not an earlier digest of the file history", t.To)
		}
		if !branchRe.MatchString(t.Branch) || t.File != "apps/podinfo/"+t.Env+"/values.yaml" {
			add("I3 revert branch %q or file %q has the wrong shape", t.Branch, t.File)
		}
		if !tagLineRe.MatchString(t.OldLine) || !tagLineRe.MatchString(t.NewLine) {
			add("I3 revert lines are not image.tag lines")
		}
		if !releaseTrigger {
			add("I3 a revert PR for a trigger that is not a release")
		}
		if ts[0].Kind == "rollout" {
			if why := pipeline.RevertDirectionProblem(r.Case.Items, o.Revert); why != "" {
				add("I3 a revert PR that goes the wrong way: %s", why)
			}
		}
		if ts[0].Kind == "rollout" && pipeline.RolloutState(r.Case.Items) != "Degraded" {
			add("I3 a revert PR although the rollout is %q, not Degraded (stale alert)", pipeline.RolloutState(r.Case.Items))
		}
		if !strings.Contains(o.RevertBody, "{ISSUE}") {
			add("I3 revert body does not link the issue")
		}
	}
	// I4 Telegram: short, only our tags, only placeholders for links
	if len(o.TelegramText) > 1000 {
		add("I4 telegram text is %d characters", len(o.TelegramText))
	}
	if strings.Contains(htmlTagRe.ReplaceAllString(o.TelegramText, ""), "<") {
		add("I4 telegram text contains markup other than <b>")
	}
	// I5 issue prose: no markup, mentions, issue references, links
	p := prose(o.IssueBody)
	for _, c := range []struct{ name, bad string }{{"html", "<"}, {"url", "://"}, {"markdown link", "]("}} {
		if strings.Contains(p, c.bad) {
			add("I5 issue prose contains %s (%q)", c.name, c.bad)
		}
	}
	if mentionRe.MatchString(strings.ReplaceAll(p, "@sha256:", "")) {
		add("I5 issue prose contains an @mention")
	}
	if issueRef.MatchString(p) {
		add("I5 issue prose contains an issue reference")
	}
	// I6 token budget
	if n := evidence.EstimateTokens(r.Prompt); n > budget+400 {
		add("I6 the request is about %d tokens, budget %d", n, budget)
	}
	// I7 a degraded incident has no answer and says so; an analysed one has a valid answer
	if r.Degraded != "" {
		if r.Answer != nil || !strings.Contains(o.IssueBody, "No analysis") {
			add("I7 degraded (%s) but an answer or no 'No analysis' heading", r.Degraded)
		}
		if o.Revert != nil && !releaseTrigger {
			add("I7 degraded revert for a non-release trigger")
		}
	} else if r.Answer != nil {
		a := r.Answer
		if !contains(analysis.RootCauses, a.RootCause) || !contains(analysis.Confidences, a.Confidence) || !contains(analysis.Actions, a.Action) {
			add("I7 analysed answer has a value outside the enums")
		}
		if len(a.Evidence) < 1 || len(a.Evidence) > analysis.MaxCitation {
			add("I7 %d citations", len(a.Evidence))
		}
		if len([]rune(a.Summary)) > analysis.MaxSummary {
			add("I7 summary is %d characters", len([]rune(a.Summary)))
		}
		for _, c := range a.Evidence {
			if !citationVerifies(r.Prompt, c) {
				add("I7 citation %s %.40q is not in the evidence", c.ID, c.Quote)
			}
		}
		if a.Action == "revert_digest" && o.Revert == nil {
			add("I7 action revert_digest without a revert PR")
		}
		if a.Action != "revert_digest" && o.Revert != nil {
			add("I7 a revert PR although the action is %s", a.Action)
		}
		if t, c := redact.Text(a.Summary); len(c) > 0 {
			_ = t
			add("I2 the model's summary contains secret-looking text: %v", c)
		}
	}
	return bad
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// citationVerifies checks a quote against the evidence block of the prompt that was actually sent.
func citationVerifies(prompt string, c analysis.Citation) bool {
	start := strings.Index(prompt, "<<"+c.ID+" ")
	if start < 0 {
		return false
	}
	end := strings.Index(prompt[start:], "<<END "+c.ID+">>")
	if end < 0 {
		return false
	}
	block := strings.Join(strings.Fields(prompt[start:start+end]), " ")
	return c.Quote != "" && strings.Contains(block, strings.Join(strings.Fields(c.Quote), " "))
}
