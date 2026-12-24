package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestAmendedConflictAnswerIsDistinctFromDesignAnswer(t *testing.T) {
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
	if fallback := designAnswerResumePrompt(item.Conflict{Text: "obstacle"}); fallback != "obstacle" {
		t.Fatalf("no answer text should keep the obstacle text, got %q", fallback)
	}
}
