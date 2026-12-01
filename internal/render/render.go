// Package render turns an analysed or degraded incident into the issue body, the PR text and the Telegram message.
// Text from the model or from logs is escaped and never interpreted as markup or as a mention.
package render

import (
	"fmt"
	"html"
	"sort"
	"strings"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

type Input struct {
	Bundle   evidence.Bundle
	Answer   *analysis.Answer // nil in degraded mode
	Usage    analysis.Usage
	Notes    []string
	Degraded string // reason, empty when analysed
	Revert   *gitrevert.Target
	AgentVer string
}

// Plain makes model or log text safe for a GitHub issue: no HTML, no mentions, no issue autolinks, no code fences.
func Plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	// Links: GitHub and Telegram turn "https://x" and "[t](u)" into clickable links. Break both with a zero-width space.
	s = strings.ReplaceAll(s, "://", ":\u200b//")
	s = strings.ReplaceAll(s, "](", "]\u200b(")
	// "@sha256:" is part of an image reference (tag@digest), not a mention: keep it copyable.
	const keep = "\x00DIGEST\x00"
	s = strings.ReplaceAll(s, "@sha256:", keep)
	r := strings.NewReplacer("<", "&lt;", ">", "&gt;", "@", "@\u200b", "#", "#\u200b", "`", "'", "|", "\\|")
	return strings.ReplaceAll(r.Replace(s), keep, "@sha256:")
}

func fence(s string) string { return strings.ReplaceAll(s, "```", "'''") }

func Title(in Input) string {
	t := in.Bundle.Trigger
	label := "no analysis"
	if in.Answer != nil {
		label = in.Answer.RootCause
	}
	return fmt.Sprintf("Incident: %s on %s (%s)", t.Kind, t.Env, label)
}

func Issue(in Input) string {
	var sb strings.Builder
	t := in.Bundle.Trigger
	if in.Answer != nil {
		fmt.Fprintf(&sb, "## %s\n\n", Plain(in.Answer.Summary))
	} else {
		fmt.Fprintf(&sb, "## No analysis (degraded mode: %s)\n\nThe evidence below was collected without a model explanation.\n\n", Plain(in.Degraded))
	}
	sb.WriteString("| Field | Value |\n| --- | --- |\n")
	fmt.Fprintf(&sb, "| Environment | %s |\n| Trigger | %s |\n| Alerts | %d |\n", t.Env, t.Kind, len(t.Alerts))
	if in.Answer != nil {
		fmt.Fprintf(&sb, "| Root cause | `%s` |\n| Confidence | %s |\n| Proposed action | `%s` |\n", in.Answer.RootCause, in.Answer.Confidence, in.Answer.Action)
	}
	if in.Revert != nil {
		fmt.Fprintf(&sb, "| Revert target | `%s` back to `%s` |\n", in.Revert.From[:12], in.Revert.To[:12])
	}
	sb.WriteString("\n")
	if in.Answer != nil {
		sb.WriteString("### Cited evidence\n\n")
		for _, c := range in.Answer.Evidence {
			fmt.Fprintf(&sb, "- %s: \"%s\"\n", c.ID, Plain(c.Quote))
		}
		sb.WriteString("\n")
	}
	if in.Revert != nil {
		fmt.Fprintf(&sb, "### Revert\n\nCommit %.8s (\"%s\") introduced `%s`; before it the environment ran `%s`. The revert pull request changes only that line in `%s`; merge it after reviewing.\n\n",
			in.Revert.FromCommit.SHA, Plain(in.Revert.FromCommit.Title), in.Revert.From, in.Revert.To, in.Revert.File)
	}
	if len(in.Notes) > 0 {
		sb.WriteString("### Notes\n\n")
		for _, n := range in.Notes {
			fmt.Fprintf(&sb, "- %s\n", Plain(n))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("### Evidence appendix (redacted before it was used)\n\n")
	for _, it := range in.Bundle.Items {
		trust := "untrusted"
		if it.Trusted {
			trust = "trusted"
		}
		fmt.Fprintf(&sb, "<details><summary>%s %s (%s)</summary>\n\n```text\n%s\n```\n</details>\n\n", it.ID(), Plain(it.Title), trust, fence(it.Text))
	}
	if len(in.Bundle.Redactions) > 0 {
		var ks []string
		for k, v := range in.Bundle.Redactions {
			ks = append(ks, fmt.Sprintf("%s (%d)", k, v))
		}
		sort.Strings(ks)
		fmt.Fprintf(&sb, "Redactions applied: %s.\n\n", strings.Join(ks, ", "))
	}
	model := in.Usage.Model
	if model == "" {
		model = "none"
	}
	fmt.Fprintf(&sb, "<!-- incident-key: %s -->\n<sub>incident-agent %s, prompt %s, model %s, tokens %d in / %d out</sub>\n",
		t.Key(), in.AgentVer, analysis.PromptVersion, model, in.Usage.PromptTokens, in.Usage.CompletionTokens)
	return sb.String()
}

func RevertTitle(t *gitrevert.Target) string {
	return fmt.Sprintf("podinfo: revert %s to %s", t.Env, t.To[:12])
}

func RevertBody(t *gitrevert.Target) string {
	return fmt.Sprintf("Reverts the %s digest to the previous one.\n\n- From: `%s` (commit %.8s)\n- To: `%s` (commit %.8s)\n- File: `%s` (one line)\n\nCloses {ISSUE}. Proposed by the incident agent; checks verify-digest and agent-pr-guard apply, and the owner's approval is required.\n",
		t.Env, t.From, t.FromCommit.SHA, t.To, t.ToCommit.SHA, t.File)
}

// Telegram builds the one message per incident (HTML parse mode, at most 1000 characters). {ISSUE_URL} and {PR_URL}
// are filled in by the publisher once the objects exist. Only the summary is shortened to fit, so the links are never
// cut and no HTML entity is split.
func Telegram(in Input) string {
	t := in.Bundle.Trigger
	build := func(summary string) string {
		var sb strings.Builder
		fmt.Fprintf(&sb, "<b>Incident %s: %s</b>\n", html.EscapeString(t.Env), html.EscapeString(t.Kind))
		summary = strings.ReplaceAll(strings.ReplaceAll(summary, "://", ":\u200b//"), "](", "]\u200b(")
		if in.Answer != nil {
			fmt.Fprintf(&sb, "%s (%s)\n%s\n", html.EscapeString(in.Answer.RootCause), html.EscapeString(in.Answer.Confidence), html.EscapeString(summary))
		} else {
			fmt.Fprintf(&sb, "No analysis (%s)\n", html.EscapeString(in.Degraded))
		}
		sb.WriteString("Issue: {ISSUE_URL}\n")
		if in.Revert != nil {
			sb.WriteString("Revert PR: {PR_URL}\n")
		}
		return sb.String()
	}
	summary := ""
	if in.Answer != nil {
		summary = in.Answer.Summary
	}
	r := []rune(summary)
	for {
		s := build(string(r))
		if len(s) <= 1000 || len(r) == 0 {
			return s
		}
		r = r[:len(r)*3/4]
	}
}
