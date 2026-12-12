package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- Cluster tab

type Pod struct {
	Namespace  string  `json:"namespace"`
	Name       string  `json:"name"`
	Phase      string  `json:"phase"`
	Ready      bool    `json:"ready"`
	Restarts   int     `json:"restarts"`
	LastReason *string `json:"last_reason"`
}

type Target struct {
	Job string `json:"job"`
	Up  bool   `json:"up"`
}

type Cluster struct {
	Series  map[string][]Point `json:"series"`
	Pods    []Pod              `json:"pods"`
	Targets []Target           `json:"targets"`
	Errors  []string           `json:"errors"`
}

func (b *Builder) Cluster(ctx context.Context) Cluster {
	b = b.fork()
	c := Cluster{Series: map[string][]Point{}}
	for key, q := range map[string]struct {
		expr string
		dec  int
	}{
		"cpu_pct":    {cpuExpr, 1},
		"mem_pct":    {memExpr, 1},
		"disk_pct":   {`100 * (1 - min(node_filesystem_avail_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"} / node_filesystem_size_bytes{mountpoint="/",fstype!~"tmpfs|rootfs"}))`, 1},
		"temp_c":     {`max(node_thermal_zone_temp)`, 1},
		"net_rx_bps": {`8 * sum(rate(node_network_receive_bytes_total{device!~"lo|veth.*|cni.*|flannel.*"}[5m]))`, 0}, // bits/s
		"net_tx_bps": {`8 * sum(rate(node_network_transmit_bytes_total{device!~"lo|veth.*|cni.*|flannel.*"}[5m]))`, 0},
	} {
		if s := b.rng(ctx, key+" series", q.expr, q.dec); len(s) > 0 {
			c.Series[key] = s[0].P
		}
	}
	phase := map[string]string{}
	for _, r := range b.vec(ctx, "pod phase", `kube_pod_status_phase == 1`) {
		phase[r.L["namespace"]+"/"+r.L["pod"]] = r.L["phase"]
	}
	ready := map[string]bool{}
	for _, r := range b.vec(ctx, "pod ready", `min by (namespace, pod) (kube_pod_container_status_ready)`) {
		ready[r.L["namespace"]+"/"+r.L["pod"]] = r.V == 1
	}
	restarts := map[string]int{}
	for _, r := range b.vec(ctx, "pod restarts", `sum by (namespace, pod) (kube_pod_container_status_restarts_total)`) {
		restarts[r.L["namespace"]+"/"+r.L["pod"]] = int(r.V)
	}
	reason := map[string]string{}
	for _, r := range b.vec(ctx, "pod last terminated", `max by (namespace, pod, reason) (kube_pod_container_status_last_terminated_reason) == 1`) {
		reason[r.L["namespace"]+"/"+r.L["pod"]] = r.L["reason"]
	}
	for k, ph := range phase {
		ns, name, _ := strings.Cut(k, "/")
		p := Pod{Namespace: ns, Name: name, Phase: ph, Ready: ready[k], Restarts: restarts[k]}
		if r, ok := reason[k]; ok {
			p.LastReason = &r
		}
		c.Pods = append(c.Pods, p)
	}
	sort.Slice(c.Pods, func(i, j int) bool {
		bi, bj := !c.Pods[i].Ready || c.Pods[i].Phase != "Running", !c.Pods[j].Ready || c.Pods[j].Phase != "Running"
		if c.Pods[i].Phase == "Succeeded" {
			bi = false
		}
		if c.Pods[j].Phase == "Succeeded" {
			bj = false
		}
		if bi != bj {
			return bi
		}
		return c.Pods[i].Namespace+c.Pods[i].Name < c.Pods[j].Namespace+c.Pods[j].Name
	})
	for _, r := range b.vec(ctx, "targets", `min by (job) (up)`) {
		c.Targets = append(c.Targets, Target{Job: r.L["job"], Up: r.V == 1})
	}
	sort.Slice(c.Targets, func(i, j int) bool {
		if c.Targets[i].Up != c.Targets[j].Up {
			return !c.Targets[i].Up
		}
		return c.Targets[i].Job < c.Targets[j].Job
	})
	c.Errors = b.errors()
	return c
}

// ---------------------------------------------------------------- Delivery and Service tabs

type Rollout struct {
	Env          string   `json:"env"`
	Phase        *string  `json:"phase"`
	Image        *string  `json:"image"`
	CanaryWeight *float64 `json:"canary_weight"`
}

type Delivery struct {
	Apps     []App     `json:"apps"`
	Rollouts []Rollout `json:"rollouts"`
	Errors   []string  `json:"errors"`
}

func (b *Builder) Delivery(ctx context.Context) Delivery {
	b = b.fork()
	d := Delivery{Apps: b.apps(ctx)}
	for _, e := range b.envs(ctx) {
		d.Rollouts = append(d.Rollouts, Rollout{Env: e.Name, Phase: e.RolloutPhase, Image: e.Image, CanaryWeight: e.CanaryWeight})
	}
	d.Errors = b.errors()
	return d
}

type ServiceEnv struct {
	Env
	BurnRate1h *float64 `json:"burn_rate_1h"`
}

type Service struct {
	Envs   []ServiceEnv `json:"envs"`
	Errors []string     `json:"errors"`
}

func (b *Builder) Service(ctx context.Context) Service {
	b = b.fork()
	burn := byEnv(b.vec(ctx, "burn rate", `slo:sli_error:ratio_rate1h{sloth_id=~"podinfo-(staging|prod)-availability"} / on (sloth_id) group_left slo:error_budget:ratio{sloth_id=~"podinfo-(staging|prod)-availability"}`), "sloth_id")
	s := Service{}
	for _, e := range b.envs(ctx) {
		se := ServiceEnv{Env: e}
		if v, ok := burn[e.Name]; ok {
			se.BurnRate1h = round(&v, 2)
		}
		s.Envs = append(s.Envs, se)
	}
	s.Errors = b.errors()
	return s
}

// ---------------------------------------------------------------- Logs tab

type LogEntry struct {
	At        string `json:"at"`
	Namespace string `json:"namespace"`
	App       string `json:"app"`
	Line      string `json:"line"`
}

type Logs struct {
	Lines     []LogEntry `json:"lines"`
	Truncated bool       `json:"truncated"`
	Errors    []string   `json:"errors"`
}

var (
	ranges   = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour}
	levelRes = map[string]string{
		"any":   "",
		"error": `(?i)(level=error|"level":"error"|\berror\b|\bfatal\b|\bpanic\b)`,
		"warn":  `(?i)(level=warn|"level":"warn|\bwarn(ing)?\b)`,
	}
	nsRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

const maxLogLines = 200

func (b *Builder) loki(ctx context.Context, path string, q url.Values, out any) error {
	if b.LokiURL == "" {
		return fmt.Errorf("no Loki configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.LokiURL, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := b.HC.Do(req)
	if err != nil {
		return fmt.Errorf("unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

// Namespaces lists the namespaces Loki has logs for: the allow-list for the log viewer.
func (b *Builder) Namespaces(ctx context.Context) ([]string, error) {
	var r struct {
		Data []string `json:"data"`
	}
	q := url.Values{"start": {strconv.FormatInt(b.now().Add(-24*time.Hour).UnixNano(), 10)}}
	if err := b.loki(ctx, "/loki/api/v1/label/namespace/values", q, &r); err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range r.Data {
		if nsRe.MatchString(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// logqlString quotes s as a LogQL double-quoted string literal.
func logqlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// ansiRe matches terminal colour/cursor sequences (CSI), which some components write into their logs.
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func cleanLine(s string, max int) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return -1 // no terminal escapes or control characters reach the page
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// LogQuery holds the viewer's parameters; the LogQL is built here, never taken from the browser.
type LogQuery struct{ NS, Level, Q, Range string }

// BadQuery is a rejected viewer parameter (HTTP 400), as opposed to Loki failing (HTTP 502).
type BadQuery struct{ msg string }

func (e *BadQuery) Error() string { return e.msg }

func (q LogQuery) validate(allowed []string) error {
	if err := q.check(allowed); err != nil {
		return &BadQuery{err.Error()}
	}
	return nil
}

func (q LogQuery) check(allowed []string) error {
	ok := q.NS == "" // all namespaces
	for _, n := range allowed {
		ok = ok || n == q.NS
	}
	switch {
	case !ok:
		return fmt.Errorf("unknown namespace")
	case levelRes[q.Level] == "" && q.Level != "any":
		return fmt.Errorf("level must be any, error or warn")
	case ranges[q.Range] == 0:
		return fmt.Errorf("range must be 15m, 1h, 6h or 24h")
	case q.NS == "" && ranges[q.Range] > 6*time.Hour:
		return fmt.Errorf("pick a namespace to search 24 h (all namespaces: up to 6 h, Loki runs on a 4 GB node)")
	case len(q.Q) > 100 || strings.ContainsFunc(q.Q, func(r rune) bool { return r < 0x20 }):
		return fmt.Errorf("search text too long or with control characters")
	}
	return nil
}

func (q LogQuery) logql() string {
	s := `{namespace=~".+"}`
	if q.NS != "" {
		s = `{namespace=` + logqlString(q.NS) + `}`
	}
	if re := levelRes[q.Level]; re != "" {
		s += ` |~ ` + logqlString(re)
	}
	if q.Q != "" {
		s += ` |= ` + logqlString(q.Q)
	}
	return s
}

func (b *Builder) Logs(ctx context.Context, q LogQuery) (Logs, error) {
	ns, err := b.Namespaces(ctx)
	if err != nil {
		return Logs{}, fmt.Errorf("loki: %w", err)
	}
	if err := q.validate(ns); err != nil {
		return Logs{}, err
	}
	end := b.now()
	var r struct {
		Data struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	v := url.Values{"query": {q.logql()}, "limit": {strconv.Itoa(maxLogLines + 1)}, "direction": {"backward"},
		"start": {strconv.FormatInt(end.Add(-ranges[q.Range]).UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)}}
	if err := b.loki(ctx, "/loki/api/v1/query_range", v, &r); err != nil {
		return Logs{}, fmt.Errorf("loki: %w", err)
	}
	out := Logs{Lines: []LogEntry{}, Errors: []string{}}
	for _, st := range r.Data.Result {
		for _, val := range st.Values {
			n, _ := strconv.ParseInt(val[0], 10, 64)
			out.Lines = append(out.Lines, LogEntry{At: time.Unix(0, n).UTC().Format(time.RFC3339Nano), Namespace: st.Stream["namespace"],
				App: cleanLine(st.Stream["app"], 64), Line: cleanLine(val[1], 1000)})
		}
	}
	sort.Slice(out.Lines, func(i, j int) bool { return out.Lines[i].At > out.Lines[j].At })
	if len(out.Lines) > maxLogLines {
		out.Lines, out.Truncated = out.Lines[:maxLogLines], true
	}
	return out, nil
}

// ---------------------------------------------------------------- Security tab

type SSHEvent struct {
	At     string `json:"at"`
	Result string `json:"result"` // accepted, failed, invalid
	User   string `json:"user"`
	From   string `json:"from"`
	Method string `json:"method"`
}

type Denial struct {
	At       string `json:"at"`
	Policy   string `json:"policy"`
	Resource string `json:"resource"`
	Message  string `json:"message"`
}

type Security struct {
	SSH       []SSHEvent                `json:"ssh"`
	SSHCounts map[string]map[string]int `json:"ssh_counts"`
	Denials   []Denial                  `json:"denials"`
	Errors    []string                  `json:"errors"`
}

var (
	sshAccepted = regexp.MustCompile(`Accepted (\S+) for (\S+) from (\S+) port`)
	sshFailed   = regexp.MustCompile(`Failed (\S+) for (?:invalid user )?(\S+) from (\S+) port`)
	sshInvalid  = regexp.MustCompile(`Invalid user (\S*) from (\S+)`)
	policyRe    = regexp.MustCompile(`(?:policy[ =:"]+|Policy )([a-z0-9-]{3,63})`)
	resourceRe  = regexp.MustCompile(`(?:resource[ =:"]+|"name":")([A-Za-z0-9./-]{1,120})`)
)

func parseSSH(at, line string) (SSHEvent, bool) {
	if m := sshAccepted.FindStringSubmatch(line); m != nil {
		return SSHEvent{At: at, Result: "accepted", Method: m[1], User: m[2], From: m[3]}, true
	}
	if m := sshFailed.FindStringSubmatch(line); m != nil {
		return SSHEvent{At: at, Result: "failed", Method: m[1], User: m[2], From: m[3]}, true
	}
	if m := sshInvalid.FindStringSubmatch(line); m != nil {
		return SSHEvent{At: at, Result: "invalid", User: m[1], From: m[2]}, true
	}
	return SSHEvent{}, false
}

func (b *Builder) lokiLines(ctx context.Context, what, query string, since time.Duration, limit int) [][2]string {
	end := b.now()
	var r struct {
		Data struct {
			Result []struct {
				Values [][2]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	v := url.Values{"query": {query}, "limit": {strconv.Itoa(limit)}, "direction": {"backward"},
		"start": {strconv.FormatInt(end.Add(-since).UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)}}
	if err := b.loki(ctx, "/loki/api/v1/query_range", v, &r); err != nil {
		b.fail("loki: "+what, err)
		return nil
	}
	out := [][2]string{} // empty, not nil: "no lines" is an answer, nil means Loki failed
	for _, st := range r.Data.Result {
		for _, val := range st.Values {
			n, _ := strconv.ParseInt(val[0], 10, 64)
			out = append(out, [2]string{time.Unix(0, n).UTC().Format(time.RFC3339), val[1]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] > out[j][0] })
	return out
}

func (b *Builder) Security(ctx context.Context) Security {
	b = b.fork()
	s := Security{SSH: []SSHEvent{}, Denials: []Denial{}, SSHCounts: map[string]map[string]int{"24h": {"accepted": 0, "failed": 0}, "7d": {"accepted": 0, "failed": 0}}}
	day := b.now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	for _, l := range b.lokiLines(ctx, "ssh journal", `{job="node-journal", unit="ssh.service"} |~ "Accepted|Failed|Invalid user"`, 7*24*time.Hour, 500) {
		e, ok := parseSSH(l[0], l[1])
		if !ok {
			continue
		}
		key := "accepted"
		if e.Result != "accepted" {
			key = "failed"
		}
		s.SSHCounts["7d"][key]++
		if l[0] >= day {
			s.SSHCounts["24h"][key]++
		}
		if len(s.SSH) < 100 {
			e.User, e.From, e.Method = cleanLine(e.User, 32), cleanLine(e.From, 64), cleanLine(e.Method, 32)
			s.SSH = append(s.SSH, e)
		}
	}
	for _, l := range b.lokiLines(ctx, "kyverno denials", `{namespace="kyverno"} |~ "(?i)(denied|blocked|failed to verify|validation error)"`, 7*24*time.Hour, 50) {
		d := Denial{At: l[0], Message: cleanLine(l[1], 300)}
		if m := policyRe.FindStringSubmatch(l[1]); m != nil {
			d.Policy = m[1]
		}
		if m := resourceRe.FindStringSubmatch(l[1]); m != nil {
			d.Resource = m[1]
		}
		s.Denials = append(s.Denials, d)
	}
	s.Errors = b.errors()
	return s
}

// ---------------------------------------------------------------- Agent tab (CI from the public GitHub API)

type CIRun struct {
	Repo       string `json:"repo"`
	Workflow   string `json:"workflow"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	At         string `json:"at"`
	URL        string `json:"url"`
}

type AgentTab struct {
	Agent  Agent    `json:"agent"`
	Evals  *Evals   `json:"evals"`
	CI     []CIRun  `json:"ci"`
	Errors []string `json:"errors"`
}

// GitHub reads the latest workflow runs of PUBLIC repositories without a token (60 requests an hour: cached).
type GitHub struct {
	BaseURL string // https://api.github.com
	Repos   []string
	HC      *http.Client
	TTL     time.Duration

	mu   sync.Mutex
	runs []CIRun // last good result, kept when a refresh fails
	at   time.Time
	err  error
}

const ciRetry = time.Minute

func (g *GitHub) Runs(ctx context.Context) ([]CIRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ttl := g.TTL
	if ttl == 0 {
		ttl = 10 * time.Minute
	}
	if g.err != nil {
		ttl = ciRetry // a failed refresh is retried soon, not after the full TTL
	}
	if !g.at.IsZero() && time.Since(g.at) < ttl {
		return g.runs, g.err
	}
	var all []CIRun
	var firstErr error
	for _, repo := range g.Repos {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.BaseURL, "/")+"/repos/"+repo+"/actions/runs?per_page=100&exclude_pull_requests=true", nil)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := g.HC.Do(req)
		if err != nil {
			firstErr = fmt.Errorf("github unreachable")
			continue
		}
		var r struct {
			Runs []struct {
				Name       string `json:"name"`
				Event      string `json:"event"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				Created    string `json:"created_at"`
				URL        string `json:"html_url"`
				Branch     string `json:"head_branch"`
			} `json:"workflow_runs"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil {
			firstErr = fmt.Errorf("github HTTP %d", resp.StatusCode)
			continue
		}
		seen := map[string]bool{}
		for _, run := range r.Runs {
			// latest run per workflow and trigger on main; "dynamic" runs are Dependabot's internal jobs
			if run.Branch != "main" || run.Event == "dynamic" || seen[run.Name+"/"+run.Event] || !strings.HasPrefix(run.URL, "https://github.com/") {
				continue
			}
			seen[run.Name+"/"+run.Event] = true
			all = append(all, CIRun{Repo: repo, Workflow: cleanLine(run.Name, 64), Event: run.Event, Status: run.Status, Conclusion: run.Conclusion, At: run.Created, URL: run.URL})
		}
	}
	g.at, g.err = time.Now(), firstErr
	if firstErr == nil || len(all) > 0 {
		g.runs = all
	}
	return g.runs, g.err
}

func (b *Builder) ciRuns(ctx context.Context) []CIRun {
	if b.CI == nil {
		return nil
	}
	runs, err := b.CI.Runs(ctx)
	if err != nil {
		b.fail("ci", err)
	}
	return runs
}

func (b *Builder) AgentTab(ctx context.Context) AgentTab {
	b = b.fork()
	t := AgentTab{Evals: b.Evals}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); t.Agent = b.agent(ctx) }()
	go func() { defer wg.Done(); t.CI = b.ciRuns(ctx) }()
	wg.Wait()
	t.Errors = b.errors()
	return t
}

// ---------------------------------------------------------------- Checks

type Check struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Status string  `json:"status"` // ok, warn, fail, unknown
	Detail string  `json:"detail"`
	LastOK *string `json:"last_ok"`
	Tab    string  `json:"tab"`
}

func check(id, name, tab string) Check { return Check{ID: id, Name: name, Tab: tab, Status: "unknown"} }

func level(v *float64, warn, fail float64) string {
	switch {
	case v == nil:
		return "unknown"
	case *v >= fail:
		return "fail"
	case *v >= warn:
		return "warn"
	}
	return "ok"
}

// Checks evaluates every "is it still working" item. s is a fresh snapshot; ci the latest CI runs (may be nil).
func (b *Builder) Checks(ctx context.Context, s Snapshot, ci []CIRun) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }

	c := check("node-ready", "Node Ready", "cluster")
	if s.Node.Ready != nil {
		c.Status, c.Detail = map[bool]string{true: "ok", false: "fail"}[*s.Node.Ready], s.Node.Name
	}
	add(c)
	c = check("memory-budget", "Memory under the 80% budget", "cluster")
	c.Status = level(s.Node.MemPct, 80, 90)
	if s.Node.MemPct != nil {
		c.Detail = fmt.Sprintf("%.1f%% used", *s.Node.MemPct)
	}
	add(c)
	c = check("disk", "Disk under 80%", "cluster")
	c.Status = level(s.Node.DiskPct, 80, 90)
	if s.Node.DiskPct != nil {
		c.Detail = fmt.Sprintf("%.1f%% used", *s.Node.DiskPct)
	}
	add(c)
	c = check("temperature", "SoC temperature", "cluster")
	c.Status = level(s.Node.TempC, 70, 80)
	if s.Node.TempC != nil {
		c.Detail = fmt.Sprintf("%.1f °C (throttles at 80)", *s.Node.TempC)
	}
	add(c)

	c = check("targets", "Every scrape target up", "cluster")
	if rows := b.vec(ctx, "targets", `min by (job) (up)`); rows != nil {
		var down []string
		for _, r := range rows {
			if r.V != 1 {
				down = append(down, r.L["job"])
			}
		}
		sort.Strings(down)
		c.Status, c.Detail = "ok", fmt.Sprintf("%d targets up", len(rows))
		if len(down) > 0 {
			c.Status, c.Detail = "fail", "down: "+strings.Join(down, ", ")
		}
	}
	add(c)
	c = check("pods", "No pod crash-looping or restarting", "cluster")
	if rows := b.vec(ctx, "restarts", `sum by (namespace, pod) (increase(kube_pod_container_status_restarts_total[1h])) > 0`); rows != nil {
		c.Status, c.Detail = "ok", "no restarts in the last hour"
		if len(rows) > 0 {
			c.Status, c.Detail = "warn", fmt.Sprintf("%d pod(s) restarted in the last hour", len(rows))
		}
		if cl := b.vec(ctx, "crashloop", `kube_pod_container_status_waiting_reason{reason=~"CrashLoopBackOff|ImagePullBackOff|CreateContainerConfigError"} == 1`); len(cl) > 0 {
			c.Status, c.Detail = "fail", fmt.Sprintf("%d container(s) %s", len(cl), cl[0].L["reason"])
		}
	}
	add(c)

	c = check("alerting", "Alert pipeline alive (Watchdog firing)", "overview")
	if rows := b.vec(ctx, "watchdog", `ALERTS{alertname="Watchdog",alertstate="firing"}`); rows != nil {
		c.Status, c.Detail = "fail", "Watchdog is not firing: Prometheus or its rules are broken"
		if len(rows) > 0 {
			c.Status, c.Detail = "ok", "Watchdog firing as expected"
		}
	}
	add(c)
	c = check("logging", "Log shipping without errors", "logs")
	if v := b.scalar(ctx, "fluent-bit errors", `sum(increase(fluentbit_output_errors_total[1h]))`); v != nil {
		c.Status, c.Detail = level(v, 1, 20), fmt.Sprintf("%.0f output error(s) in the last hour", *v)
	}
	add(c)
	c = check("tunnel", "Cloudflare Tunnel connected", "delivery")
	if v := b.scalar(ctx, "tunnel", `sum(cloudflared_tunnel_ha_connections)`); v != nil {
		c.Status, c.Detail = "ok", fmt.Sprintf("%.0f edge connection(s)", *v)
		if *v < 1 {
			c.Status = "fail"
		} else if *v < 2 {
			c.Status = "warn"
		}
	}
	add(c)

	c = check("apps", "Argo CD apps Synced and Healthy", "delivery")
	if s.Apps != nil {
		var bad []string
		for _, a := range s.Apps {
			if a.Sync != "Synced" || a.Health != "Healthy" {
				bad = append(bad, a.Name+" "+a.Sync+"/"+a.Health)
			}
		}
		c.Status, c.Detail = "ok", fmt.Sprintf("%d/%d", len(s.Apps)-len(bad), len(s.Apps))
		if len(bad) > 0 {
			c.Status, c.Detail = "fail", strings.Join(bad, ", ")
		}
	}
	add(c)
	for _, e := range s.Envs {
		c = check("rollout-"+e.Name, "Rollout "+e.Name+" Healthy", "delivery")
		if e.RolloutPhase != nil {
			c.Status, c.Detail = map[string]string{"Healthy": "ok", "Progressing": "warn", "Paused": "warn", "Degraded": "fail"}[*e.RolloutPhase], *e.RolloutPhase
		}
		add(c)
		c = check("slo-"+e.Name, "SLO budget "+e.Name, "service")
		if e.SLOBudgetRemaining != nil {
			r := *e.SLOBudgetRemaining
			c.Detail = fmt.Sprintf("%.0f%% of the error budget left", r*100)
			c.Status = "ok"
			if r < 0.2 {
				c.Status = "warn"
			}
			if r <= 0 {
				c.Status = "fail"
			}
		}
		add(c)
	}

	c = check("agent", "Incident agent up", "agent")
	if s.Agent.Up != nil {
		c.Status = map[bool]string{true: "ok", false: "fail"}[*s.Agent.Up]
		if s.Agent.Version != nil {
			c.Detail = "version " + *s.Agent.Version
		}
	}
	add(c)
	c = check("one-tap", "One-tap approval enabled", "agent")
	if s.Agent.OneTap != nil {
		c.Status, c.Detail = map[bool]string{true: "ok", false: "warn"}[*s.Agent.OneTap], map[bool]string{true: "Telegram Approve button on", false: "no owner token: buttons off"}[*s.Agent.OneTap]
	}
	add(c)

	c = check("backup", "Weekly Sealed Secrets key backup", "security")
	// The backup script's own lines (unit sealed-secrets-backup.service): "<file>.yaml.age uploaded" on success.
	// systemd's "Finished" line belongs to init.scope, so it is not here.
	lines := b.lokiLines(ctx, "backup journal", `{job="node-journal", unit="sealed-secrets-backup.service"}`, 8*24*time.Hour, 50)
	if lines != nil {
		c.Detail = "no run in the shipped journal yet (weekly timer)"
		for _, l := range lines {
			low := strings.ToLower(l[1])
			if strings.Contains(low, "uploaded") {
				at := l[0]
				c.Status, c.Detail, c.LastOK = "ok", "uploaded to R2", &at
				break
			}
			if strings.Contains(low, "error") || strings.Contains(low, "failed") {
				c.Status, c.Detail = "fail", cleanLine(l[1], 160)
				break
			}
		}
	}
	add(c)

	for _, w := range []struct{ repo, name, id, label, event string }{
		{"aidantiu/incident-agent", "evals", "nightly-eval", "Nightly eval", "schedule"},
		{"aidantiu/incident-agent", "release", "agent-release", "Agent release signed", ""},
		{"aidantiu/podinfo", "ci", "podinfo-ci", "podinfo CI on main", ""},
	} {
		c = check(w.id, w.label, "agent")
		for _, r := range ci {
			if r.Repo != w.repo || (w.name != "" && r.Workflow != w.name) || (w.event != "" && r.Event != w.event) {
				continue
			}
			at := r.At
			c.Detail = r.Workflow + ": " + r.Status + " " + r.Conclusion
			switch {
			case r.Status != "completed":
				c.Status = "warn"
			case r.Conclusion == "success":
				c.Status, c.LastOK = "ok", &at
			default:
				c.Status = "fail"
			}
			if w.id == "nightly-eval" && c.Status == "ok" {
				if t, err := time.Parse(time.RFC3339, r.At); err == nil && b.now().Sub(t) > 36*time.Hour {
					c.Status, c.Detail = "warn", "no scheduled run in 36 h"
				}
			}
			break
		}
		add(c)
	}
	return out
}

// ---------------------------------------------------------------- helpers

func (b *Builder) errors() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string{}, b.errs...)
}
