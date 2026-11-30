package evidence

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Webhook is the Alertmanager webhook payload (version 4), only the fields the agent reads.
type Webhook struct {
	Version  string `json:"version"`
	GroupKey string `json:"groupKey"`
	Status   string `json:"status"`
	Alerts   []struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		StartsAt    time.Time         `json:"startsAt"`
	} `json:"alerts"`
}

// ParseWebhook returns one Trigger per (environment, kind) among the FIRING alerts; everything else is ignored.
func ParseWebhook(body []byte) ([]Trigger, error) {
	var w Webhook
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("bad webhook payload: %w", err)
	}
	if w.Version != "4" {
		return nil, fmt.Errorf("unsupported webhook version %q", w.Version)
	}
	groups := map[string]*Trigger{}
	for _, a := range w.Alerts {
		if a.Status != "firing" {
			continue
		}
		al := Alert{Name: a.Labels["alertname"], Severity: a.Labels["severity"], Status: a.Status, Labels: a.Labels, Annotations: a.Annotations, StartsAt: a.StartsAt}
		kind, env, ok := Classify(al)
		if !ok {
			continue
		}
		t := groups[env+"/"+kind]
		if t == nil {
			t = &Trigger{Env: env, Kind: kind, GroupKey: w.GroupKey, StartsAt: a.StartsAt}
			groups[env+"/"+kind] = t
		}
		if a.StartsAt.Before(t.StartsAt) {
			t.StartsAt = a.StartsAt
		}
		t.Alerts = append(t.Alerts, al)
	}
	out := make([]Trigger, 0, len(groups))
	for _, t := range groups {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out, nil
}

// AlertItem is evidence E1: the alerts themselves, with only a fixed list of label and annotation keys.
func AlertItem(t Trigger) Item {
	keep := []string{"alertname", "severity", "namespace", "exported_namespace", "name", "argocd_app", "sloth_service", "sloth_slo", "pod", "container", "reason", "phase"}
	ann := []string{"summary", "description"}
	var s string
	for _, a := range t.Alerts {
		s += fmt.Sprintf("alert %s (severity %s) firing since %s\n", a.Name, a.Severity, a.StartsAt.UTC().Format(time.RFC3339))
		for _, k := range keep {
			if v := a.Labels[k]; v != "" && k != "alertname" && k != "severity" {
				s += fmt.Sprintf("  label %s=%s\n", k, v)
			}
		}
		for _, k := range ann {
			if v := a.Annotations[k]; v != "" {
				s += fmt.Sprintf("  %s: %s\n", k, v)
			}
		}
	}
	return Item{N: ItemAlert, Source: "alert", Trusted: true, Title: "Alertmanager alerts", Text: s}
}
