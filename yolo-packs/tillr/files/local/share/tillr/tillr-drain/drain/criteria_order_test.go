package drain

import (
	"context"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// naturalCriteriaOrder is the order c1, c2, c10, c16 takes under natural c<N> ordering; a
// lexical sort would put c10 and c16 before c2.
var naturalCriteriaOrder = []string{"c1", "c2", "c10", "c16"}

// notDoneVerdicts returns not-done verdicts filed out of natural order, each with a finding
// so judgeRefusalFindings keeps it.
func notDoneVerdicts(ids ...string) []item.JudgeEntry {
	var out []item.JudgeEntry
	for _, id := range ids {
		out = append(out, item.JudgeEntry{
			CriterionID: id,
			Verdict:     item.VerdictNotDone,
			Reason:      "reason " + id,
			Findings:    item.VerdictFindings{{Kind: "gap", Case: "case " + id}},
		})
	}
	return out
}

func TestJudgeRefusalFindingsOrdersCriteriaNaturally(t *testing.T) {
	t.Parallel()
	got := judgeRefusalFindings(notDoneVerdicts("c16", "c10", "c2", "c1"), item.JudgeOutput{})
	if got == nil {
		t.Fatal("expected findings, got nil")
	}
	var order []string
	for _, f := range got.Findings {
		order = append(order, f.Criterion)
	}
	if !reflect.DeepEqual(order, naturalCriteriaOrder) {
		t.Fatalf("finding order = %v, want %v", order, naturalCriteriaOrder)
	}
}

func TestCheckedVerifyFeedbackOrdersCriteriaNaturally(t *testing.T) {
	t.Parallel()
	// A non-file evidence locator makes verifyFindingSnapshot return the tree at once, so a
	// zero Loop and Candidate are enough to exercise the ordering.
	var l *Loop
	output := item.JudgeOutput{Verdicts: append(notDoneVerdicts("c16", "c10", "c2", "c1"), item.JudgeEntry{CriterionID: "c3", Verdict: item.VerdictDone})}
	for i := range output.Verdicts[:4] {
		output.Verdicts[i].Evidence = []string{"note: judged"}
	}
	got := l.checkedVerifyFeedback(context.Background(), Candidate{}, "tree", output)
	var order []string
	for _, f := range got.Findings {
		order = append(order, f.Criterion)
	}
	if !reflect.DeepEqual(order, naturalCriteriaOrder) {
		t.Fatalf("finding order = %v, want %v", order, naturalCriteriaOrder)
	}
	if !reflect.DeepEqual(got.Passed, []string{"c3"}) {
		t.Fatalf("passed = %v, want [c3]", got.Passed)
	}
}
