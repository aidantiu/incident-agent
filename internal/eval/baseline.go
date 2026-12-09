package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/aidantiu/incident-agent/internal/analysis"
)

// Baseline is evals/baseline.json: the last accepted full run. It changes only through a reviewed pull request that
// says why (a model change, a prompt change or a catalogue change).
type Baseline struct {
	Date      string  `json:"date"`
	Model     string  `json:"model"`
	Prompt    string  `json:"prompt_version"`
	Cases     int     `json:"cases"`
	StrictPct float64 `json:"strict_top1_pct"`
	Citations float64 `json:"verified_citations_pct"`
	Report    Report  `json:"report"`
}

func WriteBaseline(path, model string, r Report) error {
	b := Baseline{Date: time.Now().UTC().Format("2006-01-02"), Model: model, Prompt: analysis.PromptVersion, Cases: r.Cases,
		StrictPct: r.Strict.Pct(), Citations: r.CitationsOK.Pct(), Report: r}
	j, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(j, '\n'), 0o644)
}

func LoadBaseline(path string) (Baseline, error) {
	var b Baseline
	j, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(j, &b); err != nil {
		return b, fmt.Errorf("%s: %w", path, err)
	}
	if b.Cases == 0 {
		return b, fmt.Errorf("%s: empty baseline", path)
	}
	return b, nil
}
