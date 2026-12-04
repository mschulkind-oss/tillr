package triage

import (
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func answeredPrevious(text string) item.Conflict {
	return item.Conflict{Status: "closed", WaitingOn: "build", AnswerHead: "abc", RunID: "run-1", Text: text}
}

func TestRepeatedAnsweredObstacleComparesDefinitionEvidence(t *testing.T) {
	t.Parallel()
	const first = "OBSTACLE: definition\nCRITERIA: c1, c2\nEVIDENCE: 15 production files with 95 Loop methods\n"
	for _, tc := range []struct {
		name string
		next string
		want bool
	}{
		{"identical", first, true},
		{"whitespace only", "OBSTACLE: definition\nCRITERIA: c2, c1\nEVIDENCE:   15 production files\n  with 95 Loop methods\n", true},
		{"different evidence", "OBSTACLE: definition\nCRITERIA: c1, c2\nEVIDENCE: 8 test files coupled to drain.ProcessSteps\n", false},
		{"different paths", first + "PATHS: a_test.go\n", false},
		{"different criteria", "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: 15 production files with 95 Loop methods\n", false},
	} {
		next := item.Conflict{RunID: "run-2", Text: tc.next}
		got := RepeatedAnsweredObstacle(answeredPrevious(first), next, ParseObstacle(tc.next))
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
