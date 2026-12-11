package status

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

type row struct {
	l map[string]string
	v string
}

// fakeProm answers an instant query with the rows of the first key contained in the query; no match is an empty result.
// Rows carry the noisy labels a real Prometheus adds (instance IPs, pod names, URLs).
func fakeProm(t *testing.T, data map[string][]row, failing ...string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		for _, f := range failing {
			if strings.Contains(q, f) {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
		}
		res := []map[string]any{}
		best := ""
		for k := range data {
			if strings.Contains(q, k) && len(k) > len(best) {
				best = k
			}
		}
		for _, x := range data[best] {
			res = append(res, map[string]any{"metric": x.l, "value": []any{1.0, x.v}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": res}})
	}))
}

func noise(extra map[string]string) map[string]string {
	m := map[string]string{"instance": "192.168.31.41:9100", "pod": "podinfo-prod-65689b9-t2j58", "repo": "https://github.com/aidantiu/platform-gitops", "service": "svc.cluster.local"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func fullData() map[string][]row {
	return map[string][]row{
		"kube_node_status_condition": {{noise(nil), "1"}},
		"node_cpu_seconds_total":     {{noise(nil), "14.234"}},
		"node_memory_MemAvailable":   {{noise(nil), "71.55"}},
		"node_filesystem_avail":      {{noise(nil), "38.04"}},
		"node_boot_time_seconds":     {{noise(nil), "864000.4"}},
		"kube_pod_status_phase":      {{noise(nil), "41"}},
		"argocd_app_info": {
			{noise(map[string]string{"name": "argo-rollouts", "sync_status": "Synced", "health_status": "Healthy"}), "1"},
			{noise(map[string]string{"name": "podinfo-staging", "sync_status": "Synced", "health_status": "Degraded"}), "1"},
			{noise(map[string]string{"name": "secret-app-10.0.0.1", "sync_status": "OutOfSync", "health_status": "Healthy"}), "1"}, // not a valid app name
			{noise(map[string]string{"name": "weird", "sync_status": "free text from nowhere", "health_status": "Healthy"}), "1"},
		},
		`http_requests_total{namespace=~"podinfo-(staging|prod)",status=~"5.."}`: {{map[string]string{"namespace": "podinfo-staging"}, "0.08"}},
		"http_requests_total": {
			{map[string]string{"namespace": "podinfo-staging"}, "0.8"},
			{map[string]string{"namespace": "podinfo-prod"}, "1.1"},
		},
		"http_request_duration_seconds_bucket": {
			{map[string]string{"namespace": "podinfo-staging"}, "0.024"},
			{map[string]string{"namespace": "podinfo-prod"}, "NaN"},
		},
		"slo:period_error_budget_remaining": {
			{map[string]string{"sloth_id": "podinfo-staging-availability"}, "0.97"},
			{map[string]string{"sloth_id": "podinfo-prod-availability"}, "-0.2"},
		},
		"rollout_phase": {
			{map[string]string{"exported_namespace": "podinfo-staging", "phase": "Completed", "pod": "argo-rollouts-76b7b9c6b4-2gc72"}, "1"},
			{map[string]string{"exported_namespace": "podinfo-prod", "phase": "Abort"}, "1"},
		},
		"kube_pod_container_info": {
			{map[string]string{"namespace": "podinfo-staging", "image_spec": "ghcr.io/aidantiu/podinfo:sha-f005a32d@sha256:" + strings.Repeat("a", 64)}, "2"},
			{map[string]string{"namespace": "podinfo-staging", "image_spec": "ghcr.io/aidantiu/podinfo:sha-0badf00d@sha256:" + strings.Repeat("b", 64)}, "1"},
			{map[string]string{"namespace": "podinfo-prod", "image_spec": "docker.io/other/thing:latest"}, "1"},
		},
		"ALERTS": {
			{map[string]string{"alertname": "KubePodCrashLooping", "severity": "warning"}, "2"},
			{map[string]string{"alertname": "CPUThrottlingHigh", "severity": "info"}, "3"},
			{map[string]string{"alertname": "SecretNameLeak-10.1.2.3", "severity": "critical"}, "1"},
			{map[string]string{"alertname": "Watchdog", "severity": "none"}, "1"},
		},
		"up{job": {{noise(nil), "1"}},
		"incident_agent_incidents_total": {
			{map[string]string{"mode": "analysed"}, "12"},
			{map[string]string{"mode": "degraded"}, "1"},
		},
		"incident_agent_last_incident_timestamp_seconds": {
			{map[string]string{"env": "staging", "kind": "rollout", "root_cause": "bad_release_errors"}, "1796800000"},
			{map[string]string{"env": "http://evil", "kind": "rollout", "root_cause": "x"}, "1796900000"},
		},
		"incident_agent_tokens_total": {{nil, "5400.4"}},
	}
}

func build(t *testing.T, data map[string][]row, failing ...string) Snapshot {
	t.Helper()
	srv := fakeProm(t, data, failing...)
	t.Cleanup(srv.Close)
	b := &Builder{BaseURL: srv.URL, HC: srv.Client(), Now: func() time.Time { return time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC) }}
	return b.Snapshot(context.Background())
}

func TestSnapshotShape(t *testing.T) {
	s := build(t, fullData())
	if s.V != 1 || s.GeneratedAt != "2026-12-11T10:00:00Z" {
		t.Fatalf("%+v", s)
	}
	n := s.Node
	if n.Ready == nil || !*n.Ready || *n.CPUPct != 14.2 || *n.MemPct != 71.6 || *n.DiskPct != 38 || *n.UptimeS != 864000 || *n.Pods != 41 {
		t.Fatalf("node %+v", n)
	}
	if a := s.Apps; a.Total != 3 || a.Synced != 2 || a.Healthy != 2 || len(a.NotOK) != 2 || a.NotOK[0] != (NotOK{"podinfo-staging", "Synced", "Degraded"}) {
		t.Fatalf("apps %+v", a) // "secret-app-10.0.0.1" is not a valid app name and is dropped
	}
	if s.Apps.NotOK[1] != (NotOK{"weird", "Unknown", "Healthy"}) {
		t.Fatalf("free text must collapse to Unknown: %+v", s.Apps.NotOK)
	}
	st, pr := s.Envs[0], s.Envs[1]
	if st.Name != "staging" || pr.Name != "prod" {
		t.Fatalf("envs %+v", s.Envs)
	}
	if *st.RolloutPhase != "Healthy" || *st.Image != "sha-f005a32d" || *st.RPS != 0.8 || *st.ErrRatio != 0.1 || *st.P95S != 0.024 || *st.SLOBudgetRemaining != 0.97 {
		t.Fatalf("staging %s %s %v %v %v %v", *st.RolloutPhase, *st.Image, *st.RPS, *st.ErrRatio, st.P95S, *st.SLOBudgetRemaining)
	}
	if *pr.RolloutPhase != "Degraded" || pr.Image != nil || pr.P95S != nil /* NaN */ || *pr.SLOBudgetRemaining != 0 || *pr.ErrRatio != 0 {
		t.Fatalf("prod %+v", pr)
	}
	al := s.Alerts
	if al.Firing != 6 || al.BySeverity["warning"] != 2 || al.BySeverity["critical"] != 1 || len(al.Names) != 1 || al.Names[0] != "KubePodCrashLooping" {
		t.Fatalf("alerts %+v", al)
	}
	ag := s.Agent
	if !*ag.Up || ag.Incidents.Analysed != 12 || ag.Incidents.Degraded != 1 || *ag.Tokens24h != 5400 {
		t.Fatalf("agent %+v", ag)
	}
	if *ag.LastIncident != (LastIncident{"2026-12-09T07:06:40Z", "staging", "rollout", "bad_release_errors"}) {
		t.Fatalf("last incident %+v", ag.LastIncident)
	}
}

func TestFailedQueriesAreNullNeverInvented(t *testing.T) {
	s := build(t, fullData(), "node_cpu", "node_memory", "argocd_app_info", "ALERTS", "rollout_phase", "incident_agent_incidents_total", "incident_agent_tokens_total", "incident_agent_last_incident", "up{job")
	if s.Node.CPUPct != nil || s.Node.MemPct != nil || s.Apps != nil || s.Alerts != nil || s.Envs[0].RolloutPhase != nil || s.Agent.Up != nil || s.Agent.Incidents != nil || s.Agent.Tokens24h != nil {
		t.Fatalf("failed queries must be null: %+v", s)
	}
	if s.Node.DiskPct == nil || s.Envs[0].RPS == nil {
		t.Fatal("other fields keep their values")
	}
	b, err := Marshal(s)
	if err != nil || !strings.Contains(string(b), `"cpu_pct":null`) || !strings.Contains(string(b), `"apps":null`) {
		t.Fatalf("%s %v", b, err)
	}
	// Prometheus entirely down: everything null, envs still listed.
	empty := build(t, nil, "")
	if empty.Node.Ready != nil || empty.Apps != nil || empty.Alerts != nil || len(empty.Envs) != 2 || empty.Agent.LastIncident != nil || empty.Agent.Up != nil {
		t.Fatalf("%+v", empty)
	}
}

func TestAgentWithoutEventsIsZeroNotNull(t *testing.T) {
	s := build(t, map[string][]row{"up{job": {{nil, "1"}}})
	if s.Agent.Incidents == nil || *s.Agent.Tokens24h != 0 || s.Agent.LastIncident != nil {
		t.Fatalf("%+v", s.Agent)
	}
	s = build(t, map[string][]row{"up{job": {{nil, "0"}}})
	if s.Agent.Incidents != nil || s.Agent.Tokens24h != nil || *s.Agent.Up {
		t.Fatalf("down agent: %+v", s.Agent)
	}
}

func TestNoErrRatioWithoutTraffic(t *testing.T) {
	d := fullData()
	d["http_requests_total"] = []row{{map[string]string{"namespace": "podinfo-staging"}, "0"}}
	if e := build(t, d).Envs[0]; e.ErrRatio != nil || *e.RPS != 0 {
		t.Fatalf("%+v", e)
	}
}

func TestAllowListAndPrivacy(t *testing.T) {
	d := fullData()
	// Many apps not ok, all with forbidden-looking labels.
	var apps []row
	for i := 0; i < 40; i++ {
		apps = append(apps, row{noise(map[string]string{"name": "app-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), "sync_status": "OutOfSync", "health_status": "Degraded"}), "1"})
	}
	d["argocd_app_info"] = apps
	d["ALERTS"] = append(d["ALERTS"], row{map[string]string{"alertname": "NodeMemoryHigh", "severity": "warning"}, "1"}, row{map[string]string{"alertname": "InfoInhibitor", "severity": "none"}, "1"})
	s := build(t, d)
	if len(s.Apps.NotOK) != 10 || s.Apps.Total != 40 {
		t.Fatalf("not_ok capped at 10: %+v", s.Apps)
	}
	if got := strings.Join(s.Alerts.Names, ","); got != "KubePodCrashLooping,NodeMemoryHigh" {
		t.Fatalf("names %s", got)
	}
	b, err := Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*regexp.Regexp{
		regexp.MustCompile(`\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}`),                                       // IPv4
		regexp.MustCompile(`https?://`), regexp.MustCompile(`podinfo-[a-z]+-[0-9a-f]{6,}-[a-z0-9]{5}`), // pod names
		regexp.MustCompile(`cluster\.local`), regexp.MustCompile(`sha256:`), regexp.MustCompile(`ghcr\.io|docker\.io`),
		regexp.MustCompile(`secret|Secret|evil|platform-gitops`),
	} {
		if m := bad.Find(b); m != nil {
			t.Fatalf("leak %q in %s", m, b)
		}
	}
}

func TestBodyCap(t *testing.T) {
	s := build(t, fullData())
	if b, err := Marshal(s); err != nil || len(b) > MaxBody {
		t.Fatalf("%d %v", len(b), err)
	}
	s.Alerts.Names = make([]string, 10000)
	if _, err := Marshal(s); err == nil {
		t.Fatal("a snapshot over 16 KiB must not be sent")
	}
}

func TestPushSendsBearerAndNeverLeaksTheTokenInErrors(t *testing.T) {
	const token = "bearer-for-the-test"
	var gotAuth, gotCT, gotMethod string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotCT, gotMethod = r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Method
		gotBody = make([]byte, r.ContentLength)
		_, _ = r.Body.Read(gotBody)
		w.WriteHeader(http.StatusNoContent)
	}))
	code, err := Push(context.Background(), srv.Client(), srv.URL, token, []byte(`{"v":1}`))
	if err != nil || code != 204 || gotAuth != "Bearer "+token || gotCT != "application/json" || gotMethod != "POST" || string(gotBody) != `{"v":1}` {
		t.Fatalf("%d %v %q %q %q %q", code, err, gotAuth, gotCT, gotMethod, gotBody)
	}
	srv.Close()
	_, err = Push(context.Background(), http.DefaultClient, srv.URL, token, []byte(`{}`))
	if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("error must not carry token or URL: %v", err)
	}
}
