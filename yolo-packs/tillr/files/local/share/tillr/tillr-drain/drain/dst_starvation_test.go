package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func prepareDSTReadyCandidates(t *testing.T, f refusalLoopFixture, l *Loop, readyIDs ...string) map[string]Candidate {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	candidates := map[string]Candidate{}
	for _, p := range mustPlan(t, l) {
		if !slices.Contains(readyIDs, p.decision.ItemID) {
			continue
		}
		if p.decision.Action != ActionDispatch {
			t.Fatalf("fixture plan for %s = %+v", p.decision.ItemID, p.decision)
		}
		d := p.decision
		if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
			t.Fatalf("dispatch %s: ok=%v err=%v", d.ItemID, ok, err)
		}
		path := l.lanePath(d.LaneID)
		writeForkFile(t, filepath.Join(path, "candidate.txt"), d.ItemID+"\n")
		runGit(t, path, "add", "candidate.txt")
		runGit(t, path, "commit", "-qm", "candidate "+d.ItemID)
		head := runGit(t, path, "rev-parse", "HEAD")
		writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "candidate.txt\n")
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
		candidate := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: path, BaseSHA: base, HeadSHA: head}
		candidates[d.ItemID] = candidate
		fixtureWrite(t, f, func(tx *store.Tx) error {
			now := l.cfg.Now()
			rec := run.Record{RunID: candidate.RunID, ItemID: candidate.ItemID, LaneID: candidate.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: now.Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{}}
			if err := applyTerminal(tx, rec); err != nil {
				return err
			}
			return appendEffect(tx, candidateReadyKind, candidate.RunID, candidate, now)
		})
	}
	return candidates
}

// The persistent fault has a finite per-binding budget, but it must not hold the
// other eligible lane hostage. Rebuilding Loop models a process restart between
// the inconclusive answer and the terminal hold.
func TestDSTStarvationPersistentGateNoVerdictServesHealthySibling(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &noVerdictSteps{errors: 100}
	l.cfg.Steps = steps
	candidates := prepareDSTReadyCandidates(t, f, l, "item-a")
	budget := dst.NewSemanticBudget(1)
	gateKey := dst.GateInput(candidates["item-a"].HeadSHA, candidates["item-a"].BaseSHA)
	if finding := budget.Check(dst.SemanticBudgetStep{Input: gateKey, Attempt: true}); finding != nil {
		t.Fatal(finding)
	}

	var first LoopResult
	if _, err := l.pass(context.Background(), &first); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	drainOwned(t, l, &first)
	if len(steps.gatesOf("item-a")) != 1 {
		t.Fatalf("first pass gated item-a %d times, want one", len(steps.gatesOf("item-a")))
	}
	if first.Landed != 0 {
		t.Fatalf("unexpected landing during the faulted first pass: %+v", first)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var waits int
		if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id='item-a' AND reason=?`, ReasonGateNoVerdict).Scan(&waits); err != nil {
			return err
		}
		if waits != 1 {
			t.Errorf("gate-no-verdict waits = %d, want 1 before restart", waits)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, held := faults["item-a"]; held {
			t.Errorf("item-a held before its one automatic retry: %+v", faults["item-a"])
		}
		if _, held := faults["item-b"]; held {
			t.Errorf("healthy sibling held: %+v", faults["item-b"])
		}
		return nil
	})

	restarted, err := NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	var second LoopResult
	if _, err := restarted.pass(context.Background(), &second); err != nil {
		t.Fatalf("pass after restart: %v", err)
	}
	drainOwned(t, restarted, &second)
	fixtureRead(t, f, func(r *store.Reader) error {
		var starts int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND payload LIKE '%"item_id":"item-b"%'`, dispatchStartedKind).Scan(&starts); err != nil {
			return err
		}
		if starts == 0 {
			t.Errorf("healthy sibling had no dispatch after the fault hold")
		}
		return nil
	})
	if finding := budget.Check(dst.SemanticBudgetStep{Input: gateKey, Attempt: true}); finding == nil {
		t.Fatal("semantic oracle accepted an unchanged second attempt after restart")
	}
	gates := steps.gatesOf("item-a")
	if len(gates) != 2 {
		t.Fatalf("item-a gated %d times across restart, want exactly 2", len(gates))
	}
	for _, got := range gates {
		if got.HeadSHA != gateKey.CandidateSHA || got.BaseSHA != gateKey.BaseSHA {
			t.Errorf("gate binding changed without semantic input change: %+v", got)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		exhausted, err := gateNoVerdictExhausted(r, &gates[1])
		if err != nil {
			return err
		}
		if !exhausted {
			t.Error("same candidate binding still eligible after bounded retry")
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, id := range []string{"item-a", "item-b"} {
			if fault, held := faults[id]; held {
				t.Errorf("%s acquired an operator fault instead of a loop hold for item-a: %+v", id, fault)
			}
		}
		return nil
	})
	for _, p := range mustPlan(t, restarted) {
		if p.decision.ItemID == "item-a" {
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonGateNoVerdict {
				t.Fatalf("exhausted candidate plan = %+v, want %s hold", p.decision, ReasonGateNoVerdict)
			}
			return
		}
	}
	t.Fatal("planner omitted the exhausted candidate")
}

func TestDSTStarvationConflictAnsweredRebaseServesHealthySibling(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)
	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"base.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)
	writeForkFile(t, filepath.Join(target, "base.txt"), "node 0 edit\n")
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "feat: conflicting node 0")
	objectorHead := runGit(t, target, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(RunDir(f.root, c.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(RunDir(f.root, c.RunID), ItemBaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
	targetHead := runGit(t, f.root, "rev-parse", TrunkRef)
	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{State: trunkgreen.StateCheckRepairedOnTip, StagedBaseSHA: oldBase, TargetSHA: targetHead, RepairedChecks: []string{"go-test-tillr-drain"}, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	d := Decision{Action: ActionDispatch, Reason: ReasonConflictAnswered, ItemID: c.ItemID, LaneID: c.LaneID, ConflictID: "conflict-" + c.ItemID, Workflow: wf, NodeIndex: 1, NodeBaseSHA: objectorHead, NodeStartRunID: c.RunID, Attempt: 1, RunRequest: &run.Request{RunID: "run-" + c.ItemID + "-a1-n2", ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"}}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		conflict := item.Conflict{ConflictID: d.ConflictID, ItemID: c.ItemID, RunID: c.RunID, Status: "answered", WaitingOn: "build", ObjectorHeadSHA: objectorHead, LastTakeInSHA: oldBase, AnswerHead: targetHead, DesignBranchHeadSHA: objectorHead, Text: "resolve the trunk conflict"}
		if err := item.RecordConflict(tx, conflict, at); err != nil {
			return err
		}
		conflict.Status = "closed"
		if err := item.RecordConflict(tx, conflict, at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d}, at)
	})
	budget := dst.NewSemanticBudget(1)
	stageKey := dst.StageInput(d.ConflictID, objectorHead, targetHead)
	if finding := budget.Check(dst.SemanticBudgetStep{Input: stageKey, Attempt: true}); finding != nil {
		t.Fatal(finding)
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, targetHead, &LoopResult{})
	if err != nil {
		t.Fatalf("persistent conflict pass: %v\n%s", err, report.String())
	}
	if len(staged) != 0 {
		t.Fatalf("conflicting answered dispatch staged %d decisions", len(staged))
	}
	if finding := budget.Check(dst.SemanticBudgetStep{Input: stageKey, Evidence: []string{"stage_prepare:rebase-conflict"}, Superseded: true}); finding != nil {
		t.Fatal(finding)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if err := applyTerminal(tx, run.Record{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339)}); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, at); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: d.ConflictID, ItemID: c.ItemID, RunID: c.RunID, Status: "answered", WaitingOn: "build", ObjectorHeadSHA: objectorHead, LastTakeInSHA: oldBase, AnswerHead: targetHead, DesignBranchHeadSHA: objectorHead, Text: "resolve the trunk conflict"}, at)
	})
	var refusalCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&refusalCount)
	})
	if refusalCount == 0 {
		t.Fatal("stage_prepare conflict discarded its refusal evidence")
	}

	runGit(t, f.root, "worktree", "remove", "--force", target)
	l.cfg.Stage = &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join(f.root, "brief-template.md")}
	writeCollectFile(t, filepath.Join(f.root, "brief-template.md"), "# {{ITEM_ID}}\n{{TASK}}\n")
	plans, _, err := l.passPlans(ctx, l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	var returned, healthy *plannedApplication
	for i := range plans {
		switch plans[i].decision.ItemID {
		case c.ItemID:
			returned = &plans[i]
		default:
			if healthy == nil && plans[i].decision.Action == ActionDispatch {
				healthy = &plans[i]
			}
		}
	}
	if returned == nil || returned.decision.Action != ActionDispatch || returned.decision.Reason != ReasonConflictAnswered || returned.decision.Returned == nil || returned.decision.Returned.Cause != RefusalConflict {
		t.Fatalf("next faulted plan = %+v, want preserved conflict return", returned)
	}
	if returned.decision.NodeBaseSHA == objectorHead || returned.decision.NodeBaseSHA != "" {
		t.Fatalf("superseded objector head was dispatchable: %+v", returned.decision)
	}
	if healthy == nil || healthy.decision.Action != ActionDispatch {
		t.Fatalf("healthy sibling was not offered: %+v", healthy)
	}
	if finding := budget.Check(dst.SemanticBudgetStep{Input: stageKey, Evidence: []string{"stage_prepare:rebase-conflict"}, Dispatch: true}); finding == nil {
		t.Fatal("semantic oracle accepted dispatch of superseded objector")
	}

	for _, p := range []*plannedApplication{returned, healthy} {
		ok, work, err := l.applyPlan(ctx, *p, targetHead, l.cfg.Now())
		if err != nil || !ok || work == nil {
			t.Fatalf("apply %s: ok=%v work=%+v err=%v", p.decision.ItemID, ok, work, err)
		}
		staged, err = l.stageDispatches(ctx, []Decision{work.Decision}, targetHead, &LoopResult{})
		if err != nil {
			t.Fatalf("stage %s: %v\n%s", p.decision.ItemID, err, report.String())
		}
		if len(staged) != 1 {
			t.Fatalf("%s staged %d decisions, want 1", p.decision.ItemID, len(staged))
		}
		if p.decision.ItemID == c.ItemID && staged[0].NodeBaseSHA != targetHead {
			t.Fatalf("returned item base = %s, want trunk %s", staged[0].NodeBaseSHA, targetHead)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var after int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&after); err != nil {
			return err
		}
		if after != refusalCount {
			t.Errorf("same conflict refusal was retried/discarded: %d -> %d", refusalCount, after)
		}
		var siblingStarted int
		pattern := `%"item_id":"` + healthy.decision.ItemID + `"%`
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND payload LIKE ?`, dispatchStartedKind, pattern).Scan(&siblingStarted); err != nil {
			return err
		}
		if siblingStarted == 0 {
			t.Errorf("healthy sibling %s was not dispatched/served", healthy.decision.ItemID)
		}
		return nil
	})
	if _, err := os.Stat(RunDir(f.root, c.RunID)); err != nil {
		t.Errorf("preserved refusal run disappeared: %v", err)
	}
}
