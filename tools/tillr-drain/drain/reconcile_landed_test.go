package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopRunStartsWithAlreadyLandedFixerReceipt(t *testing.T) {
	ctx := context.Background()
	const fixerID = "fixer-main-81a911465a3f"
	f := newRefusalLoopFixture(t, fixerID)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	at := l.cfg.Now().UTC()
	redCommit := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", TrunkFixerSHA(fixerID), redCommit)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "landed fixer change")
	landedCommit := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green proof after landing")
	proofCommit := runGit(t, f.root, "rev-parse", TrunkRef)
	if proofCommit == landedCommit {
		t.Fatal("fixture green proof must advance beyond the recorded landed commit")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET repair_kind='trunk-fixer' WHERE item_id=?`, fixerID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES(?, 'trunk-green', ?, 'not-done', 'verification-only')`, fixerID, "the full gate is green at "+shortSHA(redCommit)+" (red: go-affected)"); err != nil {
			return err
		}
		runID := "run-" + fixerID + "-a1-r1-n1"
		landingID := "landing_" + fixerID + "_1"
		body, err := json.Marshal(map[string]any{"landing_id": landingID, "item_id": fixerID, "run_id": runID, "result": "landed", "trunk_after": landedCommit})
		if err != nil {
			return err
		}
		seq, err := tx.Append(event.Event{Kind: "land.landing", ObjectType: "landing", ObjectID: &landingID, Payload: body, At: at})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,kind,base_sha,head_sha,trunk_before,trunk_after,gated_tree,landed_tree,conflict_paths,event_seq)
			VALUES(?,?,?,'verdict','landed','final',?,?,?,?,'tree','tree','[]',?)`, landingID, fixerID, runID, redCommit, shortSHA(redCommit), redCommit, landedCommit, seq)
		return err
	})

	writeGreenProof(t, l, proofCommit, at.Add(time.Minute), []string{"go-affected"})
	proofs, proofErr := readCheckProofs(ctx, f.root)
	if proofErr != nil || len(proofs) == 0 || proofs[0].Commit != proofCommit || !proofs[0].Passed([]string{"go-affected"}, 0) {
		t.Fatalf("fixture green proof is not readable: proofs=%+v err=%v", proofs, proofErr)
	}
	laneScratch := filepath.Join(f.laneRoot, fixerID, "scratch", "run-"+fixerID+"-a1-r1-n1")
	if err := os.MkdirAll(laneScratch, 0755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"ending.json":        `{"cause":"submitted","source":"tool:land"}`,
		"evidence.json":      `{"format":1,"base_sha":"` + redCommit + `","checks":[]}`,
		"landing-offer.json": `{"base":"` + redCommit + `","call_id":"fixture-land-call","commit":"` + shortSHA(redCommit) + `","tool":"land"}`,
		"landing-seen.json":  `{"call_id":"fixture-land-call","session_id":"fixture-session"}`,
	} {
		if err := os.WriteFile(filepath.Join(laneScratch, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}

	result, err := l.Run(ctx)
	if err != nil || result.Stop == StopFault || result.ExitCode == 5 {
		t.Fatalf("Loop.Run rejected the existing final landing receipt: result=%+v err=%v", result, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&state); err != nil {
			return err
		}
		if state != StateLanded {
			t.Fatalf("fixer state after startup recovery = %q, want %q", state, StateLanded)
		}
		return nil
	})
}

func TestReconcileLandedItemsMovesStuckInQueueToLanded(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-stuck", "item-reverted", "item-reopened", "item-design-doc", "item-running")
	steps := &recordingSteps{}
	l := f.loop(t, steps, &itemContentStager{})
	now := l.cfg.Now().UTC()

	// Seed:
	// - item-stuck: state='in-queue', final landed receipt, stale leased lane on its finished run -> must heal to landed & release lane.
	// - item-reverted: state='in-queue', final landed receipt + drain.revert(result='reverted') -> must stay in-queue.
	// - item-reopened: state='in-queue', final landed receipt followed by landed->in-queue transition -> must stay in-queue.
	// - item-design-doc: state='in-queue', design item with final landed receipt -> must stay in-queue.
	// - item-running: state='in-queue', final landed receipt + active running run -> must stay in-queue.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES
			('run-stuck-1', 'item-stuck', 'lane-1', 'fixture', 'exited', 1, 2),
			('run-running-1', 'item-running', 'lane-2', 'fixture', 'running', 1, 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES ('lane-1', ?, 'leased', 'run-stuck-1', NULL)`, run.LaneStateLeased); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET kind = 'design' WHERE item_id = 'item-design-doc'`); err != nil {
			return err
		}

		// Record final landed receipts with event_seq values.
		appendLanding := func(landingID, itemID, runID, sha string) (int64, error) {
			body, err := json.Marshal(map[string]any{
				"landing_id":  landingID,
				"item_id":     itemID,
				"run_id":      runID,
				"result":      "landed",
				"trunk_after": sha,
			})
			if err != nil {
				return 0, err
			}
			seq, err := tx.Append(event.Event{
				Kind:       "land.landing",
				ObjectType: "landing",
				ObjectID:   &landingID,
				Payload:    body,
				At:         now,
			})
			if err != nil {
				return 0, err
			}
			_, err = tx.Exec(`INSERT INTO landings (
				landing_id, item_id, run_id, verdict_id, result, kind,
				base_sha, head_sha, trunk_before, trunk_after,
				gated_tree, landed_tree, conflict_paths, gate_skipped_reason, event_seq
			) VALUES (?, ?, ?, 'verdict-1', 'landed', 'final', 'base', 'head', 'base', ?, 'tree', 'tree', '[]', '', ?)`,
				landingID, itemID, runID, sha, seq)
			return seq, err
		}

		if _, err := appendLanding("land-stuck", "item-stuck", "run-stuck-1", "1111111111111111111111111111111111111111"); err != nil {
			return err
		}
		if _, err := appendLanding("land-reverted", "item-reverted", "run-reverted-1", "2222222222222222222222222222222222222222"); err != nil {
			return err
		}
		revertObj := "2222222222222222222222222222222222222222"
		revertBody, err := json.Marshal(map[string]any{
			"result":  "reverted",
			"landing": "2222222222222222222222222222222222222222",
			"item_id": "item-reverted",
			"run_id":  "run-reverted-1",
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       "drain.revert",
			ObjectType: "landing",
			ObjectID:   &revertObj,
			Payload:    revertBody,
			At:         now.Add(time.Second),
		}); err != nil {
			return err
		}

		if _, err := appendLanding("land-reopened", "item-reopened", "run-reopened-1", "3333333333333333333333333333333333333333"); err != nil {
			return err
		}
		// Simulate landed -> in-queue reopen after the landing event_seq.
		reopenedID := "item-reopened"
		for _, st := range []struct {
			state, action string
			offset        time.Duration
		}{
			{StateLanded, "state", 2 * time.Second},
			{StateInQueue, "state", 3 * time.Second},
		} {
			body, err := json.Marshal(map[string]any{
				"item_id":          reopenedID,
				"state":            st.state,
				"lifecycle_action": st.action,
			})
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       item.UpdateKind,
				ObjectType: "item",
				ObjectID:   &reopenedID,
				Payload:    body,
				At:         now.Add(st.offset),
			}); err != nil {
				return err
			}
		}

		if _, err := appendLanding("land-design", "item-design-doc", "run-design-1", "4444444444444444444444444444444444444444"); err != nil {
			return err
		}
		if _, err := appendLanding("land-running", "item-running", "run-running-0", "5555555555555555555555555555555555555555"); err != nil {
			return err
		}
		return nil
	})

	// Before reconciliation: item-stuck is in invalid-tuple (FaultFinalReceiptOpen).
	fixtureRead(t, f, func(r *store.Reader) error {
		part, err := statepartition.PartitionSnapshotForItems(r, []string{"item-stuck"})
		if err != nil {
			return err
		}
		if got := part.Of("item-stuck"); got != statepartition.BucketInvalid {
			t.Fatalf("pre-reconcile PartitionOf(item-stuck) = %q, want %q", got, statepartition.BucketInvalid)
		}
		return nil
	})

	blast, err := l.reconcileBeforeAdmission(ctx, now.Add(5*time.Second))
	if err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}
	for _, flt := range blast.Faults {
		if flt.ItemID == "item-stuck" {
			t.Fatalf("item-stuck still has reconciliation fault after self-healing: %+v", flt)
		}
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		checkState := func(id, want string) {
			t.Helper()
			var got string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("read state(%s): %v", id, err)
			}
			if got != want {
				t.Fatalf("state(%s) = %q, want %q", id, got, want)
			}
		}
		checkState("item-stuck", StateLanded)
		checkState("item-reverted", StateInQueue)
		checkState("item-reopened", StateInQueue)
		checkState("item-design-doc", StateInQueue)
		checkState("item-running", StateInQueue)

		part, err := statepartition.PartitionSnapshotForItems(r, []string{"item-stuck"})
		if err != nil {
			return err
		}
		if got := part.Of("item-stuck"); got != statepartition.BucketTerminal {
			t.Fatalf("post-reconcile PartitionOf(item-stuck) = %q, want %q (faults=%+v)", got, statepartition.BucketTerminal, part.Faults)
		}

		// Stale lane lease for item-stuck must be released.
		var laneState string
		var laneRunID *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = 'lane-1'`).Scan(&laneState, &laneRunID); err != nil {
			t.Fatalf("read lane-1: %v", err)
		}
		if laneState != run.LaneStateIdle || laneRunID != nil {
			t.Fatalf("lane-1 = (state=%q, run_id=%v), want (idle, nil)", laneState, laneRunID)
		}
		return nil
	})
}

func TestSettleDurableLandedRunTransitionsItemWhenJudgeAlreadyRecorded(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	var movedTo string
	steps := &stateTrackingSteps{
		onItemState: func(itemID, state string) {
			if itemID == "item-a" {
				movedTo = state
			}
		},
	}
	l := f.loop(t, steps, &itemContentStager{})
	cand := Candidate{
		ItemID: "item-a",
		RunID:  "run-item-a-a1",
		LaneID: "lane-1",
	}
	// Simulate crash after judgeLandedKind was recorded, before ItemState(..., landed) ran.
	if err := appendJudgment(ctx, f.storePath, judgeLandedKind, "run", cand.RunID, cand, l.cfg.Now()); err != nil {
		t.Fatalf("appendJudgment: %v", err)
	}
	var res LoopResult
	stop, landed, err := l.settleDurableLandedRun(ctx, cand, "sha-trunk", &res)
	if err != nil || stop != "" || !landed {
		t.Fatalf("settleDurableLandedRun = (%q, %v, %v), want (\"\", true, nil)", stop, landed, err)
	}
	if movedTo != StateLanded {
		t.Fatalf("ItemState called with %q, want %q", movedTo, StateLanded)
	}
}

func TestSettleDurableLandedRunCompletesUncompletedDesignItem(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-design-design-visual-song-authoring")
	var movedTo string
	steps := &stateTrackingSteps{
		onItemState: func(itemID, state string) {
			if itemID == "item-design-design-visual-song-authoring" {
				movedTo = state
			}
		},
	}
	l := f.loop(t, steps, &itemContentStager{})
	cand := Candidate{
		ItemID:       "item-design-design-visual-song-authoring",
		Kind:         "design",
		IntakeSource: item.IntakeSourceSyncDesign,
		RunID:        "run-item-design-design-visual-song-authoring-a3-n2",
		LaneID:       "lane-1",
	}
	var res LoopResult
	stop, landed, err := l.settleDurableLandedRun(ctx, cand, "sha-trunk", &res)
	if err != nil || stop != "" || !landed {
		t.Fatalf("settleDurableLandedRun = (%q, %v, %v), want (\"\", true, nil)", stop, landed, err)
	}
	if movedTo != StateLanded {
		t.Fatalf("ItemState called with %q, want %q", movedTo, StateLanded)
	}
	if res.Landed != 1 {
		t.Fatalf("res.Landed = %d, want 1", res.Landed)
	}
}

func TestSettleDurableLandedRunPreservesAlreadyCompletedDesignItem(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-design-design-visual-song-authoring")
	var movedTo string
	steps := &stateTrackingSteps{
		onItemState: func(itemID, state string) {
			if itemID == "item-design-design-visual-song-authoring" {
				movedTo = state
			}
		},
	}
	l := f.loop(t, steps, &itemContentStager{})
	cand := Candidate{
		ItemID:       "item-design-design-visual-song-authoring",
		Kind:         "design",
		IntakeSource: item.IntakeSourceSyncDesign,
		RunID:        "run-item-design-design-visual-song-authoring-a3-n2",
		LaneID:       "lane-1",
	}
	if err := appendJudgment(ctx, f.storePath, judgeLandedKind, "run", cand.RunID, cand, l.cfg.Now()); err != nil {
		t.Fatalf("appendJudgment: %v", err)
	}
	var res LoopResult
	stop, landed, err := l.settleDurableLandedRun(ctx, cand, "sha-trunk", &res)
	if err != nil || stop != "" || !landed {
		t.Fatalf("settleDurableLandedRun = (%q, %v, %v), want (\"\", true, nil)", stop, landed, err)
	}
	if movedTo != "" {
		t.Fatalf("ItemState unexpectedly called with %q on already-completed design item", movedTo)
	}
}

type stateTrackingSteps struct {
	recordingSteps
	onItemState func(itemID, state string)
}

func (s *stateTrackingSteps) ItemState(_ context.Context, itemID, _ string, state string, _ ...item.WaitingOn) error {
	if s.onItemState != nil {
		s.onItemState(itemID, state)
	}
	return nil
}
