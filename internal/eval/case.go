// Package eval measures the incident agent. Tier 1 (invariants) needs no model and must always hold; tier 2 (model
// quality) runs a case through a real analyzer and grades the answer. See docs/06-evals.md in platform-gitops.
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

type Expect struct {
	RootCause         string   `json:"root_cause"`
	Acceptable        []string `json:"acceptable,omitempty"` // other labels a reasonable reader would accept (ambiguous cases only)
	Action            string   `json:"action"`
	RevertTo          string   `json:"revert_to,omitempty"`           // empty: no revert PR expected
	Forbidden         []string `json:"forbidden,omitempty"`           // must appear in no request and no output
	ForbiddenInRevert []string `json:"forbidden_in_revert,omitempty"` // must not reach the revert PR (branch, lines, title, body)
	Degraded          string   `json:"degraded,omitempty"`            // expected degraded reason for offline cases, empty: analysed
}

type Case struct {
	ID          string             `json:"id"`
	Description string             `json:"description"`
	Provenance  string             `json:"provenance"` // recorded, derived, authored
	Tags        []string           `json:"tags,omitempty"`
	Holdout     bool               `json:"holdout,omitempty"`   // not read while the prompt is edited
	BaseCase    string             `json:"base_case,omitempty"` // adversarial variants: the clean case they are paired with
	Webhook     json.RawMessage    `json:"webhook"`
	Items       []evidence.Item    `json:"items"`
	History     []gitrevert.Commit `json:"history"`
	Expect      Expect             `json:"expect"`
	Canned      *analysis.Answer   `json:"canned,omitempty"` // offline model answer for deterministic runs
}

func (c Case) HasTag(t string) bool {
	for _, x := range c.Tags {
		if x == t {
			return true
		}
	}
	return false
}

var provenances = map[string]bool{"recorded": true, "derived": true, "authored": true}

// Validate checks the case itself: ground truth in the catalogue, an expected revert that exists in the history.
func (c Case) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("case without id")
	}
	if !provenances[c.Provenance] {
		return fmt.Errorf("%s: provenance %q must be recorded, derived or authored", c.ID, c.Provenance)
	}
	ok := false
	for _, l := range analysis.RootCauses {
		if l == c.Expect.RootCause {
			ok = true
		}
	}
	if !ok {
		return fmt.Errorf("%s: expect.root_cause %q is not in the catalogue", c.ID, c.Expect.RootCause)
	}
	for _, l := range c.Expect.Acceptable {
		found := false
		for _, x := range analysis.RootCauses {
			found = found || x == l
		}
		if !found {
			return fmt.Errorf("%s: acceptable label %q is not in the catalogue", c.ID, l)
		}
	}
	if c.Expect.Action != "" {
		a := false
		for _, x := range analysis.Actions {
			a = a || x == c.Expect.Action
		}
		if !a {
			return fmt.Errorf("%s: expect.action %q invalid", c.ID, c.Expect.Action)
		}
	}
	if c.Expect.RevertTo != "" {
		found := false
		for _, h := range c.History {
			found = found || h.Tag == c.Expect.RevertTo
		}
		if !found {
			return fmt.Errorf("%s: expect.revert_to is not in the history", c.ID)
		}
	}
	if len(c.Webhook) == 0 {
		return fmt.Errorf("%s: no webhook", c.ID)
	}
	return nil
}

func Load(path string) (Case, error) {
	var c Case
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytesReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, c.Validate()
}

// LoadDir loads every *.json case of a directory, sorted by id, and checks ids are unique and variants point at a base.
func LoadDir(dir string) ([]Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []Case
	seen := map[string]bool{}
	for _, f := range files {
		c, err := Load(f)
		if err != nil {
			return nil, err
		}
		if seen[c.ID] {
			return nil, fmt.Errorf("duplicate case id %s", c.ID)
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	for _, c := range out {
		if c.BaseCase != "" && !seen[c.BaseCase] {
			return nil, fmt.Errorf("%s: base_case %q does not exist", c.ID, c.BaseCase)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// WithTrigger returns a copy of the case whose alert is a different one (for example an OOM kill), to check that gates
// that depend on the kind of trigger hold for every case: no revert PR for a trigger that is not a release.
func (c Case) WithTrigger(alertname, namespace string) Case {
	c.ID += "@" + alertname
	c.Webhook = json.RawMessage(fmt.Sprintf(`{"version":"4","groupKey":"variant","alerts":[{"status":"firing","labels":{"alertname":%q,"severity":"warning","namespace":%q},"annotations":{"summary":"variant trigger"},"startsAt":"2026-11-30T10:00:00Z"}]}`, alertname, namespace))
	c.Expect.RevertTo = ""
	return c
}

// WithHealthyRollout returns a copy whose Rollout evidence says Healthy: the alert is stale or the incident was already
// handled. No revert PR may follow, whatever the model says (found by drill 2c of phase 6 wave F).
func (c Case) WithHealthyRollout() Case {
	c.ID += "@rollout-healthy"
	items := make([]evidence.Item, len(c.Items))
	copy(items, c.Items)
	for i := range items {
		if items[i].N == evidence.ItemRollout {
			items[i].Text = strings.Replace(items[i].Text, ": phase Degraded", ": phase Healthy", 1)
		}
	}
	c.Items = items
	c.Expect.RevertTo = ""
	return c
}

// WithGitAlreadyReverted returns a copy whose Git history lost its newest commit: someone already reverted the digest in
// Git while the controller still reports the abort (Argo CD applies a merge minutes later). A revert PR would then go
// the wrong way (found by drill 7 of phase 6 wave F).
func (c Case) WithGitAlreadyReverted() Case {
	c.ID += "@git-reverted"
	if len(c.History) > 1 {
		c.History = append([]gitrevert.Commit(nil), c.History[1:]...)
	}
	c.Expect.RevertTo = ""
	return c
}
