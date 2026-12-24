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

func TestLeftUndoneCanonicalizesMarkdownAndWhitespaceInQuote(t *testing.T) {
	s, id := openAmendStore(t)
	var recorded []item.LeftUndoneEntry
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		var err error
		recorded, err = item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
			ItemID:  id,
			RunID:   "run-normalized-quote",
			HeadSHA: "abc123",
			Entries: []item.LeftUndoneEntryInput{{
				Quote:    "Update the `slice table`  to mark this slice built.",
				Reason:   item.LeftUndoneReasonOtherSeat,
				Evidence: "the design seat owns the table",
			}},
			At: time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		t.Fatalf("RecordLeftUndone: %v", err)
	}
	if len(recorded) != 1 {
		t.Fatalf("recorded = %+v, want one entry", recorded)
	}
	if want := "Update the slice table to mark this slice built."; recorded[0].Quote != want {
		t.Fatalf("recorded quote = %q, want exact saved-words span %q", recorded[0].Quote, want)
	}
}

func TestLeftUndoneAcceptsFilerCriteriaWithStandardLikeIDs(t *testing.T) {
	s, id := openAmendStore(t)
	// A filer criterion stored under the standard id c1 with text that is not the standard text,
	// and one whose id only carries a c1 prefix.
	exec(t, s, `UPDATE item_criteria SET text = 'Filer criterion that reuses the c1 id.' WHERE item_id = ? AND criterion_id = 'c1'`, id)
	exec(t, s, `INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class, live_check) VALUES (?, 'c1-extra', 'Filer criterion with a c1 prefix.', '', 'verification-only', '')`, id)

	reason := item.LeftUndoneReasonTreeDoesNotEstablish
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, cid := range []string{"c1", "c1-extra", "c5"} {
			if err := item.ValidateLeftUndoneEntries(r, id, []item.LeftUndoneEntryInput{{CriterionID: cid, Reason: reason, Evidence: "checked"}}); err != nil {
				t.Errorf("left_undone citing filer criterion %s rejected: %v", cid, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A genuine standard criterion, whose id and text both match the request's fixed criteria, is still rejected.
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		err := item.ValidateLeftUndoneEntries(r, id, []item.LeftUndoneEntryInput{{CriterionID: "c2", Reason: reason, Evidence: "checked"}})
		var rej *item.ExitError
		if !errors.As(err, &rej) || rej.Rule != "criterion-standard" {
			t.Fatalf("standard c2 got err %v, want rule criterion-standard", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
