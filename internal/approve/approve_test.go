package approve

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidantiu/incident-agent/internal/publish"
)

const (
	owner   = int64(4242)
	repo    = "aidantiu/platform-gitops"
	botName = "ymnwri-incident-agent[bot]"
)

// now is the fixed start of every test clock; each Approver advances its own copy.
var now = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

type fake struct {
	mu       sync.Mutex
	pr       publish.PR
	mergedAt int // PullRequest calls after which the PR reports merged (0: never)
	prReads  int
	reviews  []string // Authorization header of each review call
	automrg  []string // Authorization header of each GraphQL call
	tg       []string // Telegram method + text
	answers  []string
}

func (f *fake) github(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/7"):
		f.prReads++
		pr := f.pr
		if f.mergedAt > 0 && f.prReads > f.mergedAt {
			pr.Merged, pr.State = true, "closed"
		}
		_ = json.NewEncoder(w).Encode(pr)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls/7/reviews"):
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"APPROVE"`) {
			w.WriteHeader(422)
			return
		}
		f.reviews = append(f.reviews, r.Header.Get("Authorization"))
		w.Write([]byte(`{}`))
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "enablePullRequestAutoMerge") || !strings.Contains(string(b), f.pr.NodeID) {
			w.Write([]byte(`{"errors":[{"message":"bad mutation"}]}`))
			return
		}
		f.automrg = append(f.automrg, r.Header.Get("Authorization"))
		w.Write([]byte(`{"data":{}}`))
	default:
		w.WriteHeader(404)
	}
}

func (f *fake) telegram(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	m := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	switch m {
	case "answerCallbackQuery":
		f.answers = append(f.answers, r.Form.Get("text"))
	default:
		f.tg = append(f.tg, m+": "+r.Form.Get("text"))
	}
	w.Write([]byte(`{"ok":true,"result":true}`))
}

func goodPR() publish.PR {
	var pr publish.PR
	pr.Number, pr.State, pr.NodeID, pr.Changed, pr.CreatedAt = 7, "open", "PR_node7", 1, now.Add(-10*time.Minute)
	pr.User.Login, pr.Base.Ref, pr.Head.Ref, pr.Head.Repo.FullName = botName, "main", "agent/revert-staging-a6b5a238", repo
	return pr
}

func setup(t *testing.T, pr publish.PR) (*Approver, *fake) {
	t.Helper()
	f := &fake{pr: pr}
	gh := httptest.NewServer(http.HandlerFunc(f.github))
	tg := httptest.NewServer(http.HandlerFunc(f.telegram))
	t.Cleanup(gh.Close)
	t.Cleanup(tg.Close)
	tok := func(s string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, nil }
	}
	a := &Approver{
		TG:      &publish.Telegram{BaseURL: tg.URL, Token: "bot", ChatID: "4242"},
		App:     &publish.GitHub{BaseURL: gh.URL, Repo: repo, Token: tok("app-token")},
		Owner:   &publish.GitHub{BaseURL: gh.URL, Repo: repo, Token: tok("owner-token")},
		OwnerID: owner, ChatID: owner, BotLogin: botName, Repo: repo, MaxAge: 6 * time.Hour,
		Watch: time.Minute, Poll: time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	var cmu sync.Mutex
	clock := now
	a.Now = func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	a.Sleep = func(context.Context, time.Duration) { cmu.Lock(); clock = clock.Add(time.Second); cmu.Unlock() }
	return a, f
}

func tap(from, chat int64, data string) publish.Callback {
	var cb publish.Callback
	cb.ID, cb.Data = "cb1", data
	cb.From.ID = from
	cb.Message = &struct {
		MessageID int    `json:"message_id"`
		Text      string `json:"text"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	}{MessageID: 99, Text: "Incident staging: rollout"}
	cb.Message.Chat.ID = chat
	return cb
}

func TestOnlyTheOwnerInTheOwnersChatCanApprove(t *testing.T) {
	for name, cb := range map[string]publish.Callback{
		"stranger":      tap(1, owner, "approve:7"),
		"owner, group":  tap(owner, -100, "approve:7"),
		"no message":    {ID: "x", Data: "approve:7"},
		"bad data":      tap(owner, owner, "merge:7"),
		"bad number":    tap(owner, owner, "approve:abc"),
		"zero":          tap(owner, owner, "approve:0"),
		"injected data": tap(owner, owner, "approve:7;rm"),
	} {
		a, f := setup(t, goodPR())
		if name == "no message" {
			cb.From.ID = owner
		}
		a.Handle(context.Background(), cb)
		if len(f.reviews) != 0 || len(f.automrg) != 0 || f.prReads != 0 {
			t.Errorf("%s: GitHub was called: reviews %d automerge %d reads %d", name, len(f.reviews), len(f.automrg), f.prReads)
		}
		if len(f.answers) != 1 {
			t.Errorf("%s: the tap must always be answered: %v", name, f.answers)
		}
	}
}

func TestApproveUsesTheOwnerTokenForTheReviewAndTheAppForAutoMerge(t *testing.T) {
	pr := goodPR()
	a, f := setup(t, pr)
	f.mergedAt = 3
	a.Handle(context.Background(), tap(owner, owner, "approve:7"))
	time.Sleep(50 * time.Millisecond) // the merge watcher runs in a goroutine with the fake clock
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reviews) != 1 || f.reviews[0] != "Bearer owner-token" {
		t.Fatalf("review must be submitted once with the owner's token: %v", f.reviews)
	}
	if len(f.automrg) != 1 || f.automrg[0] != "Bearer app-token" {
		t.Fatalf("auto-merge must be enabled once with the App token: %v", f.automrg)
	}
	all := strings.Join(f.tg, "\n")
	if !strings.Contains(all, "Approved by you") || !strings.Contains(all, "Merged at") {
		t.Fatalf("the message must say approved, then merged: %s", all)
	}
}

func TestRefusals(t *testing.T) {
	cases := map[string]func(*publish.PR){
		"merged":      func(p *publish.PR) { p.Merged = true },
		"closed":      func(p *publish.PR) { p.State = "closed" },
		"draft":       func(p *publish.PR) { p.Draft = true },
		"human PR":    func(p *publish.PR) { p.User.Login = "aidantiu" },
		"fork":        func(p *publish.PR) { p.Head.Repo.FullName = "evil/platform-gitops" },
		"not to main": func(p *publish.PR) { p.Base.Ref = "dev" },
		"branch":      func(p *publish.PR) { p.Head.Ref = "agent/anything" },
		"two files":   func(p *publish.PR) { p.Changed = 2 },
		"too old":     func(p *publish.PR) { p.CreatedAt = now.Add(-7 * time.Hour) },
	}
	for name, mod := range cases {
		pr := goodPR()
		mod(&pr)
		a, f := setup(t, pr)
		a.Handle(context.Background(), tap(owner, owner, "approve:7"))
		if len(f.reviews) != 0 || len(f.automrg) != 0 {
			t.Errorf("%s: approved anyway", name)
		}
		if len(f.answers) != 1 || !strings.HasPrefix(f.answers[0], "Refused") {
			t.Errorf("%s: answer %v", name, f.answers)
		}
	}
}

func TestIgnoreWritesNothingToGitHub(t *testing.T) {
	a, f := setup(t, goodPR())
	a.Handle(context.Background(), tap(owner, owner, "ignore:7"))
	if f.prReads != 0 || len(f.reviews) != 0 || len(f.automrg) != 0 {
		t.Fatal("ignore must not touch GitHub")
	}
	if len(f.tg) != 1 || !strings.Contains(f.tg[0], "Ignored") {
		t.Fatalf("%v", f.tg)
	}
}

func TestMergeTimeoutIsReported(t *testing.T) {
	a, f := setup(t, goodPR())
	a.watch(context.Background(), 7, 99, "x")
	if len(f.tg) != 1 || !strings.Contains(f.tg[0], "not merged after") {
		t.Fatalf("%v", f.tg)
	}
}

// The poll loop hands each tap to Handle once and acknowledges it by moving the offset.
func TestRunAdvancesTheOffset(t *testing.T) {
	var offsets []string
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			offsets = append(offsets, r.Form.Get("offset"))
			if r.Form.Get("allowed_updates") != `["callback_query"]` {
				t.Errorf("only callbacks may be requested: %s", r.Form.Get("allowed_updates"))
			}
			calls++
			if calls == 1 {
				w.Write([]byte(`{"ok":true,"result":[{"update_id":10,"callback_query":{"id":"c","from":{"id":1},"data":"approve:7","message":{"message_id":1,"chat":{"id":1}}}}]}`))
				return
			}
			cancel()
			w.Write([]byte(`{"ok":true,"result":[]}`))
		default:
			w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer tg.Close()
	a, _ := setup(t, goodPR())
	a.TG = &publish.Telegram{BaseURL: tg.URL, Token: "bot", ChatID: "4242"}
	a.Run(ctx)
	if len(offsets) < 2 || offsets[0] != "0" || offsets[1] != "11" {
		t.Fatalf("offsets %v", offsets)
	}
}
