// Package gitrevert computes the revert target from Git history. The model never chooses a digest: the target is the
// digest the environment's values file held before the commit that introduced the running one.
package gitrevert

import (
	"errors"
	"fmt"
	"regexp"
)

type Commit struct {
	SHA    string `json:"sha"`
	Title  string `json:"title"`
	Author string `json:"author"`
	Date   string `json:"date"`
	Tag    string `json:"tag"` // image.tag value at this commit: sha-<8 hex>@sha256:<64 hex>
}

type Target struct {
	Env        string `json:"env"`
	File       string `json:"file"`
	From       string `json:"from"` // running tag@digest (introduced by FromCommit)
	To         string `json:"to"`   // previous tag@digest
	FromCommit Commit `json:"fromCommit"`
	ToCommit   Commit `json:"toCommit"`
	Branch     string `json:"branch"`
	OldLine    string `json:"oldLine"`
	NewLine    string `json:"newLine"`
}

var (
	tagRe  = regexp.MustCompile(`^sha-[0-9a-f]{8}@sha256:[0-9a-f]{64}$`)
	lineRe = regexp.MustCompile(`(?m)^  tag: "(sha-[0-9a-f]{8}@sha256:[0-9a-f]{64})"$`)
)

// FileFor is the values file the agent may ever touch.
func FileFor(env string) (string, error) {
	if env != "staging" && env != "prod" {
		return "", fmt.Errorf("unknown environment %q", env)
	}
	return "apps/podinfo/" + env + "/values.yaml", nil
}

// TagFromFile extracts the single image.tag value from a values file.
func TagFromFile(content string) (string, error) {
	m := lineRe.FindAllStringSubmatch(content, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("expected exactly one image.tag line, found %d", len(m))
	}
	return m[0][1], nil
}

// Compute takes the commit history of the values file, newest first, and returns the revert target: the nearest older
// commit whose tag differs from the newest one.
func Compute(env string, history []Commit) (*Target, error) {
	file, err := FileFor(env)
	if err != nil {
		return nil, err
	}
	if len(history) < 2 {
		return nil, errors.New("not enough history to find a previous digest")
	}
	for _, c := range history {
		if !tagRe.MatchString(c.Tag) {
			return nil, fmt.Errorf("commit %.8s has no valid image tag", c.SHA)
		}
	}
	running := history[0]
	// the commit that introduced the running tag: walk back while the tag is unchanged
	from := running
	i := 0
	for i+1 < len(history) && history[i+1].Tag == running.Tag {
		i++
		from = history[i]
	}
	if i+1 >= len(history) {
		return nil, errors.New("no previous digest in the history window")
	}
	prev := history[i+1]
	return &Target{
		Env: env, File: file, From: running.Tag, To: prev.Tag, FromCommit: from, ToCommit: prev,
		Branch:  fmt.Sprintf("agent/revert-%s-%s", env, running.Tag[4:12]),
		OldLine: fmt.Sprintf("  tag: %q", running.Tag),
		NewLine: fmt.Sprintf("  tag: %q", prev.Tag),
	}, nil
}
