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

func TestRepeatedAnsweredObstacleComparesPerKindRequiredFields(t *testing.T) {
	t.Parallel()
	const seatFirst = "OBSTACLE: seat\nTRIED: read the gp9h section\nMISSING: a tricky-seat route\n"
	const trunkFirst = "OBSTACLE: trunk\nBASE: abc123\nCHECKS: go-test-tillr\nEVIDENCE: red on base\n"
	const toolingFirst = "OBSTACLE: tooling\nCOMMAND: just format\nEVIDENCE: missing binary\nPATHS: a.go\n"
	const accessFirst = "OBSTACLE: access\nMISSING: store read\nEVIDENCE: permission denied\n"
	const withLead = "Blocked finding:\n" + seatFirst
	for _, tc := range []struct {
		name  string
		first string
		next  string
		want  bool
	}{
		{"seat identical", seatFirst, seatFirst, true},
		{"seat whitespace only", seatFirst, "OBSTACLE: seat\nTRIED:  read the gp9h\n  section\nMISSING: a tricky-seat   route\n", true},
		{"seat distinct tried", seatFirst, "OBSTACLE: seat\nTRIED: checked fogdispatch\nMISSING: a tricky-seat route\n", false},
		{"seat distinct missing", seatFirst, "OBSTACLE: seat\nTRIED: read the gp9h section\nMISSING: a split item\n", false},
		{"seat distinct tried with lead", withLead, "OBSTACLE: seat\nTRIED: checked fogdispatch\nMISSING: a tricky-seat route\n", false},
		{"seat repeat with appended design instruction", seatFirst, seatFirst + "\n\nThe worker named a seat obstacle; answer it.", true},
		{"seat distinct with appended design instruction", seatFirst, "OBSTACLE: seat\nTRIED: other\nMISSING: x\n\n\nThe worker named a seat obstacle; answer it.", false},
		{"access missing", accessFirst, "OBSTACLE: access\nMISSING: store write\nEVIDENCE: permission denied\n", false},
		{"access identical", accessFirst, accessFirst, true},
		{"trunk base", trunkFirst, "OBSTACLE: trunk\nBASE: def456\nCHECKS: go-test-tillr\nEVIDENCE: red on base\n", false},
		{"trunk identical", trunkFirst, trunkFirst, true},
		{"tooling command", toolingFirst, "OBSTACLE: tooling\nCOMMAND: just pack-sync\nEVIDENCE: missing binary\nPATHS: a.go\n", false},
		{"tooling identical", toolingFirst, toolingFirst, true},
	} {
		next := item.Conflict{RunID: "run-2", Text: tc.next}
		first := answeredPrevious(tc.first)
		got := RepeatedAnsweredObstacle(first, next, ParseObstacle(WorkerConflictReport(tc.next)))
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
