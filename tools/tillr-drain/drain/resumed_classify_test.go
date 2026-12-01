package drain

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A worker resumed after a gate refusal in a graph that gained its classify node after the
// returned attempt ran must not be followed by classify: staging a first node resets the
// lane to the base and drops the commit the resumed worker made.
//
// Recorded 2026-11-29: two resumed workers' corrected commits were reset away this way, and
// the next examination refused the attempt as a no-op.
func TestResumedWorkerAfterGateRefusalIsNotFollowedByClassify(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	const itemID, attempt = "item-resumed-classify", 2
	w := &Workflow{Name: "single-worker", Version: 1,
		Stages: []WorkflowStage{
			{ID: "classify", Kind: "agent", Seat: "classify", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "classify", To: "work"}},
	}
	workRun := "run-" + itemID + "-a2-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Attempt 1 ran the work node alone: its graph had no classify node.
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,1,'work',?,'passed')`, itemID, "run-"+itemID+"-a1"); err != nil {
			return err
		}
		d := Decision{
			ItemID: itemID, Attempt: attempt, NodeIndex: 1, Workflow: w,
			RunRequest:          &run.Request{RunID: workRun, SessionTurn: true},
			WorkerSessionReason: "resumed-worker",
			Returned: &ReturnedEnding{Cause: RefusalGate, WorkerSession: &WorkerSession{
				RunID: "run-" + itemID + "-a1", NodeIndex: 0, Attempt: 1, Workflow: w,
			}},
		}
		if err := carryReturnedNodeInputs(tx, d); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,'work',?,'passed')`, itemID, attempt, workRun)
		return err
	})
	next, err := l.nextWorkflowNode(ctx, Decision{ItemID: itemID, Attempt: attempt, Workflow: w, NodeIndex: 1})
	if err != nil {
		t.Fatal(err)
	}
	if next >= 0 {
		t.Fatalf("a node was dispatched after the resumed worker: %s", w.Stages[next].ID)
	}
}

// A lane tip that no recorded candidate contains is kept under refs/tillr/preserved before
// staging clears it.
func TestClearingUnrecordedLaneTipPreservesIt(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	runGit(t, f.root, "checkout", "-qb", "lane-work")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "worker fix")
	sha := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, "run-item-a-a1-n2", pendingWork{
			Decision:    Decision{ItemID: "item-a", LaneID: "lane-1", NodeBaseSHA: sha, RunRequest: &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1"}},
			ParentRunID: "run-item-a-a1-n2", Done: true,
		}, time.Now().UTC())
	})
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	if _, err := stager.clearableLaneCopy(ctx, "lane-1", "item-a", sha, ""); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", preservedPrefix+"lane-tip-"+sha+"^{commit}"); got != sha {
		t.Fatalf("preserved %s, want %s", got, sha)
	}
}

// Staging that clears a lane tip no recorded candidate contains keeps it under
// refs/tillr/preserved and names that ref in the lane-copy record.
func TestStagingClearingUnrecordedTipNamesItsPreservedRef(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-qb", "lane-copy")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "resumed worker fix")
	sha := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, "run-item-a-a1-n2", pendingWork{
			Decision:    Decision{ItemID: "item-a", LaneID: "lane-1", NodeBaseSHA: sha, RunRequest: &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1"}},
			ParentRunID: "run-item-a-a1-n2", Done: true,
		}, time.Now().UTC())
	})
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	if err := stager.refuseUnlandedCommit(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, f.root); err != nil {
		t.Fatal(err)
	}
	ref := preservedPrefix + "lane-tip-" + sha
	if got := runGit(t, f.root, "rev-parse", "--verify", ref+"^{commit}"); got != sha {
		t.Fatalf("preserved %s, want %s", got, sha)
	}
	got := laneCopyEvents(t, f)
	if len(got) != 1 || !strings.Contains(got[0], `"preserved_ref":"`+ref+`"`) {
		t.Fatalf("the reset does not name the preserved ref: %v", got)
	}
}

// When a resumed builder repairs a gate refusal and calls land, its branch is not reset
// before the resume, the offered commit goes to the gate, and no classify step runs.
func TestResumedBuilderRepairsGateRefusalAndCallsLandGoesToGateWithoutClassify(t *testing.T) {
	f, l := designSeatFixture(t)
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Seats["classify"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]', body_ref='' WHERE item_id='item-a'`)
		return err
	})
	first := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	w := &Workflow{Name: "single-worker", Version: 1, Stages: []WorkflowStage{
		{ID: "classify", Kind: "agent", Seat: "classify", Access: "read_only", Outputs: map[string]string{deliveryOutput: "json"}},
		{ID: "work", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"candidate.txt"}}},
	}, Edges: []WorkflowEdge{{From: "classify", To: "work"}}}
	first.decision.Workflow = w
	first.decision.NodeIndex = 1
	first.decision.NodeBaseSHA = base
	dir := l.laneDirPath(first.decision.LaneID)
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	target := l.laneTarget(first.decision.LaneID)
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "first\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "first")
	firstHead := runGit(t, target, "rev-parse", "HEAD")
	finishRefused(t, f, l, first, RefusalGate, "fixture refusal", "documents", "dead anchor")
	if stop := l.abandon(context.Background(), first.decision.LaneID, first.decision.RunRequest.RunID, firstHead); stop != "" {
		t.Fatal(stop)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}

	p := mustPlan(t, l)[0]
	if p.decision.NodeIndex != 1 || p.decision.Workflow == nil || !p.decision.RunRequest.SessionTurn {
		t.Fatalf("expected resumed writer at node 1, got %+v", p.decision)
	}
	p.decision.RunRequest.Command = []string{continuationShell(t), "-c", `test "$TILLR_SESSION_MODE" = resume || exit 71
printf 'second\n' > candidate.txt
git add candidate.txt
git commit -qm second
echo 'RESULT: done'
`}
	d := applyReturnedTurn(t, l, p, base)
	if got := runGit(t, target, "rev-parse", "HEAD"); got != firstHead {
		t.Fatalf("resumed builder branch was reset before resume: head=%s, want=%s", got, firstHead)
	}
	steps := &returnedGraphSteps{returnedLandingSteps: &returnedLandingSteps{continuationSteps: &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}, root: f.root}}
	l.cfg.Steps = steps
	rec, log, err := steps.Run(context.Background(), *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}
	repairedHead := runGit(t, target, "rev-parse", "HEAD")
	stagedBase := l.laneFile(d.LaneID, BaseSHAFile)
	if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID), landingOfferFile, landingOffer{
		CallID: "land-repair",
		Tool:   "land",
		Commit: repairedHead,
		Base:   stagedBase,
	}); err != nil {
		t.Fatal(err)
	}
	outcome := l.settle(context.Background(), d, rec, log, base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle resumed land call: stop=%q err=%v", outcome.stop, outcome.err)
	}
	if steps.gates != 1 || steps.lands != 1 {
		t.Fatalf("offered commit did not go to gate and land: gates=%d lands=%d", steps.gates, steps.lands)
	}
	offered := runGit(t, f.root, "rev-parse", steps.landedHead+"^{tree}")
	if offered != runGit(t, target, "rev-parse", "HEAD^{tree}") || runGit(t, f.root, "log", "-1", "--format=%s", steps.landedHead) != "second" {
		t.Fatalf("landed %q, want resumed builder's commit %s", steps.landedHead, repairedHead)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT (SELECT count(*) FROM runs WHERE item_id='item-a' AND run_id LIKE ?) + (SELECT count(*) FROM dispatches WHERE item_id='item-a' AND run_id LIKE ?)`, "%-a"+strconv.Itoa(d.Attempt)+"-n1%", "%-a"+strconv.Itoa(d.Attempt)+"-n1%").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("classify was dispatched in attempt %d", d.Attempt)
		}
		return nil
	})
}
