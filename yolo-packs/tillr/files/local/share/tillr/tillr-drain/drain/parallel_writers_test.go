package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestParallelWritersClaimPinAndJoin(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Policy = &Policy{
		Seats: map[string]string{"build": "fixture", "verify": "fixture"},
		Backends: map[string]Backend{
			"fixture": {Adapter: "true", WorkingDir: WorktreeDir},
		},
	}

	wf := &Workflow{
		Name:    "parallel-test",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "work/p1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"docs/"}}},
			{ID: "work/p2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"tests/"}}},
			{ID: "work/join", Kind: "join", Access: "write"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
		},
		Edges: []WorkflowEdge{
			{From: "work/p1", To: "work/join"},
			{From: "work/p2", To: "work/join"},
			{From: "work/join", To: "verify"},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"work/join", "verify"}, EvaluatorSlot: "verify"},
	}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	d := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 0,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n1",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
		},
	}
	stampDecisionRequest(d, d.RunRequest)
	if !strings.HasPrefix(d.RunRequest.WorkingDir, "nodes/") {
		t.Fatalf("expected node working_dir, got %q", d.RunRequest.WorkingDir)
	}

	// With 2 lanes, claimParallelWithWorks claims both work/p1 and work/p2.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := l.claimParallelWithWorks(tx, &d, l.rotationLanes(), nil, nil, nil); err != nil {
			return err
		}
		if err := startNode(tx, d); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, &pendingWork{Decision: d, BaseSHA: base}, time.Now().UTC())
	})
	if len(d.Parallel) != 1 || d.Parallel[0].RunRequest.NodeID != "work/p2" {
		t.Fatalf("expected work/p2 in d.Parallel, got %+v", d.Parallel)
	}
	if d.RunRequest.Access != run.AccessWrite || d.Parallel[0].RunRequest.Access != run.AccessWrite {
		t.Fatalf("expected write access on parallel writers, got primary=%q sibling=%q", d.RunRequest.Access, d.Parallel[0].RunRequest.Access)
	}

	// Stage both writers into their isolated node checkouts.
	ctx := context.Background()
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	l.cfg.Stage = stager
	spec0 := StageSpec{Policy: l.cfg.Policy, Node: &wf.Stages[0], LaneID: "lane-1", ItemID: "item-a", RunID: d.RunRequest.RunID, Backend: "fixture", BaseSHA: base, WorkingDir: d.RunRequest.WorkingDir}
	if err := stager.Stage(ctx, spec0); err != nil {
		t.Fatalf("stage primary writer: %v", err)
	}
	d, err := l.stageParallel(ctx, d, base)
	if err != nil {
		t.Fatalf("stageParallel: %v", err)
	}

	wt1 := l.nodeTarget(d)
	wt2 := l.nodeTarget(d.Parallel[0])
	if wt1 == wt2 || !strings.Contains(wt1, "/nodes/") || !strings.Contains(wt2, "/nodes/") {
		t.Fatalf("expected distinct node worktrees, got %q and %q", wt1, wt2)
	}

	// Each writer commits in its own checkout without touching the primary worktree.
	if err := os.MkdirAll(filepath.Dir(filepath.Join(wt1, "docs", "a.md")), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt1, "docs", "a.md"), "# A\n")
	runGit(t, wt1, "add", ".")
	runGit(t, wt1, "commit", "-qm", "feat: add docs/a.md")
	sha1 := runGit(t, wt1, "rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Dir(filepath.Join(wt2, "tests", "b.txt")), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt2, "tests", "b.txt"), "b\n")
	runGit(t, wt2, "add", ".")
	runGit(t, wt2, "commit", "-qm", "feat: add tests/b.txt")
	sha2 := runGit(t, wt2, "rev-parse", "HEAD")

	if err := l.pinNodeCommit(ctx, "lane-1", "item-a", "work/p1", d.RunRequest.RunID, sha1); err != nil {
		t.Fatalf("pinNodeCommit p1: %v", err)
	}
	if err := l.pinNodeCommit(ctx, "lane-1", "item-a", "work/p2", d.Parallel[0].RunRequest.RunID, sha2); err != nil {
		t.Fatalf("pinNodeCommit p2: %v", err)
	}

	// Run join stage in-process.
	joinDec := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 2,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			WorkingDir: WorktreeDir,
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return startNode(tx, joinDec)
	})
	rec, log, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err != nil {
		t.Fatalf("runJoinStage: %v", err)
	}
	if rec.Backend != "command" || !strings.Contains(log, "RESULT: done") {
		t.Fatalf("unexpected join rec/log: %+v / %q", rec, log)
	}

	primaryWT := l.laneTarget("lane-1")
	joinedHead := runGit(t, primaryWT, "rev-parse", "HEAD")
	if joinedHead == base {
		t.Fatal("expected primary worktree HEAD to advance after join")
	}
	if got := runGit(t, primaryWT, "show", joinedHead+":docs/a.md"); got != "# A" {
		t.Fatalf("docs/a.md = %q, want # A", got)
	}
	if got := runGit(t, primaryWT, "show", joinedHead+":tests/b.txt"); got != "b" {
		t.Fatalf("tests/b.txt = %q, want b", got)
	}
	// NodePinRefs remain while per-node checkouts are deleted.
	if got := runGit(t, f.root, "rev-parse", nodePinRef("item-a", "work/p1")); got != sha1 {
		t.Fatalf("NodePinRef p1 = %s, want %s", got, sha1)
	}
	if _, err := os.Stat(wt1); !os.IsNotExist(err) {
		t.Fatalf("expected node checkout %q to be deleted after join", wt1)
	}

	// Verify evaluatorCandidate skips kind: "join".
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE run_id=?`, joinDec.RunRequest.RunID)
		return err
	})
	verifyDec := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 3,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n4",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
		},
	}
	c, err := l.evaluatorCandidate(ctx, verifyDec)
	if err != nil {
		t.Fatalf("evaluatorCandidate: %v", err)
	}
	for _, w := range c.Writers {
		if w.NodeID == "work/join" {
			t.Fatalf("evaluatorCandidate should skip kind: join, got %+v", c.Writers)
		}
	}
}

func TestJoinConflictSplicesReconcileAndEscalatesRepeat(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Policy = &Policy{
		Seats: map[string]string{"build": "fixture", "verify": "fixture"},
		Backends: map[string]Backend{
			"fixture": {Adapter: "true", WorkingDir: WorktreeDir},
		},
	}

	wf := &Workflow{
		Name:    "parallel-conflict",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "work/p1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"shared.txt"}}},
			{ID: "work/p2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"shared.txt", "extra.txt"}}},
			{ID: "work/join", Kind: "join", Access: "write"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
		},
		Edges: []WorkflowEdge{
			{From: "work/p1", To: "work/join"},
			{From: "work/p2", To: "work/join"},
			{From: "work/join", To: "verify"},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"work/join", "verify"}, EvaluatorSlot: "verify"},
	}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ctx := context.Background()

	// Create two conflicting commits and pin them at NodePinRef.
	wt1 := nodeWorktreePath(f.laneRoot, "item-a", "work/p1")
	runGit(t, f.root, "worktree", "add", "-f", "-B", "tillr/test-nodes/item-a/p1", wt1, base)
	writeForkFile(t, filepath.Join(wt1, "shared.txt"), "from p1\n")
	runGit(t, wt1, "add", ".")
	runGit(t, wt1, "commit", "-qm", "feat: p1")
	sha1 := runGit(t, wt1, "rev-parse", "HEAD")
	if err := l.pinNodeCommit(ctx, "lane-1", "item-a", "work/p1", "run-p1", sha1); err != nil {
		t.Fatal(err)
	}

	wt2 := nodeWorktreePath(f.laneRoot, "item-a", "work/p2")
	runGit(t, f.root, "worktree", "add", "-f", "-B", "tillr/test-nodes/item-a/p2", wt2, base)
	writeForkFile(t, filepath.Join(wt2, "shared.txt"), "from p2\n")
	runGit(t, wt2, "add", ".")
	runGit(t, wt2, "commit", "-qm", "feat: p2")
	sha2 := runGit(t, wt2, "rev-parse", "HEAD")
	if err := l.pinNodeCommit(ctx, "lane-1", "item-a", "work/p2", "run-p2", sha2); err != nil {
		t.Fatal(err)
	}

	joinDec := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 2,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			WorkingDir: WorktreeDir,
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return startNode(tx, joinDec)
	})

	_, log, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err != nil {
		t.Fatalf("runJoinStage conflict: %v", err)
	}
	if !strings.Contains(log, "conflict across 2 writers on shared.txt") {
		t.Fatalf("unexpected conflict log: %q", log)
	}

	// Verify node_runs.outcome = 'handled-fail' and graph_revisions spliced work/join-reconcile.
	var outcome, target string
	var splicedWF *Workflow
	if err := l.readStore(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, joinDec.RunRequest.RunID).Scan(&outcome); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT target FROM graph_revisions WHERE item_id='item-a' ORDER BY rowid DESC LIMIT 1`).Scan(&target); err != nil {
			return err
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works["item-a"]; w != nil {
			splicedWF = w.Decision.Workflow
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if outcome != "handled-fail" || target != "work/join-reconcile" || splicedWF == nil {
		t.Fatalf("outcome=%q target=%q splicedWF=%v", outcome, target, splicedWF)
	}

	// Identical repeat conflict escalates to design (item.conflict).
	joinDec2 := joinDec
	joinDec2.Attempt = 2
	joinDec2.RunRequest = &run.Request{RunID: "run-item-a-a2-n3-repeat", ItemID: "item-a", LaneID: "lane-1", Backend: "command", WorkingDir: WorktreeDir}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return startNode(tx, joinDec2)
	})
	if _, _, err := l.runJoinStage(ctx, joinDec2, time.Now().UTC(), &LoopResult{}); err != nil {
		t.Fatalf("repeat runJoinStage conflict: %v", err)
	}
	var conflictCount int
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.conflict' AND json_extract(payload,'$.conflict_id')=?`, "conflict-"+joinDec2.RunRequest.RunID).Scan(&conflictCount)
	}); err != nil {
		t.Fatal(err)
	}
	if conflictCount != 1 {
		t.Fatalf("expected 1 design conflict on identical repeat, got %d", conflictCount)
	}
}

// pwsJoinWorkflow is a two-writer join: work/p1 and work/p2 both feed work/join.
func pwsJoinWorkflow() *Workflow {
	return &Workflow{
		Name:    "parallel-pws",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "work/p1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"docs/"}}},
			{ID: "work/p2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"tests/"}}},
			{ID: "work/join", Kind: "join", Access: "write"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
		},
		Edges: []WorkflowEdge{
			{From: "work/p1", To: "work/join"},
			{From: "work/p2", To: "work/join"},
			{From: "work/join", To: "verify"},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"work/join", "verify"}, EvaluatorSlot: "verify"},
	}
}

// pwsRecordNode writes a node_runs row for item-a attempt 1 with the given outcome.
func pwsRecordNode(t *testing.T, f refusalLoopFixture, node, outcome string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,?,?,?)`, node, "run-"+node, outcome)
		return err
	})
}

// pwsNodeCommit makes a writer's checkout with one file, pins it, and returns its sha.
func pwsNodeCommit(t *testing.T, f refusalLoopFixture, l *Loop, base, node, file, content string) (string, string) {
	t.Helper()
	wt := nodeWorktreePath(f.laneRoot, "item-a", node)
	branch := "tillr/test-nodes/item-a/" + strings.TrimPrefix(node, "work/")
	runGit(t, f.root, "worktree", "add", "-f", "-B", branch, wt, base)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, file)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, file), content)
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "feat: "+node)
	sha := runGit(t, wt, "rev-parse", "HEAD")
	if err := l.pinNodeCommit(context.Background(), "lane-1", "item-a", node, "run-"+node, sha); err != nil {
		t.Fatalf("pin %s: %v", node, err)
	}
	return sha, wt
}

// pwsJoinDecision is the join node's decision for item-a attempt 1.
func pwsJoinDecision(wf *Workflow) Decision {
	return Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 2,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			WorkingDir: WorktreeDir,
		},
	}
}

// TestJoinFailsLoudlyOnUnpinnedPassedSibling: a passed writer with no pin must fail the join
// before the primary worktree moves or any sibling checkout is deleted (D-PWS3).
func TestJoinFailsLoudlyOnUnpinnedPassedSibling(t *testing.T) {
	f, l := passFixture(t, "item-a")
	wf := pwsJoinWorkflow()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ctx := context.Background()

	pwsNodeCommit(t, f, l, base, "work/p1", "docs/a.md", "# A\n")
	pwsRecordNode(t, f, "work/p1", "passed")
	_, wt2 := pwsNodeCommit(t, f, l, base, "work/p2", "tests/b.txt", "b\n")
	// Drop the pin but keep the checkout: the join must not treat the writer as absent.
	runGit(t, f.root, "update-ref", "-d", nodePinRef("item-a", "work/p2"))
	pwsRecordNode(t, f, "work/p2", "passed")

	joinDec := pwsJoinDecision(wf)
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, joinDec) })
	_, _, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err == nil || !strings.Contains(err.Error(), "work/p2") {
		t.Fatalf("runJoinStage error = %v, want an error naming work/p2", err)
	}
	primaryWT := l.laneTarget("lane-1")
	if got := runGit(t, primaryWT, "rev-parse", "HEAD"); got != base {
		t.Fatalf("primary HEAD = %s, want unchanged base %s", got, base)
	}
	if _, statErr := os.Stat(wt2); statErr != nil {
		t.Fatalf("sibling checkout %q was removed after a pin error: %v", wt2, statErr)
	}
}

// TestJoinSkipsUnpinnedSkippedSibling: a skipped writer never passed, so it has no pin to join.
func TestJoinSkipsUnpinnedSkippedSibling(t *testing.T) {
	f, l := passFixture(t, "item-a")
	wf := pwsJoinWorkflow()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ctx := context.Background()

	sha1, _ := pwsNodeCommit(t, f, l, base, "work/p1", "docs/a.md", "# A\n")
	pwsRecordNode(t, f, "work/p1", "passed")
	pwsRecordNode(t, f, "work/p2", "skipped")

	joinDec := pwsJoinDecision(wf)
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, joinDec) })
	_, log, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err != nil {
		t.Fatalf("runJoinStage: %v", err)
	}
	if !strings.Contains(log, "fast-forwarded 1 changed writer (work/p1 -> "+sha1+")") {
		t.Fatalf("unexpected join log: %q", log)
	}
}

// TestJoinSkipsZeroChangePinnedSibling: a zero-change writer pinned at base is skipped cleanly
// while the changed writer is joined (D-PWS2, D-PWS3).
func TestJoinSkipsZeroChangePinnedSibling(t *testing.T) {
	f, l := passFixture(t, "item-a")
	wf := pwsJoinWorkflow()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ctx := context.Background()

	sha1, _ := pwsNodeCommit(t, f, l, base, "work/p1", "docs/a.md", "# A\n")
	pwsRecordNode(t, f, "work/p1", "passed")
	if err := l.pinNodeCommit(ctx, "lane-1", "item-a", "work/p2", "run-work/p2", base); err != nil {
		t.Fatal(err)
	}
	pwsRecordNode(t, f, "work/p2", "passed")

	joinDec := pwsJoinDecision(wf)
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, joinDec) })
	_, log, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err != nil {
		t.Fatalf("runJoinStage: %v", err)
	}
	if !strings.Contains(log, "fast-forwarded 1 changed writer (work/p1 -> "+sha1+")") {
		t.Fatalf("unexpected join log: %q", log)
	}
}

// TestGroupMemberSuppressesGroupTransitions: while a context marks a parallel group member,
// markExamined, advanceNode, and finishWorkflow record nothing, so only the group owner
// transitions (D-PWS1). The unmarked context still records the examination.
func TestGroupMemberSuppressesGroupTransitions(t *testing.T) {
	_, l := passFixture(t, "item-a")
	wf := pwsJoinWorkflow()
	d := pwsJoinDecision(wf)
	d.NodeIndex = 0
	d.RunRequest = &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", LaneID: "lane-1", Backend: "command", WorkingDir: WorktreeDir}
	ctx := context.Background()

	count := func(kind string) int {
		var n int
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, kind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	member := groupMemberContext(ctx)
	if err := l.markExamined(member, d); err != nil {
		t.Fatalf("markExamined in group: %v", err)
	}
	if err := l.advanceNode(member, d, "", ""); err != nil {
		t.Fatalf("advanceNode in group: %v", err)
	}
	if handled, err := l.finishWorkflow(member, d, run.Record{RunID: d.RunRequest.RunID}, "", "", &LoopResult{}); !handled || err != nil {
		t.Fatalf("finishWorkflow in group = (%v, %v), want (true, nil)", handled, err)
	}
	if n := count("drain.examined") + count("drain.node-advanced"); n != 0 {
		t.Fatalf("group member recorded %d group transitions, want 0", n)
	}

	if err := l.markExamined(ctx, d); err != nil {
		t.Fatalf("markExamined ungrouped: %v", err)
	}
	if n := count("drain.examined"); n != 1 {
		t.Fatalf("ungrouped markExamined recorded %d drain.examined, want 1", n)
	}
}

// pwsSettleGroup claims and stages two writers the way a parallel dispatch does, then returns
// the primary decision (with work/p2 as its sibling) and the base both writers start from.
func pwsSettleGroup(t *testing.T) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Policy = &Policy{
		Seats: map[string]string{"build": "fixture", "verify": "fixture"},
		Backends: map[string]Backend{
			"fixture": {Adapter: "true", WorkingDir: WorktreeDir},
		},
	}
	wf := pwsJoinWorkflow()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	d := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 0,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n1",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
		},
	}
	stampDecisionRequest(d, d.RunRequest)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := l.claimParallelWithWorks(tx, &d, l.rotationLanes(), nil, nil, nil); err != nil {
			return err
		}
		if err := startNode(tx, d); err != nil {
			return err
		}
		if len(d.Parallel) == 1 {
			if err := startNode(tx, d.Parallel[0]); err != nil {
				return err
			}
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, &pendingWork{Decision: d, BaseSHA: base}, time.Now().UTC())
	})
	if len(d.Parallel) != 1 {
		t.Fatalf("expected one sibling writer, got %+v", d.Parallel)
	}
	ctx := context.Background()
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	spec0 := StageSpec{Policy: l.cfg.Policy, Node: &wf.Stages[0], LaneID: "lane-1", ItemID: "item-a", RunID: d.RunRequest.RunID, Backend: "fixture", BaseSHA: base, WorkingDir: d.RunRequest.WorkingDir}
	if err := l.cfg.Stage.Stage(ctx, spec0); err != nil {
		t.Fatalf("stage primary writer: %v", err)
	}
	d, err := l.stageParallel(ctx, d, base)
	if err != nil {
		t.Fatalf("stageParallel: %v", err)
	}
	return f, l, d, base
}

// pwsWriterCommit commits one file in a staged writer's checkout and returns the new head.
func pwsWriterCommit(t *testing.T, wt, file, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, file)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, file), content)
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "feat: "+file)
	return runGit(t, wt, "rev-parse", "HEAD")
}

// pwsDone is a writer report that finished its work.
const pwsDone = "Done.\nRESULT: done\n"

// pwsFinishMember writes the terminal record of one writer run with its report and exit code.
func pwsFinishMember(t *testing.T, f refusalLoopFixture, l *Loop, d Decision, base, report string, exitCode int) {
	t.Helper()
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
	rec := makeTerminalRunRecord(t, d, report, l.cfg.Now().UTC())
	rec.ExitCode = countPtr(exitCode)
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
}

// pwsEventCount counts events of one kind across the store.
func pwsEventCount(t *testing.T, l *Loop, kind string) int {
	t.Helper()
	var n int
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, kind).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// pwsNodeState reads a node's recorded outcome and whether it has a durable ending.
func pwsNodeState(t *testing.T, l *Loop, runID, nodeID string) (string, int) {
	t.Helper()
	var outcome string
	var endings int
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id = ?`, runID).Scan(&outcome); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM node_endings WHERE item_id = 'item-a' AND node_id = ?`, nodeID).Scan(&endings)
	}); err != nil {
		t.Fatal(err)
	}
	return outcome, endings
}

// TestParallelGroupSettlesPassingWritersAsOneTransition: two passing writers settle through
// settleParallelWriters with no examination or lane release until the group's single advance.
func TestParallelGroupSettlesPassingWritersAsOneTransition(t *testing.T) {
	f, l, d, base := pwsSettleGroup(t)
	ctx := context.Background()
	sha1 := pwsWriterCommit(t, l.nodeTarget(d), "docs/a.md", "# A\n")
	sha2 := pwsWriterCommit(t, l.nodeTarget(d.Parallel[0]), "tests/b.txt", "b\n")
	pwsFinishMember(t, f, l, d, base, pwsDone, 0)
	pwsFinishMember(t, f, l, d.Parallel[0], base, pwsDone, 0)

	examined := pwsEventCount(t, l, "drain.examined")
	released := pwsEventCount(t, l, "drain.lane-released")
	advanced := pwsEventCount(t, l, "drain.node-advanced")
	out := l.settleParallelWriters(ctx, &pendingWork{Decision: d, BaseSHA: base}, &LoopResult{}, &PassTiming{}, nil)
	if out.err != nil {
		t.Fatalf("settleParallelWriters: %v", out.err)
	}
	if n := pwsEventCount(t, l, "drain.examined") - examined; n != 0 {
		t.Fatalf("settlement recorded %d drain.examined during a passing group, want 0", n)
	}
	if n := pwsEventCount(t, l, "drain.lane-released") - released; n != 0 {
		t.Fatalf("settlement recorded %d drain.lane-released during a passing group, want 0", n)
	}
	if n := pwsEventCount(t, l, "drain.node-advanced") - advanced; n != 1 {
		t.Fatalf("settlement recorded %d drain.node-advanced, want 1 for work/join", n)
	}
	for _, c := range []struct {
		node, sha string
		run       string
	}{{"work/p1", sha1, d.RunRequest.RunID}, {"work/p2", sha2, d.Parallel[0].RunRequest.RunID}} {
		outcome, endings := pwsNodeState(t, l, c.run, c.node)
		if outcome != "passed" {
			t.Fatalf("%s outcome = %q, want passed", c.node, outcome)
		}
		if endings != 1 {
			t.Fatalf("%s has %d node endings, want 1", c.node, endings)
		}
		if got := runGit(t, f.root, "rev-parse", nodePinRef("item-a", c.node)); got != c.sha {
			t.Fatalf("NodePinRef %s = %s, want %s", c.node, got, c.sha)
		}
	}
}

// TestParallelGroupMemberFaultExaminesOnceAfterSiblings: a faulted first writer does not end
// the group before its sibling settles; the group examines once, after both members settle.
func TestParallelGroupMemberFaultExaminesOnceAfterSiblings(t *testing.T) {
	f, l, d, base := pwsSettleGroup(t)
	ctx := context.Background()
	pwsWriterCommit(t, l.nodeTarget(d), "docs/a.md", "# A\n")
	sha2 := pwsWriterCommit(t, l.nodeTarget(d.Parallel[0]), "tests/b.txt", "b\n")
	pwsFinishMember(t, f, l, d, base, "Blocked here.\nRESULT: blocked\n", 0)
	pwsFinishMember(t, f, l, d.Parallel[0], base, pwsDone, 0)

	examined := pwsEventCount(t, l, "drain.examined")
	advanced := pwsEventCount(t, l, "drain.node-advanced")
	out := l.settleParallelWriters(ctx, &pendingWork{Decision: d, BaseSHA: base}, &LoopResult{}, &PassTiming{}, nil)
	if out.err != nil {
		t.Fatalf("settleParallelWriters: %v", out.err)
	}
	if n := pwsEventCount(t, l, "drain.examined") - examined; n != 1 {
		t.Fatalf("faulted group recorded %d drain.examined, want exactly 1", n)
	}
	if n := pwsEventCount(t, l, "drain.node-advanced") - advanced; n != 0 {
		t.Fatalf("faulted group recorded %d drain.node-advanced, want 0", n)
	}
	outcome, endings := pwsNodeState(t, l, d.Parallel[0].RunRequest.RunID, "work/p2")
	if outcome != "passed" || endings != 1 {
		t.Fatalf("sibling work/p2 outcome=%q endings=%d, want passed with 1 ending", outcome, endings)
	}
	if got := runGit(t, f.root, "rev-parse", nodePinRef("item-a", "work/p2")); got != sha2 {
		t.Fatalf("NodePinRef work/p2 = %s, want %s", got, sha2)
	}
}

// TestParallelGroupZeroChangeWriterPinsBase: a writer that changes nothing still pins its
// commit at the node base before it is marked passed (D-PWS2).
func TestParallelGroupZeroChangeWriterPinsBase(t *testing.T) {
	f, l, d, base := pwsSettleGroup(t)
	ctx := context.Background()
	sha1 := pwsWriterCommit(t, l.nodeTarget(d), "docs/a.md", "# A\n")
	pwsFinishMember(t, f, l, d, base, pwsDone, 0)
	pwsFinishMember(t, f, l, d.Parallel[0], base, pwsDone, 0)

	out := l.settleParallelWriters(ctx, &pendingWork{Decision: d, BaseSHA: base}, &LoopResult{}, &PassTiming{}, nil)
	if out.err != nil {
		t.Fatalf("settleParallelWriters: %v", out.err)
	}
	outcome, _ := pwsNodeState(t, l, d.Parallel[0].RunRequest.RunID, "work/p2")
	if outcome != "passed" {
		t.Fatalf("zero-change work/p2 outcome = %q, want passed", outcome)
	}
	if got := runGit(t, f.root, "rev-parse", nodePinRef("item-a", "work/p2")); got != base {
		t.Fatalf("zero-change NodePinRef work/p2 = %s, want base %s", got, base)
	}
	if got := runGit(t, f.root, "rev-parse", nodePinRef("item-a", "work/p1")); got != sha1 {
		t.Fatalf("NodePinRef work/p1 = %s, want %s", got, sha1)
	}
}
