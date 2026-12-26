package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// milestoneCutoffFixture ranks item-m2 (inside v0.9) and item-post (behind it), then sets the
// v0.9 cutoff. It returns the why reason the drain reports for item-post.
func milestoneCutoffFixture(t *testing.T) (refusalLoopFixture, *Loop, string) {
	t.Helper()
	f, l := passFixture(t, "item-m2", "item-post")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id WHEN 'item-m2' THEN 'am' WHEN 'item-post' THEN 'b' ELSE '' END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m2' THEN 'v0.9: Reliable local storage'
				WHEN 'item-post' THEN 'v1.0: Offline client'
				ELSE '' END`)
		return err
	})
	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	lanes := []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	s := openFixture(t, f.storePath)
	defer s.Close()
	var whyReason string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		ans, err := Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, row := range ans.Rows {
			if row.ItemID == "item-post" {
				whyReason = row.Reason
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("Why: %v", err)
	}
	if !strings.HasPrefix(whyReason, milestoneHoldReason) || strings.Count(whyReason, "[behind-cutoff]") != 1 {
		t.Fatalf("why reason for item-post = %q, want %q with one [behind-cutoff] marker", whyReason, milestoneHoldReason)
	}
	return f, l, whyReason
}

// milestoneHoldReason is the planner's hold reason. The why table appends the behind-cutoff
// marker to it; the dispatch decision carries the bare milestone reason.
const milestoneHoldReason = "held behind milestone cutoff v0.9"

// TestMilestoneCutoffBlocksDispatchAfterRestart pins that an ordinary item the drain
// reports as "held behind milestone cutoff" is not dispatched by a pass run after a
// loop restart, and that the pass decision agrees with `tillr-drain why`.
func TestMilestoneCutoffBlocksDispatchAfterRestart(t *testing.T) {
	f, l, whyReason := milestoneCutoffFixture(t)

	// A fresh loop over the same store stands in for the restarted drain: a real dispatch
	// pass must run the in-cutoff item and never claim or run the held one.
	steps := &recordingSteps{}
	restarted := f.loop(t, steps, &itemContentStager{})
	restarted.cfg.TmpUsagePath = t.TempDir()
	restarted.cfg.Policy.Backends = l.cfg.Policy.Backends
	restarted.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	onePassNoStop(t, restarted)
	if steps.ran("item-post") {
		t.Fatalf("restarted dispatch pass ran item-post while why reports %q", whyReason)
	}
	if !steps.ran("item-m2") {
		t.Fatal("restarted dispatch pass ran no in-cutoff item; the held assertion is vacuous")
	}
	for _, p := range mustPlan(t, restarted) {
		if p.decision.ItemID == "item-post" && !holdReasonMatches(p.decision.Reason, milestoneHoldReason) {
			t.Fatalf("restarted pass reason = %q, want %q (matching why)", p.decision.Reason, milestoneHoldReason)
		}
	}
}

// TestMilestoneCutoffHoldsPersistedContinuationAfterRestart pins the restart path fresh
// planning never sees: a Ready continuation persisted before a loop restart is resumed by
// the restarted loop's pass. Under the active cutoff that pass must hold it with the reason
// `tillr-drain why` reports, not dispatch it.
func TestMilestoneCutoffHoldsPersistedContinuationAfterRestart(t *testing.T) {
	f, l, whyReason := milestoneCutoffFixture(t)
	at := l.cfg.Now().UTC()

	buildReq := &run.Request{RunID: "run-item-post-a1-n2", ItemID: "item-post", LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
	buildDec := Decision{ItemID: "item-post", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Seat: "build", RunRequest: buildReq}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, buildReq.RunID, &pendingWork{Decision: buildDec, Ready: true}, at)
	})

	restarted := f.loop(t, &recordingSteps{}, &itemContentStager{})
	restarted.cfg.TmpUsagePath = t.TempDir()
	restarted.cfg.Policy.Backends = l.cfg.Policy.Backends
	restarted.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	sawHeld := false
	for _, p := range mustPlan(t, restarted) {
		if p.decision.ItemID != "item-post" {
			continue
		}
		sawHeld = true
		if p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry {
			t.Fatalf("restarted pass dispatched the persisted continuation for item-post (%s, %s) while why reports %q", p.decision.Action, p.decision.Reason, whyReason)
		}
		if p.decision.Action != ActionHold || !holdReasonMatches(p.decision.Reason, milestoneHoldReason) {
			t.Fatalf("restarted continuation = (%s, %q), want (hold, %q) matching why", p.decision.Action, p.decision.Reason, milestoneHoldReason)
		}
	}
	if !sawHeld {
		t.Fatal("restarted pass produced no decision for item-post; the held assertion is vacuous")
	}
}

// TestMilestoneCutoffSetAfterPlanningDeclinesApply pins the claim-time recheck: a dispatch
// planned before a cutoff was set is declined when applied, with the reason `why` reports,
// and nothing is written for it.
func TestMilestoneCutoffSetAfterPlanningDeclinesApply(t *testing.T) {
	f, l := passFixture(t, "item-m2", "item-post")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id WHEN 'item-m2' THEN 'am' WHEN 'item-post' THEN 'b' ELSE '' END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m2' THEN 'v0.9: Reliable local storage'
				WHEN 'item-post' THEN 'v1.0: Offline client'
				ELSE '' END`)
		return err
	})
	var plan plannedApplication
	found := false
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-post" && isDispatch(p.decision) {
			plan, found = p, true
		}
	}
	if !found {
		t.Fatal("pre-cutoff plan did not dispatch item-post; the apply assertion would be vacuous")
	}

	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	const wantReason = "held behind milestone cutoff v0.9"
	before := eventCount(t, f.storePath)
	ok, _, err := l.applyPlan(context.Background(), plan, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now().UTC())
	if err != nil || ok {
		t.Fatalf("dispatch applied behind an active cutoff: ok=%v err=%v", ok, err)
	}
	assertOnlyDispatchDecline(t, f.storePath, before, plan.decision, wantReason)
}

// cutoffDesignRetryFixture raises item-a's conflict again through the design retry face, the
// queued design retry TILLR-306 reports, then sets a milestone cutoff that holds item-a. The
// cutoff target item-m2 is inside the cutoff and item-a sits behind it.
func cutoffDesignRetryFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, "item-m2", "item-a")
	commitBlock(t, f.root, "item-a", "- **c1:** the first criterion of item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{root: f.root, laneRoot: f.laneRoot})
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"design": {"fixture"}}
	holdWALKeeper(t, f.storePath)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemFenceFile), "")
	rec := run.Record{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	recordItemAConflict(t, f, l, "raised", "design")
	design := endDesignRun(t, f, l, RefusalNoOp)
	objectToOwner(t, f, l, design)
	if _, err := retryDesignRun(t, f, l, design); err != nil {
		t.Fatalf("the design retry was refused: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id WHEN 'item-m2' THEN 'am' WHEN 'item-a' THEN 'b' ELSE '' END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m2' THEN 'v0.9: Reliable local storage'
				WHEN 'item-a' THEN 'v1.0: Offline client'
				ELSE '' END`)
		return err
	})
	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	return f, l
}

// TestCutoffHoldsQueuedDesignRetryAsHold pins that a queued design retry for an item behind
// an active milestone cutoff plans as a hold with the cutoff reason, not as a design dispatch
// that the claim-time recheck would decline on every pass.
func TestCutoffHoldsQueuedDesignRetryAsHold(t *testing.T) {
	_, l := cutoffDesignRetryFixture(t)
	const wantReason = "held behind milestone cutoff v0.9"
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionHold || !holdReasonMatches(p.decision.Reason, wantReason) {
		t.Fatalf("queued design retry behind the cutoff planned as (%s, %q), want (hold, %q): %+v", p.decision.Action, p.decision.Reason, wantReason, p.decision)
	}
}

// TestMilestoneCutoffHoldsRewriteCallDesignDispatch pins the fresh-planning path that bypasses
// the release-cutoff predicate: a pending rewrite call dispatches a design run before the
// item's cutoff check runs, so the planner emitted a dispatch that the claim-time recheck
// then declined as "held behind milestone cutoff", spinning every pass. The planner must hold
// the item with the reason the claim gate reports.
func TestMilestoneCutoffHoldsRewriteCallDesignDispatch(t *testing.T) {
	f, l, itemID := splitFixture(t)
	recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "c5 asks for unrecorded cause")
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET rank = CASE item_id WHEN 'queue-before' THEN 'a' ELSE '' END WHERE item_id IN ('queue-before', ?)`, itemID)
		return err
	})
	if _, _, err := SetCutoff(context.Background(), f.storePath, "queue-before"); err != nil {
		t.Fatalf("SetCutoff(queue-before): %v", err)
	}
	const wantReason = "held behind milestone cutoff queue-before"
	d := decisionFor(t, l, itemID).decision
	if d.Action == ActionDispatch {
		t.Fatalf("planner dispatched %s (%s) under the cutoff; claimDispatch declines it as %q", itemID, d.Reason, wantReason)
	}
	if d.Action != ActionHold || d.Reason != wantReason {
		t.Fatalf("decision for %s = (%s, %q), want (hold, %q)", itemID, d.Action, d.Reason, wantReason)
	}
}

func TestMilestoneCutoffUsesMembershipAndDependencyClosure(t *testing.T) {
	f, _ := passFixture(t, "m1", "m2", "m3", "legacy-low", "legacy-equal", "legacy-empty", "dep-one", "dep-two")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id WHEN 'm1' THEN 'r-001' WHEN 'm2' THEN 'r-002' WHEN 'm3' THEN 'r-003'
				WHEN 'legacy-low' THEN '----legacy' WHEN 'legacy-equal' THEN 'r-002' WHEN 'legacy-empty' THEN ''
				WHEN 'dep-one' THEN 'z-001' WHEN 'dep-two' THEN 'z-002' ELSE rank END,
			roadmap_milestone = CASE item_id WHEN 'm1' THEN 'Milestone 1: First'
				WHEN 'm2' THEN 'Milestone 2: Second' WHEN 'm3' THEN 'Milestone 3: Third' ELSE '' END`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
			('m2','dep-one','blocked_by'), ('dep-one','dep-two','blocked_by')`)
		return err
	})
	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "Milestone 2"); err != nil {
		t.Fatalf("SetCutoff: %v", err)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	var held map[string]bool
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { var err error; held, _, err = BelowMilestoneCutoffIDs(r); return err }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"legacy-low", "legacy-equal", "legacy-empty", "m3"} {
		if !held[id] {
			t.Errorf("%s not held behind milestone cutoff; held=%v", id, held)
		}
	}
	for _, id := range []string{"m1", "m2", "dep-one", "dep-two"} {
		if held[id] {
			t.Errorf("%s held despite milestone membership/dependency closure; held=%v", id, held)
		}
	}
}

// holdReasonMatches answers whether a hold reason is want. The planner appends the missing
// stored fact to a hold past a cutoff (" (no intake_source is stored)"), so a hold matches
// its bare reason with or without that detail.
func holdReasonMatches(got, want string) bool {
	return got == want || strings.HasPrefix(got, want+" (")
}
