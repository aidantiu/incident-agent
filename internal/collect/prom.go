package collect

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/aidantiu/incident-agent/internal/evidence"
)

type Prom struct {
	BaseURL string // http://kube-prometheus-stack-prometheus.monitoring.svc:9090
	HC      *http.Client
}

// The fixed query list; NS is replaced by the validated namespace. Nothing else is ever queried.
var queries = []struct{ name, expr string }{
	{"5xx per second by pod", `sum by (pod) (rate(http_requests_total{namespace="NS",status=~"5.."}[2m]))`},
	{"requests per second by pod", `sum by (pod) (rate(http_requests_total{namespace="NS"}[2m]))`},
	{"p95 latency seconds by pod", `histogram_quantile(0.95, sum by (le, pod) (rate(http_request_duration_seconds_bucket{namespace="NS"}[2m])))`},
	{"container restarts by pod", `sum by (pod) (kube_pod_container_status_restarts_total{namespace="NS"})`},
	{"memory working set bytes by pod", `sum by (pod) (container_memory_working_set_bytes{namespace="NS",container!=""})`},
	{"memory limit bytes by pod", `sum by (pod) (kube_pod_container_resource_limits{namespace="NS",resource="memory"})`},
	{"cpu throttled ratio by pod", `sum by (pod) (rate(container_cpu_cfs_throttled_periods_total{namespace="NS"}[5m])) / sum by (pod) (rate(container_cpu_cfs_periods_total{namespace="NS"}[5m]))`},
	{"targets up by pod", `up{namespace="NS"}`},
	{"node memory used ratio", `1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes`},
}

type promResp struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func (p *Prom) Collect(ctx context.Context, t evidence.Trigger) (evidence.Item, error) {
	ns, err := namespace(t.Env)
	if err != nil {
		return evidence.Item{}, err
	}
	var sb strings.Builder
	failed := 0
	for _, q := range queries {
		var r promResp
		u := strings.TrimRight(p.BaseURL, "/") + "/api/v1/query?query=" + url.QueryEscape(strings.ReplaceAll(q.expr, "NS", ns))
		if err := getJSON(ctx, p.HC, u, nil, &r); err != nil || r.Status != "success" {
			failed++
			fmt.Fprintf(&sb, "%s: query failed\n", q.name)
			continue
		}
		if len(r.Data.Result) == 0 {
			fmt.Fprintf(&sb, "%s: no data\n", q.name)
			continue
		}
		var vals []string
		for _, s := range r.Data.Result {
			who := s.Metric["pod"]
			if who == "" {
				who = "all"
			}
			vals = append(vals, fmt.Sprintf("%s=%v", who, s.Value[1]))
		}
		sort.Strings(vals)
		fmt.Fprintf(&sb, "%s: %s\n", q.name, strings.Join(vals, " "))
	}
	if failed == len(queries) {
		return evidence.Item{}, fmt.Errorf("all %d queries failed", failed)
	}
	return evidence.Item{N: evidence.ItemMetrics, Source: "prometheus", Trusted: true, Title: "Prometheus, namespace " + ns, Text: sb.String()}, nil
}
