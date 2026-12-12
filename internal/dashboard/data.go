// Package dashboard serves the private operations dashboard at gitops.ymnwri.com (behind Cloudflare Access): one page
// and one JSON snapshot built from Prometheus. A value that cannot be queried is null, never invented.
package dashboard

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
	"sync"
	"time"
)

type Snapshot struct {
	GeneratedAt string    `json:"generated_at"`
	Node        Node      `json:"node"`
	Apps        []App     `json:"apps"`
	Envs        []Env     `json:"envs"`
	Alerts      []Alert   `json:"alerts"`
	Agent       Agent     `json:"agent"`
	Evals       *Evals    `json:"evals"`
	Logs        []LogLine `json:"logs"` // latest error-level lines, podinfo staging and prod, last hour; null when Loki fails
	Checks      []Check   `json:"checks"`
	Errors      []string  `json:"errors"`
}

// Point is [unix seconds, value]; the value is null for a gap.
type Point [2]any

type Node struct {
	Name         string             `json:"name"`
	Ready        *bool              `json:"ready"`
	CPUPct       *float64           `json:"cpu_pct"`
	MemPct       *float64           `json:"mem_pct"`
	MemBudgetPct float64            `json:"mem_budget_pct"`
	DiskPct      *float64           `json:"disk_pct"`
	UptimeS      *int64             `json:"uptime_s"`
	PodsRunning  *int64             `json:"pods_running"`
	TempC        *float64           `json:"temp_c"`
	Series       map[string][]Point `json:"series"`
}

type App struct {
	Name     string `json:"name"`
	Sync     string `json:"sync"`
	Health   string `json:"health"`
	Syncs24h int    `json:"syncs_24h"`
}

// LogLine is untrusted text from the workloads: the UI must render it as text, never as markup.
type LogLine struct {
	Env  string `json:"env"`
	At   string `json:"at"`
	Line string `json:"line"`
}

type Env struct {
	Name               string             `json:"name"`
	RolloutPhase       *string            `json:"rollout_phase"`
	Image              *string            `json:"image"`
	CanaryWeight       *float64           `json:"canary_weight"`
	RPS                *float64           `json:"rps"`
	ErrRatio           *float64           `json:"err_ratio"`
	P95S               *float64           `json:"p95_s"`
	SLOBudgetRemaining *float64           `json:"slo_budget_remaining"`
	Series             map[string][]Point `json:"series"`
}

type Alert struct {
	Name      string `json:"name"`
	Severity  string `json:"severity"`
	Namespace string `json:"namespace"`
	Since     string `json:"since"`
	Count     int    `json:"count"`
}

type Agent struct {
	Up           *bool          `json:"up"`
	Version      *string        `json:"version"`
	OneTap       *bool          `json:"one_tap"`
	Incidents    map[string]int `json:"incidents"`
	Publish      map[string]int `json:"publish"`
	LastIncident *LastIncident  `json:"last_incident"`
	Tokens24h    *int64         `json:"tokens_24h"`
	Taps         map[string]int `json:"taps"`
}

type LastIncident struct {
	At        string `json:"at"`
	Env       string `json:"env"`
	Kind      string `json:"kind"`
	RootCause string `json:"root_cause"`
}

type Evals struct {
	StrictTop1Pct float64 `json:"strict_top1_pct"`
	CitationsPct  float64 `json:"verified_citations_pct"`
	Cases         int     `json:"cases"`
	Date          string  `json:"date"`
	PromptVersion string  `json:"prompt_version"`
	Model         string  `json:"model"`
}

var (
	phaseMap  = map[string]string{"Completed": "Healthy", "Healthy": "Healthy", "Progressing": "Progressing", "Paused": "Paused", "Abort": "Degraded", "Degraded": "Degraded", "Error": "Degraded", "Timeout": "Degraded"}
	imageTag  = regexp.MustCompile(`:(sha-[0-9a-f]{8})(?:@|$)`)
	envLabels = map[string]string{"podinfo-staging": "staging", "podinfo-prod": "prod"}
)

const (
	window = 6 * time.Hour
	step   = 5 * time.Minute
	ns     = `namespace=~"podinfo-(staging|prod)"`
)

// Builder queries Prometheus. Now is injectable for tests.
type Builder struct {
	BaseURL  string // http://kube-prometheus-stack-prometheus.monitoring.svc:9090
	LokiURL  string // http://loki.monitoring.svc:3100; empty: no log tile
	HC       *http.Client
	Now      func() time.Time
	NodeName string
	Evals    *Evals  // from the embedded evals/baseline.json
	CI       *GitHub // latest workflow runs of the public repositories; nil: no CI checks

	mu   sync.Mutex
	errs []string
}

// fork returns a fresh Builder with the same configuration and its own error list: every request builds on its own
// fork, so parallel requests never share (or race on) collected errors.
func (b *Builder) fork() *Builder {
	return &Builder{BaseURL: b.BaseURL, LokiURL: b.LokiURL, HC: b.HC, Now: b.Now, NodeName: b.NodeName, Evals: b.Evals, CI: b.CI}
}

type sample struct {
	L map[string]string
	V float64
}

type series struct {
	L map[string]string
	P []Point
}

func (b *Builder) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Builder) fail(what string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.errs) < 10 {
		b.errs = append(b.errs, fmt.Sprintf("%s: %v", what, err))
	}
}

func (b *Builder) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.BaseURL, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := b.HC.Do(req)
	if err != nil {
		return fmt.Errorf("unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func num(v any) (float64, bool) {
	s, _ := v.(string)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false // no traffic gives NaN quantiles: null, not a number
	}
	return f, true
}

func (b *Builder) vec(ctx context.Context, name, expr string) []sample {
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := b.get(ctx, "/api/v1/query", url.Values{"query": {expr}}, &r); err != nil || r.Status != "success" {
		if err == nil {
			err = fmt.Errorf("bad response")
		}
		b.fail("prometheus: "+name, err)
		return nil
	}
	out := make([]sample, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		if v, ok := num(s.Value[1]); ok {
			out = append(out, sample{L: s.Metric, V: v})
		}
	}
	return out
}

// rng returns the last 6 hours at 5-minute steps, one series per label set, gaps as null.
func (b *Builder) rng(ctx context.Context, name, expr string, dec int) []series {
	end := b.now().Truncate(step)
	start := end.Add(-window)
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	q := url.Values{"query": {expr}, "start": {strconv.FormatInt(start.Unix(), 10)}, "end": {strconv.FormatInt(end.Unix(), 10)}, "step": {strconv.Itoa(int(step.Seconds()))}}
	if err := b.get(ctx, "/api/v1/query_range", q, &r); err != nil || r.Status != "success" {
		if err == nil {
			err = fmt.Errorf("bad response")
		}
		b.fail("prometheus: "+name, err)
		return nil
	}
	out := make([]series, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		got := map[int64]float64{}
		for _, v := range s.Values {
			t, _ := v[0].(float64)
			if f, ok := num(v[1]); ok {
				got[int64(t)] = f
			}
		}
		pts := make([]Point, 0, int(window/step)+1)
		for t := start; !t.After(end); t = t.Add(step) {
			if f, ok := got[t.Unix()]; ok {
				p := math.Pow10(dec)
				pts = append(pts, Point{t.Unix(), math.Round(f*p) / p})
			} else {
				pts = append(pts, Point{t.Unix(), nil})
			}
		}
		out = append(out, series{L: s.Metric, P: pts})
	}
	return out
}

func (b *Builder) scalar(ctx context.Context, name, expr string) *float64 {
	s := b.vec(ctx, name, expr)
	if len(s) == 0 {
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

// Snapshot builds the snapshot. Each part runs in parallel and degrades to null on its own.
func (b *Builder) Snapshot(ctx context.Context) Snapshot {
	b = b.fork()
	s := Snapshot{GeneratedAt: b.now().UTC().Format(time.RFC3339), Evals: b.Evals}
	var ci []CIRun
	var wg sync.WaitGroup
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	run(func() { s.Node = b.node(ctx) })
	run(func() { s.Apps = b.apps(ctx) })
	run(func() { s.Envs = b.envs(ctx) })
	run(func() { s.Alerts = b.alerts(ctx) })
	run(func() { s.Agent = b.agent(ctx) })
	run(func() { s.Logs = b.logs(ctx) })
	run(func() { ci = b.ciRuns(ctx) })
	wg.Wait()
	s.Checks = b.Checks(ctx, s, ci)
	s.Errors = b.errors()
	return s
}

const (
	cpuExpr = `100 - avg(rate(node_cpu_seconds_total{mode="idle"}[5m])) * 100`
	memExpr = `(1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)) * 100`
)

func (b *Builder) node(ctx context.Context) Node {
	n := Node{Name: b.NodeName, MemBudgetPct: 80, Series: map[string][]Point{}}
	if v := b.scalar(ctx, "node ready", `max(kube_node_status_condition{condition="Ready",status="true"})`); v != nil {
		ok := *v == 1
		n.Ready = &ok
	}
	n.CPUPct = pct(b.scalar(ctx, "cpu", cpuExpr))
	n.MemPct = pct(b.scalar(ctx, "memory", memExpr))
	n.DiskPct = pct(b.scalar(ctx, "disk", `100 * (1 - min(node_filesystem_avail_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"} / node_filesystem_size_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"}))`))
	n.UptimeS = i64(b.scalar(ctx, "uptime", `time() - max(node_boot_time_seconds)`))
	n.PodsRunning = i64(b.scalar(ctx, "pods", `sum(kube_pod_status_phase{phase="Running"})`))
	n.TempC = round(b.scalar(ctx, "temperature", `max(node_thermal_zone_temp)`), 1)
	for key, expr := range map[string]string{"cpu_pct": cpuExpr, "mem_pct": memExpr} {
		if s := b.rng(ctx, key+" series", expr, 1); len(s) > 0 {
			n.Series[key] = s[0].P
		}
	}
	return n
}

func (b *Builder) apps(ctx context.Context) []App {
	rows := b.vec(ctx, "argocd apps", `argocd_app_info`)
	if rows == nil {
		return nil
	}
	syncs := map[string]int{}
	for _, r := range b.vec(ctx, "argocd syncs", `sum by (name) (increase(argocd_app_sync_total[24h]))`) {
		syncs[r.L["name"]] = int(math.Round(r.V))
	}
	seen := map[string]App{}
	for _, r := range rows {
		if n := r.L["name"]; n != "" {
			seen[n] = App{Name: n, Sync: r.L["sync_status"], Health: r.L["health_status"], Syncs24h: syncs[n]}
		}
	}
	out := make([]App, 0, len(seen))
	for _, a := range seen {
		out = append(out, a)
	}
	ok := func(a App) bool { return a.Sync == "Synced" && a.Health == "Healthy" }
	sort.Slice(out, func(i, j int) bool {
		if ok(out[i]) != ok(out[j]) {
			return !ok(out[i])
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// byEnv maps samples to staging/prod using the given label.
func byEnv(rows []sample, label string) map[string]float64 {
	out := map[string]float64{}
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

func seriesByEnv(ss []series) map[string][]Point {
	out := map[string][]Point{}
	for _, s := range ss {
		if e, ok := envLabels[s.L["namespace"]]; ok {
			out[e] = s.P
		}
	}
	return out
}

const (
	rpsExpr = `sum by (namespace) (rate(http_requests_total{` + ns + `}[5m]))`
	// No 5xx at all means no 5xx series: count it as 0 so a clean service reads 0%, not "no data".
	errExpr = `(sum by (namespace) (rate(http_requests_total{` + ns + `,status=~"5.."}[5m])) or 0 * sum by (namespace) (rate(http_requests_total{` + ns + `}[5m]))) / sum by (namespace) (rate(http_requests_total{` + ns + `}[5m]))`
	p95Expr = `histogram_quantile(0.95, sum by (le, namespace) (rate(http_request_duration_seconds_bucket{` + ns + `}[5m])))`
)

func (b *Builder) envs(ctx context.Context) []Env {
	rps := byEnv(b.vec(ctx, "rps", rpsExpr), "namespace")
	errs := byEnv(b.vec(ctx, "5xx ratio", errExpr), "namespace")
	p95 := byEnv(b.vec(ctx, "p95", p95Expr), "namespace")
	slo := byEnv(b.vec(ctx, "slo budget", `slo:period_error_budget_remaining:ratio{sloth_id=~"podinfo-(staging|prod)-availability"}`), "sloth_id")
	weight := byEnv(b.vec(ctx, "canary weight", `max by (exported_namespace) (rollout_info_replicas_updated) / max by (exported_namespace) (rollout_info_replicas_desired) * 100`), "exported_namespace")
	phase := map[string]string{}
	for _, r := range b.vec(ctx, "rollout phase", `rollout_info == 1`) {
		if e, ok := envLabels[r.L["exported_namespace"]]; ok {
			if m, ok := phaseMap[r.L["phase"]]; ok {
				phase[e] = m
			}
		}
	}
	// During a canary two images run; the stable one has the most pods.
	image := map[string]string{}
	best := map[string]float64{}
	for _, r := range b.vec(ctx, "images", `count by (namespace, image_spec) (kube_pod_container_info{`+ns+`,container="podinfo"})`) {
		e, ok := envLabels[r.L["namespace"]]
		m := imageTag.FindStringSubmatch(r.L["image_spec"])
		if !ok || m == nil {
			continue
		}
		if r.V > best[e] || (r.V == best[e] && m[1] < image[e]) {
			best[e], image[e] = r.V, m[1]
		}
	}
	rpsS := seriesByEnv(b.rng(ctx, "rps series", rpsExpr, 3))
	errS := seriesByEnv(b.rng(ctx, "5xx series", errExpr, 4))
	p95S := seriesByEnv(b.rng(ctx, "p95 series", p95Expr, 4))
	out := make([]Env, 0, 2)
	for _, name := range []string{"staging", "prod"} {
		e := Env{Name: name, Series: map[string][]Point{"rps": rpsS[name], "err_ratio": errS[name], "p95_s": p95S[name]}}
		if v, ok := phase[name]; ok {
			e.RolloutPhase = &v
		}
		if v, ok := image[name]; ok {
			e.Image = &v
		}
		if v, ok := weight[name]; ok && e.RolloutPhase != nil && *e.RolloutPhase == "Progressing" {
			e.CanaryWeight = round(&v, 0)
		}
		if v, ok := rps[name]; ok {
			e.RPS = round(&v, 3)
		}
		if v, ok := errs[name]; ok {
			e.ErrRatio = round(&v, 4)
		} else if v, ok := rps[name]; ok && v > 0 {
			z := 0.0 // traffic but no 5xx series: the ratio is 0, not unknown
			e.ErrRatio = &z
		}
		if v, ok := p95[name]; ok {
			e.P95S = round(&v, 4)
		}
		if v, ok := slo[name]; ok {
			c := math.Min(1, math.Max(-1, v))
			e.SLOBudgetRemaining = round(&c, 4)
		}
		out = append(out, e)
	}
	return out
}

func (b *Builder) alerts(ctx context.Context) []Alert {
	rows := b.vec(ctx, "alerts", `count by (alertname, severity, namespace) (ALERTS{alertstate="firing",alertname!~"Watchdog|InfoInhibitor"})`)
	if rows == nil {
		return nil
	}
	since := map[string]float64{}
	for _, r := range b.vec(ctx, "alerts since", `min by (alertname, namespace) (ALERTS_FOR_STATE{alertname!~"Watchdog|InfoInhibitor"})`) {
		since[r.L["alertname"]+"/"+r.L["namespace"]] = r.V
	}
	out := make([]Alert, 0, len(rows))
	for _, r := range rows {
		a := Alert{Name: r.L["alertname"], Severity: r.L["severity"], Namespace: r.L["namespace"], Count: int(r.V)}
		if t, ok := since[a.Name+"/"+a.Namespace]; ok {
			a.Since = time.Unix(int64(t), 0).UTC().Format(time.RFC3339)
		}
		out = append(out, a)
	}
	rank := map[string]int{"critical": 0, "warning": 1, "info": 2}
	sort.Slice(out, func(i, j int) bool {
		ri, ok := rank[out[i].Severity]
		if !ok {
			ri = 3
		}
		rj, ok := rank[out[j].Severity]
		if !ok {
			rj = 3
		}
		if ri != rj {
			return ri < rj
		}
		return out[i].Name+out[i].Namespace < out[j].Name+out[j].Namespace
	})
	return out
}

func sumBy(rows []sample, label string) map[string]int {
	out := map[string]int{}
	for _, r := range rows {
		out[r.L[label]] += int(math.Round(r.V))
	}
	return out
}

func (b *Builder) agent(ctx context.Context) Agent {
	a := Agent{Incidents: map[string]int{"analysed": 0, "degraded": 0}, Publish: map[string]int{"created": 0, "failed": 0}, Taps: map[string]int{"approved": 0, "ignored": 0, "refused": 0}}
	if v := b.scalar(ctx, "agent up", `max(up{job=~".*incident-agent.*"})`); v != nil {
		up := *v == 1
		a.Up = &up
	}
	for _, r := range b.vec(ctx, "agent image", `kube_pod_container_info{namespace="incident-agent",container="incident-agent"}`) {
		if m := imageTag.FindStringSubmatch(r.L["image_spec"]); m != nil {
			v := strings.TrimPrefix(m[1], "sha-")
			a.Version = &v
		}
	}
	if v := b.scalar(ctx, "one-tap", `max(incident_agent_one_tap_enabled)`); v != nil {
		on := *v == 1
		a.OneTap = &on
	}
	// Counters exist only after their first event: no series means zero.
	for k, v := range sumBy(b.vec(ctx, "incidents", `sum by (mode) (incident_agent_incidents_total)`), "mode") {
		a.Incidents[k] = v
	}
	for k, v := range sumBy(b.vec(ctx, "publish", `sum by (result) (incident_agent_publish_total)`), "result") {
		a.Publish[k] = v
	}
	for k, v := range sumBy(b.vec(ctx, "taps", `sum by (result) (incident_agent_telegram_taps_total)`), "result") {
		a.Taps[k] = v
	}
	var last *sample
	for _, r := range b.vec(ctx, "last incident", `incident_agent_last_incident_timestamp_seconds`) {
		r := r
		if last == nil || r.V > last.V {
			last = &r
		}
	}
	if last != nil {
		a.LastIncident = &LastIncident{At: time.Unix(int64(last.V), 0).UTC().Format(time.RFC3339), Env: last.L["env"], Kind: last.L["kind"], RootCause: last.L["root_cause"]}
	}
	if rows := b.vec(ctx, "tokens", `sum(increase(incident_agent_tokens_total[24h]))`); rows != nil {
		var v float64
		if len(rows) > 0 {
			v = math.Max(0, rows[0].V)
		}
		a.Tokens24h = i64(&v)
	}
	return a
}

const maxLogLine = 240

func (b *Builder) logs(ctx context.Context) []LogLine {
	if b.LokiURL == "" {
		return nil
	}
	end := b.now()
	q := url.Values{"query": {`{namespace=~"podinfo-(staging|prod)"} |~ "(?i)(level=error|\"level\":\"error\"|ERROR)"`},
		"limit": {"12"}, "direction": {"backward"},
		"start": {strconv.FormatInt(end.Add(-time.Hour).UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.LokiURL, "/")+"/loki/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil
	}
	resp, err := b.HC.Do(req)
	if err != nil {
		b.fail("loki", fmt.Errorf("unreachable"))
		return nil
	}
	defer resp.Body.Close()
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r) != nil || r.Status != "success" {
		b.fail("loki", fmt.Errorf("HTTP %d", resp.StatusCode))
		return nil
	}
	out := []LogLine{}
	for _, st := range r.Data.Result {
		env := envLabels[st.Stream["namespace"]]
		for _, v := range st.Values {
			ns, _ := strconv.ParseInt(v[0], 10, 64)
			line := strings.Map(func(r rune) rune {
				if r < 0x20 && r != '\t' {
					return -1 // no control characters (terminal escapes) reach the page
				}
				return r
			}, v[1])
			if len([]rune(line)) > maxLogLine {
				line = string([]rune(line)[:maxLogLine]) + "…"
			}
			out = append(out, LogLine{Env: env, At: time.Unix(0, ns).UTC().Format(time.RFC3339), Line: line})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}
