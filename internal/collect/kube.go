package collect

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/evidence"
)

// Kube reads through the Kubernetes REST API with the pod's ServiceAccount token. Only GETs of fixed paths in the
// podinfo namespaces; the ServiceAccount has no other permission (RBAC is the real control).
type Kube struct {
	Base  string // https://kubernetes.default.svc
	Token func() string
	HC    *http.Client
	Now   func() time.Time
}

// InCluster builds a client from the standard in-cluster files.
func InCluster() (*Kube, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" {
		return nil, fmt.Errorf("not running in a cluster")
	}
	tok := func() string {
		b, _ := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
		return strings.TrimSpace(string(b))
	}
	hc, err := caClient("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	if err != nil {
		return nil, err
	}
	return &Kube{Base: "https://" + host + ":" + port, Token: tok, HC: hc}, nil
}

func (k *Kube) get(ctx context.Context, path string, out any) error {
	return getJSON(ctx, k.HC, strings.TrimRight(k.Base, "/")+path, map[string]string{"Authorization": "Bearer " + k.Token()}, out)
}

type obj map[string]any

func s(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	switch v := cur.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%g", v)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func list(m map[string]any) []map[string]any {
	items, _ := m["items"].([]any)
	var out []map[string]any
	for _, i := range items {
		if mm, ok := i.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// Collect returns E2 (rollout, replicasets, analysis runs), E3 (warning events) and E7 (denials and network blocks).
func (k *Kube) Collect(ctx context.Context, t evidence.Trigger) ([]evidence.Item, error) {
	ns, err := namespace(t.Env)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if k.Now != nil {
		now = k.Now()
	}
	var items []evidence.Item
	var errs []string

	// E2: rollout
	var sb strings.Builder
	var ro map[string]any
	curHash := ""
	if err := k.get(ctx, "/apis/argoproj.io/v1alpha1/namespaces/"+ns+"/rollouts/"+ns, &ro); err != nil {
		errs = append(errs, "rollout: "+err.Error())
	} else {
		fmt.Fprintf(&sb, "rollout %s: phase %s, message %q, step %s, replicas %s ready %s updated %s\n", ns,
			s(ro, "status", "phase"), s(ro, "status", "message"), s(ro, "status", "currentStepIndex"), s(ro, "spec", "replicas"),
			s(ro, "status", "readyReplicas"), s(ro, "status", "updatedReplicas"))
		curHash = s(ro, "status", "currentPodHash")
		if conds, ok := ro["status"].(map[string]any)["conditions"].([]any); ok {
			for _, c := range conds {
				cm, _ := c.(map[string]any)
				fmt.Fprintf(&sb, "  condition %s=%s reason %s: %s\n", s(cm, "type"), s(cm, "status"), s(cm, "reason"), cut(s(cm, "message"), 160))
			}
		}
	}
	var rs map[string]any
	if err := k.get(ctx, "/apis/apps/v1/namespaces/"+ns+"/replicasets", &rs); err != nil {
		errs = append(errs, "replicasets: "+err.Error())
	} else {
		l := list(rs)
		sort.Slice(l, func(i, j int) bool {
			return s(l[i], "metadata", "creationTimestamp") > s(l[j], "metadata", "creationTimestamp")
		})
		n := 0
		for _, r := range l {
			if s(r, "spec", "replicas") == "0" && n >= 2 {
				continue
			}
			img := ""
			if cs, ok := r["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any); ok && len(cs) > 0 {
				img = s(cs[0].(map[string]any), "image")
			}
			fmt.Fprintf(&sb, "replicaset %s: created %s, replicas %s ready %s, image %s\n", s(r, "metadata", "name"), s(r, "metadata", "creationTimestamp"),
				s(r, "spec", "replicas"), s(r, "status", "readyReplicas"), img)
			if n++; n >= 3 {
				break
			}
		}
		// The ReplicaSet of the current (for an aborted rollout: the failed) update by name. The newest by creation time is
		// not reliable: an aborted update can reuse an old ReplicaSet. Drill 7 of phase 6 wave F.
		for _, r := range l {
			if curHash != "" && s(r, "metadata", "name") == ns+"-"+curHash {
				img := ""
				if cs, ok := r["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any); ok && len(cs) > 0 {
					img = s(cs[0].(map[string]any), "image")
				}
				fmt.Fprintf(&sb, "update replicaset %s image %s\n", s(r, "metadata", "name"), img)
			}
		}
	}
	var ar map[string]any
	if err := k.get(ctx, "/apis/argoproj.io/v1alpha1/namespaces/"+ns+"/analysisruns", &ar); err != nil {
		errs = append(errs, "analysisruns: "+err.Error())
	} else {
		for _, r := range list(ar) {
			ts, _ := time.Parse(time.RFC3339, s(r, "metadata", "creationTimestamp"))
			if now.Sub(ts) > 30*time.Minute {
				continue
			}
			fmt.Fprintf(&sb, "analysisrun %s: phase %s\n", s(r, "metadata", "name"), s(r, "status", "phase"))
			if mrs, ok := r["status"].(map[string]any)["metricResults"].([]any); ok {
				for _, mr := range mrs {
					m, _ := mr.(map[string]any)
					fmt.Fprintf(&sb, "  metric %s: phase %s", s(m, "name"), s(m, "phase"))
					if ms, ok := m["measurements"].([]any); ok {
						for _, x := range ms {
							xm, _ := x.(map[string]any)
							fmt.Fprintf(&sb, " value=%s(%s)", s(xm, "value"), s(xm, "phase"))
						}
					}
					sb.WriteString("\n")
				}
			}
		}
	}
	if sb.Len() > 0 {
		items = append(items, evidence.Item{N: evidence.ItemRollout, Source: "kubernetes", Trusted: true, Title: "Rollout, ReplicaSets and AnalysisRuns, " + ns, Text: sb.String()})
	}

	// Pods that are not Ready or have restarted: phase, why a container waits, why the last one terminated. The reason a
	// container died (OOMKilled, CreateContainerConfigError, CrashLoopBackOff) is not in any event and not in the Rollout.
	var pods map[string]any
	if err := k.get(ctx, "/api/v1/namespaces/"+ns+"/pods", &pods); err != nil {
		errs = append(errs, "pods: "+err.Error())
	} else {
		var pb strings.Builder
		for _, p := range list(pods) {
			name := s(p, "metadata", "name")
			css, _ := p["status"].(map[string]any)["containerStatuses"].([]any)
			var parts []string
			for _, c := range css {
				cm, _ := c.(map[string]any)
				ready := s(cm, "ready") == "true"
				restarts := s(cm, "restartCount")
				wait := s(cm, "state", "waiting", "reason")
				last := s(cm, "lastState", "terminated", "reason")
				if ready && restarts == "0" && wait == "" {
					continue
				}
				d := fmt.Sprintf("container %s ready=%v restarts=%s", s(cm, "name"), ready, restarts)
				if wait != "" {
					d += " waiting=" + wait + " (" + cut(s(cm, "state", "waiting", "message"), 160) + ")"
				}
				if last != "" {
					d += fmt.Sprintf(" last-terminated=%s exitCode=%s", last, s(cm, "lastState", "terminated", "exitCode"))
				}
				parts = append(parts, d)
			}
			if s(p, "status", "phase") != "Running" || len(parts) > 0 {
				fmt.Fprintf(&pb, "pod %s: phase %s", name, s(p, "status", "phase"))
				if r := s(p, "status", "reason"); r != "" {
					fmt.Fprintf(&pb, " reason %s", r)
				}
				pb.WriteString("\n")
				for _, d := range parts {
					pb.WriteString("  " + d + "\n")
				}
			}
		}
		if pb.Len() > 0 {
			items = append(items, evidence.Item{N: evidence.ItemPods, Source: "kubernetes", Trusted: false, Title: "Pods that are not Ready or have restarted, " + ns, Text: pb.String()})
		}
	}

	// E3 and E7: events (messages can carry outside text, so they are untrusted)
	var ev map[string]any
	if err := k.get(ctx, "/api/v1/namespaces/"+ns+"/events", &ev); err != nil {
		errs = append(errs, "events: "+err.Error())
	} else {
		l := list(ev)
		sort.Slice(l, func(i, j int) bool { return s(l[i], "lastTimestamp") > s(l[j], "lastTimestamp") })
		var warn, deny strings.Builder
		nw := 0
		for _, e := range l {
			if s(e, "type") != "Warning" {
				continue
			}
			msg := cut(strings.ReplaceAll(s(e, "message"), "\n", " "), 220)
			line := fmt.Sprintf("%s %s %s/%s: %s\n", s(e, "lastTimestamp"), s(e, "reason"), s(e, "involvedObject", "kind"), s(e, "involvedObject", "name"), msg)
			lm := strings.ToLower(msg)
			if strings.Contains(lm, "denied the request") || strings.Contains(lm, "networkpolicy") || strings.Contains(lm, "admission webhook") {
				deny.WriteString(line)
			}
			if nw < 20 {
				warn.WriteString(line)
				nw++
			}
		}
		if warn.Len() > 0 {
			items = append(items, evidence.Item{N: evidence.ItemEvents, Source: "kubernetes", Title: "Warning events, " + ns, Text: warn.String()})
		}
		var np map[string]any
		if e := k.get(ctx, "/apis/networking.k8s.io/v1/namespaces/"+ns+"/networkpolicies", &np); e != nil {
			errs = append(errs, "networkpolicies: "+e.Error())
		} else if l := list(np); len(l) > 0 {
			deny.WriteString("NetworkPolicies in the namespace (no event is written when a policy drops a packet):\n")
			for _, p := range l {
				types, _ := p["spec"].(map[string]any)["policyTypes"].([]any)
				var ts []string
				for _, t := range types {
					ts = append(ts, fmt.Sprint(t))
				}
				sel, _ := p["spec"].(map[string]any)["podSelector"].(map[string]any)["matchLabels"].(map[string]any)
				fmt.Fprintf(&deny, "  %s types=%s podSelector=%v created %s\n", s(p, "metadata", "name"), strings.Join(ts, ","), sel, s(p, "metadata", "creationTimestamp"))
			}
		}
		if deny.Len() > 0 {
			items = append(items, evidence.Item{N: evidence.ItemDenials, Source: "kubernetes", Title: "Admission and network denials, " + ns, Text: deny.String()})
		}
	}
	if len(errs) > 0 {
		return items, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return items, nil
}
