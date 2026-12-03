package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func openFollowupTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, root
}

func seedTestItem(t *testing.T, s *store.Store, id, title, state string) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	payload := map[string]any{
		"item_id":       id,
		"title":         title,
		"state":         state,
		"seat":          "build",
		"workflow":      item.SingleWorkerWorkflow,
		"allowed_paths": []string{},
		"blocked_by":    []string{},
		"criteria": []map[string]string{
			{"criterion_id": "c1", "text": "Criterion one"},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		Kind:      item.RecordKind,
		ID:        id,
		CreatedAt: at,
		Payload:   raw,
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, env)
		return err
	}); err != nil {
		t.Fatalf("seedTestItem %s: %v", id, err)
	}
}

func readShowMap(t *testing.T, s *store.Store, root, id string) map[string]any {
	t.Helper()
	var env record.Envelope
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		env, err = item.ReadStored(r, id, root)
		return err
	})
	if err != nil {
		t.Fatalf("ReadStored(%s): %v", id, err)
	}
	var m map[string]any
	if err := json.Unmarshal(env.Payload, &m); err != nil {
		t.Fatalf("Unmarshal ReadStored(%s): %v", id, err)
	}
	return m
}

func TestTwoWorkersReportingSameDefectProduceOneItem(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	t.Run("same_cause_key", func(t *testing.T) {
		s, root := openFollowupTestStore(t)
		seedTestItem(t, s, "item-alpha", "Alpha work", "in-queue")
		seedTestItem(t, s, "item-bravo", "Bravo work", "in-queue")

		var resA, resB item.OutsideWorkResult
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			resA, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at,
				Entries: []item.OutsideWorkEntry{{
					Title:    "Parser drops trailing comments",
					Words:    "Observed EOF in src/config/parser.go when trailing comment appears.",
					CauseKey: "src/config/parser.go:trailing-comment-eof",
					Paths:    []string{"src/config/parser.go"},
					Mode:     item.OutsideWorkModeBlock,
				}},
			})
			return err
		}); err != nil {
			t.Fatalf("RecordOutsideWork A: %v", err)
		}
		if resA.Filed != 1 || resA.Results[0].Disposition != item.OutsideWorkDispositionFiled {
			t.Fatalf("resA = %+v, want 1 filed", resA)
		}
		targetID := resA.Results[0].TargetItemID

		// Second worker reports same cause_key with different title/words -> M1 deduplication.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			resB, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-bravo",
				SourceRunID:  "run-bravo-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at.Add(time.Second),
				Entries: []item.OutsideWorkEntry{{
					Title:    "Multi-line block comment EOF bug",
					Words:    "Different prose describing the same parser failure.",
					CauseKey: "src/config/parser.go:trailing-comment-eof",
				}},
			})
			return err
		}); err != nil {
			t.Fatalf("RecordOutsideWork B: %v", err)
		}
		if resB.Deduplicated != 1 || resB.Results[0].Disposition != item.OutsideWorkDispositionDeduplicated {
			t.Fatalf("resB = %+v, want 1 deduplicated", resB)
		}
		if resB.Results[0].TargetItemID != targetID || resB.Results[0].MatchedBy != "dedup_key" {
			t.Fatalf("resB.Results[0] = %+v, want target=%s matched_by=dedup_key", resB.Results[0], targetID)
		}

		// Verify target item properties: Ordinary == true, provenance trailer, followup_origins.
		targetMap := readShowMap(t, s, root, targetID)
		if express, _ := targetMap["express"].(bool); express {
			t.Fatalf("target express = true, want false (Ordinary = true)")
		}
		reqWords, _ := targetMap["request_words"].(string)
		if !strings.Contains(reqWords, "Reported outside work: item=item-alpha run=run-alpha-1") {
			t.Fatalf("request_words missing provenance trailer: %q", reqWords)
		}
		origins, _ := targetMap["followup_origins"].([]any)
		if len(origins) != 2 {
			t.Fatalf("len(followup_origins) = %d, want 2: %+v", len(origins), targetMap["followup_origins"])
		}

		alphaMap := readShowMap(t, s, root, "item-alpha")
		followups, _ := alphaMap["followups"].([]any)
		if len(followups) != 1 {
			t.Fatalf("alpha followups = %+v, want 1", alphaMap["followups"])
		}
	})

	t.Run("same_normalized_open_title", func(t *testing.T) {
		s, _ := openFollowupTestStore(t)
		seedTestItem(t, s, "item-alpha", "Alpha work", "in-queue")
		seedTestItem(t, s, "item-bravo", "Bravo work", "in-queue")
		seedTestItem(t, s, "item-existing", "Fix `parser`   trailing comment bug", "in-queue")

		var resA, resB item.OutsideWorkResult
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			resA, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at,
				Entries: []item.OutsideWorkEntry{{
					Title: "  fix parser trailing   comment BUG ",
					Words: "Details from alpha",
				}},
			})
			return err
		}); err != nil {
			t.Fatalf("RecordOutsideWork A: %v", err)
		}
		if resA.Deduplicated != 1 || resA.Results[0].TargetItemID != "item-existing" || resA.Results[0].MatchedBy != "open_title" {
			t.Fatalf("resA = %+v, want deduplicated onto item-existing via open_title", resA)
		}

		// M3: words_digest match when title differs.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			resB, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-bravo",
				SourceRunID:  "run-bravo-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at.Add(time.Second),
				Entries: []item.OutsideWorkEntry{{
					Title: "Completely different title",
					Words: "  Details from alpha\n",
				}},
			})
			return err
		}); err != nil {
			t.Fatalf("RecordOutsideWork B: %v", err)
		}
		if resB.Deduplicated != 1 || resB.Results[0].TargetItemID != "item-existing" || resB.Results[0].MatchedBy != "words_digest" {
			t.Fatalf("resB = %+v, want deduplicated onto item-existing via words_digest", resB)
		}
	})

	t.Run("concurrent_write_tx", func(t *testing.T) {
		s, _ := openFollowupTestStore(t)
		seedTestItem(t, s, "item-alpha", "Alpha work", "in-queue")
		seedTestItem(t, s, "item-bravo", "Bravo work", "in-queue")

		var wg sync.WaitGroup
		results := make([]item.OutsideWorkResult, 2)
		errs := make([]error, 2)
		inputs := []item.OutsideWorkInput{
			{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at,
				Entries: []item.OutsideWorkEntry{{
					Title:    "Concurrent defect",
					Words:    "Same defect discovered concurrently.",
					CauseKey: "pkg/foo.go:panic",
					Mode:     item.OutsideWorkModeBlock,
				}},
			},
			{
				SourceItemID: "item-bravo",
				SourceRunID:  "run-bravo-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at,
				Entries: []item.OutsideWorkEntry{{
					Title:    "Concurrent defect",
					Words:    "Same defect discovered concurrently.",
					CauseKey: "pkg/foo.go:panic",
					Mode:     item.OutsideWorkModeBlock,
				}},
			},
		}
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = s.WriteTx(ctx, func(tx *store.Tx) error {
					var err error
					results[idx], err = item.RecordOutsideWork(ctx, tx, inputs[idx])
					return err
				})
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("goroutine %d err: %v", i, err)
			}
		}
		filedCount := results[0].Filed + results[1].Filed
		dedupCount := results[0].Deduplicated + results[1].Deduplicated
		if filedCount != 1 || dedupCount != 1 {
			t.Fatalf("concurrent filed=%d dedup=%d, want 1 and 1 (r0=%+v r1=%+v)", filedCount, dedupCount, results[0], results[1])
		}
		if results[0].Results[0].TargetItemID != results[1].Results[0].TargetItemID {
			t.Fatalf("targets differ: %s vs %s", results[0].Results[0].TargetItemID, results[1].Results[0].TargetItemID)
		}
	})

	t.Run("single_slot_cap_and_post_close_regression", func(t *testing.T) {
		s, _ := openFollowupTestStore(t)
		seedTestItem(t, s, "item-alpha", "Alpha work", "in-queue")
		seedTestItem(t, s, "item-bravo", "Bravo work", "in-queue")
		seedTestItem(t, s, "item-charlie", "Charlie work", "in-queue")

		// Two workers report defect 1 -> consumes 1 of max_open=2.
		var target1 string
		for _, pair := range []struct{ itemID, runID string }{
			{"item-alpha", "run-alpha-1"},
			{"item-bravo", "run-bravo-1"},
		} {
			var res item.OutsideWorkResult
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				var err error
				res, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
					SourceItemID: pair.itemID,
					SourceRunID:  pair.runID,
					MaxPerRun:    3,
					MaxOpen:      2,
					At:           at,
					Entries: []item.OutsideWorkEntry{{
						Title:    "Defect one",
						Words:    "Defect one body",
						CauseKey: "defect:1",
						Mode:     item.OutsideWorkModeBlock,
					}},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if target1 == "" {
				target1 = res.Results[0].TargetItemID
			}
		}

		// Defect 2 fits into slot 2 of 2.
		var target2 string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			res, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-charlie",
				SourceRunID:  "run-charlie-1",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at,
				Entries: []item.OutsideWorkEntry{{
					Title:    "Defect two",
					Words:    "Defect two body",
					CauseKey: "defect:2",
					Mode:     item.OutsideWorkModeBlock,
				}},
			})
			if err != nil {
				return err
			}
			if res.Filed != 1 {
				t.Fatalf("defect 2 res = %+v, want filed=1", res)
			}
			target2 = res.Results[0].TargetItemID
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Close target1 -> open_used drops from 2 to 1, and closed target1 must not match!
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Close(ctx, tx, target1, "fixed", "owner", at.Add(time.Minute))
			return err
		}); err != nil {
			t.Fatalf("Close(%s): %v", target1, err)
		}

		// Re-reporting defect 1 after close must file a NEW item (not deduplicate, not fail request-closed).
		var resRe item.OutsideWorkResult
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			resRe, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-charlie",
				SourceRunID:  "run-charlie-2",
				MaxPerRun:    3,
				MaxOpen:      2,
				At:           at.Add(2 * time.Minute),
				Entries: []item.OutsideWorkEntry{{
					Title:    "Defect one",
					Words:    "Defect one body",
					CauseKey: "defect:1",
					Mode:     item.OutsideWorkModeBlock,
				}},
			})
			return err
		}); err != nil {
			t.Fatalf("post-close re-file: %v", err)
		}
		if resRe.Filed != 1 || resRe.Results[0].TargetItemID == target1 || resRe.Results[0].TargetItemID == target2 {
			t.Fatalf("post-close re-file res = %+v, want new item != %s", resRe, target1)
		}
	})
}

func TestOutsideWorkPastOwnerLimitKeepsAndShowsReport(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	s, root := openFollowupTestStore(t)
	seedTestItem(t, s, "item-alpha", "Alpha work", "in-queue")
	seedTestItem(t, s, "item-bravo", "Bravo work", "in-queue")

	// With numeric caps retired (OQ-OW1), a non-duplicate mode=continue report is stored as pending-triage (target_item_id = NULL) even when MaxOpen = 0.
	var resA, resB item.OutsideWorkResult
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		resA, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			MaxPerRun:    3,
			MaxOpen:      0,
			At:           at,
			Entries: []item.OutsideWorkEntry{{
				Title:    "Held defect",
				Words:    "Details of held defect.",
				CauseKey: "pkg/held.go:bug",
			}},
		})
		return err
	}); err != nil {
		t.Fatalf("RecordOutsideWork A: %v", err)
	}
	if resA.PendingTriage != 1 || resA.Results[0].Disposition != item.OutsideWorkDispositionPendingTriage || resA.Results[0].TargetItemID != "" {
		t.Fatalf("resA = %+v, want pending-triage with empty target_item_id", resA)
	}
	heldID1 := resA.Results[0].FollowupLinkID

	// Second worker reports sibling held duplicate (also held-at-limit since no open item exists yet).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		resB, err = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-bravo",
			SourceRunID:  "run-bravo-1",
			MaxPerRun:    3,
			MaxOpen:      0,
			At:           at.Add(time.Second),
			Entries: []item.OutsideWorkEntry{{
				Title:    "Held defect",
				Words:    "Corroborating details.",
				CauseKey: "pkg/held.go:bug",
			}},
		})
		return err
	}); err != nil {
		t.Fatalf("RecordOutsideWork B: %v", err)
	}
	heldID2 := resB.Results[0].FollowupLinkID

	// Surfaced via Show and ListOutsideWork.
	alphaShow := readShowMap(t, s, root, "item-alpha")
	if followups, _ := alphaShow["followups"].([]any); len(followups) != 1 {
		t.Fatalf("Show(item-alpha) followups = %+v, want 1", alphaShow["followups"])
	}
	var listed []item.OutsideWorkRecord
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		listed, err = item.ListOutsideWork(r, item.OutsideWorkFilter{HeldOnly: true})
		return err
	}); err != nil {
		t.Fatalf("ListOutsideWork: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("len(ListOutsideWork(HeldOnly)) = %d, want 2", len(listed))
	}

	// Dismiss heldID2 reversibly, then promote heldID1 (coalescing nothing for dismissed, or test sibling coalescing).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		rec, err := item.DismissOutsideWork(ctx, tx, item.DismissOutsideWorkInput{
			FollowupLinkID: heldID2,
			By:             "owner",
			Reason:         "checking reversible dismiss",
			At:             at.Add(2 * time.Second),
		})
		if err != nil {
			return err
		}
		if rec.Disposition != item.OutsideWorkDispositionDismissed {
			t.Fatalf("dismissed disposition = %q, want dismissed", rec.Disposition)
		}
		return nil
	}); err != nil {
		t.Fatalf("DismissOutsideWork: %v", err)
	}

	// Reversible: promoting dismissed heldID2 files one item!
	var promotedTarget string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		pres, err := item.PromoteOutsideWork(ctx, tx, item.PromoteOutsideWorkInput{
			FollowupLinkID: heldID2,
			By:             "owner",
			At:             at.Add(3 * time.Second),
		})
		if err != nil {
			return err
		}
		if pres.Record.Disposition != item.OutsideWorkDispositionFiled || pres.Record.TargetItemID == "" {
			t.Fatalf("PromoteOutsideWork(dismissed) = %+v, want filed", pres)
		}
		promotedTarget = pres.Record.TargetItemID
		// Coalesced heldID1 should now be deduplicated onto promotedTarget!
		if !slices.Contains(pres.CoalescedIDs, heldID1) {
			t.Fatalf("CoalescedIDs = %v, want %s included", pres.CoalescedIDs, heldID1)
		}
		return nil
	}); err != nil {
		t.Fatalf("PromoteOutsideWork: %v", err)
	}

	// Verify target show has followup_origins for both.
	targetShow := readShowMap(t, s, root, promotedTarget)
	if origins, _ := targetShow["followup_origins"].([]any); len(origins) != 2 {
		t.Fatalf("target followup_origins = %+v, want 2", targetShow["followup_origins"])
	}

	// Verify unblocks projection when an open item has blocked_by -> promotedTarget.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetDeps(ctx, tx, "item-alpha", []string{promotedTarget}, nil, at.Add(4*time.Second))
		return err
	}); err != nil {
		t.Fatalf("SetDeps: %v", err)
	}
	targetShow2 := readShowMap(t, s, root, promotedTarget)
	unblocks, _ := targetShow2["unblocks"].([]any)
	if len(unblocks) != 1 || unblocks[0] != "item-alpha" {
		t.Fatalf("target unblocks = %+v, want [item-alpha]", targetShow2["unblocks"])
	}
}

func TestValidateOutsideWorkEntrySeats(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seat     string
		wantSeat string
		wantErr  bool
	}{
		{name: "empty defaults to build", seat: "", wantSeat: "build"},
		{name: "build", seat: "build", wantSeat: "build"},
		{name: "design", seat: "design", wantSeat: "design"},
		{name: "edit", seat: "edit", wantSeat: "edit"},
		{name: "test-write", seat: "test-write", wantSeat: "test-write"},
		{name: "uppercase rejected", seat: "Edit", wantErr: true},
		{name: "spaces rejected", seat: "bad seat", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := item.OutsideWorkEntry{
				Title: "Fix something",
				Words: "Details about the fix.",
				Seat:  tc.seat,
			}
			err := item.ValidateOutsideWorkEntry(&e, item.OutsideWorkModeContinue)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateOutsideWorkEntry(%q) = nil, want error", tc.seat)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateOutsideWorkEntry(%q): %v", tc.seat, err)
			}
			if e.Seat != tc.wantSeat {
				t.Fatalf("e.Seat = %q, want %q", e.Seat, tc.wantSeat)
			}
		})
	}
}

func TestRecordAndPromoteOutsideWorkWithEditSeat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, root := openFollowupTestStore(t)
	seedTestItem(t, s, "item-alpha", "Title for item-alpha", "in-queue")
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	var linkID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-edit-1",
			Entries: []item.OutsideWorkEntry{{
				Title: "Apply edit handoff",
				Words: "Apply the settled edit.",
				Seat:  "edit",
			}},
			At:  at,
			By:  "tillr-drain",
			Via: "outside-work",
		})
		if err != nil {
			return err
		}
		if len(res.Results) != 1 || res.Results[0].Disposition != item.OutsideWorkDispositionPendingTriage {
			t.Fatalf("RecordOutsideWork(edit) = %+v", res)
		}
		linkID = res.Results[0].FollowupLinkID
		return nil
	}); err != nil {
		t.Fatalf("RecordOutsideWork: %v", err)
	}

	var promotedTarget string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		pres, err := item.PromoteOutsideWork(ctx, tx, item.PromoteOutsideWorkInput{
			FollowupLinkID: linkID,
			By:             "owner",
			At:             at.Add(time.Second),
		})
		if err != nil {
			return err
		}
		promotedTarget = pres.Record.TargetItemID
		return nil
	}); err != nil {
		t.Fatalf("PromoteOutsideWork: %v", err)
	}

	targetShow := readShowMap(t, s, root, promotedTarget)
	if targetShow["seat"] != "edit" {
		t.Fatalf("promoted item seat = %v, want edit", targetShow["seat"])
	}
	if targetShow["workflow"] != item.SingleWorkerWorkflow {
		t.Fatalf("promoted item workflow = %v, want %s", targetShow["workflow"], item.SingleWorkerWorkflow)
	}
}
