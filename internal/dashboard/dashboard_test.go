package dashboard

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)

type idp struct {
	key *rsa.PrivateKey
	srv *httptest.Server
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{key: k}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" {
			w.WriteHeader(404)
			return
		}
		e := big.NewInt(int64(k.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kid": "k1", "kty": "RSA", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(e)}}})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *idp) token(t *testing.T, hdr, claims map[string]any, key *rsa.PrivateKey) string {
	t.Helper()
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	in := enc(hdr) + "." + enc(claims)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (p *idp) access() *Access {
	return &Access{TeamDomain: p.srv.URL, AUD: "aud-123", Emails: []string{"owner@example.com"}, Now: func() time.Time { return t0 }}
}

func goodClaims(p *idp) map[string]any {
	return map[string]any{"aud": []string{"aud-123"}, "iss": p.srv.URL, "exp": t0.Add(time.Hour).Unix(), "nbf": t0.Add(-time.Minute).Unix(), "email": "Owner@example.com"}
}

func TestAccessAcceptsOnlyAValidTokenForTheOwner(t *testing.T) {
	p := newIDP(t)
	a := p.access()
	hdr := map[string]any{"alg": "RS256", "kid": "k1"}
	if email, err := a.Verify(context.Background(), p.token(t, hdr, goodClaims(p), p.key)); err != nil || email != "Owner@example.com" {
		t.Fatalf("valid token refused: %v", err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	mod := func(f func(map[string]any)) map[string]any { c := goodClaims(p); f(c); return c }
	bad := map[string]string{
		"empty":         "",
		"garbage":       "a.b",
		"wrong key":     p.token(t, hdr, goodClaims(p), other),
		"alg none":      p.token(t, map[string]any{"alg": "none", "kid": "k1"}, goodClaims(p), p.key),
		"unknown kid":   p.token(t, map[string]any{"alg": "RS256", "kid": "k9"}, goodClaims(p), p.key),
		"wrong aud":     p.token(t, hdr, mod(func(c map[string]any) { c["aud"] = "other-app" }), p.key),
		"wrong issuer":  p.token(t, hdr, mod(func(c map[string]any) { c["iss"] = "https://evil.cloudflareaccess.com" }), p.key),
		"expired":       p.token(t, hdr, mod(func(c map[string]any) { c["exp"] = t0.Add(-time.Second).Unix() }), p.key),
		"not yet valid": p.token(t, hdr, mod(func(c map[string]any) { c["nbf"] = t0.Add(time.Hour).Unix() }), p.key),
		"other person":  p.token(t, hdr, mod(func(c map[string]any) { c["email"] = "someone@example.com" }), p.key),
	}
	for name, tok := range bad {
		if _, err := a.Verify(context.Background(), tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a signature over different claims (tampered payload) must fail
	good := p.token(t, hdr, goodClaims(p), p.key)
	parts := strings.Split(good, ".")
	evil, _ := json.Marshal(mod(func(c map[string]any) { c["email"] = "owner@example.com"; c["aud"] = "aud-123" }))
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(append(evil, ' ')) + "." + parts[2]
	if _, err := a.Verify(context.Background(), tampered); err == nil {
		t.Error("tampered claims accepted")
	}
}

type fixed struct {
	Source // tab methods unused here
	calls  int
}

func (f *fixed) Snapshot(context.Context) Snapshot {
	f.calls++
	return Snapshot{GeneratedAt: "x", Errors: []string{}}
}

func TestServerFailsClosedAndSetsHeaders(t *testing.T) {
	p := newIDP(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	data := &fixed{}
	unconfigured := httptest.NewServer((&Server{Data: data, Access: &Access{}, Log: log}).Mux())
	defer unconfigured.Close()
	for _, path := range []string{"/", "/api/snapshot", "/static/app.css"} {
		resp, err := http.Get(unconfigured.URL + path)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s without Access config: %v %v", path, err, resp.StatusCode)
		}
	}
	if resp, _ := http.Get(unconfigured.URL + "/healthz"); resp.StatusCode != 200 {
		t.Fatal("healthz must stay open for the probes")
	}

	srv := httptest.NewServer((&Server{Data: data, Access: p.access(), Log: log, TTL: time.Hour}).Mux())
	defer srv.Close()
	get := func(path, tok string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if tok != "" {
			req.Header.Set("Cf-Access-Jwt-Assertion", tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if r := get("/api/snapshot", ""); r.StatusCode != 401 {
		t.Fatalf("no token: %d", r.StatusCode)
	}
	tok := p.token(t, map[string]any{"alg": "RS256", "kid": "k1"}, goodClaims(p), p.key)
	for _, path := range []string{"/", "/api/snapshot", "/static/app.js", "/static/fonts/inter.woff2"} {
		r := get(path, tok)
		if r.StatusCode != 200 {
			t.Fatalf("%s with a valid token: %d", path, r.StatusCode)
		}
		if !strings.HasPrefix(r.Header.Get("Cache-Control"), "private") {
			t.Errorf("%s: a shared cache could keep it: %q", path, r.Header.Get("Cache-Control"))
		}
		if !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'self'") || r.Header.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: security headers missing: %v", path, r.Header)
		}
	}
	get("/api/snapshot", tok)
	if data.calls != 1 {
		t.Fatalf("the snapshot must be cached: %d builds", data.calls)
	}
	if r := get("/../../etc/passwd", tok); r.StatusCode == 200 {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "root:") {
			t.Fatal("path traversal")
		}
	}
}

// fakeProm answers instant and range queries by matching a substring of the expression.
func fakeProm(t *testing.T, instant map[string]string, failing string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if failing != "" && strings.Contains(q, failing) {
			w.WriteHeader(500)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/query_range") {
			start := r.URL.Query().Get("start")
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"namespace":"podinfo-staging"},"values":[[%s,"1.5"]]}]}}`, start)
			return
		}
		for k, v := range instant {
			if strings.Contains(q, k) {
				fmt.Fprintf(w, `{"status":"success","data":{"result":%s}}`, v)
				return
			}
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestSnapshotFromPrometheus(t *testing.T) {
	prom := fakeProm(t, map[string]string{
		"argocd_app_info": `[{"metric":{"name":"zeta","sync_status":"Synced","health_status":"Healthy"},"value":[0,"1"]},
			{"metric":{"name":"podinfo-staging","sync_status":"Synced","health_status":"Degraded"},"value":[0,"1"]},
			{"metric":{"name":"alpha","sync_status":"Synced","health_status":"Healthy"},"value":[0,"1"]}]`,
		"node_thermal_zone_temp":             `[{"metric":{},"value":[0,"43.33"]}]`,
		"node_memory_MemAvailable_bytes":     `[{"metric":{},"value":[0,"73.44"]}]`,
		`rollout_info == 1`:                  `[{"metric":{"exported_namespace":"podinfo-staging","phase":"Abort"},"value":[0,"1"]}]`,
		"histogram_quantile":                 `[{"metric":{"namespace":"podinfo-prod"},"value":[0,"NaN"]}]`,
		"incident_agent_one_tap_enabled":     `[{"metric":{},"value":[0,"1"]}]`,
		"incident_agent_telegram_taps_total": `[{"metric":{"result":"approved"},"value":[0,"2"]}]`,
	}, "ALERTS{")
	b := &Builder{BaseURL: prom.URL, HC: prom.Client(), Now: func() time.Time { return t0 }, NodeName: "pi"}
	s := b.Snapshot(context.Background())
	if len(s.Apps) != 3 || s.Apps[0].Name != "podinfo-staging" || s.Apps[1].Name != "alpha" {
		t.Fatalf("apps must list not-OK first, then by name: %+v", s.Apps)
	}
	if s.Node.TempC == nil || *s.Node.TempC != 43.3 || s.Node.MemPct == nil || *s.Node.MemPct != 73.4 || s.Node.CPUPct != nil {
		t.Fatalf("node %+v", s.Node)
	}
	if len(s.Node.Series["cpu_pct"]) != 73 || s.Node.Series["cpu_pct"][0][1] != 1.5 || s.Node.Series["cpu_pct"][1][1] != nil {
		t.Fatalf("series must have 73 points (6 h, 5 min) with gaps as null: %d", len(s.Node.Series["cpu_pct"]))
	}
	st, prod := s.Envs[0], s.Envs[1]
	if st.RolloutPhase == nil || *st.RolloutPhase != "Degraded" || prod.P95S != nil {
		t.Fatalf("envs %+v %+v", st, prod)
	}
	if s.Alerts != nil {
		t.Fatal("a failed alerts query must be null, not an empty list")
	}
	if len(s.Errors) == 0 || !strings.Contains(strings.Join(s.Errors, "|"), "alerts") {
		t.Fatalf("errors must name the failed part: %v", s.Errors)
	}
	if s.Agent.OneTap == nil || !*s.Agent.OneTap || s.Agent.Taps["approved"] != 2 || s.Agent.Incidents["analysed"] != 0 {
		t.Fatalf("agent %+v", s.Agent)
	}
}

func TestLogsAreTextOnlyBoundedAndNewestFirst(t *testing.T) {
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		long := strings.Repeat("x", 400)
		fmt.Fprintf(w, `{"status":"success","data":{"result":[{"stream":{"namespace":"podinfo-staging"},"values":[["1765458000000000000","level=error old"],["1765458060000000000","level=error \u001b[31mred\u001b[0m <script>x</script> %s"]]}]}}`, long)
	}))
	defer loki.Close()
	b := &Builder{LokiURL: loki.URL, HC: loki.Client(), Now: func() time.Time { return t0 }}
	l := b.logs(context.Background())
	if len(l) != 2 || l[0].Env != "staging" || !strings.Contains(l[1].Line, "old") {
		t.Fatalf("%+v", l)
	}
	if strings.ContainsRune(l[0].Line, 0x1b) || len([]rune(l[0].Line)) > maxLogLine+1 {
		t.Fatalf("control characters or unbounded length: %q", l[0].Line)
	}
}

func TestLogQueryIsAllowListedAndEscaped(t *testing.T) {
	ns := []string{"argocd", "podinfo-prod"}
	for name, q := range map[string]LogQuery{
		"unknown namespace":  {NS: "kube-system", Level: "any", Range: "1h"},
		"selector injection": {NS: `argocd"} or {namespace=~".+`, Level: "any", Range: "1h"},
		"bad level":          {NS: "argocd", Level: "debug", Range: "1h"},
		"bad range":          {NS: "argocd", Level: "any", Range: "30d"},
		"control characters": {NS: "argocd", Level: "any", Range: "1h", Q: "a\nb"},
		"too long":           {NS: "argocd", Level: "any", Range: "1h", Q: strings.Repeat("a", 101)},
	} {
		var bad *BadQuery
		if err := q.validate(ns); !errors.As(err, &bad) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	q := LogQuery{NS: "podinfo-prod", Level: "error", Range: "15m", Q: `x" |~ ".*`}
	if err := q.validate(ns); err != nil {
		t.Fatal(err)
	}
	got := q.logql()
	if !strings.HasPrefix(got, `{namespace="podinfo-prod"} |~ "(?i)`) || !strings.HasSuffix(got, ` |= "x\" |~ \".*"`) {
		t.Fatalf("search text not kept as one literal: %s", got)
	}
}

func TestSSHLinesParse(t *testing.T) {
	for line, want := range map[string]SSHEvent{
		"Accepted publickey for pi from 100.114.166.18 port 53909 ssh2: ED25519 SHA256:x": {Result: "accepted", User: "pi", From: "100.114.166.18", Method: "publickey"},
		"Failed password for invalid user admin from 203.0.113.9 port 4242 ssh2":          {Result: "failed", User: "admin", From: "203.0.113.9", Method: "password"},
		"Failed password for root from 203.0.113.9 port 4243 ssh2":                        {Result: "failed", User: "root", From: "203.0.113.9", Method: "password"},
		"Invalid user oracle from 198.51.100.7 port 5000":                                 {Result: "invalid", User: "oracle", From: "198.51.100.7"},
	} {
		got, ok := parseSSH("t", line)
		want.At = "t"
		if !ok || got != want {
			t.Errorf("%q: got %+v", line, got)
		}
	}
	if _, ok := parseSSH("t", "pam_unix(sshd:session): session opened for user pi"); ok {
		t.Error("session line counted as a login")
	}
}

func TestLocalPreviewOnlyForLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:5000": true, "[::1]:5000": true, "10.42.0.7:5000": false, "100.90.142.25:1": false, "garbage": false} {
		if loopback(addr) != want {
			t.Errorf("%s: want %v", addr, want)
		}
	}
}

func TestCleanLineStripsTerminalSequences(t *testing.T) {
	in := "\x1b[90m2026-12-11T15:28:33Z\x1b[0m \x1b[34mTRC\x1b[0m \x1b[1mtracker.go:101\x1b[0m\x1b[36m >\x1b[0m admission\x07"
	if got := cleanLine(in, 1000); got != "2026-12-11T15:28:33Z TRC tracker.go:101 > admission" {
		t.Fatalf("%q", got)
	}
}

func TestCIKeepsLastGoodRunsWhenGitHubFails(t *testing.T) {
	up := true
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			w.WriteHeader(http.StatusForbidden) // rate limited
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[{"name":"ci","event":"push","status":"completed","conclusion":"success","created_at":"2026-12-11T10:00:00Z","html_url":"https://github.com/a/b/actions/runs/1","head_branch":"main"}]}`)
	}))
	defer gh.Close()
	g := &GitHub{BaseURL: gh.URL, Repos: []string{"a/b"}, HC: gh.Client(), TTL: time.Nanosecond}
	if runs, err := g.Runs(context.Background()); err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	up = false
	time.Sleep(time.Millisecond)
	runs, err := g.Runs(context.Background())
	if err == nil || len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("lost the last good runs on a failed refresh: %v %v", runs, err)
	}
}
