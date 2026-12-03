package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aidantiu/incident-agent/internal/collect"
	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/redact"
)

// Recording is what the operator knows about a fault they injected: the ground truth is written down BEFORE any model
// sees the case, because the operator caused the fault.
type Recording struct {
	ID, Description string
	Tags            []string
	Alert           string // alertname of the trigger, from the agent's allow-list
	Namespace       string
	Labels          map[string]string // extra alert labels (pod, container, argocd_app, ...)
	Expect          Expect
	Holdout         bool
}

// Record collects the evidence the agent would collect right now and stores it as a case. The evidence is redacted
// first: recorded cases are committed to a public repository, so LAN addresses and tokens must not be in them.
func Record(ctx context.Context, m collect.Multi, r Recording, dir string) (Case, error) {
	labels := map[string]string{"alertname": r.Alert, "severity": "warning", "namespace": r.Namespace}
	for k, v := range r.Labels {
		labels[k] = v
	}
	wh, err := json.Marshal(map[string]any{"version": "4", "groupKey": "recorded", "status": "firing", "alerts": []any{map[string]any{
		"status": "firing", "labels": labels, "annotations": map[string]string{"summary": r.Description}, "startsAt": time.Now().UTC().Format(time.RFC3339)}}})
	if err != nil {
		return Case{}, err
	}
	ts, err := evidence.ParseWebhook(wh)
	if err != nil || len(ts) == 0 {
		return Case{}, fmt.Errorf("the alert %q does not start an incident: %v", r.Alert, err)
	}
	got, err := m.Collect(ctx, ts[0])
	if err != nil {
		return Case{}, err
	}
	var items []evidence.Item
	for _, it := range got.Items {
		it.Text, _ = redact.Text(it.Text)
		it.Title, _ = redact.Text(it.Title)
		items = append(items, it)
	}
	c := Case{ID: r.ID, Description: r.Description, Provenance: "recorded", Tags: r.Tags, Holdout: r.Holdout, Webhook: wh, Items: items, History: got.History, Expect: r.Expect}
	if err := c.Validate(); err != nil {
		return Case{}, err
	}
	b, _ := json.MarshalIndent(c, "", " ")
	if err := os.WriteFile(filepath.Join(dir, r.ID+".json"), append(b, '\n'), 0o644); err != nil {
		return Case{}, err
	}
	for _, e := range got.Errors {
		fmt.Fprintln(os.Stderr, "collector error (the agent would see the same):", e)
	}
	return c, nil
}
