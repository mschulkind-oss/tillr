package diffreview

import (
	"strings"
	"testing"
)

func TestIsCodeLanding(t *testing.T) {
	t.Parallel()
	docs := []string{"docs/**/*.md"}
	for _, tc := range []struct {
		name    string
		changed []string
		want    bool
	}{
		{"empty", nil, false},
		{"docs only", []string{"docs/a.md", "docs/design/b.md", "docs/x/y/z.md"}, false},
		{"code", []string{"tools/a.go"}, true},
		{"mixed", []string{"docs/a.md", "tools/a.go"}, true},
		{"readme outside docs", []string{"README.md"}, true},
		{"non-markdown in docs", []string{"docs/a.png"}, true},
		{"docs-prefixed sibling", []string{"docsx/a.md"}, true},
	} {
		if got := IsCodeLanding(tc.changed, docs); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if !IsCodeLanding([]string{"docs/a.md"}, nil) {
		t.Error("with no document patterns every path is code")
	}
}

func TestFormatDiff(t *testing.T) {
	t.Parallel()
	same := Candidate{BaseSHA: "b", WorkerHeadSHA: "h", HeadSHA: "h"}
	if got := FormatDiff(same, "AUTHOR\n", "ignored"); got != "AUTHOR\n" {
		t.Fatalf("one part: %q", got)
	}
	unset := Candidate{BaseSHA: "b", HeadSHA: "h"}
	if got := FormatDiff(unset, "AUTHOR\n", ""); got != "AUTHOR\n" {
		t.Fatalf("unset worker head: %q", got)
	}
	two := Candidate{BaseSHA: "b", WorkerHeadSHA: "w", HeadSHA: "h"}
	got := FormatDiff(two, "AUTHOR", "MAINT")
	for _, want := range []string{"b..w", "AUTHOR\n", "w..h", "automation maintenance", "No agent wrote this part", "MAINT\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("two parts missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "AUTHOR") > strings.Index(got, "MAINT") {
		t.Error("author part must come first")
	}
}

func TestBrief(t *testing.T) {
	t.Parallel()
	full := Brief(BriefInput{
		ItemTitle: "Title", ItemText: "Body text",
		Criteria:      []Criterion{{"c1", "First"}, {"c2", "Second"}},
		CommitMessage: "feat: x\n", PassedChecks: []string{"go-test-a", "pack-sync"},
		Earlier:               []Objection{{Text: "bad thing", Answer: "kept because"}},
		EvaluatorInstructions: "Check the schema.",
		DiffPath:              "candidate.diff", VerdictPath: "verdict.json",
	})
	for _, want := range []string{"You did not\nwrite it", "- accidental:", "- unrelated:", "candidate.diff", "verdict.json", "Body text", "**c2:** Second", "feat: x", "go-test-a", "pack-sync", "bad thing", "kept because", "Check the schema.", `"outcome": "pass"|"objection"|"cannot-judge"`, `"criteria":`, `"findings":`, `"paths":`} {
		if !strings.Contains(full, want) {
			t.Errorf("brief missing %q", want)
		}
	}
	bare := Brief(BriefInput{ItemTitle: "T", CommitMessage: "m"})
	for _, absent := range []string{"Earlier reviews", "Workflow evaluator instructions"} {
		if strings.Contains(bare, absent) {
			t.Errorf("bare brief carries %q", absent)
		}
	}
	if !strings.Contains(bare, "no criteria") || !strings.Contains(bare, "None recorded") {
		t.Error("bare brief must say it has no criteria and no checks")
	}
}

func TestEvidenceKey(t *testing.T) {
	t.Parallel()
	a := EvidenceKey([]string{"c2", "c1"}, []Finding{{"bug", "b.go"}, {"secret", "a.go"}})
	b := EvidenceKey([]string{"c1", "c2"}, []Finding{{"secret", "a.go"}, {"bug", "b.go"}})
	if a != b {
		t.Fatalf("order changed the key:\n%q\n%q", a, b)
	}
	for name, other := range map[string]string{
		"criterion": EvidenceKey([]string{"c1"}, []Finding{{"secret", "a.go"}, {"bug", "b.go"}}),
		"category":  EvidenceKey([]string{"c1", "c2"}, []Finding{{"secret", "a.go"}, {"bug", "c.go"}}),
		"path":      EvidenceKey([]string{"c1", "c2"}, []Finding{{"secret", "a.go"}, {"missing-test", "b.go"}}),
		"moved":     EvidenceKey([]string{"c1"}, []Finding{{"c2", "a.go"}}),
	} {
		if other == a {
			t.Errorf("%s change left the key equal", name)
		}
	}
	if EvidenceKey(nil, nil) != EvidenceKey([]string{}, []Finding{}) {
		t.Error("nil and empty differ")
	}
}
