// Package publish is where an incident leaves the agent: an issue, an optional revert PR and a Telegram message.
// Wave B ships the dry-run publisher; the GitHub and Telegram writers arrive with wave D.
package publish

import (
	"context"
	"encoding/json"
	"io"

	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

type Output struct {
	Key          string            `json:"key"`
	IssueTitle   string            `json:"issueTitle"`
	IssueBody    string            `json:"issueBody"`
	Revert       *gitrevert.Target `json:"revert,omitempty"`
	RevertTitle  string            `json:"revertTitle,omitempty"`
	RevertBody   string            `json:"revertBody,omitempty"`
	TelegramText string            `json:"telegramText"`
}

type Publisher interface {
	Publish(ctx context.Context, o Output) error
}

// DryRun prints what would be created and writes nothing anywhere else.
type DryRun struct{ W io.Writer }

func (d DryRun) Publish(_ context.Context, o Output) error {
	enc := json.NewEncoder(d.W)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"dry_run": true, "output": o})
}
