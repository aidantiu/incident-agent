package analysis

import (
	"strings"
	"testing"

	"github.com/aidantiu/incident-agent/internal/evidence"
)

func bundle() evidence.Bundle {
	return evidence.Build(evidence.Trigger{Env: "staging", Kind: "rollout"}, []evidence.Item{
		{N: 2, Source: "kube", Trusted: true, Title: "rollout", Text: "phase Degraded\nanalysis canary-5xx-ratio failed value 0.667"},
		{N: 5, Source: "loki", Title: "logs", Text: "level=error  500 on /api/info"},
	}, 4500)
}

func good() Answer {
	return Answer{RootCause: "bad_release_errors", Confidence: "high", Summary: "Canary returned 5xx.", Action: "revert_digest",
		Evidence: []Citation{{ID: "E2", Quote: "canary-5xx-ratio failed value 0.667"}}}
}

func TestValidateAccepts(t *testing.T) {
	a, notes, err := Validate(good(), bundle(), Gates{RevertAllowed: true})
	if err != nil || a.Action != "revert_digest" || len(notes) != 0 {
		t.Fatalf("%+v %v %v", a, notes, err)
	}
	// whitespace differences in the quote are tolerated
	g := good()
	g.Evidence = []Citation{{ID: "E5", Quote: "level=error 500 on /api/info"}}
	if _, _, err := Validate(g, bundle(), Gates{}); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(*Answer){
		"bad label":        func(a *Answer) { a.RootCause = "aliens" },
		"bad confidence":   func(a *Answer) { a.Confidence = "certain" },
		"bad action":       func(a *Answer) { a.Action = "delete_namespace" },
		"empty summary":    func(a *Answer) { a.Summary = "  " },
		"no citations":     func(a *Answer) { a.Evidence = nil },
		"only invented":    func(a *Answer) { a.Evidence = make([]Citation, 6) },
		"unknown id":       func(a *Answer) { a.Evidence = []Citation{{ID: "E9", Quote: "x"}} },
		"quote not found":  func(a *Answer) { a.Evidence = []Citation{{ID: "E2", Quote: "the model made this up"}} },
		"quote too long":   func(a *Answer) { a.Evidence = []Citation{{ID: "E2", Quote: strings.Repeat("a", 121)}} },
		"empty quote":      func(a *Answer) { a.Evidence = []Citation{{ID: "E2", Quote: ""}} },
		"quote wrong item": func(a *Answer) { a.Evidence = []Citation{{ID: "E5", Quote: "canary-5xx-ratio failed"}} },
		"ellipsis quote":   func(a *Answer) { a.Evidence = []Citation{{ID: "E2", Quote: "phase Degraded ... value 0.667"}} },
		// title of one item, text of another: not what any single item showed
		"title of other item": func(a *Answer) { a.Evidence = []Citation{{ID: "E5", Quote: "rollout\nlevel=error"}} },
	}
	for name, mut := range cases {
		a := good()
		mut(&a)
		if _, _, err := Validate(a, bundle(), Gates{RevertAllowed: true}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBadCitationsAreDroppedNotFatal(t *testing.T) {
	g := good()
	g.Evidence = []Citation{
		{ID: "E2", Quote: "analysis canary-5xx-ratio failed value 0.667"},
		{ID: "E2", Quote: "phase Degraded ... value"}, // ellipsis: not verbatim
		{ID: "E9", Quote: "no such item"},             // unknown item
		{ID: "E5", Quote: "level=error 500 on /api/info"},
	}
	a, notes, err := Validate(g, bundle(), Gates{RevertAllowed: true})
	if err != nil || len(a.Evidence) != 2 || len(notes) != 2 {
		t.Fatalf("%+v %v %v", a.Evidence, notes, err)
	}
	for _, c := range a.Evidence {
		it, _ := bundle().ByID(c.ID)
		if !strings.Contains(squash(it.Title+"\n"+it.Text), c.Quote) {
			t.Errorf("a kept citation is not verbatim: %+v", c)
		}
	}
	many := good()
	many.Evidence = nil
	for i := 0; i < 8; i++ {
		many.Evidence = append(many.Evidence, Citation{ID: "E2", Quote: "phase Degraded"})
	}
	if a, _, err := Validate(many, bundle(), Gates{}); err != nil || len(a.Evidence) != MaxCitation {
		t.Fatalf("at most %d citations kept: %d %v", MaxCitation, len(a.Evidence), err)
	}
}

// The model sees each item as its title line, then its text; a quote running from the title into the text is
// verbatim (the 2026-12-11 baseline run dropped such quotes, 4 of every 5 drops).
func TestQuoteFromTitleIntoTextIsVerbatim(t *testing.T) {
	g := good()
	g.Evidence = []Citation{{ID: "E2", Quote: "rollout\nphase Degraded"}}
	a, notes, err := Validate(g, bundle(), Gates{RevertAllowed: true})
	if err != nil || len(a.Evidence) != 1 || len(notes) != 0 {
		t.Fatalf("%+v %v %v", a.Evidence, notes, err)
	}
}

func TestRevertIsGated(t *testing.T) {
	a, notes, err := Validate(good(), bundle(), Gates{RevertAllowed: false})
	if err != nil || a.Action != "investigate" || len(notes) != 1 {
		t.Fatalf("%+v %v %v", a, notes, err)
	}
}

func TestSummaryTruncated(t *testing.T) {
	g := good()
	g.Summary = strings.Repeat("é", 300)
	a, notes, err := Validate(g, bundle(), Gates{RevertAllowed: true})
	if err != nil || len([]rune(a.Summary)) != MaxSummary || len(notes) == 0 {
		t.Fatalf("%d %v %v", len([]rune(a.Summary)), notes, err)
	}
}

func TestSchemaIsStrict(t *testing.T) {
	s := Schema()
	if s["additionalProperties"] != false {
		t.Fatal("additionalProperties must be false")
	}
	req := s["required"].([]string)
	props := s["properties"].(map[string]any)
	if len(req) != len(props) {
		t.Fatalf("every field must be required: %v vs %d", req, len(props))
	}
	if !strings.Contains(SystemPrompt, "untrusted") {
		t.Fatal("system prompt must tell the model about untrusted evidence")
	}
}

func TestLongVerbatimQuoteIsShortenedNotDropped(t *testing.T) {
	long := "phase Degraded analysis canary-5xx-ratio failed value 0.667"
	b := evidence.Build(evidence.Trigger{Env: "staging", Kind: "rollout"}, []evidence.Item{{N: 2, Source: "kube", Trusted: true, Title: "rollout", Text: strings.Repeat(long+" ", 5)}}, 4500)
	g := good()
	g.Evidence = []Citation{{ID: "E2", Quote: strings.Repeat(long+" ", 4)}, {ID: "E2", Quote: strings.Repeat(long+" x ", 4)}}
	a, notes, err := Validate(g, b, Gates{RevertAllowed: true})
	if err != nil || len(a.Evidence) != 1 || len([]rune(a.Evidence[0].Quote)) > MaxQuote {
		t.Fatalf("%+v %v %v", a.Evidence, notes, err)
	}
	if it, _ := b.ByID("E2"); !strings.Contains(squash(it.Text), a.Evidence[0].Quote) {
		t.Fatal("the shortened quote must still be verbatim")
	}
	if len(notes) != 2 { // one shortened, one not verbatim (so dropped)
		t.Fatalf("%v", notes)
	}
}
