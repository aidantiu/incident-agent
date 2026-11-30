package collect

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

// Git reads the history of an environment's values file through the GitHub REST API (read only).
type Git struct {
	BaseURL string // https://api.github.com
	Repo    string // aidantiu/platform-gitops
	Token   func(ctx context.Context) (string, error)
	HC      *http.Client
	Commits int // history window, 5
}

type ghCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string                      `json:"message"`
		Author  struct{ Name, Date string } `json:"author"`
	} `json:"commit"`
}

// Collect returns E6 and the commit history (newest first) that gitrevert.Compute needs.
func (g *Git) Collect(ctx context.Context, t evidence.Trigger) (evidence.Item, []gitrevert.Commit, error) {
	file, err := gitrevert.FileFor(t.Env)
	if err != nil {
		return evidence.Item{}, nil, err
	}
	tok, err := g.Token(ctx)
	if err != nil {
		return evidence.Item{}, nil, fmt.Errorf("token: %w", err)
	}
	hdr := map[string]string{"Authorization": "Bearer " + tok, "Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
	n := g.Commits
	if n == 0 {
		n = 5
	}
	base := strings.TrimRight(g.BaseURL, "/") + "/repos/" + g.Repo
	var cs []ghCommit
	if err := getJSON(ctx, g.HC, fmt.Sprintf("%s/commits?path=%s&sha=main&per_page=%d", base, url.QueryEscape(file), n), hdr, &cs); err != nil {
		return evidence.Item{}, nil, err
	}
	var hist []gitrevert.Commit
	var sb strings.Builder
	for _, c := range cs {
		var f struct {
			Content string `json:"content"`
		}
		if err := getJSON(ctx, g.HC, fmt.Sprintf("%s/contents/%s?ref=%s", base, file, c.SHA), hdr, &f); err != nil {
			return evidence.Item{}, nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
		if err != nil {
			return evidence.Item{}, nil, err
		}
		tag, err := gitrevert.TagFromFile(string(raw))
		if err != nil {
			return evidence.Item{}, nil, fmt.Errorf("commit %.8s: %w", c.SHA, err)
		}
		title := strings.SplitN(c.Commit.Message, "\n", 2)[0]
		hist = append(hist, gitrevert.Commit{SHA: c.SHA, Title: title, Author: c.Commit.Author.Name, Date: c.Commit.Author.Date, Tag: tag})
		fmt.Fprintf(&sb, "%.8s %s %s: %q -> %s\n", c.SHA, c.Commit.Author.Date, c.Commit.Author.Name, cut(title, 100), tag)
	}
	return evidence.Item{N: evidence.ItemGit, Source: "github", Trusted: true, Title: "Last commits of " + file, Text: sb.String()}, hist, nil
}
