package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLandedDesignRunInQueueDoesNotRaiseCandidateRecordMismatch(t *testing.T) {
	ctx := context.Background()
	designID := "item-design-design-tillr-ended-item-saves"
	childID := "item-tillr-ended-item-saves-t6"
	f := newRefusalLoopFixture(t, designID, childID)
	designDoc := "docs/design/tillr-ended-item-saves.md"
	planDoc := "docs/design/tillr-ended-item-saves-plan.md"

	designText := "---\ntitle: Ended item saves\nstage: DECIDED\nstatus: accepted\n---\n# Ended item saves\n"
	planText := "---\nstage: DECIDED\nplanning-actions: none\n---\n# Plan\n**Design stamped at:** `" + testBlobSHA(designText) + "`\n## Tasks\n"
	writeZeroOQFile(t, filepath.Join(f.root, designDoc), designText)
	runGit(t, f.root, "add", designDoc)
	runGit(t, f.root, "commit", "-qm", "docs: add decided design")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat='plan', design_doc=?, allowed_paths='["docs/design/"]' WHERE item_id=?`, designDoc, designID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET seat='build', design_doc=?, allowed_paths='["tools/"]' WHERE item_id=?`, designDoc, childID); err != nil {
			return err
		}
		return nil
	})

	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument, definition.PrerequisiteDesignQuestions}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	defStore, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, defStore, raw); err != nil {
		_ = defStore.Close()
		t.Fatal(err)
	}
	if err := defStore.Close(); err != nil {
		t.Fatal(err)
	}
	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeZeroOQFile(t, indexFile, `{"index":{"config":{"stages":{"DECIDED":"ready"}},"documents":[{"path":"`+designDoc+`","stage":"DECIDED","status":"accepted","questions":[]}]}}`)

	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture"}

	planned := mustPlan(t, l)
	var designPlan *plannedApplication
	for i := range planned {
		if planned[i].decision.ItemID == designID {
			designPlan = &planned[i]
			break
		}
	}
	if designPlan == nil {
		t.Fatalf("expected planned dispatch for %s, got %+v", designID, planned)
	}
	if designPlan.decision.Action != ActionDispatch {
		t.Fatalf("designPlan.decision = %+v, want ActionDispatch", designPlan.decision)
	}
	if ok, _, err := l.applyPlan(ctx, *designPlan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runID := designPlan.decision.RunRequest.RunID
	laneID := designPlan.decision.LaneID
	lane := l.laneTarget(laneID)
	seedRunRecordFiles(t, f.root, l.laneDirPath(laneID), runID, "", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), FenceFile), "docs/design/\n")

	writeZeroOQFile(t, filepath.Join(lane, planDoc), planText)
	runGit(t, lane, "add", planDoc)
	runGit(t, lane, "commit", "-qm", "plan: add companion plan")
	preSquashHead := runGit(t, lane, "rev-parse", "HEAD")

	// Squash-land the design run onto main while the design item remains in-queue
	// waiting on its child tasks, and move the lane HEAD to the squashed trunk commit.
	runGit(t, f.root, "merge", "--squash", preSquashHead)
	runGit(t, f.root, "commit", "-qm", "plan: land companion plan (squashed)")
	squashedTrunk := runGit(t, f.root, "rev-parse", TrunkRef)
	if squashedTrunk == preSquashHead {
		t.Fatalf("expected squashed trunk %s to differ from pre-squash head %s", squashedTrunk, preSquashHead)
	}
	runGit(t, lane, "reset", "-q", "--hard", squashedTrunk)

	cand := Candidate{
		ItemID:   designID,
		RunID:    runID,
		LaneID:   laneID,
		Worktree: lane,
		BaseSHA:  base,
		HeadSHA:  preSquashHead,
		Request:  designPlan.decision.RunRequest,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, candidateReadyKind, runID, cand, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateGatedKind, runID, cand, l.cfg.Now()); err != nil {
			return err
		}
		// Simulate the worker having exited and the candidate holding a retained
		// examination lease (leased_until = NULL) rather than an active worker lease.
		if _, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'leased', run_id = ?, leased_until = NULL WHERE lane_id = ?`, run.LaneStateLeased, runID, laneID); err != nil {
			return err
		}
		return recordFixtureLanding(tx, designID, runID, squashedTrunk, 1)
	})

	// Subsequent pass on the same loop must settle without raising candidate-record-mismatch,
	// without re-gating or re-landing, and without moving the design item out of in-queue.
	gatesBefore := steps.gates
	landsBefore := steps.lands
	runOnePass(t, l)

	if steps.gates != gatesBefore || steps.lands != landsBefore {
		t.Fatalf("landed design run was re-gated or re-landed: gates %d->%d lands %d->%d", gatesBefore, steps.gates, landsBefore, steps.lands)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[designID]; held {
			t.Fatalf("unexpected fault on %s after subsequent pass: %+v", designID, fault)
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, designID).Scan(&state); err != nil {
			return err
		}
		if state != StateInQueue {
			t.Fatalf("%s state = %q, want %q", designID, state, StateInQueue)
		}
		return nil
	})

	// Restart into a fresh Loop instance and run another pass: the design item stays held
	// on waits-on-pieces with no candidate-record-mismatch fault.
	restarted := f.loop(t, steps, &itemContentStager{})
	restarted.cfg.Lanes = []string{"lane-1", "lane-2"}
	restarted.cfg.QuestionsCmd = []string{"cat", indexFile}
	restarted.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture"}

	afterRestartPlan := mustPlan(t, restarted)
	var designDecision *Decision
	for i := range afterRestartPlan {
		if afterRestartPlan[i].decision.ItemID == designID {
			d := afterRestartPlan[i].decision
			designDecision = &d
			break
		}
	}
	if designDecision == nil || designDecision.Action != ActionHold || designDecision.Reason != ReasonWaitsOnPieces {
		t.Fatalf("after restart plan for %s = %+v, want hold %q", designID, designDecision, ReasonWaitsOnPieces)
	}
	runOnePass(t, restarted)
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[designID]; held {
			t.Fatalf("unexpected fault on %s after restart: %+v", designID, fault)
		}
		return nil
	})
}

func TestVerifyDurableLandedRunSkipsCandidateMismatch(t *testing.T) {
	ctx := context.Background()
	designID := "item-design-design-verify-landed"
	f := newRefusalLoopFixture(t, designID)
	designDoc := "docs/design/verify-landed.md"
	writeZeroOQFile(t, filepath.Join(f.root, designDoc), "---\ntitle: Verify Landed\nstage: DECIDED\n---\n# Verify Landed\n")
	runGit(t, f.root, "add", designDoc)
	runGit(t, f.root, "commit", "-qm", "docs: add verify-landed")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='plan', design_doc=?, allowed_paths='["docs/design/"]' WHERE item_id=?`, designDoc, designID)
		return err
	})

	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeZeroOQFile(t, indexFile, `{"index":{"config":{"stages":{"DECIDED":"ready"}},"documents":[{"path":"`+designDoc+`","stage":"DECIDED","status":"accepted","questions":[]}]}}`)

	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture"}

	p := mustPlan(t, l)[0]
	if p.decision.Action != ActionDispatch {
		t.Fatalf("p.decision = %+v, want ActionDispatch", p.decision)
	}
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	lane := l.laneTarget(laneID)
	seedRunRecordFiles(t, f.root, l.laneDirPath(laneID), runID, "", base)
	runGit(t, lane, "reset", "-q", "--hard", base)

	writeZeroOQFile(t, filepath.Join(lane, designDoc), "---\ntitle: Verify Landed\nstage: DECIDED\n---\n# Verify Landed\nUpdated.\n")
	runGit(t, lane, "add", designDoc)
	runGit(t, lane, "commit", "-qm", "docs: update verify-landed")
	preSquashHead := runGit(t, lane, "rev-parse", "HEAD")

	runGit(t, f.root, "merge", "--squash", preSquashHead)
	runGit(t, f.root, "commit", "-qm", "docs: land verify-landed")
	squashedTrunk := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, lane, "reset", "-q", "--hard", squashedTrunk)

	cand := Candidate{
		ItemID:   designID,
		RunID:    runID,
		LaneID:   laneID,
		Worktree: lane,
		BaseSHA:  base,
		HeadSHA:  preSquashHead,
		Request:  p.decision.RunRequest,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, candidateReadyKind, runID, cand, l.cfg.Now()); err != nil {
			return err
		}
		return recordFixtureLanding(tx, designID, runID, squashedTrunk, 1)
	})

	var res LoopResult
	stop, landed, err := l.Verify(ctx, cand, &res, nil)
	if err != nil || stop != "" || !landed {
		t.Fatalf("Verify = (stop=%q landed=%v err=%v), want landed=true", stop, landed, err)
	}
	if steps.gates != 0 || steps.lands != 0 {
		t.Fatalf("Verify re-gated or re-landed: gates=%d lands=%d", steps.gates, steps.lands)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[designID]; held {
			t.Fatalf("Verify raised fault %+v", fault)
		}
		return nil
	})
}
