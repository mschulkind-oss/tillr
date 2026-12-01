package item_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLeftUndoneValidationAndRecording(t *testing.T) {
	s, id := openAmendStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("rejects invalid entries", func(t *testing.T) {
		cases := []struct {
			name    string
			entries []item.LeftUndoneEntryInput
			rule    string
		}{
			{
				name:    "empty list",
				entries: nil,
				rule:    "left-undone-empty",
			},
			{
				name:    "neither quote nor criterion_id",
				entries: []item.LeftUndoneEntryInput{{Reason: item.LeftUndoneReasonOtherSeat, Evidence: "needs design"}},
				rule:    "left-undone-target",
			},
			{
				name:    "quote mismatch",
				entries: []item.LeftUndoneEntryInput{{Quote: "Not in words.", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "needs design"}},
				rule:    "quote-mismatch",
			},
			{
				name:    "standard criterion rejected",
				entries: []item.LeftUndoneEntryInput{{CriterionID: "c1", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "standard"}},
				rule:    "criterion-standard",
			},
			{
				name:    "unknown criterion rejected",
				entries: []item.LeftUndoneEntryInput{{CriterionID: "c99", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "missing"}},
				rule:    "criterion-unknown",
			},
			{
				name:    "invalid reason",
				entries: []item.LeftUndoneEntryInput{{CriterionID: "c5", Reason: "bogus", Evidence: "ev"}},
				rule:    "left-undone-reason",
			},
			{
				name:    "empty evidence",
				entries: []item.LeftUndoneEntryInput{{CriterionID: "c5", Reason: item.LeftUndoneReasonTreeContradicts, Evidence: "   "}},
				rule:    "evidence-required",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
					_, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
						ItemID: id, RunID: "run-bad", HeadSHA: "abc123", Entries: tc.entries, At: now,
					})
					return err
				})
				var rej *item.ExitError
				if !errors.As(err, &rej) || rej.Rule != tc.rule {
					t.Fatalf("got err %v, want rule %q", err, tc.rule)
				}
			})
		}
	})

	// Valid entries: one by quote, one by filer criterion c5.
	var recorded []item.LeftUndoneEntry
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		var err error
		recorded, err = item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
			ItemID:  id,
			RunID:   "run-worker-1",
			HeadSHA: "deadbeef",
			Entries: []item.LeftUndoneEntryInput{
				{
					Quote:    "Update the slice table to mark this slice built.",
					Reason:   item.LeftUndoneReasonOtherSeat,
					Evidence: "DesignDocumentRule: only the design seat marks slices built",
				},
				{
					CriterionID: "c5",
					Reason:      item.LeftUndoneReasonTreeDoesNotEstablish,
					Evidence:    "Checked gate runs; no stop cause column exists yet",
				},
			},
			At: now,
		})
		return err
	}); err != nil {
		t.Fatalf("RecordLeftUndone failed: %v", err)
	}
	if len(recorded) != 2 {
		t.Fatalf("expected 2 recorded entries, got %d", len(recorded))
	}

	// Idempotent replay for same (item_id, run_id).
	var replayed []item.LeftUndoneEntry
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		var err error
		replayed, err = item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
			ItemID:  id,
			RunID:   "run-worker-1",
			HeadSHA: "deadbeef",
			Entries: []item.LeftUndoneEntryInput{{CriterionID: "c5", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "x"}},
			At:      now,
		})
		return err
	}); err != nil {
		t.Fatalf("replay RecordLeftUndone failed: %v", err)
	}
	if len(replayed) != 2 || replayed[0].EntryID != recorded[0].EntryID {
		t.Fatalf("expected idempotent replay, got %+v", replayed)
	}

	// Answer entries: one stands, one rejected.
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
			ItemID:      id,
			DesignRunID: "run-design-1",
			AmendmentID: "amend-1",
			Answers: []item.LeftUndoneEntryAnswer{
				{EntryID: recorded[0].EntryID, Status: item.LeftUndoneStatusStands, Note: "F1: design owns slice mark"},
				{EntryID: recorded[1].EntryID, Status: item.LeftUndoneStatusRejected, Note: "column exists in gate_runs"},
			},
			At: now.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("AnswerLeftUndone failed: %v", err)
	}

	// Pending should now be empty; ShowWithQuestions should project left_undone with answers.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		pending, err := item.PendingLeftUndone(r, id)
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Fatalf("expected 0 pending entries, got %d", len(pending))
		}
		env, err := item.ShowWithQuestions(r, id, "", nil)
		if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(env.Payload, &fields); err != nil {
			return err
		}
		var shown []item.LeftUndoneEntry
		if err := json.Unmarshal(fields["left_undone"], &shown); err != nil {
			t.Fatalf("expected left_undone in show output: %v", err)
		}
		if len(shown) != 2 || shown[0].Status != item.LeftUndoneStatusStands || shown[1].Status != item.LeftUndoneStatusRejected {
			t.Fatalf("unexpected left_undone in show: %+v", shown)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
