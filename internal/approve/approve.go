// Package approve turns a tap on the incident message's Approve button into an approving review by the owner and
// GitHub auto-merge (ADR-0023). Every tap is checked again here, independently of the message that carried the button:
//   - the tap comes from the owner's Telegram account, in the owner's chat;
//   - the pull request is an open, non-draft PR by the agent's GitHub App, from an agent/revert-<env>-<sha8> branch of
//     this repository, into main, changing one file, and younger than MaxAge;
//   - the review is submitted with the OWNER's token (agent-pr-guard requires the owner's approval), and GitHub merges
//     only when every required check passes (agent-pr-guard re-validates the one-line revert shape after the review).
package approve

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/publish"
)

// Metrics is the subset of the metrics registry used here.
type Metrics interface {
	Add(name string, v float64, labels ...string)
}

type Approver struct {
	TG       *publish.Telegram
	App      *publish.GitHub // the agent's App: reads the PR, enables auto-merge
	Owner    *publish.GitHub // the owner's fine-grained token: submits the approving review only
	OwnerID  int64           // Telegram user id allowed to tap
	ChatID   int64           // the chat the buttons live in
	BotLogin string          // ymnwri-incident-agent[bot]
	Repo     string          // aidantiu/platform-gitops
	MaxAge   time.Duration   // older PRs must be approved in GitHub
	Watch    time.Duration   // how long to wait for the merge before saying so
	Poll     time.Duration   // how often to look while watching
	Log      *slog.Logger
	Metrics  Metrics
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration)
}

var branchRe = regexp.MustCompile(`^agent/revert-(staging|prod)-[0-9a-f]{8}$`)

// Buttons is the keyboard attached to an incident message that carries a revert PR.
func Buttons(pr int) [][]publish.Button {
	n := strconv.Itoa(pr)
	return [][]publish.Button{{{Text: "Approve and merge #" + n, Data: "approve:" + n}, {Text: "Ignore", Data: "ignore:" + n}}}
}

func (a *Approver) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Approver) sleep(ctx context.Context, d time.Duration) {
	if a.Sleep != nil {
		a.Sleep(ctx, d)
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (a *Approver) count(result string) {
	if a.Metrics != nil {
		a.Metrics.Add("incident_agent_telegram_taps_total", 1, "result", result)
	}
}

// Run long-polls Telegram until ctx ends. Errors back off; they never stop the agent.
func (a *Approver) Run(ctx context.Context) {
	var offset int64
	backoff := time.Second
	for ctx.Err() == nil {
		ups, err := a.TG.Updates(ctx, offset, 50*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.Log.Warn("telegram polling failed", "error", err.Error())
			a.sleep(ctx, backoff)
			if backoff < 2*time.Minute {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		for _, u := range ups {
			offset = u.UpdateID + 1
			if u.Callback != nil {
				a.Handle(ctx, *u.Callback)
			}
		}
	}
}

// Handle processes one tap. It always answers the callback, so the button never spins forever.
func (a *Approver) Handle(ctx context.Context, cb publish.Callback) {
	if cb.From.ID != a.OwnerID || cb.Message == nil || cb.Message.Chat.ID != a.ChatID {
		a.count("rejected-sender")
		a.Log.Warn("button tap from someone other than the owner, ignored", "from", cb.From.ID)
		_ = a.TG.Answer(ctx, cb.ID, "Not allowed.")
		return
	}
	verb, num, ok := strings.Cut(cb.Data, ":")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n <= 0 || (verb != "approve" && verb != "ignore") {
		a.count("rejected-data")
		_ = a.TG.Answer(ctx, cb.ID, "Unknown button.")
		return
	}
	msg := cb.Message.MessageID
	text := cb.Message.Text
	if verb == "ignore" {
		a.count("ignored")
		_ = a.TG.Answer(ctx, cb.ID, "Ignored. The PR stays open.")
		_ = a.TG.Edit(ctx, msg, text+"\n\nIgnored. The revert PR stays open; approve it in GitHub if you change your mind.", nil)
		return
	}
	pr, err := a.App.PullRequest(ctx, n)
	if err != nil {
		a.count("error")
		a.Log.Error("could not read the pull request", "pr", n, "error", err.Error())
		_ = a.TG.Answer(ctx, cb.ID, "GitHub could not be reached. Try again.")
		return
	}
	if why := a.refuse(pr); why != "" {
		a.count("refused")
		a.Log.Warn("approval refused", "pr", n, "reason", why)
		_ = a.TG.Answer(ctx, cb.ID, "Refused: "+why)
		_ = a.TG.Edit(ctx, msg, text+"\n\nNot approved: "+why+".", nil)
		return
	}
	if err := a.Owner.Approve(ctx, n, "Approved from Telegram (one-tap, ADR-0023)."); err != nil {
		a.count("error")
		a.Log.Error("approving review failed", "pr", n, "error", err.Error())
		_ = a.TG.Answer(ctx, cb.ID, "The approval failed. Approve in GitHub.")
		return
	}
	if err := a.App.EnableAutoMerge(ctx, pr.NodeID); err != nil {
		a.count("approved-no-automerge")
		a.Log.Error("auto-merge could not be enabled", "pr", n, "error", err.Error())
		_ = a.TG.Answer(ctx, cb.ID, "Approved, but auto-merge failed. Merge in GitHub.")
		_ = a.TG.Edit(ctx, msg, text+"\n\nApproved by you. Auto-merge could not be enabled: merge it in GitHub.", nil)
		return
	}
	a.count("approved")
	a.Log.Info("approved from Telegram, auto-merge enabled", "pr", n)
	_ = a.TG.Answer(ctx, cb.ID, "Approved. Merging when the checks pass.")
	_ = a.TG.Edit(ctx, msg, text+"\n\nApproved by you at "+a.now().UTC().Format("15:04")+" UTC. Merging when the checks pass.", nil)
	go a.watch(context.WithoutCancel(ctx), n, msg, text)
}

func (a *Approver) refuse(pr *publish.PR) string {
	switch {
	case pr.Merged:
		return fmt.Sprintf("PR #%d is already merged", pr.Number)
	case pr.State != "open":
		return fmt.Sprintf("PR #%d is closed", pr.Number)
	case pr.Draft:
		return "the PR is a draft"
	case pr.User.Login != a.BotLogin:
		return "the PR was not opened by the incident agent"
	case pr.Head.Repo.FullName != a.Repo || pr.Base.Ref != "main":
		return "the PR does not go from this repository into main"
	case !branchRe.MatchString(pr.Head.Ref):
		return "the branch is not an agent revert branch"
	case pr.Changed != 1:
		return "the PR changes more than one file"
	case a.MaxAge > 0 && a.now().Sub(pr.CreatedAt) > a.MaxAge:
		return "the PR is older than " + a.MaxAge.String() + ": approve it in GitHub after checking it still applies"
	}
	return ""
}

// watch tells the owner how it ended: merged, closed, or still waiting after Watch.
func (a *Approver) watch(ctx context.Context, n, msg int, text string) {
	deadline := a.now().Add(a.Watch)
	for a.now().Before(deadline) {
		a.sleep(ctx, a.Poll)
		pr, err := a.App.PullRequest(ctx, n)
		if err != nil {
			continue
		}
		if pr.Merged {
			a.count("merged")
			_ = a.TG.Edit(ctx, msg, text+"\n\nMerged at "+a.now().UTC().Format("15:04")+" UTC. Argo CD applies it next.", nil)
			return
		}
		if pr.State != "open" {
			_ = a.TG.Edit(ctx, msg, text+"\n\nThe PR was closed without merging.", nil)
			return
		}
	}
	a.count("merge-timeout")
	_ = a.TG.Edit(ctx, msg, text+"\n\nApproved, but not merged after "+a.Watch.String()+": a required check is failing or still running. Look at the PR.", nil)
}
