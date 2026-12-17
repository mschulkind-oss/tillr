package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr/reviewrules"
)

// TestConflictAnswerAuditedNoOpUsesAuditedHead pins the rule that a conflict-answer head equal to
// the stale design continuation head is a no-op only when the check audited that same head.
func TestConflictAnswerAuditedNoOpUsesAuditedHead(t *testing.T) {
	const cont = "1111111111111111111111111111111111111111"
	const amended = "2222222222222222222222222222222222222222"
	answer := Decision{DesignContinuationHead: cont, Workflow: &Workflow{Name: reviewrules.ConflictAnswerWorkflow, Version: 1}}

	cases := []struct {
		name    string
		d       Decision
		head    string
		audited string
		want    bool
	}{
		{"amended commit audited, stale continuation head is not a no-op", answer, cont, amended, false},
		{"check audited the continuation head itself, no-op", answer, cont, cont, true},
		{"no check audit, continuation head stays a no-op", answer, cont, "", true},
		{"head moved past continuation, not a no-op", answer, amended, amended, false},
		{"non conflict-answer workflow keeps the continuation rule", Decision{DesignContinuationHead: cont}, cont, amended, true},
	}
	for _, c := range cases {
		if got := conflictAnswerAuditedNoOp(c.d, c.head, c.audited); got != c.want {
			t.Errorf("%s: conflictAnswerAuditedNoOp(head=%s, audited=%s) = %v, want %v", c.name, c.head, c.audited, got, c.want)
		}
	}
}

// TestConflictAnswerCandidateHeadUsesAuditedCommit pins that a conflict-answer whose head is
// still the stale continuation head builds its candidate from the commit the check audited.
func TestConflictAnswerCandidateHeadUsesAuditedCommit(t *testing.T) {
	const cont = "1111111111111111111111111111111111111111"
	const amended = "2222222222222222222222222222222222222222"
	answer := Decision{DesignContinuationHead: cont, Workflow: &Workflow{Name: reviewrules.ConflictAnswerWorkflow, Version: 1}}
	cases := []struct {
		name    string
		d       Decision
		head    string
		audited string
		want    string
	}{
		{"stale continuation head replaced by audited amended commit", answer, cont, amended, amended},
		{"audit of the continuation head keeps it", answer, cont, cont, cont},
		{"no audit keeps head", answer, cont, "", cont},
		{"head already moved past continuation keeps head", answer, amended, cont, amended},
		{"non conflict-answer workflow keeps head", Decision{DesignContinuationHead: cont}, cont, amended, cont},
	}
	for _, c := range cases {
		if got := conflictAnswerCandidateHead(c.d, c.head, c.audited); got != c.want {
			t.Errorf("%s: conflictAnswerCandidateHead(head=%s, audited=%s) = %s, want %s", c.name, c.head, c.audited, got, c.want)
		}
	}
}
