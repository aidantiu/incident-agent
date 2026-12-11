package publish

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// Live creates the issue, the revert PR and the Telegram message, in this order: Telegram last, so it can say whether a
// PR exists. Failures are reported in the Telegram message and as errors, never silently.
type Live struct {
	GH *GitHub
	TG *Telegram // nil: no Telegram message
	// Buttons, when set, adds Approve and Ignore buttons to the message of an incident with a revert PR (ADR-0023).
	Buttons func(pr int) [][]Button
	Log     *slog.Logger
	Done    func(result string) // optional metrics hook: created, existing, failed
}

func (l Live) done(r string) {
	if l.Done != nil {
		l.Done(r)
	}
}

func (l Live) Publish(ctx context.Context, o Output) error {
	if ex, err := l.GH.FindOpenIssue(ctx, o.Key); err != nil {
		l.done("failed")
		l.telegram(ctx, "<b>Incident agent</b>: could not reach GitHub to create the incident issue for "+o.Key+". The alert itself was sent separately.")
		return fmt.Errorf("find open issue: %w", err)
	} else if ex != nil {
		l.Log.Info("incident already has an open issue, not creating another", "key", o.Key, "issue", ex.Number)
		l.done("existing")
		return nil
	}
	issue, err := l.GH.CreateIssue(ctx, o.IssueTitle, o.IssueBody)
	if err != nil {
		l.done("failed")
		l.telegram(ctx, "<b>Incident agent</b>: the incident issue for "+o.Key+" could not be created (GitHub error). The alert itself was sent separately.")
		return fmt.Errorf("create issue: %w", err)
	}
	var pr *Ref
	var prErr error
	if o.Revert != nil {
		pr, prErr = l.GH.CreateRevertPR(ctx, o.Revert, o.RevertTitle, strings.ReplaceAll(o.RevertBody, "{ISSUE}", fmt.Sprintf("#%d", issue.Number)))
		note := ""
		if prErr != nil {
			note = "The revert pull request could not be created: " + prErr.Error()
		} else {
			note = fmt.Sprintf("Revert pull request: #%d (%s). It needs your approval; the incident agent never merges on its own.", pr.Number, pr.URL)
			if l.Buttons != nil && l.TG != nil {
				note += " You can also approve it with the button in the Telegram message: GitHub then merges it once every required check passes."
			}
		}
		if err := l.GH.Comment(ctx, issue.Number, note); err != nil {
			l.Log.Warn("could not comment on the issue", "error", err.Error())
		}
	}
	text := strings.ReplaceAll(o.TelegramText, "{ISSUE_URL}", issue.URL)
	switch {
	case o.Revert == nil:
	case prErr != nil:
		text = strings.ReplaceAll(text, "Revert PR: {PR_URL}", "Revert PR: not created (see the issue)")
	default:
		text = strings.ReplaceAll(text, "{PR_URL}", pr.URL)
	}
	if pr != nil && prErr == nil && l.Buttons != nil && l.TG != nil {
		if _, err := l.TG.SendButtons(ctx, text, l.Buttons(pr.Number)); err != nil {
			l.Log.Error("telegram message failed", "error", err.Error())
		}
	} else {
		l.telegram(ctx, text)
	}
	if prErr != nil {
		l.done("failed")
		return fmt.Errorf("revert pr: %w", prErr)
	}
	l.done("created")
	return nil
}

func (l Live) telegram(ctx context.Context, text string) {
	if l.TG == nil {
		return
	}
	if err := l.TG.Send(ctx, text); err != nil {
		l.Log.Error("telegram message failed", "error", err.Error())
	}
}
