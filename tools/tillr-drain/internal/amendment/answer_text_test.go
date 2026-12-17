package amendment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// TestResumedWorkerAnswerInlinesAmendedCriterionText reproduces the conflict-answer path that
// resumes a worker: a design amendment replaces c6, and the conflict's answer detail (the text
// the resumed worker's landing toolResult carries) must hold the replaced criterion text.
func TestResumedWorkerAnswerInlinesAmendedCriterionText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, itemID := openObstacleTestStore(t)
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	stmt := item.AmendmentStatement{
		Reasons:  []item.AmendmentReason{{Flaw: "F1", Evidence: "slice table is design seat's share"}},
		Readings: []item.AmendmentReading{{Quote: "update the slice table.", Reading: "design seat marks slice"}},
		Scope:    []string{"Only the slice table"},
		Criteria: map[string]item.AmendmentCriterion{
			"c5": {Action: item.AmendActionKeep},
			"c6": {Action: item.AmendActionReplace, NewText: "Design seat updates slice table", Reason: "F1"},
		},
	}
	raw, err := json.Marshal(stmt)
	if err != nil {
		t.Fatal(err)
	}
	c := item.Conflict{ConflictID: "c-1", ItemID: itemID, RunID: "run-w1", Text: "worker obstacle", Status: "raised", WaitingOn: "design"}
	var updated item.Conflict
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, u, err := RecordObstacleAmendment(ctx, tx, c, "run-d1", raw, now)
		updated = u
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Recorded amendment", "c6 replace: Design seat updates slice table", "Only the slice table", `"update the slice table.": design seat marks slice`} {
		if !strings.Contains(updated.AnswerDetail, want) {
			t.Fatalf("answer detail missing %q:\n%s", want, updated.AnswerDetail)
		}
	}
	if strings.Contains(updated.AnswerDetail, "worker obstacle") {
		t.Fatalf("answer detail must not repeat the stale obstacle:\n%s", updated.AnswerDetail)
	}
}
