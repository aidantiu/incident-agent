// Package metrics is a tiny Prometheus text-format registry (counters, plus single-series gauges), to keep the binary free of dependencies.
package metrics

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

type Registry struct {
	mu sync.Mutex
	c  map[string]float64
}

func New() *Registry { return &Registry{c: map[string]float64{}} }

func key(name string, labels []string) string {
	var sb strings.Builder
	sb.WriteString(name)
	if len(labels) > 0 {
		sb.WriteString("{")
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				sb.WriteString(",")
			}
			fmt.Fprintf(&sb, "%s=%q", labels[i], labels[i+1])
		}
		sb.WriteString("}")
	}
	return sb.String()
}

// Add increments the counter name{labels}. labels are key, value pairs.
func (r *Registry) Add(name string, v float64, labels ...string) {
	k := key(name, labels)
	r.mu.Lock()
	r.c[k] += v
	r.mu.Unlock()
}

// SetOnly makes name{labels} the single series of the gauge name: every other series of that name is dropped,
// so a gauge whose labels vary (the last incident) keeps a constant cardinality.
func (r *Registry) SetOnly(name string, v float64, labels ...string) {
	k := key(name, labels)
	r.mu.Lock()
	for old := range r.c {
		if old == name || strings.HasPrefix(old, name+"{") {
			delete(r.c, old)
		}
	}
	r.c[k] = v
	r.mu.Unlock()
}

func (r *Registry) Write(w io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]string, 0, len(r.c))
	for k := range r.c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s %g\n", k, r.c[k])
	}
}
