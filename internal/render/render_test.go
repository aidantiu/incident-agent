package render

import (
	"strings"
	"testing"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

func input(sum string) Input {
	b := evidence.Build(evidence.Trigger{Env: "prod", Kind: "rollout"}, []evidence.Item{{N: 1, Source: "alert", Trusted: true, Title: "alerts", Text: "```break out``` @owner #123"}}, 4500)
	return Input{Bundle: b, AgentVer: "test", Answer: &analysis.Answer{RootCause: "bad_release_errors", Confidence: "high", Summary: sum, Action: "wait",
		Evidence: []analysis.Citation{{ID: "E1", Quote: "@everyone <b>x</b>"}}}}
}

func TestIssueNeutralisesModelAndLogText(t *testing.T) {
	body := Issue(input("Visit <script>alert(1)</script> and ping @owner about #12 `rm -rf`"))
	// Outside the code fences (where GitHub renders text), nothing the model or a log wrote may act as markup, a
	// mention or an issue link. Inside the appendix fences text is shown literally.
	var prose strings.Builder
	for i, part := range strings.Split(body, "```") {
		if i%2 == 0 {
			prose.WriteString(part)
		}
	}
	for _, bad := range []string{"<script>", "@owner", "#12", "`rm -rf`", "@everyone", "<b>x</b>"} {
		if strings.Contains(prose.String(), bad) {
			t.Errorf("%q in the issue prose", bad)
		}
	}
	if strings.Count(body, "```") != 2 { // exactly the appendix fence (open and close), the log text cannot add one
		t.Errorf("code fences: %d\n%s", strings.Count(body, "```"), body)
	}
	if !strings.Contains(body, "<!-- incident-key: prod/rollout -->") {
		t.Error("dedupe key missing")
	}
}

func TestDegradedIssueSaysSo(t *testing.T) {
	in := input("x")
	in.Answer, in.Degraded = nil, "rate-limited"
	body := Issue(in)
	if !strings.Contains(body, "No analysis (degraded mode: rate-limited)") || !strings.Contains(Title(in), "no analysis") {
		t.Fatalf("%s", body)
	}
}

func TestTelegramEscapedAndShort(t *testing.T) {
	in := input("<b>bold</b> & more " + strings.Repeat("x", 2000))
	tg := Telegram(in)
	if strings.Contains(tg, "<b>bold</b>") || len(tg) > 1000 || !strings.Contains(tg, "{ISSUE_URL}") || strings.Contains(tg, "&lt;b&gt;bold&lt;/b&gt; &amp; more xxx&") {
		t.Fatalf("%d %s", len(tg), tg)
	}
	if strings.HasSuffix(strings.SplitN(tg, "\n", 3)[2], "&") || strings.Contains(tg, "&l\n") {
		t.Fatalf("split entity: %s", tg)
	}
	in.Revert = &gitrevert.Target{}
	if got := Telegram(in); !strings.Contains(got, "{PR_URL}") || len(got) > 1000 {
		t.Fatalf("PR link must survive the cut: %d %s", len(got), got)
	}
}

func TestPlainKeepsImageReferencesCopyable(t *testing.T) {
	ref := "sha-f005a32d@sha256:906dea74a512a0786c7333d52ef3019a065cebdd9022f26000636a7ce65056f1"
	if got := Plain("quote: " + ref + " and @owner"); !strings.Contains(got, ref) || strings.Contains(got, "@owner") {
		t.Fatalf("%q", got)
	}
}

func TestRevertBodyNamesTheRealChecks(t *testing.T) {
	b := RevertBody(&gitrevert.Target{Env: "staging", From: "sha-aaaaaaaa@sha256:" + strings.Repeat("a", 64), To: "sha-bbbbbbbb@sha256:" + strings.Repeat("b", 64), File: "apps/podinfo/staging/values.yaml"})
	if !strings.Contains(b, "agent-pr-guard") || strings.Contains(b, "bot-path-guard") || !strings.Contains(b, "Closes {ISSUE}") {
		t.Fatalf("%s", b)
	}
}
