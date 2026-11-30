package collect

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/evidence"
)

type Loki struct {
	BaseURL string // http://loki.monitoring.svc:3100
	HC      *http.Client
	Now     func() time.Time
}

type lokiResp struct {
	Data struct {
		Result []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// Logs are untrusted: anyone who can send a request to podinfo can influence them.
func (l *Loki) Collect(ctx context.Context, t evidence.Trigger) (evidence.Item, error) {
	ns, err := namespace(t.Env)
	if err != nil {
		return evidence.Item{}, err
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	q := fmt.Sprintf(`{namespace=%q} |~ "(?i)(error|panic|fatal|level=err|exception)"`, ns)
	u := strings.TrimRight(l.BaseURL, "/") + "/loki/api/v1/query_range?" + url.Values{
		"query": {q}, "limit": {"40"}, "direction": {"backward"},
		"start": {strconv.FormatInt(now.Add(-15*time.Minute).UnixNano(), 10)}, "end": {strconv.FormatInt(now.UnixNano(), 10)},
	}.Encode()
	var r lokiResp
	if err := getJSON(ctx, l.HC, u, nil, &r); err != nil {
		return evidence.Item{}, err
	}
	type line struct {
		ts int64
		s  string
	}
	var lines []line
	for _, s := range r.Data.Result {
		app := s.Stream["app"]
		for _, v := range s.Values {
			ts, _ := strconv.ParseInt(v[0], 10, 64)
			lines = append(lines, line{ts, fmt.Sprintf("%s %s: %s", time.Unix(0, ts).UTC().Format("15:04:05"), app, cut(strings.ReplaceAll(v[1], "\n", " "), 200))})
		}
	}
	for i := 1; i < len(lines); i++ { // newest first, at most 40
		for j := i; j > 0 && lines[j].ts > lines[j-1].ts; j-- {
			lines[j], lines[j-1] = lines[j-1], lines[j]
		}
	}
	if len(lines) > 40 {
		lines = lines[:40]
	}
	var sb strings.Builder
	for _, ln := range lines {
		sb.WriteString(ln.s + "\n")
	}
	if len(lines) == 0 {
		sb.WriteString("no error-level log lines in the last 15 minutes\n")
	}
	return evidence.Item{N: evidence.ItemLogs, Source: "loki", Trusted: false, Title: "Logs (error level, last 15 minutes), namespace " + ns, Text: sb.String()}, nil
}
