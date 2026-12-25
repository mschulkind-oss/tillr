package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestAmendedConflictAnswerIsDistinctFromDesignAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer string
		want   bool
	}{
		{"recorded amendment", "Recorded amendment amend-1 (seq 1)\nCriteria: ...", true},
		{"ordinary design answer", "Use lock order A then B.", false},
		{"blank answer", "", false},
	} {
		if got := conflictAnswerRecordsAmendment(item.Conflict{AnswerDetail: tc.answer}); got != tc.want {
			t.Errorf("%s: amendment=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDesignAnswerResumePromptCarriesAnswerNotStaleObstacle(t *testing.T) {
	t.Parallel()
	c := item.Conflict{
		Text:         "Obstacle: lock order is unclear. Design-seat prompt follows.",
		AnswerDetail: "Use lock order A then B and keep both locks in one scope.",
	}
	got := designAnswerResumePrompt(c)
	if !strings.Contains(got, c.AnswerDetail) {
		t.Fatalf("resume prompt missing design answer:\n%s", got)
	}
	if strings.Contains(got, "Design-seat prompt follows") {
		t.Fatalf("resume prompt still carries the stale obstacle:\n%s", got)
	}
}

// With no answer detail, the resume prompt must not hand the builder its own obstacle text:
// that text carries the design seat's prompt, which the design answer supersedes.
func TestDesignAnswerResumePromptWithoutAnswerDetailNeverEchoesDesignPrompt(t *testing.T) {
	t.Parallel()
	c := item.Conflict{
		Text:         "Obstacle: c6 cannot be met as written.\n\nDesign-seat prompt follows: write amend-statement.json for request-flaws.json.",
		DesignAnswer: "The block stands as written; build it.",
		DesignRunID:  "run-design-1",
	}
	got := designAnswerResumePrompt(c)
	if strings.Contains(got, "Design-seat prompt follows") || strings.Contains(got, "request-flaws.json") {
		t.Fatalf("resume prompt echoes the superseded design prompt:\n%s", got)
	}
	if !strings.Contains(got, "The block stands as written; build it.") {
		t.Fatalf("resume prompt drops the recorded design answer:\n%s", got)
	}
}

func TestDesignAnswerResumePromptWithoutAnyAnswerNamesDesignRun(t *testing.T) {
	t.Parallel()
	c := item.Conflict{
		Text:        "Obstacle: c6 cannot be met as written.\n\nDesign-seat prompt follows.",
		DesignRunID: "run-design-1",
	}
	got := designAnswerResumePrompt(c)
	if strings.Contains(got, "Design-seat prompt follows") {
		t.Fatalf("resume prompt echoes the superseded design prompt:\n%s", got)
	}
	if !strings.Contains(got, "run-design-1") {
		t.Fatalf("resume prompt does not point at the answering design run:\n%s", got)
	}
}
