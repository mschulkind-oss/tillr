package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestAmendedResumePromptCarriesAmendedCriterionNotStaleObstacle(t *testing.T) {
	t.Parallel()
	c := item.Conflict{
		Text:         "Obstacle: c6 cannot be met as written. Design-seat prompt follows.",
		AnswerDetail: "Recorded amendment amend-1 (seq 1)\nCriteria (the amended text replaces the criterion of the same ID):\n- c6 replace: Design seat updates slice table",
	}
	got := amendedResumePrompt(c)
	if !strings.Contains(got, "c6 replace: Design seat updates slice table") {
		t.Fatalf("resume prompt missing amended criterion:\n%s", got)
	}
	if strings.Contains(got, "Design-seat prompt follows") {
		t.Fatalf("resume prompt still carries the stale obstacle:\n%s", got)
	}
	if fallback := amendedResumePrompt(item.Conflict{Text: "obstacle"}); fallback != "obstacle" {
		t.Fatalf("no answer text should keep the obstacle text, got %q", fallback)
	}
}
