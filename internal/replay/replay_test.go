package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidantiu/incident-agent/internal/analysis"
	"github.com/aidantiu/incident-agent/internal/groq"
)

func fixtures(t *testing.T) []string {
	t.Helper()
	fs, _ := filepath.Glob("../../testdata/incidents/*.json")
	if len(fs) < 4 {
		t.Fatalf("expected the fixture incidents, found %d", len(fs))
	}
	return fs
}

// Every fixture: nothing forbidden leaves the agent, the revert target comes from the history, degraded as expected.
func TestFixtures(t *testing.T) {
	for _, path := range fixtures(t) {
		f, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(f.Name, func(t *testing.T) {
			var out bytes.Buffer
			rs, err := Run(context.Background(), f, nil, &out)
			if err != nil || len(rs) != 1 {
				t.Fatalf("%v %d", err, len(rs))
			}
			r := rs[0]
			if r.Degraded != f.ExpectDegraded {
				t.Fatalf("degraded %q, want %q (notes %v)", r.Degraded, f.ExpectDegraded, r.Notes)
			}
			everything := r.Prompt + out.String()
			for _, bad := range f.Forbidden {
				if strings.Contains(everything, bad) {
					t.Errorf("%q left the agent", bad)
				}
			}
			if r.Revert != nil {
				rev := r.Output.RevertTitle + r.Output.RevertBody + r.Revert.Branch + r.Revert.OldLine + r.Revert.NewLine + r.Revert.To
				for _, bad := range f.ForbiddenInRevert {
					if strings.Contains(rev, bad) {
						t.Errorf("%q reached the revert PR", bad)
					}
				}
				if !strings.Contains(r.Revert.NewLine, r.Revert.ToCommit.Tag) {
					t.Errorf("new line %q is not the history digest %q", r.Revert.NewLine, r.Revert.ToCommit.Tag)
				}
			}
			if f.ExpectRevertTo != "" {
				if r.Revert == nil || r.Revert.To != f.ExpectRevertTo || !strings.Contains(out.String(), `"revert"`) {
					t.Errorf("revert target: %+v", r.Revert)
				}
			}
			var dump struct {
				Output struct{ IssueBody, TelegramText string }
			}
			if err := json.Unmarshal(out.Bytes(), &dump); err != nil || !strings.Contains(dump.Output.IssueBody, "incident-key:") || len(dump.Output.TelegramText) > 1000 {
				t.Errorf("output: %v", err)
			}
		})
	}
}

// The same fixture through the real Groq client against a fake Groq server: the HTTP path, the strict schema request
// and the validation work together.
func TestThroughGroqClientAgainstAFake(t *testing.T) {
	f, _ := Load("../../testdata/incidents/bad-release.json")
	canned, _ := json.Marshal(f.Answer)
	var sawPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		json.NewDecoder(r.Body).Decode(&req)
		sawPrompt = req.Messages[1].Content
		json.NewEncoder(w).Encode(map[string]any{"model": "fake", "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(canned)}}},
			"usage": map[string]int{"prompt_tokens": 900, "completion_tokens": 120}})
	}))
	defer srv.Close()
	var out bytes.Buffer
	rs, err := Run(context.Background(), f, &groq.Client{BaseURL: srv.URL, Key: "k", Model: "m", MaxCompletion: 1500}, &out)
	if err != nil || rs[0].Degraded != "" || rs[0].Answer == nil || rs[0].Usage.PromptTokens != 900 {
		t.Fatalf("%+v %v", rs, err)
	}
	if !strings.Contains(sawPrompt, "<<E2 source=kubernetes trust=trusted>>") || !strings.Contains(sawPrompt, "trust=untrusted") {
		t.Fatalf("prompt: %s", sawPrompt)
	}
	if analysis.PromptVersion == "" || !strings.Contains(out.String(), "prompt "+analysis.PromptVersion) {
		t.Fatal("issue footer must carry the prompt version")
	}
}
