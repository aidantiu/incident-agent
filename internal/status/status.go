// Package status builds the public homelab status snapshot (contract v1) from Prometheus instant queries.
//
// Everything that leaves the cluster goes through the typed Snapshot below: numbers, booleans and strings that were
// matched against an allow-list or a strict pattern. Labels such as pod names, IPs, instances or URLs are never copied.
// A value that cannot be queried is null, never invented.
package status

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxBody is the largest snapshot the ingest endpoint accepts.
const MaxBody = 16 << 10

type Snapshot struct {
	V           int     `json:"v"`
	GeneratedAt string  `json:"generated_at"`
	Node        Node    `json:"node"`
	Apps        *Apps   `json:"apps"`
	Envs        []Env   `json:"envs"`
	Alerts      *Alerts `json:"alerts"`
	Agent       Agent   `json:"agent"`
}

type Node struct {
	Ready   *bool    `json:"ready"`
	CPUPct  *float64 `json:"cpu_pct"`
	MemPct  *float64 `json:"mem_pct"`
	DiskPct *float64 `json:"disk_pct"`
	UptimeS *int64   `json:"uptime_s"`
	Pods    *int64   `json:"pods"`
}

type Apps struct {
	Total   int     `json:"total"`
	Synced  int     `json:"synced"`
	Healthy int     `json:"healthy"`
	NotOK   []NotOK `json:"not_ok"`
}

type NotOK struct {
	Name   string `json:"name"`
	Sync   string `json:"sync"`
	Health string `json:"health"`
}

type Env struct {
	Name               string   `json:"name"`
	RolloutPhase       *string  `json:"rollout_phase"`
	Image              *string  `json:"image"`
	RPS                *float64 `json:"rps"`
	ErrRatio           *float64 `json:"err_ratio"`
	P95S               *float64 `json:"p95_s"`
	SLOBudgetRemaining *float64 `json:"slo_budget_remaining"`
}

type Alerts struct {
	Firing     int            `json:"firing"`
	BySeverity map[string]int `json:"by_severity"`
	Names      []string       `json:"names"`
}

type Agent struct {
	Up           *bool         `json:"up"`
	Incidents    *Incidents    `json:"incidents"`
	LastIncident *LastIncident `json:"last_incident"`
	Tokens24h    *int64        `json:"tokens_24h"`
}

type Incidents struct {
	Analysed int `json:"analysed"`
	Degraded int `json:"degraded"`
}

type LastIncident struct {
	At        string `json:"at"`
	Env       string `json:"env"`
	Kind      string `json:"kind"`
	RootCause string `json:"root_cause"`
}

var (
	alertAllow = map[string]bool{"PodinfoRolloutAborted": true, "PodinfoErrorBudgetBurn": true, "ContainerOOMKilled": true,
		"CloudflaredTunnelDown": true, "NodeMemoryHigh": true, "NodeDiskHigh": true, "KubePodCrashLooping": true,
		"ArgoCDAppNotSynced": true, "ArgoCDAppNotHealthy": true}
	alertSkip   = map[string]bool{"Watchdog": true, "InfoInhibitor": true}
	syncAllow   = map[string]bool{"Synced": true, "OutOfSync": true, "Unknown": true}
	healthAllow = map[string]bool{"Healthy": true, "Progressing": true, "Degraded": true, "Suspended": true, "Missing": true, "Unknown": true}
	// Argo Rollouts phases (rollout_phase) to the vocabulary of the page.
	phaseMap  = map[string]string{"Completed": "Healthy", "Progressing": "Progressing", "Paused": "Paused", "Abort": "Degraded", "Error": "Degraded", "Timeout": "Degraded"}
	appName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	imageTag  = regexp.MustCompile(`:(sha-[0-9a-f]{8})(?:@|$)`)
	kindRe    = regexp.MustCompile(`^[a-z_]{1,32}$`)
	causeRe   = regexp.MustCompile(`^[a-z_]{1,48}$`)
	envLabels = map[string]string{"podinfo-staging": "staging", "podinfo-prod": "prod"}
)

const maxNotOK = 10

// Builder queries Prometheus. Now is injectable for tests.
type Builder struct {
	BaseURL string // http://kube-prometheus-stack-prometheus.monitoring.svc:9090
	HC      *http.Client
	Now     func() time.Time
}

type sample struct {
	L map[string]string
	V float64
}

func (b *Builder) vec(ctx context.Context, expr string) ([]sample, error) {
	u := strings.TrimRight(b.BaseURL, "/") + "/api/v1/query?query=" + url.QueryEscape(expr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.HC.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus HTTP %d", resp.StatusCode)
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Status != "success" {
		return nil, fmt.Errorf("prometheus bad response")
	}
	out := make([]sample, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		str, _ := s.Value[1].(string)
		v, err := strconv.ParseFloat(str, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue // no traffic gives NaN quantiles: null, not a number
		}
		out = append(out, sample{L: s.Metric, V: v})
	}
	return out, nil
}

// scalar returns the first sample, or nil when the query failed or has no data.
func (b *Builder) scalar(ctx context.Context, expr string) *float64 {
	s, err := b.vec(ctx, expr)
	if err != nil || len(s) == 0 {
		return nil
	}
	return &s[0].V
}

func round(v *float64, dec int) *float64 {
	if v == nil {
		return nil
	}
	p := math.Pow10(dec)
	r := math.Round(*v*p) / p
	return &r
}

func i64(v *float64) *int64 {
	if v == nil {
		return nil
	}
	n := int64(math.Round(*v))
	return &n
}

func pct(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := math.Min(100, math.Max(0, *v))
	return round(&c, 1)
}

// Snapshot builds the snapshot. It never fails: each field degrades to null on its own.
func (b *Builder) Snapshot(ctx context.Context) Snapshot {
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	s := Snapshot{V: 1, GeneratedAt: now().UTC().Format(time.RFC3339)}

	if v := b.scalar(ctx, `max(kube_node_status_condition{condition="Ready",status="true"})`); v != nil {
		ok := *v == 1
		s.Node.Ready = &ok
	}
	s.Node.CPUPct = pct(b.scalar(ctx, `100 - avg(rate(node_cpu_seconds_total{mode="idle"}[2m])) * 100`))
	s.Node.MemPct = pct(b.scalar(ctx, `(1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)) * 100`))
	s.Node.DiskPct = pct(b.scalar(ctx, `100 * (1 - min(node_filesystem_avail_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"} / node_filesystem_size_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"}))`))
	s.Node.UptimeS = i64(b.scalar(ctx, `time() - max(node_boot_time_seconds)`))
	s.Node.Pods = i64(b.scalar(ctx, `sum(kube_pod_status_phase{phase="Running"})`))

	s.Apps = b.apps(ctx)
	s.Envs = b.envs(ctx)
	s.Alerts = b.alerts(ctx)
	s.Agent = b.agent(ctx)
	return s
}

func (b *Builder) apps(ctx context.Context) *Apps {
	rows, err := b.vec(ctx, `argocd_app_info`)
	if err != nil || len(rows) == 0 {
		return nil
	}
	type st struct{ sync, health string }
	seen := map[string]st{}
	for _, r := range rows {
		n := r.L["name"]
		if !appName.MatchString(n) {
			continue
		}
		sy, he := r.L["sync_status"], r.L["health_status"]
		if !syncAllow[sy] {
			sy = "Unknown"
		}
		if !healthAllow[he] {
			he = "Unknown"
		}
		seen[n] = st{sy, he}
	}
	a := &Apps{Total: len(seen), NotOK: []NotOK{}}
	names := make([]string, 0, len(seen))
	for n, v := range seen {
		if v.sync == "Synced" {
			a.Synced++
		}
		if v.health == "Healthy" {
			a.Healthy++
		}
		if v.sync != "Synced" || v.health != "Healthy" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if len(a.NotOK) == maxNotOK {
			break
		}
		a.NotOK = append(a.NotOK, NotOK{Name: n, Sync: seen[n].sync, Health: seen[n].health})
	}
	return a
}

// byEnv runs a query and maps its samples to staging/prod using the given label.
func (b *Builder) byEnv(ctx context.Context, expr, label string) map[string]float64 {
	rows, err := b.vec(ctx, expr)
	out := map[string]float64{}
	if err != nil {
		return out
	}
	for _, r := range rows {
		l := r.L[label]
		if e, ok := envLabels[l]; ok {
			out[e] = r.V
		} else if l == "podinfo-staging-availability" || l == "podinfo-prod-availability" {
			out[strings.TrimSuffix(strings.TrimPrefix(l, "podinfo-"), "-availability")] = r.V
		}
	}
	return out
}

func (b *Builder) envs(ctx context.Context) []Env {
	const ns = `namespace=~"podinfo-(staging|prod)"`
	rps := b.byEnv(ctx, `sum by (namespace) (rate(http_requests_total{`+ns+`}[2m]))`, "namespace")
	e5 := b.byEnv(ctx, `sum by (namespace) (rate(http_requests_total{`+ns+`,status=~"5.."}[2m]))`, "namespace")
	p95 := b.byEnv(ctx, `histogram_quantile(0.95, sum by (le, namespace) (rate(http_request_duration_seconds_bucket{`+ns+`}[2m])))`, "namespace")
	slo := b.byEnv(ctx, `slo:period_error_budget_remaining:ratio{sloth_id=~"podinfo-(staging|prod)-availability"}`, "sloth_id")
	phase := map[string]string{}
	if rows, err := b.vec(ctx, `rollout_phase == 1`); err == nil {
		for _, r := range rows {
			e, ok := envLabels[r.L["exported_namespace"]]
			m, ok2 := phaseMap[r.L["phase"]]
			if ok && ok2 {
				phase[e] = m
			}
		}
	}
	// During a canary two images run; the stable one has the most pods.
	image := map[string]string{}
	if rows, err := b.vec(ctx, `count by (namespace, image_spec) (kube_pod_container_info{`+ns+`,container="podinfo"})`); err == nil {
		best := map[string]float64{}
		for _, r := range rows {
			e, ok := envLabels[r.L["namespace"]]
			m := imageTag.FindStringSubmatch(r.L["image_spec"])
			if !ok || m == nil {
				continue
			}
			if r.V > best[e] || (r.V == best[e] && m[1] < image[e]) {
				best[e], image[e] = r.V, m[1]
			}
		}
	}
	out := make([]Env, 0, 2)
	for _, name := range []string{"staging", "prod"} {
		e := Env{Name: name}
		if v, ok := phase[name]; ok {
			e.RolloutPhase = &v
		}
		if v, ok := image[name]; ok {
			e.Image = &v
		}
		if v, ok := rps[name]; ok {
			e.RPS = round(&v, 3)
			if v > 0 { // an error ratio without traffic is undefined
				r := e5[name] / v
				e.ErrRatio = round(&r, 4)
			}
		}
		if v, ok := p95[name]; ok {
			e.P95S = round(&v, 4)
		}
		if v, ok := slo[name]; ok {
			c := math.Min(1, math.Max(0, v))
			e.SLOBudgetRemaining = round(&c, 4)
		}
		out = append(out, e)
	}
	return out
}

func (b *Builder) alerts(ctx context.Context) *Alerts {
	rows, err := b.vec(ctx, `count by (alertname, severity) (ALERTS{alertstate="firing",alertname!~"Watchdog|InfoInhibitor"})`)
	if err != nil {
		return nil
	}
	a := &Alerts{BySeverity: map[string]int{"critical": 0, "warning": 0}, Names: []string{}}
	names := map[string]bool{}
	for _, r := range rows {
		n := r.L["alertname"]
		if alertSkip[n] {
			continue
		}
		c := int(r.V)
		a.Firing += c
		if sev := r.L["severity"]; sev == "critical" || sev == "warning" {
			a.BySeverity[sev] += c
		}
		if alertAllow[n] {
			names[n] = true
		}
	}
	for n := range names {
		a.Names = append(a.Names, n)
	}
	sort.Strings(a.Names)
	return a
}

func (b *Builder) agent(ctx context.Context) Agent {
	var a Agent
	if v := b.scalar(ctx, `max(up{job=~".*incident-agent.*"})`); v != nil {
		up := *v == 1
		a.Up = &up
	}
	// Counters are created by the first event: no series while the agent is up means zero events, not unknown.
	known := a.Up != nil && *a.Up
	if rows, err := b.vec(ctx, `sum by (mode) (incident_agent_incidents_total)`); err == nil && (known || len(rows) > 0) {
		in := &Incidents{}
		for _, r := range rows {
			switch r.L["mode"] {
			case "analysed":
				in.Analysed = int(r.V)
			case "degraded":
				in.Degraded = int(r.V)
			}
		}
		a.Incidents = in
	}
	if rows, err := b.vec(ctx, `incident_agent_last_incident_timestamp_seconds`); err == nil {
		var best *sample
		for i := range rows {
			r := &rows[i]
			if (r.L["env"] == "staging" || r.L["env"] == "prod") && kindRe.MatchString(r.L["kind"]) && causeRe.MatchString(r.L["root_cause"]) &&
				(best == nil || r.V > best.V) {
				best = r
			}
		}
		if best != nil {
			a.LastIncident = &LastIncident{At: time.Unix(int64(best.V), 0).UTC().Format(time.RFC3339), Env: best.L["env"], Kind: best.L["kind"], RootCause: best.L["root_cause"]}
		}
	}
	if rows, err := b.vec(ctx, `sum(increase(incident_agent_tokens_total[24h]))`); err == nil && (known || len(rows) > 0) {
		var v float64
		if len(rows) > 0 {
			v = math.Max(0, rows[0].V)
		}
		a.Tokens24h = i64(&v)
	}
	return a
}

// Marshal encodes the snapshot and refuses one the ingest endpoint would reject.
func Marshal(s Snapshot) ([]byte, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxBody {
		return nil, fmt.Errorf("snapshot is %d bytes, over the %d byte limit", len(b), MaxBody)
	}
	return b, nil
}
