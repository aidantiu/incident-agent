package publish

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/gitrevert"
)

const IssueLabel = "incident"

// GitHub writes the issue and the revert pull request with a GitHub App installation token. The App never approves
// and never merges by itself: a merge happens only through GitHub auto-merge after the owner approved (ADR-0023).
type GitHub struct {
	BaseURL string // https://api.github.com
	Repo    string // aidantiu/platform-gitops
	Token   func(ctx context.Context) (string, error)
	HC      *http.Client
}

type apiError struct {
	Status int
	Msg    string
}

func (e apiError) Error() string { return fmt.Sprintf("github HTTP %d: %s", e.Status, e.Msg) }

func (g *GitHub) do(ctx context.Context, method, path string, in, out any) error {
	return g.doURL(ctx, method, strings.TrimRight(g.BaseURL, "/")+"/repos/"+g.Repo+path, in, out)
}

func (g *GitHub) doURL(ctx context.Context, method, u string, in, out any) error {
	tok, err := g.Token(ctx)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := g.HC
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return apiError{resp.StatusCode, e.Message}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type Ref struct {
	Number int
	URL    string
}

// FindOpenIssue returns the open incident issue carrying the incident key marker, if any (dedupe across restarts).
func (g *GitHub) FindOpenIssue(ctx context.Context, key string) (*Ref, error) {
	var issues []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
		PR      any    `json:"pull_request"`
	}
	if err := g.do(ctx, http.MethodGet, "/issues?state=open&labels="+IssueLabel+"&per_page=100", nil, &issues); err != nil {
		return nil, err
	}
	marker := "<!-- incident-key: " + key + " -->"
	for _, i := range issues {
		if i.PR == nil && strings.Contains(i.Body, marker) {
			return &Ref{i.Number, i.HTMLURL}, nil
		}
	}
	return nil, nil
}

func (g *GitHub) ensureLabel(ctx context.Context) error {
	err := g.do(ctx, http.MethodGet, "/labels/"+IssueLabel, nil, nil)
	var ae apiError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return g.do(ctx, http.MethodPost, "/labels", map[string]string{"name": IssueLabel, "color": "B60205", "description": "Opened by the incident agent"}, nil)
	}
	return err
}

func (g *GitHub) CreateIssue(ctx context.Context, title, body string) (*Ref, error) {
	if err := g.ensureLabel(ctx); err != nil {
		return nil, fmt.Errorf("label: %w", err)
	}
	var out struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := g.do(ctx, http.MethodPost, "/issues", map[string]any{"title": title, "body": body, "labels": []string{IssueLabel}}, &out); err != nil {
		return nil, err
	}
	return &Ref{out.Number, out.HTMLURL}, nil
}

func (g *GitHub) Comment(ctx context.Context, issue int, body string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", issue), map[string]string{"body": body}, nil)
}

// CreateRevertPR opens the pull request that changes exactly one line. It refuses when the running digest on main is no
// longer the one the analysis saw, and reuses an open PR from the same branch.
func (g *GitHub) CreateRevertPR(ctx context.Context, t *gitrevert.Target, title, body string) (*Ref, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.do(ctx, http.MethodGet, "/git/ref/heads/main", nil, &ref); err != nil {
		return nil, fmt.Errorf("main: %w", err)
	}
	var file struct {
		SHA     string `json:"sha"`
		Content string `json:"content"`
	}
	if err := g.do(ctx, http.MethodGet, "/contents/"+t.File+"?ref=main", nil, &file); err != nil {
		return nil, fmt.Errorf("file: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	n := 0
	for i, l := range lines {
		if l == t.OldLine {
			lines[i] = t.NewLine
			n++
		}
	}
	if n != 1 {
		return nil, fmt.Errorf("the running digest on main is no longer %.12s (found the line %d times): not reverting", t.From, n)
	}
	err = g.do(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/" + t.Branch, "sha": ref.Object.SHA}, nil)
	var ae apiError
	if errors.As(err, &ae) && ae.Status == http.StatusUnprocessableEntity { // branch exists: reuse an open PR from it
		var prs []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
		}
		owner, _, _ := strings.Cut(g.Repo, "/")
		if e := g.do(ctx, http.MethodGet, "/pulls?state=open&head="+url.QueryEscape(owner+":"+t.Branch), nil, &prs); e == nil && len(prs) > 0 {
			return &Ref{prs[0].Number, prs[0].HTMLURL}, nil
		}
		return nil, fmt.Errorf("branch %s exists without an open pull request", t.Branch)
	} else if err != nil {
		return nil, fmt.Errorf("branch: %w", err)
	}
	if err := g.do(ctx, http.MethodPut, "/contents/"+t.File, map[string]string{
		"message": fmt.Sprintf("podinfo: revert %s to %s", t.Env, t.To[:12]), "branch": t.Branch, "sha": file.SHA,
		"content": base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n"))),
	}, nil); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := g.do(ctx, http.MethodPost, "/pulls", map[string]string{"title": title, "head": t.Branch, "base": "main", "body": body}, &pr); err != nil {
		return nil, fmt.Errorf("pull request: %w", err)
	}
	return &Ref{pr.Number, pr.HTMLURL}, nil
}

// PR is what the one-tap approval needs to know about a pull request before acting on it.
type PR struct {
	Number    int       `json:"number"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged"`
	Draft     bool      `json:"draft"`
	NodeID    string    `json:"node_id"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	Changed   int       `json:"changed_files"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func (g *GitHub) PullRequest(ctx context.Context, n int) (*PR, error) {
	var pr PR
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/pulls/%d", n), nil, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// Approve submits an approving review. Used with the OWNER's token (agent-pr-guard counts only the owner's review).
func (g *GitHub) Approve(ctx context.Context, n int, body string) error {
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/pulls/%d/reviews", n), map[string]string{"event": "APPROVE", "body": body}, nil)
}

// EnableAutoMerge asks GitHub to squash-merge the pull request once every required check passes. GitHub merges, not
// the agent: if a check fails (agent-pr-guard, verify-digest, ...) nothing is merged.
func (g *GitHub) EnableAutoMerge(ctx context.Context, nodeID string) error {
	q := map[string]any{
		"query":     `mutation($id: ID!) { enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: SQUASH}) { clientMutationId } }`,
		"variables": map[string]string{"id": nodeID},
	}
	var out struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := g.doURL(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/graphql", q, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		return fmt.Errorf("auto-merge: %s", out.Errors[0].Message)
	}
	return nil
}
