package gitrevert

import "testing"

const (
	a = "sha-aaaaaaaa@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b = "sha-bbbbbbbb@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	c = "sha-cccccccc@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func TestComputeTarget(t *testing.T) {
	h := []Commit{{SHA: "3", Tag: c}, {SHA: "2", Tag: b}, {SHA: "1", Tag: a}}
	tg, err := Compute("prod", h)
	if err != nil {
		t.Fatal(err)
	}
	if tg.From != c || tg.To != b || tg.File != "apps/podinfo/prod/values.yaml" || tg.Branch != "agent/revert-prod-cccccccc" {
		t.Fatalf("%+v", tg)
	}
	if tg.OldLine != `  tag: "`+c+`"` || tg.NewLine != `  tag: "`+b+`"` {
		t.Fatalf("lines %q %q", tg.OldLine, tg.NewLine)
	}
}

func TestComputeSkipsUnchangedCommits(t *testing.T) {
	// a later commit touched the file without changing the tag: the revert target is still the older digest
	h := []Commit{{SHA: "3", Tag: c}, {SHA: "2", Tag: c}, {SHA: "1", Tag: a}}
	tg, err := Compute("staging", h)
	if err != nil || tg.To != a || tg.FromCommit.SHA != "2" {
		t.Fatalf("%+v %v", tg, err)
	}
}

func TestComputeErrors(t *testing.T) {
	if _, err := Compute("prod", []Commit{{Tag: a}}); err == nil {
		t.Fatal("one commit must fail")
	}
	if _, err := Compute("prod", []Commit{{Tag: a}, {Tag: a}}); err == nil {
		t.Fatal("no previous digest must fail")
	}
	if _, err := Compute("prod", []Commit{{Tag: c}, {Tag: "latest"}}); err == nil {
		t.Fatal("invalid tag must fail")
	}
	if _, err := Compute("evil", []Commit{{Tag: c}, {Tag: a}}); err == nil {
		t.Fatal("unknown environment must fail")
	}
}

func TestTagFromFile(t *testing.T) {
	ok := "image:\n  repository: x\n  tag: \"" + c + "\"\n  pullPolicy: IfNotPresent\n"
	if got, err := TagFromFile(ok); err != nil || got != c {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := TagFromFile(ok + ok); err == nil {
		t.Fatal("two tag lines must fail")
	}
}
