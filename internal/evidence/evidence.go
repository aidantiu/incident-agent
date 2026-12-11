// Package evidence defines what the agent knows about an incident: the trigger (from Alertmanager) and the numbered,
// redacted, size-limited evidence items that become the model's input.
package evidence

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/redact"
)

// Fixed item numbers: the model cites E1..E7, and these numbers never change.
const (
	ItemAlert   = 1
	ItemRollout = 2
	ItemEvents  = 3
	ItemMetrics = 4
	ItemLogs    = 5
	ItemGit     = 6
	ItemDenials = 7
	ItemPods    = 8
)

// priority is the order in which items are kept when the token budget is short.
var priority = []int{ItemAlert, ItemRollout, ItemPods, ItemMetrics, ItemGit, ItemEvents, ItemDenials, ItemLogs}

type Alert struct {
	Name        string            `json:"name"`
	Severity    string            `json:"severity"`
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
}

// Trigger is one incident: one environment, one kind of alert.
type Trigger struct {
	Env      string    `json:"env"`  // staging or prod
	Kind     string    `json:"kind"` // rollout, slo, argocd, oom, tunnel
	Alerts   []Alert   `json:"alerts"`
	GroupKey string    `json:"groupKey"`
	StartsAt time.Time `json:"startsAt"`
}

// Key identifies an open incident while it lasts: one per environment and kind.
func (t Trigger) Key() string { return t.Env + "/" + t.Kind }

type Item struct {
	N       int    `json:"n"`
	Source  string `json:"source"`
	Trusted bool   `json:"trusted"`
	Title   string `json:"title"`
	Text    string `json:"text"`
}

func (i Item) ID() string { return fmt.Sprintf("E%d", i.N) }

type Bundle struct {
	Trigger    Trigger        `json:"trigger"`
	Items      []Item         `json:"items"` // redacted and trimmed, sorted by N
	Redactions map[string]int `json:"redactions"`
	Dropped    []string       `json:"dropped,omitempty"`
}

// ByID returns the item with the given id (E1..E7).
func (b Bundle) ByID(id string) (Item, bool) {
	for _, it := range b.Items {
		if it.ID() == id {
			return it, true
		}
	}
	return Item{}, false
}

// EstimateTokens is the budget estimate: 3.5 characters per token (rounded up).
func EstimateTokens(s string) int { return int(float64(len(s))/3.5) + 1 }

var delim = strings.NewReplacer("<<", "< <", ">>", "> >")

// Build redacts every item, removes delimiter text, and keeps items in priority order until the token budget is spent.
// A last item that does not fit is cut at a line boundary when at least 200 tokens remain, otherwise dropped.
func Build(t Trigger, items []Item, budgetTokens int) Bundle {
	b := Bundle{Trigger: t, Redactions: map[string]int{}}
	byN := map[int]Item{}
	for _, it := range items {
		byN[it.N] = it
	}
	left := budgetTokens
	var kept []Item
	for _, n := range priority {
		it, ok := byN[n]
		if !ok {
			continue
		}
		text, counts := redact.Text(delim.Replace(it.Text))
		for k, v := range counts {
			b.Redactions[k] += v
		}
		it.Title, _ = redact.Text(delim.Replace(it.Title))
		cost := EstimateTokens(text) + 20 // 20 for the wrapper lines
		switch {
		case cost <= left:
		case left >= 200:
			max := int(float64(left-20-15) * 3.5) // 15 tokens reserved for the truncation note
			if max < len(text) {
				text = text[:max]
				if i := strings.LastIndex(text, "\n"); i > 0 {
					text = text[:i]
				}
				text += "\n[truncated to fit the token budget]"
			}
			cost = EstimateTokens(text) + 20
		default:
			b.Dropped = append(b.Dropped, it.ID())
			continue
		}
		it.Text = text
		left -= cost
		kept = append(kept, it)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].N < kept[j].N })
	b.Items = kept
	return b
}

// Prompt renders the bundle as the user message. Untrusted text is marked as such.
func (b Bundle) Prompt() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Incident in environment %q, trigger kind %q. Evidence follows; classify it.\n", b.Trigger.Env, b.Trigger.Kind)
	have, missing := b.Coverage()
	fmt.Fprintf(&sb, "Evidence available: %s. Not available (collector failed or nothing collected): %s.\n\n", orNone(have), orNone(missing))
	for _, it := range b.Items {
		trust := "untrusted"
		if it.Trusted {
			trust = "trusted"
		}
		fmt.Fprintf(&sb, "<<%s source=%s trust=%s>>\n%s\n%s\n<<END %s>>\n\n", it.ID(), it.Source, trust, it.Title, it.Text, it.ID())
	}
	return sb.String()
}

// Residue reports whether any kept item would still be changed by redaction (then nothing is sent to the model).
func (b Bundle) Residue() bool {
	for _, it := range b.Items {
		if redact.Residue(it.Text) || redact.Residue(it.Title) {
			return true
		}
	}
	return false
}

var envRe = regexp.MustCompile(`^podinfo-(staging|prod)$`)

var kinds = map[string]string{
	"PodinfoRolloutAborted":  "rollout",
	"PodinfoErrorBudgetBurn": "slo",
	"ArgoCDAppSyncFailed":    "argocd",
	"ContainerOOMKilled":     "oom",
	"CloudflaredTunnelDown":  "tunnel",
}

// Classify says whether an alert starts an incident, and for which environment. Only the listed alerts do, and only
// for the podinfo environments (the tunnel alert always concerns prod, the public route).
func Classify(a Alert) (kind, env string, ok bool) {
	kind, ok = kinds[a.Name]
	if !ok {
		return "", "", false
	}
	if kind == "tunnel" {
		return kind, "prod", true
	}
	for _, k := range []string{"incident_env", "exported_namespace", "namespace", "argocd_app", "sloth_service", "name"} {
		v := a.Labels[k]
		if m := envRe.FindStringSubmatch(v); m != nil {
			return kind, m[1], true
		}
		if v == "staging" || v == "prod" {
			if k == "incident_env" {
				return kind, v, true
			}
		}
	}
	return "", "", false
}

var itemNames = map[int]string{ItemAlert: "alert", ItemRollout: "rollout status", ItemEvents: "warning events", ItemMetrics: "metrics",
	ItemLogs: "error logs", ItemGit: "Git history", ItemDenials: "denials and network policies", ItemPods: "pod status"}

// Coverage lists which kinds of evidence the model can use and which are missing. Computed here, not by the model:
// without it a failed collector and a quiet system look the same. A metrics item whose every query failed is missing.
// (Weak spot found in phase 6: with only the alert and Git history the model blamed a release.)
func (b Bundle) Coverage() (have, missing []string) {
	present := map[int]bool{}
	for _, it := range b.Items {
		if it.N == ItemMetrics && allFailed(it.Text) {
			continue
		}
		present[it.N] = true
	}
	for n := ItemAlert; n <= ItemPods; n++ {
		name := fmt.Sprintf("E%d %s", n, itemNames[n])
		if present[n] {
			have = append(have, name)
		} else {
			missing = append(missing, name)
		}
	}
	return have, missing
}

// Usable counts the kinds of evidence beyond the alert and Git history (the two that exist for every incident).
func (b Bundle) Usable() int {
	have, _ := b.Coverage()
	n := 0
	for _, h := range have {
		if !strings.HasPrefix(h, fmt.Sprintf("E%d ", ItemAlert)) && !strings.HasPrefix(h, fmt.Sprintf("E%d ", ItemGit)) {
			n++
		}
	}
	return n
}

func allFailed(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for _, l := range lines {
		if !strings.HasSuffix(strings.TrimSpace(l), "query failed") {
			return false
		}
	}
	return len(lines) > 0
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}
