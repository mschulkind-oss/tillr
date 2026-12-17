package amendment

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A design-seat run that records an amendment with no pending rewrite call, or answers a
// left-undone list, completed its outcome. ReadAnsweredRewriteRunsForItems must name that run
// so the planner does not hold its item as run-link-missing. A pending call names nothing.
func TestReadAnsweredRewriteRunsNamesAmendmentLeftUndoneAndConflictAnswers(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	var amendItem, leftItem, pendingItem, conflictItem string
	file := func(tx *store.Tx, words string) string {
		res, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte(words),
			Title:       "Amendment settle",
			Criteria:    []string{"first criterion", "second criterion"},
			Workflow:    "single-worker@v1",
			Seat:        "build",
			FiledBy:     "whale",
			Destination: item.Destination{To: "last"},
			At:          now,
		})
		if err != nil {
			t.Fatalf("FileRequest: %v", err)
		}
		return res.ID
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		amendItem = file(tx, "Amend the first request.")
		leftItem = file(tx, "Leave the second request undone.")
		pendingItem = file(tx, "Call the design seat for the third request.")
		conflictItem = file(tx, "Answer the fourth request with no amendment.")
		// A design run amends with no pending call: the statement names the run directly.
		if _, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID:      amendItem,
			DesignRunID: "run-design-amend",
			Statement:   []byte(`{"reasons":[{"flaw":"F1","evidence":"criterion is ambiguous"}],"scope":["Amend the first request"],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`),
			At:          now.Add(time.Minute),
		}); err != nil {
			t.Fatalf("RecordAmendment: %v", err)
		}
		// A pending rewrite call that no design run has answered names no run.
		if _, err := item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID: pendingItem, Caller: item.RewriteCallerOperator, Flaws: []string{"F2"}, Evidence: "pending", At: now,
		}); err != nil {
			t.Fatalf("RecordRewriteCall: %v", err)
		}
		entries, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
			ItemID:  leftItem,
			RunID:   "run-worker-left",
			HeadSHA: "de744cfd75ba8cd88383d08aec96c2843344160c",
			Entries: []item.LeftUndoneEntryInput{{Quote: "Leave the second request undone.", Reason: "other-seat", Evidence: "needs the design seat"}},
			At:      now.Add(2 * time.Minute),
		})
		if err != nil {
			t.Fatalf("RecordLeftUndone: %v", err)
		}
		if _, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
			ItemID:      leftItem,
			DesignRunID: "run-design-left",
			Answers:     []item.LeftUndoneEntryAnswer{{EntryID: entries[0].EntryID, Status: item.LeftUndoneStatusRejected, Note: "no change"}},
			At:          now.Add(3 * time.Minute),
		}); err != nil {
			t.Fatalf("AnswerLeftUndone: %v", err)
		}
		// A worker raised a conflict; the design run answered it NO-AMENDMENT, so the conflict
		// is answered by that run with no amendment and no rewrite call.
		raised := item.Conflict{ConflictID: "c-conflict", ItemID: conflictItem, RunID: "run-worker-conflict", Status: "raised", WaitingOn: "design", Text: "worker obstacle"}
		if _, err := RecordObstacleNoAmendment(ctx, tx, raised, "run-design-conflict", "request stands as written", now.Add(4*time.Minute)); err != nil {
			t.Fatalf("RecordObstacleNoAmendment: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("setup WriteTx: %v", err)
	}

	var got map[string]bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadAnsweredRewriteRunsForItems(r, []string{amendItem, leftItem, pendingItem, conflictItem})
		return err
	}); err != nil {
		t.Fatalf("ReadAnsweredRewriteRunsForItems: %v", err)
	}
	for _, want := range []string{"run-design-amend", "run-design-left", "run-design-conflict"} {
		if !got[want] {
			t.Errorf("answered runs = %v, want %q named", got, want)
		}
	}
	if got[""] || len(got) != 3 {
		t.Errorf("answered runs = %v, want exactly the amendment, left-undone and conflict design runs", got)
	}
}
