package publish

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

const (
	tagNew = "sha-bbbbbbbb@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tagOld = "sha-aaaaaaaa@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// fakeGitHub is a small stateful GitHub: labels, issues, refs, one file, pull requests, comments.
type fakeGitHub struct {
	mu         sync.Mutex
	t          *testing.T
	file       string // values.yaml content on main
	labels     map[string]bool
	issues     []map[string]any
	refs       map[string]bool
	prs        []map[string]any
	comments   []string
	commits    []map[string]string
	failIssues bool
}

func newFake(t *testing.T, tag string) *fakeGitHub {
	return &fakeGitHub{t: t, file: "image:\n  repository: x\n  tag: \"" + tag + "\"\n  pullPolicy: IfNotPresent\n", labels: map[string]bool{}, refs: map[string]bool{}}
}

func (f *fakeGitHub) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer ghs_test" {
		f.t.Errorf("auth %q", r.Header.Get("Authorization"))
	}
	var in map[string]any
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
	}
	p := strings.TrimPrefix(r.URL.Path, "/repos/aidantiu/platform-gitops")
	out := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == "GET" && strings.HasPrefix(p, "/labels/"):
		if f.labels[strings.TrimPrefix(p, "/labels/")] {
			out(200, map[string]string{})
		} else {
			out(404, map[string]string{"message": "Not Found"})
		}
	case r.Method == "POST" && p == "/labels":
		f.labels[in["name"].(string)] = true
		out(201, in)
	case r.Method == "GET" && p == "/issues":
		out(200, f.issues)
	case r.Method == "POST" && p == "/issues":
		if f.failIssues {
			out(500, map[string]string{"message": "boom"})
			return
		}
		n := len(f.issues) + 1
		f.issues = append(f.issues, map[string]any{"number": n, "html_url": "https://github.com/x/issues/" + itoa(n), "body": in["body"], "title": in["title"], "labels": in["labels"]})
		out(201, f.issues[n-1])
	case r.Method == "POST" && strings.HasSuffix(p, "/comments"):
		f.comments = append(f.comments, in["body"].(string))
		out(201, map[string]string{})
	case r.Method == "GET" && p == "/git/ref/heads/main":
		out(200, map[string]any{"object": map[string]string{"sha": "mainsha"}})
	case r.Method == "GET" && strings.HasPrefix(p, "/contents/"):
		out(200, map[string]string{"sha": "blobsha", "content": base64.StdEncoding.EncodeToString([]byte(f.file))})
	case r.Method == "POST" && p == "/git/refs":
		ref := in["ref"].(string)
		if f.refs[ref] {
			out(422, map[string]string{"message": "Reference already exists"})
			return
		}
		f.refs[ref] = true
		out(201, map[string]string{})
	case r.Method == "PUT" && strings.HasPrefix(p, "/contents/"):
		c, _ := base64.StdEncoding.DecodeString(in["content"].(string))
		f.commits = append(f.commits, map[string]string{"branch": in["branch"].(string), "content": string(c), "sha": in["sha"].(string), "message": in["message"].(string)})
		out(200, map[string]any{})
	case r.Method == "POST" && p == "/pulls":
		n := len(f.prs) + 1
		f.prs = append(f.prs, map[string]any{"number": n, "html_url": "https://github.com/x/pull/" + itoa(n), "head": in["head"], "base": in["base"], "body": in["body"], "title": in["title"]})
		out(201, f.prs[n-1])
	case r.Method == "GET" && p == "/pulls":
		var open []map[string]any
		for _, pr := range f.prs {
			if strings.HasSuffix(r.URL.Query().Get("head"), ":"+pr["head"].(string)) {
				open = append(open, pr)
			}
		}
		out(200, open)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL.String())
		out(404, map[string]string{"message": "unexpected"})
	}
}

func itoa(i int) string {
	return strings.TrimSpace(strings.Replace(string(rune('0'+i)), "\x00", "", -1))
}

func target() *gitrevert.Target {
	return &gitrevert.Target{Env: "staging", File: "apps/podinfo/staging/values.yaml", From: tagNew, To: tagOld, Branch: "agent/revert-staging-bbbbbbbb",
		OldLine: "  tag: \"" + tagNew + "\"", NewLine: "  tag: \"" + tagOld + "\""}
}

func gh(f *fakeGitHub) (*GitHub, func()) {
	s := httptest.NewServer(http.HandlerFunc(f.handler))
	return &GitHub{BaseURL: s.URL, Repo: "aidantiu/platform-gitops", HC: s.Client(), Token: func(context.Context) (string, error) { return "ghs_test", nil }}, s.Close
}

func TestRevertPRChangesExactlyOneLine(t *testing.T) {
	f := newFake(t, tagNew)
	g, stop := gh(f)
	defer stop()
	pr, err := g.CreateRevertPR(context.Background(), target(), "title", "body")
	if err != nil || pr.Number != 1 {
		t.Fatalf("%v %+v", err, pr)
	}
	if len(f.commits) != 1 || f.commits[0]["branch"] != "agent/revert-staging-bbbbbbbb" || f.commits[0]["sha"] != "blobsha" {
		t.Fatalf("%+v", f.commits)
	}
	want := strings.Replace(f.file, tagNew, tagOld, 1)
	if f.commits[0]["content"] != want {
		t.Fatalf("content:\n%s\nwant:\n%s", f.commits[0]["content"], want)
	}
	if f.prs[0]["base"] != "main" || f.prs[0]["head"] != "agent/revert-staging-bbbbbbbb" {
		t.Fatalf("%+v", f.prs[0])
	}
}

func TestRevertRefusedWhenTheRunningDigestMoved(t *testing.T) {
	f := newFake(t, "sha-cccccccc@sha256:"+strings.Repeat("c", 64)) // someone already changed it
	g, stop := gh(f)
	defer stop()
	if _, err := g.CreateRevertPR(context.Background(), target(), "t", "b"); err == nil || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("%v", err)
	}
	if len(f.refs) != 0 || len(f.commits) != 0 {
		t.Fatal("nothing may be written when the digest moved")
	}
}

func TestRevertReusesAnOpenPR(t *testing.T) {
	f := newFake(t, tagNew)
	g, stop := gh(f)
	defer stop()
	a, _ := g.CreateRevertPR(context.Background(), target(), "t", "b")
	b, err := g.CreateRevertPR(context.Background(), target(), "t", "b")
	if err != nil || b.Number != a.Number || len(f.prs) != 1 || len(f.commits) != 1 {
		t.Fatalf("%v %+v prs=%d commits=%d", err, b, len(f.prs), len(f.commits))
	}
}

func TestLiveCreatesIssuePRCommentAndTelegramInOrder(t *testing.T) {
	f := newFake(t, tagNew)
	g, stop := gh(f)
	defer stop()
	var sent []string
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botSECRET/sendMessage" {
			t.Errorf("path %s", r.URL.Path)
		}
		r.ParseForm()
		if r.Form.Get("parse_mode") != "HTML" || r.Form.Get("chat_id") != "42" || r.Form.Get("disable_web_page_preview") != "true" {
			t.Errorf("form %v", r.Form)
		}
		sent = append(sent, r.Form.Get("text"))
	}))
	defer tg.Close()
	l := Live{GH: g, TG: &Telegram{BaseURL: tg.URL, Token: "SECRET", ChatID: "42", HC: tg.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	o := Output{Key: "staging/rollout", IssueTitle: "Incident", IssueBody: "body\n<!-- incident-key: staging/rollout -->\n", Revert: target(), RevertTitle: "rt",
		RevertBody: "Closes {ISSUE}.", TelegramText: "Issue: {ISSUE_URL}\nRevert PR: {PR_URL}\n"}
	if err := l.Publish(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if f.prs[0]["body"] != "Closes #1." || len(f.comments) != 1 || !strings.Contains(f.comments[0], "#1") || !f.labels["incident"] {
		t.Fatalf("%+v %v", f.prs, f.comments)
	}
	if len(sent) != 1 || sent[0] != "Issue: https://github.com/x/issues/1\nRevert PR: https://github.com/x/pull/1\n" {
		t.Fatalf("telegram: %q", sent)
	}
	// the same incident again: an open issue with the key exists, nothing new is created (dedupe survives a restart)
	if err := l.Publish(context.Background(), o); err != nil || len(f.issues) != 1 || len(f.prs) != 1 || len(sent) != 1 {
		t.Fatalf("second publish: %v issues=%d prs=%d sent=%d", err, len(f.issues), len(f.prs), len(sent))
	}
}

func TestLiveReportsGitHubFailureInTelegram(t *testing.T) {
	f := newFake(t, tagNew)
	f.failIssues = true
	g, stop := gh(f)
	defer stop()
	var sent []string
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.ParseForm(); sent = append(sent, r.Form.Get("text")) }))
	defer tg.Close()
	l := Live{GH: g, TG: &Telegram{BaseURL: tg.URL, Token: "S", ChatID: "1", HC: tg.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := l.Publish(context.Background(), Output{Key: "prod/slo", IssueTitle: "t", IssueBody: "b", TelegramText: "x"})
	if err == nil || len(sent) != 1 || !strings.Contains(sent[0], "could not be created") || len(f.prs) != 0 {
		t.Fatalf("%v %q", err, sent)
	}
}

func TestLiveRevertFailureIsSaidNotHidden(t *testing.T) {
	f := newFake(t, "sha-cccccccc@sha256:"+strings.Repeat("c", 64))
	g, stop := gh(f)
	defer stop()
	var sent []string
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.ParseForm(); sent = append(sent, r.Form.Get("text")) }))
	defer tg.Close()
	l := Live{GH: g, TG: &Telegram{BaseURL: tg.URL, Token: "S", ChatID: "1", HC: tg.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := l.Publish(context.Background(), Output{Key: "staging/rollout", IssueTitle: "t", IssueBody: "b", Revert: target(), RevertTitle: "r", RevertBody: "b", TelegramText: "Issue: {ISSUE_URL}\nRevert PR: {PR_URL}\n"})
	if err == nil || len(f.issues) != 1 || len(sent) != 1 || !strings.Contains(sent[0], "Revert PR: not created") || !strings.Contains(f.comments[0], "could not be created") {
		t.Fatalf("%v sent=%q comments=%v", err, sent, f.comments)
	}
}

func TestTelegramErrorsNeverContainTheToken(t *testing.T) {
	tg := &Telegram{BaseURL: "http://127.0.0.1:1", Token: "123456:SECRET-TOKEN", ChatID: "1"}
	err := tg.Send(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") {
		t.Fatalf("%v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer srv.Close()
	err = (&Telegram{BaseURL: srv.URL, Token: "SECRET-TOKEN", ChatID: "1", HC: srv.Client()}).Send(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("%v", err)
	}
}

// One-tap approval (ADR-0023): the message of an incident with a revert PR carries Approve and Ignore buttons for
// exactly that PR; a message without a PR carries none.
func TestLiveAddsButtonsOnlyWhenARevertPRExists(t *testing.T) {
	for _, withPR := range []bool{true, false} {
		f := newFake(t, tagNew)
		g, stop := gh(f)
		var markups []string
		tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			markups = append(markups, r.Form.Get("reply_markup"))
			w.Write([]byte(`{"ok":true,"result":{"message_id":5}}`))
		}))
		l := Live{GH: g, TG: &Telegram{BaseURL: tg.URL, Token: "SECRET", ChatID: "42", HC: tg.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Buttons: func(pr int) [][]Button { return [][]Button{{{Text: "Approve", Data: "approve:" + itoa(pr)}}} }}
		o := Output{Key: "staging/rollout", IssueTitle: "Incident", IssueBody: "body\n<!-- incident-key: staging/rollout -->\n", RevertTitle: "rt",
			RevertBody: "Closes {ISSUE}.", TelegramText: "Issue: {ISSUE_URL}\n"}
		if withPR {
			o.Revert = target()
		}
		if err := l.Publish(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		stop()
		tg.Close()
		if len(markups) != 1 {
			t.Fatalf("withPR=%v: %d messages", withPR, len(markups))
		}
		if withPR != strings.Contains(markups[0], `"callback_data":"approve:1"`) {
			t.Fatalf("withPR=%v: markup %q", withPR, markups[0])
		}
		if withPR && (len(f.comments) != 1 || !strings.Contains(f.comments[0], "button in the Telegram message")) {
			t.Fatalf("the issue comment must mention the button: %v", f.comments)
		}
	}
}
