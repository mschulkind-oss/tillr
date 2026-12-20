package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkflowPredecessorRunHoldsPredecessorUnstaged(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	if err := os.MkdirAll(RunDir(f.root, "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'scout', 'run-1', 'completed')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'plan', 'run-2', 'completed')`)
		return err
	})

	d := Decision{
		ItemID: "item-a", Attempt: 1, NodeIndex: 2,
		Workflow: &Workflow{
			Name: "scout-plan-build", Version: 1,
			Stages: []WorkflowStage{
				{ID: "scout", Seat: "scout", Kind: "agent", Access: "read-only"},
				{ID: "plan", Seat: "plan", Kind: "agent", Access: "read-only"},
				{ID: "build", Seat: "build", Kind: "agent", Access: "write"},
			},
		},
		RunRequest: &run.Request{ItemID: "item-a", RunID: "run-3"},
	}

	_, err := l.workflowPredecessorRun(ctx, d)
	var ph *lanepool.PreserveHoldError
	if !errors.As(err, &ph) || ph.Reason != ReasonPredecessorUnstaged || !strings.Contains(err.Error(), "run-2") {
		t.Fatalf("workflowPredecessorRun = %v, want %s naming latest predecessor run-2", err, ReasonPredecessorUnstaged)
	}
}

func TestPreservedWorkForDecisionFallsBackFromRejectingReview(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	buildRun, reviewRun := "run-a4-n1", "run-a4-n2"
	workflow := &Workflow{
		Name: "build-review", Version: 1,
		Stages: []WorkflowStage{
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
			{ID: "review", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	buildRef := preservedPrefix + buildRun
	runGit(t, f.root, "update-ref", buildRef, runGit(t, f.root, "rev-parse", TrunkRef))
	for _, tc := range []struct {
		runID string
		index int
		ref   string
	}{
		{buildRun, 0, buildRef},
		{reviewRun, 1, preservedPrefix + reviewRun},
	} {
		p := PreservedWork{RunID: tc.runID, ItemID: "item-a", LaneID: "lane-1", Ref: tc.ref, Repository: f.root}
		if err := appendJudgment(ctx, f.storePath, workPreservedKind, "run", tc.runID, p, l.cfg.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		d := Decision{ItemID: "item-a", Attempt: 4, LaneID: "lane-1", Workflow: workflow, NodeIndex: tc.index,
			RunRequest: &run.Request{ItemID: "item-a", RunID: tc.runID, LaneID: "lane-1", Backend: "fixture"}}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,?, 'item', 'item-a', ?)`,
				l.cfg.Now().UnixMilli(), DecisionKind, string(raw))
			return err
		})
	}
	if out := runGit(t, f.root, "for-each-ref", "--format=%(refname)", preservedPrefix+reviewRun); out != "" {
		t.Fatalf("rejecting review unexpectedly has preserved ref %q", out)
	}

	got, err := l.preservedWorkForDecision(ctx, Decision{ItemID: "item-a", LaneID: "lane-1"}, reviewRun)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RunID != buildRun {
		t.Fatalf("donor = %+v, want prior build %s", got, buildRun)
	}

	if err := appendJudgment(ctx, f.storePath, workPrunedKind, "run", reviewRun, PreservedWork{
		RunID: reviewRun, ItemID: "item-a", LaneID: "lane-1", Ref: preservedPrefix + reviewRun, Repository: f.root,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	got, err = l.preservedWorkForDecision(ctx, Decision{ItemID: "item-a", LaneID: "lane-1"}, reviewRun)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RunID != buildRun {
		t.Fatalf("donor without a live review record = %+v, want prior build %s", got, buildRun)
	}
}

func TestPreservedWorkForDecisionLooksUpNamedRunIDAlone(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	if err := appendJudgment(ctx, f.storePath, workPreservedKind, "run", "run-other", PreservedWork{
		RunID:      "run-other",
		ItemID:     "item-a",
		LaneID:     "lane-1",
		Ref:        "refs/tillr/preserved/run-other",
		Repository: f.root,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'build', 'run-other', 'failed')`)
		return err
	})

	d := Decision{
		ItemID:          "item-a",
		Attempt:         1,
		SupersedesRunID: "run-other",
		Workflow:        &Workflow{Name: "w", Version: 1},
	}
	for _, runID := range []string{"", "run-missing"} {
		got, err := l.preservedWorkForDecision(ctx, d, runID)
		if err != nil || got != nil {
			t.Fatalf("preservedWorkForDecision(runID=%q) = (%+v, %v), want (nil, nil)", runID, got, err)
		}
	}
	got, err := l.preservedWorkForDecision(ctx, d, "run-other")
	if err != nil || got == nil || got.RunID != "run-other" {
		t.Fatalf("preservedWorkForDecision(run-other) = (%+v, %v), want run-other", got, err)
	}
}

func TestDesignAnswerLandedHoldsStaleBaseWhenNotInTip(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	runGit(t, f.root, "checkout", "-q", "-b", "side-answer")
	writeRepoFile(t, f.root, "side.txt", "answer\n")
	runGit(t, f.root, "add", "side.txt")
	runGit(t, f.root, "commit", "-qm", "side answer")
	orphan := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	if err := appendJudgment(ctx, f.storePath, item.ConflictKind, "item", "item-a", item.Conflict{
		ConflictID:  "c-1",
		ItemID:      "item-a",
		Status:      "answered",
		WaitingOn:   "design",
		DesignRunID: "run-design",
		AnswerHead:  orphan,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(item_id, run_id, verdict_id, base_sha, head_sha, trunk_before, trunk_after, result, event_seq) VALUES('item-a', 'run-design', 'v-1', ?, ?, ?, ?, 'landed', 1)`,
			tip, orphan, tip, orphan)
		return err
	})

	s := openFixture(t, f.storePath)
	defer s.Close()
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, dErr := designAnswerLanded(ctx, r, f.root, tip, "item-a")
		var ph *lanepool.PreserveHoldError
		if !errors.As(dErr, &ph) || ph.Reason != ReasonStaleBase || !strings.Contains(dErr.Error(), orphan[:7]) {
			t.Fatalf("designAnswerLanded = %v, want %s naming %s", dErr, ReasonStaleBase, orphan[:7])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlanHoldsItemDefinitionFaultWhenBodySourceMissing(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.gatePolicy.LaneBase = "green"
	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, green)
	writeRepoFile(t, f.root, "other.txt", "advance\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "advance tip")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = 'item-a'`, filepath.Join("briefs", "missing.md"))
		return err
	})
	plans := mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("plans = %d, want 1", len(plans))
	}
	ok, _, err := l.applyPlan(ctx, plans[0], tip, l.cfg.Now())
	if err != nil || ok {
		t.Fatalf("applyPlan = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	fault, held := faultOf(t, f, "item-a")
	if !held || fault.Reason != ReasonItemDefinitionFault {
		t.Fatalf("fault = %+v (%v), want %s", fault, held, ReasonItemDefinitionFault)
	}
}

func TestStaleGreenAdvancesBaseForSyncDesignAndDefectItems(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-design-pi-fork-diet", "item-design-empty-body", "defect-04d7aed84490")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	l.gatePolicy.LaneBase = "green"
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"build": {"fixture"}, "design": {"fixture"}}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[{"path":"docs/design/pi-fork-diet.md","stage":"DESIGN","questions":[]}]}}'`}

	staleGreen := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, staleGreen)

	docPath := "docs/design/pi-fork-diet.md"
	docPath2 := "docs/design/pi-fork-diet-empty-body.md"
	writeRepoFile(t, f.root, docPath, "# Pi Fork Diet\n\nPlain design doc without item block.\n")
	writeRepoFile(t, f.root, docPath2, "# Pi Fork Diet Empty Body\n\nPlain design doc without item block.\n")
	runGit(t, f.root, "add", docPath, docPath2)
	runGit(t, f.root, "commit", "-qm", "create design docs after green")
	docCommit := runGit(t, f.root, "rev-parse", TrunkRef)

	writeRepoFile(t, f.root, "later.txt", "unrelated\n")
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "later trunk commit")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[{"path":"docs/design/pi-fork-diet.md","stage":"DESIGN","questions":[]},{"path":"docs/design/pi-fork-diet-empty-body.md","stage":"DESIGN","questions":[]}]}}'`}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET kind = 'design', seat = 'design', intake_source = 'sync-design', design_doc = ?, body_ref = ? WHERE item_id = 'item-design-pi-fork-diet'`, docPath, docPath); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET kind = 'design', seat = 'design', intake_source = 'sync-design', design_doc = ?, body_ref = '' WHERE item_id = 'item-design-empty-body'`, docPath2); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET seat = 'build', rank = '000', body_ref = '', design_doc = '', allowed_paths = ? WHERE item_id = 'defect-04d7aed84490'`, `["`+docPath+`"]`)
		return err
	})

	plans := mustPlan(t, l)
	seen := map[string]string{}
	for _, p := range plans {
		if p.decision.Action != ActionDispatch {
			t.Logf("non-dispatch plan: %+v", p.decision)
			continue
		}
		ok, work, err := l.applyPlan(ctx, p, tip, l.cfg.Now())
		if err != nil || !ok || work == nil {
			t.Fatalf("applyPlan(%s) = (ok=%v, work=%+v, err=%v), want dispatched", p.decision.ItemID, ok, work, err)
		}
		seen[p.decision.ItemID] = work.BaseSHA
	}
	for _, id := range []string{"item-design-pi-fork-diet", "item-design-empty-body", "defect-04d7aed84490"} {
		if seen[id] != docCommit {
			t.Fatalf("%s staged base = %q (staleGreen=%s), want %s containing %s", id, seen[id], staleGreen, docCommit, docPath)
		}
	}
}
