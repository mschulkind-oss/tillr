package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type gateBaseRecordingSteps struct {
	recordingSteps
	gated []Candidate
}

func (s *gateBaseRecordingSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c)
	return GateOutcome{Outcome: GatePassed}, nil
}

func ordinaryCandidateFixture(t *testing.T) (refusalLoopFixture, *Loop, *gateBaseRecordingSteps, Candidate, string, *strings.Builder) {
	t.Helper()
	f, l, _, oldBase := fixerRoutingFixture(t)
	steps := &gateBaseRecordingSteps{}
	l.cfg.Steps = steps
	report := &strings.Builder{}
	l.cfg.Report = report

	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	laneDir := l.laneDirPath("lane-1")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(oldBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(lane, "feature.txt"), "candidate change\n")
	runGit(t, lane, "add", "feature.txt")
	runGit(t, lane, "commit", "-qm", "feat: candidate change")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   "item-spare",
		LaneID:   "lane-1",
		RunID:    "run-ordinary-1",
		Worktree: lane,
		BaseSHA:  oldBase,
		HeadSHA:  head,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), c.RunID, "", oldBase)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture"}
		return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
			Decision: Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: &req},
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})
	return f, l, steps, c, oldBase, report
}

// When the drain has recorded that the trunk is repaired at a commit newer than a
// candidate's base, the candidate is rebased onto the current trunk before its landing
// gate starts, and no gate run is started on the old base.
func TestPreRebaseRepairedTrunkRebasesBeforeGateWithNoOldBaseGate(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair flaky restart test")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)

	writeForkFile(t, filepath.Join(f.root, "later.txt"), "subsequent landing\n")
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "chore: subsequent landing")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	if err := recordTrunkRepair(ctx, f.root, repaired, "repair deferred to proof of "+shortSHA(repaired)+": the focused check passed on the advanced trunk"); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if !landed {
		t.Fatalf("candidate did not land\n%s", report.String())
	}
	if len(steps.gated) != 1 {
		t.Fatalf("gate ran %d time(s), want 1: %+v", len(steps.gated), steps.gated)
	}
	got := steps.gated[0]
	if got.BaseSHA == oldBase {
		t.Fatalf("gate was started on the old base %s; want current trunk %s", shortSHA(oldBase), shortSHA(tip))
	}
	if got.BaseSHA != tip {
		t.Fatalf("gated BaseSHA = %s, want current trunk %s", shortSHA(got.BaseSHA), shortSHA(tip))
	}
	if got.HeadSHA == c.HeadSHA {
		t.Fatalf("gated HeadSHA was not rebased from %s", shortSHA(c.HeadSHA))
	}
	runGit(t, c.Worktree, "merge-base", "--is-ancestor", tip, got.HeadSHA)
	if gotBase := l.laneBase("lane-1"); gotBase != tip {
		t.Fatalf("lane base = %s, want %s", shortSHA(gotBase), shortSHA(tip))
	}
	if !strings.Contains(report.String(), "pre-rebased "+c.ItemID+" onto "+shortSHA(tip)+" before gate") {
		t.Fatalf("missing pre-rebase report line:\n%s", report.String())
	}
}

// Even when only heavy.json carries a retainRedRepairs note ("repair deferred to proof
// of <sha>: ..."), the drain still recognizes the recorded repair and rebases candidates
// from older bases onto the current trunk before their landing gate starts.
func TestPreRebaseRepairedTrunkReadsDeferredRepairFromHeavyJSON(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair restart test")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)

	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(HeavyRun{
		BaseSHA: oldBase,
		TipSHA:  oldBase,
		Result:  "red",
		Checks: []HeavyCheck{{
			CheckID: goTestPrefix + "tools/tillr-drain:example/drain:TestWhyAfterRestart",
			Result:  "fail",
			Detail:  "repair deferred to proof of " + shortSHA(repaired) + ": the focused check passed on the advanced trunk",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != repaired {
		t.Fatalf("gated = %+v, want single gate on repaired tip %s", steps.gated, shortSHA(repaired))
	}
}

// A candidate whose base is at or newer than the recorded repair is NOT needlessly
// rebased on unrelated trunk movement (landing principle 3).
func TestPreRebaseRepairedTrunkLeavesCandidateAtOrAfterRepairAlone(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	if err := recordTrunkRepair(ctx, f.root, oldBase, "repaired at candidate base"); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "unrelated landing\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "chore: unrelated landing")

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != oldBase {
		t.Fatalf("candidate at repair base was needlessly rebased: gated=%+v want base=%s", steps.gated, shortSHA(oldBase))
	}
	workerHead := steps.gated[0].WorkerHeadSHA
	if workerHead == "" {
		workerHead = steps.gated[0].HeadSHA
	}
	if workerHead != c.HeadSHA {
		t.Fatalf("candidate worker head changed from %s to %s without a newer repair", shortSHA(c.HeadSHA), shortSHA(workerHead))
	}
}

// A pre-gate rebase onto a repaired trunk that conflicts aborts cleanly, starts no gate
// on the old base, and routes through conflictFix.
func TestPreRebaseRepairedTrunkConflictRoutesToConflictFixWithoutGate(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, _, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(c.Worktree, "base.txt"), "candidate edit\n")
	runGit(t, c.Worktree, "commit", "-qam", "candidate edits base")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk repair edit\n")
	runGit(t, f.root, "commit", "-qam", "fix: conflicting trunk repair")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)

	if err := recordTrunkRepair(ctx, f.root, repaired, "repair deferred to proof of "+shortSHA(repaired)+": the focused check passed on the advanced trunk"); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify returned error on conflict: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatal("conflicting candidate landed")
	}
	if len(steps.gated) != 0 {
		t.Fatalf("gate started %d time(s) on old base despite pre-gate rebase conflict: %+v", len(steps.gated), steps.gated)
	}
	var conflicts int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&conflicts)
	})
	if conflicts == 0 {
		t.Fatalf("no conflict refusal recorded for %s:\n%s", c.RunID, report.String())
	}
}

// A "trunk was rewritten" deferral note is not a trunk repair.
func TestDeferredRepairPrefixesIgnoresTrunkRewrite(t *testing.T) {
	t.Parallel()
	got := deferredRepairPrefixes("repair deferred to proof of 51cd904b55b4: trunk was rewritten")
	if len(got) != 0 {
		t.Fatalf("deferredRepairPrefixes = %v, want empty", got)
	}
	got = deferredRepairPrefixes("first note; repair deferred to proof of 51cd904b55b4: the focused check passed on the advanced trunk")
	if len(got) != 1 || got[0] != "51cd904b55b4" {
		t.Fatalf("deferredRepairPrefixes = %v, want [51cd904b55b4]", got)
	}
}

type rebasedJudgeRouteSteps struct {
	*judgeRouteSteps
	gated []Candidate
}

func (s *rebasedJudgeRouteSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.Node == "judge" || strings.HasSuffix(req.RunID, "-judge") || req.NodeID == "evaluate" || strings.HasSuffix(req.NodeID, "/evaluate") {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		s.workerHead = runGit(s.t, target, "rev-parse", "HEAD")
	}
	return s.judgeRouteSteps.Run(ctx, req)
}

func (s *rebasedJudgeRouteSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c)
	return s.judgeRouteSteps.Gate(ctx, c)
}

// When a judged workflow candidate is rebased onto a repaired trunk before its gate,
// the drain re-judges the rebased candidate on its own and reaches the gate without
// holding the item as judge-unreadable.
func TestPreRebaseRepairedTrunkRejudgesWorkflowCandidateBeforeGate(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps := judgeRouteFixture(t, "pass")
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})

	var repaired, firstJudgedHead string
	judgeCalls := 0
	baseSteps.afterJudge = func() {
		judgeCalls++
		if judgeCalls != 1 {
			return
		}
		firstJudgedHead = baseSteps.workerHead
		writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
		runGit(t, f.root, "add", "repair.txt")
		runGit(t, f.root, "commit", "-qm", "fix: repair trunk after judge")
		repaired = runGit(t, f.root, "rev-parse", TrunkRef)
		if err := recordTrunkRepair(ctx, f.root, repaired, "repair deferred to proof of "+shortSHA(repaired)+": focused check passed"); err != nil {
			t.Fatalf("recordTrunkRepair: %v", err)
		}
	}

	result := &LoopResult{}
	for i := 0; i < 12; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatalf("pass %d: %v\n%s", i, err, report.String())
		}
		drainOwned(t, l, result)
	}

	wantOrder := []string{"worker", "worker", "judge", "gate", "landing"}
	if !reflect.DeepEqual(steps.order, wantOrder) {
		t.Fatalf("order = %v, want %v\n%s", steps.order, wantOrder, report.String())
	}
	if len(steps.gated) != 1 {
		t.Fatalf("gate ran %d time(s), want 1\n%s", len(steps.gated), report.String())
	}
	got := steps.gated[0]
	if got.BaseSHA != repaired {
		t.Fatalf("gated BaseSHA = %s, want repaired trunk %s\n%s", shortSHA(got.BaseSHA), shortSHA(repaired), report.String())
	}
	if got.Judge == nil {
		t.Fatalf("gated candidate has nil Judge\n%s", report.String())
	}
	workerHead := got.WorkerHeadSHA
	if workerHead == "" {
		workerHead = got.HeadSHA
	}
	if workerHead == firstJudgedHead {
		t.Fatalf("gated candidate head was not rebased from %s", shortSHA(firstJudgedHead))
	}
	if got.Judge.Options.Head != firstJudgedHead {
		t.Fatalf("gated Judge.Options.Head = %s, want immutable judged head %s", shortSHA(got.Judge.Options.Head), shortSHA(firstJudgedHead))
	}
	if got.RebasedFromHead != firstJudgedHead {
		t.Fatalf("gated RebasedFromHead = %s, want %s", shortSHA(got.RebasedFromHead), shortSHA(firstJudgedHead))
	}
	if !strings.Contains(report.String(), "pre-rebased item-a onto "+shortSHA(repaired)+" before gate") {
		t.Fatalf("missing pre-rebase report line:\n%s", report.String())
	}
	if !strings.Contains(report.String(), "carrying verifier judgment for item-a") {
		t.Fatalf("missing carry-over report line:\n%s", report.String())
	}

	var unreadable, verdicts int
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.step')=?`, RefusalKind, ReasonJudgeUnreadable).Scan(&unreadable); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&verdicts)
	})
	if unreadable != 0 {
		t.Fatalf("judge-unreadable refusals = %d, want 0\n%s", unreadable, report.String())
	}
	if verdicts != 1 {
		t.Fatalf("item.verdict events = %d, want 1\n%s", verdicts, report.String())
	}
}

// A saved judgment whose head matches neither the current candidate nor a drain-owned
// pre-gate rebase still holds as judge-unreadable.
func TestPreRebaseRepairedTrunkStillHoldsUnrelatedSavedJudgment(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps := judgeRouteFixture(t, "pass")
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps

	lane := l.laneTarget("lane-1")
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	if err := os.MkdirAll(filepath.Join(lane, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/item-a/work.txt"), "work\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "feat: work")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:          "item-a",
		LaneID:          "lane-1",
		RunID:           "run-unrelated-1",
		Worktree:        lane,
		BaseSHA:         oldBase,
		HeadSHA:         head,
		RebasedFromHead: oldBase,
		Judge: &JudgeReceipt{
			Request: run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: "run-unrelated-1-judge", Backend: "reviewer"},
			Raw:     json.RawMessage(`{"outcome":"pass"}`),
		},
	}
	c.Judge.Options.ItemID = "item-a"
	c.Judge.Options.Head = "0000000000000000000000000000000000000000"

	result := &LoopResult{}
	_, accepted, err := l.judgeCandidate(ctx, c, result)
	if err != nil {
		t.Fatalf("judgeCandidate returned unexpected error: %v", err)
	}
	if accepted {
		t.Fatal("judgeCandidate accepted an unrelated saved judgment")
	}
	if result.RefusedSteps[ReasonJudgeUnreadable] != 1 {
		t.Fatalf("RefusedSteps = %v, want 1 %s", result.RefusedSteps, ReasonJudgeUnreadable)
	}
}

func TestPreRebaseTreeChangeInvalidatesSavedJudgmentAndRejudges(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps := judgeRouteFixture(t, "pass")
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES('item-a', 'scout-then-build@v1', 'item', ?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow, graph=excluded.graph`, evaluatorWorkflow)
		return err
	})
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	if err := os.MkdirAll(filepath.Join(lane, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/item-a/work.txt"), "work v1\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "feat: work v1")
	rebasedFrom := runGit(t, lane, "rev-parse", "HEAD")

	// Use a second lane commit to represent a candidate whose tree changed during rebase.
	writeForkFile(t, filepath.Join(lane, "tools/item-a/work.txt"), "work v2\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "feat: work v2")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:          "item-a",
		LaneID:          "lane-1",
		RunID:           "run-rebased-1",
		Worktree:        lane,
		BaseSHA:         oldBase,
		HeadSHA:         head,
		RebasedFromHead: rebasedFrom,
		Workflow:        "scout-then-build@v1",
		Writers:         []JudgeWriter{{NodeID: "work", RunID: "run-rebased-1", SessionID: "writer-session", Backend: "fixture", Route: "fixture"}},
		Evaluator:       &run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: "run-rebased-1-judge", Backend: "reviewer", NodeID: "evaluate", Workflow: "scout-then-build@v1"},
		Judge: &JudgeReceipt{
			JudgedBase: oldBase,
			Request:    run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: "run-rebased-1-judge", Backend: "reviewer", NodeID: "evaluate", Workflow: "scout-then-build@v1"},
			Raw:        json.RawMessage(`{"outcome":"pass"}`),
		},
	}
	c.Judge.Options.ItemID = "item-a"
	c.Judge.Options.Head = rebasedFrom

	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", BriefFile),
		"the first criterion of item-a candidate.diff eval.output read-only single-token locator strings with no spaces cmd:go-test-tillr-run "+
			"defective means the request itself is wrong or impossible; it closes the item. "+
			"Example: the request requires incompatible outcomes for the same input. "+
			"A fault in the candidate is not-done, not defective. "+
			"Example: the request is valid but the candidate drops input on error.\n")
	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", SessionIDFile), "sess-1\n")

	result := &LoopResult{}
	checked, accepted, err := l.judgeCandidate(ctx, c, result)
	if err != nil {
		t.Fatalf("judgeCandidate returned unexpected error: %v", err)
	}
	if !accepted {
		var detail string
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			detail, err = judgeFailureDetail(r, "item-a", ReasonJudgeUnreadable)
			return err
		})
		t.Fatalf("judgeCandidate did not re-judge and accept rebased candidate (RefusedSteps=%v detail=%q)\n%s", result.RefusedSteps, detail, report.String())
	}
	if result.RefusedSteps[ReasonJudgeUnreadable] != 0 {
		t.Fatalf("RefusedSteps = %v, want 0 %s", result.RefusedSteps, ReasonJudgeUnreadable)
	}
	if checked.Judge == nil || checked.Judge.Request.RunID == "run-rebased-1-judge" {
		t.Fatalf("expected fresh judge run, got %+v", checked.Judge)
	}
	if got := checked.Judge.Options.JudgedActor; got != "run=run-rebased-1;session=writer-session" {
		t.Fatalf("fresh judgment attributed the work to %q instead of the writer", got)
	}
}

// When the fresh verify run after a pre-gate rebase writes a not-done verdict, it must
// take the verify-not-done path: record verify-not-done on the workflow run, dispatch the
// build step on the rebased candidate with the verifier's findings, and never record
// eval-failed or hold the item as run-link-missing for the operator.
func TestPreRebaseRejudgmentFailReturnsToBuilder(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps := judgeRouteFixture(t, "pass")
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
	runGit(t, f.root, "add", "config/tillr/workflows")
	runGit(t, f.root, "commit", "-qm", "evaluator workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
		return err
	})

	const findingReason = "regression after rebase: broken edge case"
	var repaired, rebasedHead string
	var returnedBuildBrief, returnedBuildBase, returnedBuildParent string
	judgeCalls := 0
	workerCalls := 0

	origRun := steps.Run
	customSteps := &callbackSteps{
		rebasedJudgeRouteSteps: steps,
		beforeRun: func(req run.Request) {
			isJudge := req.Node == "judge" || strings.HasSuffix(req.RunID, "-judge") || req.NodeID == "evaluate" || strings.HasSuffix(req.NodeID, "/evaluate")
			if !isJudge {
				workerCalls++
				if workerCalls == 3 {
					// Returned build step after the fresh verify failed.
					target := filepath.Join(f.laneRoot, req.LaneID, WorktreeDir)
					raw, err := os.ReadFile(filepath.Join(f.laneRoot, req.LaneID, BriefFile))
					if err != nil {
						t.Fatalf("read returned build brief: %v", err)
					}
					returnedBuildBrief = string(raw)
					returnedBuildBase = l.laneBase(req.LaneID)
					returnedBuildParent = runGit(t, target, "rev-parse", "HEAD")
				}
				return
			}
			judgeCalls++
			if judgeCalls == 2 {
				target := filepath.Join(f.laneRoot, req.LaneID, WorktreeDir)
				rebasedHead = runGit(t, target, "rev-parse", "HEAD")
				baseSteps.entries = []item.JudgeEntry{{
					CriterionID:   "c1",
					CriterionHash: item.CriterionHash("the first criterion of item-a"),
					Verdict:       item.VerdictNotDone,
					ClaimClass:    item.ClaimVerification,
					Reason:        findingReason,
					Evidence:      []string{"file:tools/item-a/result.txt"},
					Findings: item.VerdictFindings{{
						Kind:  "regression",
						Case:  "rebased candidate broke edge case",
						Paths: []string{"file:tools/item-a/result.txt"},
					}},
				}}
			} else {
				baseSteps.entries = nil
			}
		},
		runFn: origRun,
	}
	l.cfg.Steps = customSteps

	baseSteps.afterJudge = func() {
		if judgeCalls != 1 {
			return
		}
		writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
		runGit(t, f.root, "add", "repair.txt")
		runGit(t, f.root, "commit", "-qm", "fix: repair trunk after judge")
		repaired = runGit(t, f.root, "rev-parse", TrunkRef)
		if err := recordTrunkRepair(ctx, f.root, repaired, "repair deferred to proof of "+shortSHA(repaired)+": focused check passed"); err != nil {
			t.Fatalf("recordTrunkRepair: %v", err)
		}
	}

	result := &LoopResult{}
	clearedReceipt := false
	for i := 0; i < 20 && result.Landed == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatalf("pass %d: %v\n%s", i, err, report.String())
		}
		drainOwned(t, l, result)
		if judgeCalls == 1 && !clearedReceipt {
			head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
			oldBase := l.laneBase("lane-1")
			if _, err := l.preRebaseRepairedTrunk(ctx, Candidate{
				ItemID:   "item-a",
				LaneID:   "lane-1",
				RunID:    "run-item-a-a1-n3",
				Worktree: l.laneTarget("lane-1"),
				BaseSHA:  oldBase,
				HeadSHA:  head,
			}); err != nil {
				t.Fatalf("preRebaseRepairedTrunk: %v", err)
			}
			clearSavedJudgeReceiptRaw(t, f.root, "run-item-a-a1-n3")
			clearedReceipt = true
		}
	}

	var evalFailed, verifyNotDone, holds, verdicts int
	var itemState, refusalRunID string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.step')=?`, RefusalKind, ReasonEvalFailed).Scan(&evalFailed); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.step')=?`, RefusalKind, RefusalVerifyNotDone).Scan(&verifyNotDone); err != nil {
			return err
		}
		if verifyNotDone > 0 {
			if err := r.QueryRow(`SELECT object_id FROM events WHERE kind=? AND json_extract(payload,'$.step')=? ORDER BY seq DESC LIMIT 1`, RefusalKind, RefusalVerifyNotDone).Scan(&refusalRunID); err != nil {
				return err
			}
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id='item-a' AND action='hold'`).Scan(&holds); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&verdicts); err != nil {
			return err
		}
		return r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&itemState)
	})
	if evalFailed != 0 {
		t.Fatalf("eval-failed refusals = %d, want 0\n%s", evalFailed, report.String())
	}
	if holds != 0 {
		t.Fatalf("operator holds = %d, want 0\n%s", holds, report.String())
	}
	if verifyNotDone != 1 {
		t.Fatalf("verify-not-done refusals = %d, want 1\n%s", verifyNotDone, report.String())
	}
	if refusalRunID != "run-item-a-a1-n3" {
		t.Fatalf("verify-not-done refusal run_id = %q, want run-item-a-a1-n3\n%s", refusalRunID, report.String())
	}
	if !strings.Contains(report.String(), "run-item-a-a1-n3-fresh") {
		t.Fatalf("expected fresh re-judgment run run-item-a-a1-n3-fresh in report:\n%s", report.String())
	}
	if workerCalls != 3 {
		t.Fatalf("worker calls = %d, want 3 (scout, build, returned build)\n%s", workerCalls, report.String())
	}
	if returnedBuildBase != repaired {
		t.Fatalf("returned build base = %s, want repaired trunk %s\n%s", shortSHA(returnedBuildBase), shortSHA(repaired), report.String())
	}
	if returnedBuildParent != rebasedHead {
		t.Fatalf("returned build started on %s, want rebased head %s\n%s", shortSHA(returnedBuildParent), shortSHA(rebasedHead), report.String())
	}
	if !strings.Contains(returnedBuildBrief, findingReason) {
		t.Fatalf("returned build brief lacks verifier finding %q:\n%s", findingReason, returnedBuildBrief)
	}
	if itemState != StateLanded || verdicts != 1 {
		t.Fatalf("final item state = %q, verdicts = %d, want landed and 1\n%s", itemState, verdicts, report.String())
	}
}

type callbackSteps struct {
	*rebasedJudgeRouteSteps
	beforeRun func(run.Request)
	runFn     func(context.Context, run.Request) (run.Record, string, error)
}

func (s *callbackSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if s.beforeRun != nil {
		s.beforeRun(req)
	}
	return s.runFn(ctx, req)
}

type failingGateSteps struct {
	recordingSteps
	gated []Candidate
}

func (s *failingGateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c)
	return GateOutcome{
		Outcome:       GateFailed,
		FailingChecks: []string{"check-a"},
	}, nil
}

// A builder piece that resumes on a candidate rebased onto a newer trunk before the
// gate is checked against the files that resumed run changed: trunk files brought in
// by the rebase (and earlier pieces' files) are not a scope escape, while an
// out-of-scope file changed by the resumed run itself is still refused.
func TestPreRebaseResumedPieceNotRefusedForTrunkChanges(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	declareWorkerResumeFixture(t, l)
	steps := &failingGateSteps{}
	l.cfg.Steps = steps
	report := &strings.Builder{}
	l.cfg.Report = report
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	first := mustPlan(t, l)[0]
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	w := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "work/piece-one", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
			{ID: "work/piece-two", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
		Edges: []WorkflowEdge{{From: "work/piece-one", To: "work/piece-two", WhenOutcome: "pass"}},
	}

	laneID := first.decision.LaneID
	laneDir := l.laneDirPath(laneID)
	target := l.laneTarget(laneID)

	// Piece 1 commits piece1.txt atop oldBase.
	writeForkFile(t, filepath.Join(target, "piece1.txt"), "piece 1\n")
	runGit(t, target, "add", "piece1.txt")
	runGit(t, target, "commit", "-qm", "feat: piece 1")
	p1Head := runGit(t, target, "rev-parse", "HEAD")

	// Piece 2 starts at p1Head and commits piece2.txt.
	first.decision.Workflow = w
	first.decision.NodeIndex = 1
	first.decision.NodeBaseSHA = p1Head
	first.decision.RunRequest.RunID = "run-item-a-a1-n2"
	sessionID := "11111111-1111-4111-8111-111111111111"
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), sessionID+"\n")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "piece2.txt\n")
	writeForkFile(t, filepath.Join(target, "piece2.txt"), "piece 2 initial\n")
	runGit(t, target, "add", "piece2.txt")
	runGit(t, target, "commit", "-qm", "feat: piece 2")
	p2Head := runGit(t, target, "rev-parse", "HEAD")

	ok, _, err := l.applyPlan(ctx, first, oldBase, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:        first.decision.RunRequest.RunID,
			ItemID:       "item-a",
			LaneID:       laneID,
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			FinishedAt:   l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			ArtifactRefs: []run.ArtifactRef{},
			EndCause:     run.EndNormalExit,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'work/piece-one','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE item_id='item-a' AND attempt=1 AND node_id='work/piece-two'`); err != nil {
			return err
		}
		return nil
	})

	// Trunk advances with a repair commit that touches an out-of-scope file.
	if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "trunk-only.md"), "# trunk change\n")
	runGit(t, f.root, "add", "docs/trunk-only.md")
	runGit(t, f.root, "commit", "-qm", "docs: trunk change outside piece scope")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := recordTrunkRepair(ctx, f.root, repaired, "trunk repaired at "+shortSHA(repaired)); err != nil {
		t.Fatal(err)
	}

	// Verify pre-rebases the candidate onto the repaired trunk, then the gate fails.
	seedRunRecordFiles(t, f.root, l.laneDirPath(laneID), first.decision.RunRequest.RunID, "", oldBase)
	cand := Candidate{
		ItemID:   "item-a",
		LaneID:   laneID,
		RunID:    first.decision.RunRequest.RunID,
		Worktree: target,
		BaseSHA:  oldBase,
		HeadSHA:  p2Head,
	}
	var verifyRes LoopResult
	_, landed, err := l.Verify(ctx, cand, &verifyRes, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatalf("expected gate failure, not landing\n%s", report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != repaired {
		t.Fatalf("expected pre-rebased gate on %s, got %+v\n%s", shortSHA(repaired), steps.gated, report.String())
	}
	rebasedHead := steps.gated[0].HeadSHA
	if rebasedHead == p2Head {
		t.Fatalf("expected rebased head different from %s", shortSHA(p2Head))
	}
	if err := l.markExamined(ctx, first.decision); err != nil {
		t.Fatal(err)
	}

	// Plan and stage the resumed piece-2 run on the rebased candidate.
	resumed := mustPlan(t, l)[0]
	if resumed.decision.Action != ActionDispatch || resumed.decision.NodeIndex != 1 || !resumed.decision.RunRequest.SessionTurn {
		t.Fatalf("expected resumed piece-2 dispatch, got %+v", resumed.decision)
	}
	if ok, _, err := l.applyPlan(ctx, resumed, repaired, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan (resumed): ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{resumed.decision}, repaired, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches failed: err=%v staged=%d\n%s", err, len(staged), report.String())
	}
	if staged[0].NodeBaseSHA != rebasedHead {
		t.Fatalf("staged NodeBaseSHA = %s, want rebased head %s (old node base was %s)",
			shortSHA(staged[0].NodeBaseSHA), shortSHA(rebasedHead), shortSHA(p1Head))
	}

	// Resumed piece-2 commits a change only to its in-scope file piece2.txt.
	writeForkFile(t, filepath.Join(target, "piece2.txt"), "piece 2 repaired\n")
	runGit(t, target, "add", "piece2.txt")
	runGit(t, target, "commit", "-qm", "fix: piece 2 gate repair")
	repairHead := runGit(t, target, "rev-parse", "HEAD")

	fencePath := filepath.Join(laneDir, FenceFile)
	escape, err := l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-a",
		LaneID:   laneID,
		RunID:    staged[0].RunRequest.RunID,
		Worktree: target,
		BaseSHA:  staged[0].NodeBaseSHA,
		HeadSHA:  repairHead,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt failed: %v", err)
	}
	if escape != "" {
		t.Fatalf("resumed piece on rebased candidate was falsely refused: %s", escape)
	}

	// Positive control: an out-of-scope edit by the resumed run itself is still refused.
	writeForkFile(t, filepath.Join(target, "outside.txt"), "escaped\n")
	runGit(t, target, "add", "outside.txt")
	runGit(t, target, "commit", "-qm", "bad: touch out-of-scope file")
	escapedHead := runGit(t, target, "rev-parse", "HEAD")

	escape, err = l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-a",
		LaneID:   laneID,
		RunID:    staged[0].RunRequest.RunID,
		Worktree: target,
		BaseSHA:  staged[0].NodeBaseSHA,
		HeadSHA:  escapedHead,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt (escape control) failed: %v", err)
	}
	if !strings.Contains(escape, ScopeEscape) || !strings.Contains(escape, "outside.txt") {
		t.Fatalf("expected boundary-scope-escape for outside.txt, got %q", escape)
	}
}

func TestNodeBaseOnCandidateAfterPreGateRebase(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.laneTarget("lane-1")

	writeForkFile(t, filepath.Join(lane, "piece1.txt"), "piece 1\n")
	runGit(t, lane, "add", "piece1.txt")
	runGit(t, lane, "commit", "-qm", "feat: piece 1")
	p1 := runGit(t, lane, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(lane, "piece2.txt"), "piece 2\n")
	runGit(t, lane, "add", "piece2.txt")
	runGit(t, lane, "commit", "-qm", "feat: piece 2")
	p2 := runGit(t, lane, "rev-parse", "HEAD")

	// Unrebased lineage keeps the recorded node base for both first and later pieces.
	if got := l.nodeBaseOnCandidate(ctx, lane, oldBase, p1, oldBase); got != oldBase {
		t.Fatalf("unrebased first piece: got %s, want %s", shortSHA(got), shortSHA(oldBase))
	}
	if got := l.nodeBaseOnCandidate(ctx, lane, oldBase, p2, p1); got != p1 {
		t.Fatalf("unrebased later piece: got %s, want %s", shortSHA(got), shortSHA(p1))
	}

	// Rebase onto a newer trunk commit.
	writeForkFile(t, filepath.Join(f.root, "trunk-only.txt"), "trunk\n")
	runGit(t, f.root, "add", "trunk-only.txt")
	runGit(t, f.root, "commit", "-qm", "chore: trunk advance")
	newBase := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, lane, "rebase", "--onto", newBase, oldBase)
	rebasedHead := runGit(t, lane, "rev-parse", "HEAD")

	// Both an off-lineage later-piece node base (p1) and an older-than-base first-piece
	// node base (oldBase) advance to the commit the resumed run actually starts from.
	if got := l.nodeBaseOnCandidate(ctx, lane, newBase, rebasedHead, p1); got != rebasedHead {
		t.Fatalf("rebased later piece: got %s, want %s", shortSHA(got), shortSHA(rebasedHead))
	}
	if got := l.nodeBaseOnCandidate(ctx, lane, newBase, rebasedHead, oldBase); got != rebasedHead {
		t.Fatalf("rebased first piece: got %s, want %s", shortSHA(got), shortSHA(rebasedHead))
	}
}

// When a pre-gate rebase triggers a re-judgment and the first -fresh run ID is already
// recorded as ended in the store (for example from an earlier rebase before a second
// rebase arrived), the new re-judgment must advance to an unused run ID rather than
// reusing the ended run's ID and directory.
func TestPreRebaseRejudgmentAdvancesPastEndedFreshRunID(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps, c := prepareJudgeCandidate(t, "pass")
	var dispatchedRunID string
	rebasedSteps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	custom := &callbackSteps{
		rebasedJudgeRouteSteps: rebasedSteps,
		beforeRun: func(req run.Request) {
			dispatchedRunID = req.RunID
		},
		runFn: rebasedSteps.Run,
	}
	l.cfg.Steps = custom

	rebasedFrom := c.HeadSHA
	writeForkFile(t, filepath.Join(c.Worktree, "rebased.txt"), "work rebased\n")
	runGit(t, c.Worktree, "add", "rebased.txt")
	runGit(t, c.Worktree, "commit", "-qm", "feat: work rebased")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	c.RebasedFromHead = rebasedFrom

	origRunID := "run-item-a-a1-n3"
	endedFreshID := markRunID(origRunID, "fresh")
	at := l.cfg.Now().Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID: endedFreshID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "reviewer",
			State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit,
		})
	})

	var binding item.EvaluatorBinding
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		binding, err = item.ReadEvaluatorBinding(r, c.ItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.Judge = &JudgeReceipt{
		Request: run.Request{ItemID: c.ItemID, LaneID: c.LaneID, RunID: origRunID, Backend: "reviewer", Seat: "review", Node: "judge", Workflow: binding.Workflow, NodeID: binding.EvaluatorNode},
	}
	c.Judge.Options.ItemID = c.ItemID
	c.Judge.Options.Head = rebasedFrom

	res := &LoopResult{}
	_, accepted, err := l.judgeCandidate(ctx, c, res)
	if err != nil {
		t.Fatalf("judgeCandidate returned unexpected error: %v", err)
	}
	want := markRunID(endedFreshID, "fresh")
	if dispatchedRunID != want {
		t.Fatalf("re-judgment dispatched RunID %q, want unused %q (ended %q)", dispatchedRunID, want, endedFreshID)
	}
	if !accepted {
		t.Fatalf("judgeCandidate did not accept: refused=%v detail=%q", res.RefusedSteps, res.Detail)
	}
}

// Trunk that modified a file the candidate also changed (no repair recorded) pre-rebases
// the candidate before gating; hunks that conflict abort into conflictFix with no gate.
func TestPreRebaseOverlappingTrunkFilesRebasesBeforeGate(t *testing.T) {
	const text = "a\nb\nc\nd\ne\nf\ng\nh\ni\n"
	for _, conflicting := range []bool{false, true} {
		f, l, steps, c, _, report := ordinaryCandidateFixture(t)
		// A shared base whose later edits sit far apart unless the test makes them collide.
		writeForkFile(t, filepath.Join(f.root, "shared.txt"), text)
		runGit(t, f.root, "add", "shared.txt")
		runGit(t, f.root, "commit", "-qm", "chore: shared file")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		runGit(t, c.Worktree, "reset", "-q", "--hard", base)
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		writeForkFile(t, filepath.Join(c.Worktree, "shared.txt"), "a\nb\nc\nd\ne\nf\ng\nh\ncandidate\n")
		runGit(t, c.Worktree, "commit", "-qam", "candidate edits shared")
		c.BaseSHA = base
		c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

		trunkText := "trunk\nb\nc\nd\ne\nf\ng\nh\ni\n"
		if conflicting {
			trunkText = "a\nb\nc\nd\ne\nf\ng\nh\ntrunk\n"
		}
		writeForkFile(t, filepath.Join(f.root, "shared.txt"), trunkText)
		runGit(t, f.root, "commit", "-qam", "chore: trunk edits shared")

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if err != nil {
			t.Fatalf("conflicting=%v: %v\n%s", conflicting, err, report.String())
		}
		if conflicting {
			if landed || len(steps.gated) != 0 {
				t.Fatalf("conflicting overlap: landed=%v gated=%+v\n%s", landed, steps.gated, report.String())
			}
			continue
		}
		if !landed || len(steps.gated) != 1 || steps.gated[0].BaseSHA == base {
			t.Fatalf("overlap was not pre-rebased: landed=%v gated=%+v\n%s", landed, steps.gated, report.String())
		}
	}
}

// Trunk that modified only files disjoint from the candidate leaves it untouched.
func TestPreRebaseDisjointTrunkFilesLeavesCandidateAlone(t *testing.T) {
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "disjoint.txt"), "other work\n")
	runGit(t, f.root, "add", "disjoint.txt")
	runGit(t, f.root, "commit", "-qm", "chore: disjoint landing")

	var result LoopResult
	if _, landed, err := l.Verify(context.Background(), c, &result, nil); err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != oldBase {
		t.Fatalf("disjoint trunk change rebased the candidate: %+v", steps.gated)
	}
}

// A candidate branched before tools/gate/checks/ existed rebases onto main before gating
// once main has check declarations, rather than failing gate with missing checks.
func TestPreRebaseMissingGateChecksPresentOnTrunkRebasesBeforeGate(t *testing.T) {
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/format.json"), `{"id":"format","scope":"tree","tier":"fast","reads":["."]}`)
	runGit(t, f.root, "add", "tools/gate/checks/format.json")
	runGit(t, f.root, "commit", "-qm", "chore(tillr): add gate check declarations")
	newBase := runGit(t, f.root, "rev-parse", TrunkRef)

	var result LoopResult
	if _, landed, err := l.Verify(context.Background(), c, &result, nil); err != nil || !landed {
		t.Fatalf("Verify = %v, %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != newBase {
		t.Fatalf("expected rebase from %s to %s before gate, got gated=%+v\n%s", shortSHA(oldBase), shortSHA(newBase), steps.gated, report.String())
	}
	if _, err := os.Stat(filepath.Join(c.Worktree, "tools/gate/checks/format.json")); err != nil {
		t.Fatalf("expected rebased worktree to have tools/gate/checks/format.json: %v", err)
	}
}

// A finished candidate whose gate fails on a check that is red on its base and green
// at the trunk tip is rebased onto the repaired trunk and gated again with no worker
// run dispatched in between.
func TestRepairedAtTipRebasesAndReGatesWithoutWorkerRun(t *testing.T) {
	ctx := context.Background()
	f, l, _, oldBase := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip)

	var gated []Candidate
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			oldBase: {Rev: oldBase, Red: []string{"unit"}, Known: true},
			tip:     {Rev: tip, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			gated = append(gated, c)
			if c.BaseSHA == oldBase {
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"unit"},
					SuspectPaths:  []string{"request.txt"},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}
	l.cfg.Steps = steps

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id != ?`, candID)
		return err
	})

	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	laneDir := l.laneDirPath("lane-1")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(oldBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(lane, "request.txt"), "candidate change\n")
	runGit(t, lane, "add", "request.txt")
	runGit(t, lane, "commit", "-qm", "feat: candidate change")
	head := runGit(t, lane, "rev-parse", "HEAD")
	seedRunRecordFiles(t, f.root, laneDir, "run-rebased-regate-1", "", oldBase)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, "run-rebased-regate-1", pendingWork{
			Decision: Decision{ItemID: candID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-rebased-regate-1", ItemID: candID, LaneID: "lane-1", Backend: "fixture"}},
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})

	c := Candidate{
		ItemID:   candID,
		LaneID:   "lane-1",
		RunID:    "run-rebased-regate-1",
		Worktree: lane,
		BaseSHA:  oldBase,
		HeadSHA:  head,
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if !landed {
		t.Fatalf("candidate did not land\n%s", report.String())
	}
	if len(steps.runIDs) != 0 {
		t.Fatalf("worker runs dispatched = %v, want 0", steps.runIDs)
	}
	if len(gated) != 2 {
		t.Fatalf("gate calls = %d, want 2: %+v", len(gated), gated)
	}
	if gated[0].BaseSHA != oldBase {
		t.Fatalf("first gate BaseSHA = %s, want %s", shortSHA(gated[0].BaseSHA), shortSHA(oldBase))
	}
	if gated[1].BaseSHA != tip {
		t.Fatalf("second gate BaseSHA = %s, want repaired tip %s", shortSHA(gated[1].BaseSHA), shortSHA(tip))
	}
	if gated[1].HeadSHA == gated[0].HeadSHA {
		t.Fatalf("second gate HeadSHA was not rebased from %s", shortSHA(gated[0].HeadSHA))
	}
	runGit(t, lane, "merge-base", "--is-ancestor", tip, gated[1].HeadSHA)
}

// A candidate whose second gate fails on the repaired trunk goes back to its worker
// with that second gate's evidence.
func TestRepairedAtTipSecondGateFailureReturnsToWorkerWithSecondGateEvidence(t *testing.T) {
	ctx := context.Background()
	f, l, _, oldBase := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	var gated []Candidate
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
		},
		replays: map[string]ReplayOutcome{
			oldBase: {Rev: oldBase, Red: []string{"unit"}, Known: true},
			tip:     {Rev: tip, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			gated = append(gated, c)
			dir := RunDir(f.root, c.RunID)
			_ = os.MkdirAll(dir, 0o755)
			if c.BaseSHA == oldBase {
				_ = os.WriteFile(filepath.Join(dir, GateVerdictRecord), []byte(`{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-28T00:00:00Z","payload":{"result":"fail","checks":[{"check_id":"unit","result":"fail","duration_ms":1,"log_ref":""}]}}`), 0o644)
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"unit"},
					SuspectPaths:  []string{"request.txt"},
				}, nil
			}
			_ = os.WriteFile(filepath.Join(dir, GateVerdictRecord), []byte(`{"record_version":1,"kind":"gate.verdict","id":"v2","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-28T00:01:00Z","payload":{"result":"fail","checks":[{"check_id":"lint","result":"fail","duration_ms":1,"log_ref":""}]}}`), 0o644)
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"lint"},
				SuspectPaths:  []string{"request.txt"},
			}, nil
		},
	}
	l.cfg.Steps = steps

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	laneDir := l.laneDirPath("lane-1")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(oldBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(lane, "request.txt"), "candidate change\n")
	runGit(t, lane, "add", "request.txt")
	runGit(t, lane, "commit", "-qm", "feat: candidate change")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   candID,
		LaneID:   "lane-1",
		RunID:    "run-second-fail-1",
		Worktree: lane,
		BaseSHA:  oldBase,
		HeadSHA:  head,
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatalf("expected second gate failure to return to worker, not land")
	}
	if len(gated) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(gated))
	}
	if gated[1].BaseSHA != tip {
		t.Fatalf("second gate BaseSHA = %s, want %s", shortSHA(gated[1].BaseSHA), shortSHA(tip))
	}
	var detail string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload, '$.detail') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, c.RunID).Scan(&detail)
	})
	if !strings.Contains(detail, "failing checks: lint") {
		t.Fatalf("refusal detail = %q, want second gate's failing check 'lint'", detail)
	}
	if strings.Contains(detail, "repaired at") {
		t.Fatalf("refusal detail = %q, should carry second gate evidence rather than stale base-repaired message", detail)
	}
}

// A candidate whose second gate fails, and whose trunk is then repaired at a newer tip, is
// rebased again and refused with the second gate's failing checks. Each gate's verdict binds
// the base and tree that gate was invoked with, so the moved candidate's verdict is read
// against the pair the second gate judged and not the first gate's evidence.
func TestRepairedAtTipSecondGateMovedAgainRecordsSecondGateChecks(t *testing.T) {
	ctx := context.Background()
	f, l, _, oldBase := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	replays := map[string]ReplayOutcome{
		oldBase: {Rev: oldBase, Red: []string{"unit"}, Known: true},
		tip:     {Rev: tip, Red: nil, Known: true},
	}
	var gated []Candidate
	var tip2 string
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
		},
		replays: replays,
		gateFn: func(c Candidate) (GateOutcome, error) {
			gated = append(gated, c)
			dir := RunDir(f.root, c.RunID)
			_ = os.MkdirAll(dir, 0o755)
			tree := runGit(t, c.Worktree, "rev-parse", c.HeadSHA+"^{tree}")
			if c.BaseSHA == oldBase {
				_ = os.WriteFile(filepath.Join(dir, GateVerdictRecord), []byte(fmt.Sprintf(`{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-28T00:00:00Z","payload":{"base_sha":%q,"tree_sha":%q,"result":"fail","checks":[{"check_id":"unit","result":"fail","duration_ms":1,"log_ref":""}]}}`, c.BaseSHA, tree)), 0o644)
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"unit"},
					SuspectPaths:  []string{"request.txt"},
				}, nil
			}
			// The second gate fails on lint at the first repaired tip, and while it runs the
			// trunk moves on: tip is red for lint, and tip2 repairs it.
			writeForkFile(t, filepath.Join(f.root, "repair2.txt"), "second trunk repair\n")
			runGit(t, f.root, "add", "repair2.txt")
			runGit(t, f.root, "commit", "-qm", "fix: repair trunk again")
			tip2 = runGit(t, f.root, "rev-parse", TrunkRef)
			replays[tip] = ReplayOutcome{Rev: tip, Red: []string{"lint"}, Known: true}
			replays[tip2] = ReplayOutcome{Rev: tip2, Red: nil, Known: true}
			_ = os.WriteFile(filepath.Join(dir, GateVerdictRecord), []byte(fmt.Sprintf(`{"record_version":1,"kind":"gate.verdict","id":"v2","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-28T00:01:00Z","payload":{"base_sha":%q,"tree_sha":%q,"result":"fail","checks":[{"check_id":"lint","result":"fail","duration_ms":1,"log_ref":""}]}}`, c.BaseSHA, tree)), 0o644)
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"lint"},
				SuspectPaths:  []string{"request.txt"},
			}, nil
		},
	}
	l.cfg.Steps = steps

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	laneDir := l.laneDirPath("lane-1")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(oldBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(lane, "request.txt"), "candidate change\n")
	runGit(t, lane, "add", "request.txt")
	runGit(t, lane, "commit", "-qm", "feat: candidate change")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   candID,
		LaneID:   "lane-1",
		RunID:    "run-second-moved-again-1",
		Worktree: lane,
		BaseSHA:  oldBase,
		HeadSHA:  head,
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatalf("expected second gate failure to return to worker, not land")
	}
	if len(gated) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(gated))
	}
	if gated[1].BaseSHA != tip {
		t.Fatalf("second gate BaseSHA = %s, want %s", shortSHA(gated[1].BaseSHA), shortSHA(tip))
	}
	if tip2 == "" {
		t.Fatalf("the second gate did not repair the trunk at a newer tip\n%s", report.String())
	}
	var detail string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload, '$.detail') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, c.RunID).Scan(&detail)
	})
	if !strings.Contains(detail, "failing checks: lint") {
		t.Fatalf("refusal detail = %q, want second gate's failing check 'lint'", detail)
	}
	if strings.Contains(detail, "no usable failure verdict") {
		t.Fatalf("refusal detail = %q, the second gate's own verdict was dropped as foreign", detail)
	}
	if strings.Contains(detail, "failing checks: unit") {
		t.Fatalf("refusal detail = %q, carries the first gate's evidence", detail)
	}
}

// A rebase onto the repaired trunk after a base-only gate failure takes the existing
// conflict path when the candidate conflicts with the repaired trunk.
func TestRepairedAtTipRebaseConflictTakesConflictPath(t *testing.T) {
	ctx := context.Background()
	f, l, _, oldBase := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report

	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk repair content\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair shared.txt on trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
		},
		replays: map[string]ReplayOutcome{
			oldBase: {Rev: oldBase, Red: []string{"unit"}, Known: true},
			tip:     {Rev: tip, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				SuspectPaths:  []string{"shared.txt"},
			}, nil
		},
	}
	l.cfg.Steps = steps

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"shared.txt"}, false)
	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", oldBase)
	laneDir := l.laneDirPath("lane-1")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(oldBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(lane, "shared.txt"), "conflicting candidate content\n")
	runGit(t, lane, "add", "shared.txt")
	runGit(t, lane, "commit", "-qm", "feat: conflicting candidate change")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   candID,
		LaneID:   "lane-1",
		RunID:    "run-rebase-conflict-1",
		Worktree: lane,
		BaseSHA:  oldBase,
		HeadSHA:  head,
	}
	seedRunRecordFiles(t, f.root, laneDir, c.RunID, "", oldBase)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{
			Decision: Decision{ItemID: candID, LaneID: "lane-1", RunRequest: &run.Request{RunID: c.RunID, ItemID: candID, LaneID: "lane-1", Backend: "fixture"}},
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify failed: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatalf("conflicting rebase should not land")
	}
	var step string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload, '$.step') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, c.RunID).Scan(&step)
	})
	if step != RefusalConflict {
		t.Fatalf("refusal step = %q, want %q", step, RefusalConflict)
	}
}

// A candidate committed on an older trunk commit than its recorded base is replayed onto
// the base before the gate, and the gate sees a head that descends from the base.
func TestReplayOffBaseCandidateReplaysOntoRecordedBase(t *testing.T) {
	f, l, steps, c, _, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "later.txt"), "landed after the candidate's parent\n")
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "chore: landing the base moved to")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	c.BaseSHA = base
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var result LoopResult
	_, landed, err := l.Verify(context.Background(), c, &result, nil)
	if err != nil || !landed {
		t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 {
		t.Fatalf("gate ran %d time(s), want 1", len(steps.gated))
	}
	got := steps.gated[0]
	if got.BaseSHA != base || got.HeadSHA == c.HeadSHA {
		t.Fatalf("gated base %s head %s; want base %s and a replayed head", shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(base))
	}
	runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, got.HeadSHA)
	if !strings.Contains(report.String(), "replayed "+c.ItemID+" onto its recorded base") {
		t.Fatalf("missing replay report line:\n%s", report.String())
	}
}

// A replay that conflicts goes to conflict repair and is never gated unchanged.
func TestReplayOffBaseCandidateConflictRoutesToConflictFix(t *testing.T) {
	f, l, steps, c, _, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(c.Worktree, "base.txt"), "candidate edit\n")
	runGit(t, c.Worktree, "commit", "-qam", "candidate edits base")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk edit\n")
	runGit(t, f.root, "commit", "-qam", "fix: conflicting trunk edit")
	c.BaseSHA = runGit(t, f.root, "rev-parse", TrunkRef)

	var result LoopResult
	_, landed, err := l.Verify(context.Background(), c, &result, nil)
	if err != nil || landed {
		t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 0 {
		t.Fatalf("gate ran on an off-base candidate: %+v", steps.gated)
	}
	assertConflictLaneResetAndPinned(t, f, l, c, c.BaseSHA)
	if !hasRefusalStep(t, f, c.ItemID, RefusalConflict) {
		t.Fatalf("off-base replay did not record a conflict refusal for %s", c.ItemID)
	}
	if !strings.Contains(report.String(), "does not replay onto its base") {
		t.Fatalf("missing conflict report line:\n%s", report.String())
	}
}

// Conflict routing pins the producer's candidate before making the lane reusable.
func assertConflictLaneResetAndPinned(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate, tip string) {
	t.Helper()
	assertLaneClean(t, c.Worktree, tip)
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		raw, err := os.ReadFile(filepath.Join(l.laneDirPath(c.LaneID), name))
		if err != nil || strings.TrimSpace(string(raw)) != tip {
			t.Fatalf("%s = %q (%v), want trunk tip %s", name, raw, err, tip)
		}
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+c.RunID); got != c.HeadSHA {
		t.Fatalf("pinned run head %s, want candidate %s", got, c.HeadSHA)
	}
}

// A candidate that already descends from its base is left alone.
func TestReplayOffBaseCandidateLeavesDescendantAlone(t *testing.T) {
	_, l, _, c, _, _ := ordinaryCandidateFixture(t)
	got, err := l.replayOffBaseCandidate(context.Background(), c)
	if err != nil || got.HeadSHA != c.HeadSHA {
		t.Fatalf("replay changed a descendant: head %s err %v", got.HeadSHA, err)
	}
}

// A lane rebuilt from an item pin that sits on an older trunk commit than the attempt's
// recorded base is replayed onto that base at staging.
func TestReplayPinOntoBaseMovesPinOntoRecordedBase(t *testing.T) {
	_, l, _, c, _, _ := ordinaryCandidateFixture(t)
	root := l.cfg.Root
	writeForkFile(t, filepath.Join(root, "later.txt"), "later\n")
	runGit(t, root, "add", "later.txt")
	runGit(t, root, "commit", "-qm", "chore: later")
	base := runGit(t, root, "rev-parse", TrunkRef)

	s := &LaneStager{Root: root}
	s.replayPinOntoBase(context.Background(), c.Worktree, c.HeadSHA, base)
	head := runGit(t, c.Worktree, "rev-parse", "HEAD")
	runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, head)
	if head == c.HeadSHA {
		t.Fatal("pin was not replayed")
	}
}

// LaneStager.Stage replays a collected worktree rebuilt from an older item pin onto
// spec.BaseSHA for both the Continue==true restoration path (restoreCollectedWorktree)
// and the Continue==false plan-step pin-restoration path.
func TestStageReplaysCollectedPinOntoRecordedBase(t *testing.T) {
	cases := []struct {
		name      string
		cont      bool
		returned  *ReturnedEnding
		nodeID    string
		seat      string
		access    string
		nextRunID string
	}{
		{
			name:      "continue-restore",
			cont:      true,
			nodeID:    "verify",
			seat:      "verify",
			access:    "write",
			nextRunID: "run-item-stage-pin-a1-n2",
		},
		{
			name:      "plan-step-pin-restore",
			cont:      false,
			returned:  &ReturnedEnding{RunID: "run-item-stage-pin-a1-n1", Cause: "refused"},
			nodeID:    "plan",
			seat:      "plan",
			access:    "read-only",
			nextRunID: "run-item-stage-pin-a2-n1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t)
			l, _ := newWorktreeCollectTestLoop(t, f)
			l.cfg.WorktreeCountOverride = 10

			itemID := "item-stage-pin"
			runID := "run-item-stage-pin-a1-n1"
			itemDir, wt, _, _, oldPinHead := stageFixtureItemDir(t, f, itemID, runID)

			// Mark item blocked so collectIdleWorktrees removes its worktree while keeping itemPinRef.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"ruling"}' WHERE item_id=?`, itemID)
				return err
			})
			if _, err := l.collectIdleWorktrees(ctx); err != nil {
				t.Fatalf("collectIdleWorktrees: %v", err)
			}
			if _, err := os.Stat(wt); !os.IsNotExist(err) {
				t.Fatalf("expected worktree %s to be collected, stat err=%v", wt, err)
			}

			// Advance the trunk so the continuing attempt's recorded base is newer than the pin's parent.
			writeCollectFile(t, filepath.Join(f.root, "later.txt"), "landed after pin\n")
			runGit(t, f.root, "add", "later.txt")
			runGit(t, f.root, "commit", "-qm", "chore: later trunk commit")
			newBase := runGit(t, f.root, "rev-parse", "HEAD")

			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='in-queue', waiting_on='' WHERE item_id=?`, itemID)
				return err
			})

			tpl := filepath.Join(f.root, "brief-template.md")
			writeCollectFile(t, tpl, "# {{ITEM_ID}}\n{{TASK}}\n")
			stager := &LaneStager{
				Root:     f.root,
				Store:    f.storePath,
				LaneRoot: f.laneRoot,
				Template: tpl,
			}
			spec := StageSpec{
				ItemID:      itemID,
				RunID:       tc.nextRunID,
				LaneID:      itemID,
				WorkingDir:  WorktreeDir,
				BaseSHA:     newBase,
				ItemBaseSHA: newBase,
				Continue:    tc.cont,
				Returned:    tc.returned,
				Node: &WorkflowStage{
					ID:     tc.nodeID,
					Seat:   tc.seat,
					Access: tc.access,
				},
			}
			if err := stager.Stage(ctx, spec); err != nil {
				t.Fatalf("Stage: %v", err)
			}

			gotHead := runGit(t, wt, "rev-parse", "HEAD")
			if gotHead == oldPinHead {
				t.Fatalf("staged worktree HEAD stayed on old pin %s", shortSHA(oldPinHead))
			}
			baseBytes, err := os.ReadFile(filepath.Join(itemDir, BaseSHAFile))
			if err != nil {
				t.Fatalf("read %s: %v", BaseSHAFile, err)
			}
			itemBaseBytes, err := os.ReadFile(filepath.Join(itemDir, ItemBaseSHAFile))
			if err != nil {
				t.Fatalf("read %s: %v", ItemBaseSHAFile, err)
			}
			gotBase := strings.TrimSpace(string(baseBytes))
			gotItemBase := strings.TrimSpace(string(itemBaseBytes))
			if gotItemBase != newBase {
				t.Fatalf("ItemBaseSHAFile = %s, want %s", shortSHA(gotItemBase), shortSHA(newBase))
			}
			if !tc.cont && gotBase != newBase {
				t.Fatalf("BaseSHAFile = %s, want %s", shortSHA(gotBase), shortSHA(newBase))
			}
			runGit(t, wt, "merge-base", "--is-ancestor", gotBase, gotHead)
			runGit(t, wt, "merge-base", "--is-ancestor", gotItemBase, gotHead)
		})
	}
}

// A fresh attempt whose kept pin conflicts with the recorded base starts on that base, not on the
// pin. A lane left on the pin records an item base its HEAD lacks, which settlement can only hold as
// stale-base. The pinned work stays reachable and the brief names it.
func TestStageConflictingPinStartsOnRecordedBase(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 10
	itemID := "item-stage-pin"
	itemDir, wt, _, _, _ := stageFixtureItemDir(t, f, itemID, "run-item-stage-pin-a1-n1")
	writeCollectFile(t, filepath.Join(wt, "shared.txt"), "from the pin\n")
	runGit(t, wt, "add", "shared.txt")
	runGit(t, wt, "commit", "-qm", "feat: pinned work")
	pin := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", itemPinRef(itemID), pin)
	runGit(t, f.root, "worktree", "remove", "--force", wt)

	writeCollectFile(t, filepath.Join(f.root, "shared.txt"), "from trunk\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "feat: conflicting trunk work")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})

	tpl := filepath.Join(f.root, "brief-template.md")
	writeCollectFile(t, tpl, "# {{ITEM_ID}}\n{{TASK}}\n")
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: tpl}
	if err := stager.Stage(ctx, StageSpec{
		ItemID: itemID, RunID: "run-item-stage-pin-a2-n1", LaneID: itemID, WorkingDir: WorktreeDir,
		BaseSHA: base, ItemBaseSHA: base,
		Returned: &ReturnedEnding{RunID: "run-item-stage-pin-a1-n1", Cause: "refused"},
		Node:     &WorkflowStage{ID: "build", Seat: "build", Access: "write"},
	}); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	assertLaneClean(t, wt, base)
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if got := readLaneFileForTest(t, filepath.Join(itemDir, name)); got != base {
			t.Fatalf("%s = %s, want %s", name, got, base)
		}
	}
	saved := preservedPrefix + "lane-tip-" + pin
	if got := runGit(t, f.root, "rev-parse", saved); got != pin {
		t.Fatalf("%s = %s, want %s", saved, got, pin)
	}
	if brief := readLaneFileForTest(t, filepath.Join(itemDir, BriefFile)); !strings.Contains(brief, saved) {
		t.Fatalf("brief does not name the saved work %s:\n%s", saved, brief)
	}
}

func clearSavedJudgeReceiptRaw(t *testing.T, root, runID string) {
	t.Helper()
	path := filepath.Join(RunDir(root, runID), judgeReceiptFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var receipt JudgeReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	receipt.Raw = nil
	if err := writeJudgeReceipt(path, &receipt); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// Chained clean loop rebases (H_0 -> H_1 -> H_2) preserve RebasedFromHead = H_0,
// pin H_0 at refs/tillr/runs/<judge_run_id> and pre-rebase heads at refs/tillr/runs/<run_id>,
// carry over the passing JudgeReceipt without starting -fresh, and record item.verdict
// with evaluated_head == H_0, evaluated_tree == T_0, and landed == [trunk_after].
func TestPreRebaseChainedMultiRepairCarriesJudgeAcrossRebases(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps, c := prepareJudgeCandidate(t, "pass")
	report := &strings.Builder{}
	l.cfg.Report = report
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps

	b0 := c.BaseSHA
	h0 := c.HeadSHA
	t0 := runGit(t, c.Worktree, "rev-parse", h0+"^{tree}")

	res := &LoopResult{}
	judged, accepted, err := l.judgeCandidate(ctx, c, res)
	if err != nil || !accepted {
		t.Fatalf("initial judgeCandidate = (%v, %v), refused=%v detail=%q\n%s", accepted, err, res.RefusedSteps, res.Detail, report.String())
	}
	if judged.Judge == nil || judged.Judge.JudgedBase != b0 {
		t.Fatalf("JudgedBase = %q, want %q", judged.Judge.JudgedBase, b0)
	}
	judgePin := runGit(t, f.root, "rev-parse", pinRef(judged.Judge.Request.RunID))
	if judgePin != h0 {
		t.Fatalf("judge pin %s = %s, want H_0 %s", pinRef(judged.Judge.Request.RunID), shortSHA(judgePin), shortSHA(h0))
	}

	// Trunk repair 1: B_0 -> B_1, rebase H_0 -> H_1.
	writeForkFile(t, filepath.Join(f.root, "repair1.txt"), "repair 1\n")
	runGit(t, f.root, "add", "repair1.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair 1")
	b1 := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := recordTrunkRepair(ctx, f.root, b1, "repair deferred to proof of "+shortSHA(b1)+": focused check passed"); err != nil {
		t.Fatalf("recordTrunkRepair 1: %v", err)
	}
	c1, err := l.preRebaseRepairedTrunk(ctx, judged)
	if err != nil {
		t.Fatalf("preRebaseRepairedTrunk 1: %v", err)
	}
	h1 := c1.HeadSHA
	if h1 == h0 || c1.BaseSHA != b1 || c1.RebasedFromHead != h0 {
		t.Fatalf("after rebase 1: BaseSHA=%s (want %s), HeadSHA=%s (from %s), RebasedFromHead=%s (want %s)",
			shortSHA(c1.BaseSHA), shortSHA(b1), shortSHA(h1), shortSHA(h0), shortSHA(c1.RebasedFromHead), shortSHA(h0))
	}

	// Trunk repair 2: B_1 -> B_2, rebase H_1 -> H_2.
	writeForkFile(t, filepath.Join(f.root, "repair2.txt"), "repair 2\n")
	runGit(t, f.root, "add", "repair2.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair 2")
	b2 := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := recordTrunkRepair(ctx, f.root, b2, "repair deferred to proof of "+shortSHA(b2)+": focused check passed"); err != nil {
		t.Fatalf("recordTrunkRepair 2: %v", err)
	}
	c2, err := l.preRebaseRepairedTrunk(ctx, c1)
	if err != nil {
		t.Fatalf("preRebaseRepairedTrunk 2: %v", err)
	}
	h2 := c2.HeadSHA
	if h2 == h1 || c2.BaseSHA != b2 || c2.RebasedFromHead != h0 {
		t.Fatalf("after rebase 2: BaseSHA=%s (want %s), HeadSHA=%s (from %s), RebasedFromHead=%s (want %s)",
			shortSHA(c2.BaseSHA), shortSHA(b2), shortSHA(h2), shortSHA(h1), shortSHA(c2.RebasedFromHead), shortSHA(h0))
	}
	runPin := runGit(t, f.root, "rev-parse", pinRef(c2.RunID))
	if runPin != h1 {
		t.Fatalf("pre-rebase run pin %s = %s, want H_1 %s", pinRef(c2.RunID), shortSHA(runPin), shortSHA(h1))
	}

	// Carry-over in judgeCandidate must not invoke Steps.Run (-fresh).
	callsBefore := len(steps.order)
	carried, accepted, err := l.judgeCandidate(ctx, c2, res)
	if err != nil || !accepted {
		t.Fatalf("carried judgeCandidate = (%v, %v), refused=%v detail=%q\n%s", accepted, err, res.RefusedSteps, res.Detail, report.String())
	}
	if len(steps.order) != callsBefore {
		t.Fatalf("judgeCandidate started a fresh run: order=%v", steps.order)
	}
	if carried.RebasedFromHead != h0 {
		t.Fatalf("carried.RebasedFromHead = %s, want %s", shortSHA(carried.RebasedFromHead), shortSHA(h0))
	}
	if carried.Judge.Options.Head != h0 || carried.Judge.Options.Tree != t0 {
		t.Fatalf("Judge.Options = (%s, %s), want immutable (%s, %s)",
			shortSHA(carried.Judge.Options.Head), shortSHA(carried.Judge.Options.Tree), shortSHA(h0), shortSHA(t0))
	}
	if !strings.Contains(report.String(), "carrying verifier judgment for "+c.ItemID) {
		t.Fatalf("missing carry-over log line:\n%s", report.String())
	}

	checkedReceipt, err := l.checkJudgeForLanding(ctx, carried)
	if err != nil {
		t.Fatalf("checkJudgeForLanding: %v", err)
	}
	checkedReceipt.Options.Landed = b2
	carried.Judge = checkedReceipt
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,'fixture-verdict','landed',?,?,?,?,1)`,
			"landing-"+carried.RunID, carried.ItemID, carried.RunID, carried.BaseSHA, carried.HeadSHA, b2, b2)
		return err
	})
	if err := l.recordLandedJudge(ctx, carried); err != nil {
		t.Fatalf("recordLandedJudge: %v", err)
	}
	var payload string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind='item.verdict' ORDER BY seq DESC LIMIT 1`).Scan(&payload)
	})
	var ev struct {
		EvaluatedHead string   `json:"evaluated_head"`
		EvaluatedTree string   `json:"evaluated_tree"`
		Landed        []string `json:"landed"`
	}
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		t.Fatalf("unmarshal item.verdict: %v", err)
	}
	if ev.EvaluatedHead != h0 || ev.EvaluatedTree != t0 || !reflect.DeepEqual(ev.Landed, []string{b2}) {
		t.Fatalf("item.verdict = %+v, want head=%s tree=%s landed=[%s]", ev, shortSHA(h0), shortSHA(t0), shortSHA(b2))
	}
}

// Same-file disjoint-hunk rebases change git patch-id but preserve the three-way
// merge tree, so the passing JudgeReceipt carries over without a -fresh run.
func TestPreRebaseSameFileDisjointHunkCarriesJudge(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps, c := prepareJudgeCandidate(t, "pass")
	report := &strings.Builder{}
	l.cfg.Report = report
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps

	const initialText = "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nline9\n"
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), initialText)
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "chore: shared file")
	b0 := runGit(t, f.root, "rev-parse", TrunkRef)

	runGit(t, c.Worktree, "reset", "-q", "--hard", b0)
	writeForkFile(t, filepath.Join(c.Worktree, "shared.txt"), "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\ncandidate-bottom\n")
	runGit(t, c.Worktree, "add", "shared.txt")
	runGit(t, c.Worktree, "commit", "-qm", "feat: candidate bottom hunk")
	c.BaseSHA = b0
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	res := &LoopResult{}
	judged, accepted, err := l.judgeCandidate(ctx, c, res)
	if err != nil || !accepted {
		t.Fatalf("initial judgeCandidate = (%v, %v), refused=%v detail=%q", accepted, err, res.RefusedSteps, res.Detail)
	}

	// Trunk edits the top of shared.txt, changing patch-id without conflicting.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk-top\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nline9\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk top hunk")
	b1 := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := recordTrunkRepair(ctx, f.root, b1, "repair deferred to proof of "+shortSHA(b1)+": focused check passed"); err != nil {
		t.Fatalf("recordTrunkRepair: %v", err)
	}

	rebased, err := l.preRebaseRepairedTrunk(ctx, judged)
	if err != nil {
		t.Fatalf("preRebaseRepairedTrunk: %v", err)
	}
	callsBefore := len(steps.order)
	carried, accepted, err := l.judgeCandidate(ctx, rebased, res)
	if err != nil || !accepted {
		t.Fatalf("carried judgeCandidate = (%v, %v), refused=%v detail=%q\n%s", accepted, err, res.RefusedSteps, res.Detail, report.String())
	}
	if len(steps.order) != callsBefore {
		t.Fatalf("expected zero fresh judge runs on same-file disjoint-hunk rebase, got %v", steps.order)
	}
	if _, err := l.checkJudgeForLanding(ctx, carried); err != nil {
		t.Fatalf("checkJudgeForLanding: %v", err)
	}
}

// repairMirrorOnlyConflict carries over a passing JudgeReceipt when only
// PackMirrorModule paths conflicted and non-mirror paths match the clean merge.
func TestMirrorOnlyConflictRepairCarriesJudge(t *testing.T) {
	ctx := context.Background()
	f, l, baseSteps, c := prepareJudgeCandidate(t, "pass")
	report := &strings.Builder{}
	l.cfg.Report = report
	gateSteps := &gateBaseRecordingSteps{}
	steps := &rebasedJudgeRouteSteps{judgeRouteSteps: baseSteps}
	l.cfg.Steps = steps
	_ = gateSteps

	const (
		sourcePath = "tools/tillr-drain/candidate.go"
		mirrorPath = "yolo-packs/tillr/files/local/share/tillr/tillr-drain/shared.go"
	)
	for _, dir := range []string{
		filepath.Join(f.root, "yolo-packs/tillr"),
		filepath.Join(f.root, "tools/tillr-drain"),
		filepath.Join(f.root, "yolo-packs/tillr/files/local/share/tillr/tillr-drain"),
		filepath.Join(c.Worktree, "tools/tillr-drain"),
		filepath.Join(c.Worktree, "yolo-packs/tillr/files/local/share/tillr/tillr-drain"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(f.root, "yolo-packs/tillr/pack.json"), "{}\n")
	writeForkFile(t, filepath.Join(f.root, sourcePath), "package drain\n")
	writeForkFile(t, filepath.Join(f.root, mirrorPath), "package drain\n// base\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "chore: base mirror")
	b0 := runGit(t, f.root, "rev-parse", TrunkRef)

	runGit(t, c.Worktree, "reset", "-q", "--hard", b0)
	writeForkFile(t, filepath.Join(c.Worktree, sourcePath), "package drain\n// candidate\n")
	writeForkFile(t, filepath.Join(c.Worktree, mirrorPath), "package drain\n// candidate mirror\n")
	runGit(t, c.Worktree, "add", ".")
	runGit(t, c.Worktree, "commit", "-qm", "feat: candidate and mirror")
	c.BaseSHA = b0
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	res := &LoopResult{}
	judged, accepted, err := l.judgeCandidate(ctx, c, res)
	if err != nil || !accepted {
		t.Fatalf("initial judgeCandidate = (%v, %v), refused=%v detail=%q", accepted, err, res.RefusedSteps, res.Detail)
	}

	// Trunk modifies the mirror path only, creating a mirror-only conflict.
	writeForkFile(t, filepath.Join(f.root, mirrorPath), "package drain\n// trunk mirror\n")
	runGit(t, f.root, "add", mirrorPath)
	runGit(t, f.root, "commit", "-qm", "chore: trunk mirror")
	b1 := runGit(t, f.root, "rev-parse", TrunkRef)

	// Simulate repairMirrorOnlyConflict's commit: non-mirror from merged tree,
	// mirror paths restored to b1, RebasedFromHead = H_0.
	runGit(t, c.Worktree, "reset", "-q", "--hard", b1)
	writeForkFile(t, filepath.Join(c.Worktree, sourcePath), "package drain\n// candidate\n")
	runGit(t, c.Worktree, "add", sourcePath)
	runGit(t, c.Worktree, "commit", "-qm", "chore: mirror-only conflict repair")
	h1 := runGit(t, c.Worktree, "rev-parse", "HEAD")

	repaired := judged
	repaired.BaseSHA = b1
	repaired.HeadSHA = h1
	repaired.RebasedFromHead = judged.Judge.Options.Head

	callsBefore := len(steps.order)
	carried, accepted, err := l.judgeCandidate(ctx, repaired, res)
	if err != nil || !accepted {
		t.Fatalf("mirror-repaired judgeCandidate = (%v, %v), refused=%v detail=%q\n%s", accepted, err, res.RefusedSteps, res.Detail, report.String())
	}
	if len(steps.order) != callsBefore {
		t.Fatalf("expected zero fresh judge runs on mirror-only repair, got %v", steps.order)
	}
	if _, err := l.checkJudgeForLanding(ctx, carried); err != nil {
		t.Fatalf("checkJudgeForLanding: %v", err)
	}
}

// A tampered candidate head whose non-mirror tree differs from the conflict-free
// merge onto c.BaseSHA is rejected with evaluator-candidate at checkJudgeForLanding
// and recordLandedJudge, while an untampered carried-over receipt succeeds in
// recordLandedJudge / recoverJudgePublication even after c.Worktree is removed.
func TestCheckJudgeForLandingAndRecordLandedJudgeEnforceTreeEquivalence(t *testing.T) {
	ctx := context.Background()
	f, l, _, c := prepareJudgeCandidate(t, "pass")
	b0 := c.BaseSHA
	h0 := c.HeadSHA

	res := &LoopResult{}
	judged, accepted, err := l.judgeCandidate(ctx, c, res)
	if err != nil || !accepted {
		t.Fatalf("initial judgeCandidate = (%v, %v), refused=%v detail=%q", accepted, err, res.RefusedSteps, res.Detail)
	}

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair trunk")
	b1 := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := recordTrunkRepair(ctx, f.root, b1, "repair deferred to proof of "+shortSHA(b1)+": focused check passed"); err != nil {
		t.Fatalf("recordTrunkRepair: %v", err)
	}
	rebased, err := l.preRebaseRepairedTrunk(ctx, judged)
	if err != nil {
		t.Fatalf("preRebaseRepairedTrunk: %v", err)
	}
	h1 := rebased.HeadSHA

	// Tamper the candidate head with an unjudged non-mirror edit.
	writeForkFile(t, filepath.Join(rebased.Worktree, "tamper.txt"), "unjudged\n")
	runGit(t, rebased.Worktree, "add", "tamper.txt")
	runGit(t, rebased.Worktree, "commit", "-qm", "chore: tamper")
	tampered := rebased
	tampered.HeadSHA = runGit(t, rebased.Worktree, "rev-parse", "HEAD")

	if _, err := l.checkJudgeForLanding(ctx, tampered); err == nil {
		t.Fatal("checkJudgeForLanding accepted tampered head")
	} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "evaluator-candidate" {
		t.Fatalf("checkJudgeForLanding err = %v, want evaluator-candidate", err)
	}
	if err := l.recordLandedJudge(ctx, tampered); err == nil {
		t.Fatal("recordLandedJudge accepted tampered head")
	} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "evaluator-candidate" {
		t.Fatalf("recordLandedJudge err = %v, want evaluator-candidate", err)
	}

	// Restore untampered H_1, remove c.Worktree, and verify recoverJudgePublication
	// resolves objects via l.cfg.Root and writes item.verdict with H_0 / T_0 / b1.
	rebased.HeadSHA = h1
	checkedReceipt, err := l.checkJudgeForLanding(ctx, rebased)
	if err != nil {
		t.Fatalf("checkJudgeForLanding untampered: %v", err)
	}
	checkedReceipt.Options.Landed = b1
	rebased.Judge = checkedReceipt
	if err := os.RemoveAll(rebased.Worktree); err != nil {
		t.Fatalf("remove worktree: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,'fixture-verdict','landed',?,?,?,?,1)`,
			"landing-"+rebased.RunID, rebased.ItemID, rebased.RunID, rebased.BaseSHA, rebased.HeadSHA, b1, b1)
		return err
	})
	if err := appendJudgment(ctx, l.cfg.Store, judgeLandedKind, "run", rebased.RunID, rebased, l.cfg.Now()); err != nil {
		t.Fatalf("appendJudgment: %v", err)
	}
	recovered, err := l.recoverJudgePublication(ctx, rebased, res)
	if err != nil || !recovered {
		t.Fatalf("recoverJudgePublication = (%v, %v), want (true, nil)", recovered, err)
	}
	var payload string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind='item.verdict' ORDER BY seq DESC LIMIT 1`).Scan(&payload)
	})
	var ev struct {
		EvaluatedHead string   `json:"evaluated_head"`
		EvaluatedTree string   `json:"evaluated_tree"`
		Landed        []string `json:"landed"`
	}
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		t.Fatalf("unmarshal item.verdict: %v", err)
	}
	if ev.EvaluatedHead != h0 || ev.EvaluatedTree != checkedReceipt.Options.Tree || !reflect.DeepEqual(ev.Landed, []string{b1}) || b0 == "" {
		t.Fatalf("item.verdict = %+v, want head=%s tree=%s landed=[%s]", ev, shortSHA(h0), shortSHA(checkedReceipt.Options.Tree), shortSHA(b1))
	}
}

func TestReplayOffBaseCandidateBroadenedPaths(t *testing.T) {
	t.Run("nonLanding", func(t *testing.T) {
		f, l, steps, c, _, report := ordinaryCandidateFixture(t)
		l.nonLanding = true

		writeForkFile(t, filepath.Join(f.root, "later.txt"), "nonLanding base moved\n")
		runGit(t, f.root, "add", "later.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		c.BaseSHA = base
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if err != nil || !landed {
			t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
		}
		if len(steps.gated) != 1 {
			t.Fatalf("gate ran %d time(s), want 1", len(steps.gated))
		}
		got := steps.gated[0]
		if got.BaseSHA != base || got.HeadSHA == c.HeadSHA {
			t.Fatalf("gated base %s head %s; want base %s and replayed head != %s",
				shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(base), shortSHA(c.HeadSHA))
		}
		runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, got.HeadSHA)
	})

	t.Run("BaseRef", func(t *testing.T) {
		f, l, steps, c, _, report := ordinaryCandidateFixture(t)
		c.BaseRef = "refs/heads/feature-base"

		writeForkFile(t, filepath.Join(f.root, "later-ref.txt"), "base-ref moved\n")
		runGit(t, f.root, "add", "later-ref.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base-ref")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		runGit(t, f.root, "update-ref", c.BaseRef, base)
		c.BaseSHA = base
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if err != nil || !landed {
			t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
		}
		if len(steps.gated) != 1 {
			t.Fatalf("gate ran %d time(s), want 1", len(steps.gated))
		}
		got := steps.gated[0]
		if got.BaseSHA != base || got.HeadSHA == c.HeadSHA {
			t.Fatalf("gated base %s head %s; want base %s and replayed head != %s",
				shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(base), shortSHA(c.HeadSHA))
		}
		runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, got.HeadSHA)
	})

	t.Run("LandingKind=early without WorkerHeadSHA", func(t *testing.T) {
		f, l, steps, c, _, report := ordinaryCandidateFixture(t)
		c.LandingKind = "early"
		c.WorkerHeadSHA = ""

		writeForkFile(t, filepath.Join(f.root, "later-early.txt"), "early base moved\n")
		runGit(t, f.root, "add", "later-early.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		c.BaseSHA = base
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(base+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if err != nil || !landed {
			t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
		}
		if len(steps.gated) != 1 {
			t.Fatalf("gate ran %d time(s), want 1", len(steps.gated))
		}
		got := steps.gated[0]
		if got.BaseSHA != base || got.HeadSHA == c.HeadSHA {
			t.Fatalf("gated base %s head %s; want base %s and replayed head != %s",
				shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(base), shortSHA(c.HeadSHA))
		}
		runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, got.HeadSHA)
	})

	for _, itemID := range []string{"fixer-main-1234", "remote-sync-1234"} {
		t.Run(itemID, func(t *testing.T) {
			f, l, _, c, _, _ := ordinaryCandidateFixture(t)
			c.ItemID = itemID

			writeForkFile(t, filepath.Join(f.root, "later-maint.txt"), "maint base moved\n")
			runGit(t, f.root, "add", "later-maint.txt")
			runGit(t, f.root, "commit", "-qm", "chore: move base")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			c.BaseSHA = base

			got, err := l.replayOffBaseCandidate(context.Background(), c)
			if err != nil {
				t.Fatalf("replayOffBaseCandidate(%s): %v", itemID, err)
			}
			if got.BaseSHA != base || got.HeadSHA == c.HeadSHA {
				t.Fatalf("replayed base %s head %s; want base %s and replayed head != %s",
					shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(base), shortSHA(c.HeadSHA))
			}
			runGit(t, c.Worktree, "merge-base", "--is-ancestor", base, got.HeadSHA)
		})
	}

	t.Run("disjoint history holds as candidate-record-mismatch", func(t *testing.T) {
		f, l, steps, c, _, _ := ordinaryCandidateFixture(t)
		runGit(t, c.Worktree, "checkout", "--orphan", "orphan-branch")
		writeForkFile(t, filepath.Join(c.Worktree, "orphan.txt"), "orphan\n")
		runGit(t, c.Worktree, "add", "orphan.txt")
		runGit(t, c.Worktree, "commit", "-qm", "orphan commit")
		c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if !errors.Is(err, errItemFaultHeld) || landed {
			t.Fatalf("Verify = landed %v, err %v, want errItemFaultHeld", landed, err)
		}
		if len(steps.gated) != 0 {
			t.Fatalf("gate ran %d time(s), want 0", len(steps.gated))
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, held := faults[c.ItemID]
			if !held || fault.Reason != ReasonCandidateMismatch {
				t.Errorf("fault = %+v (held %v), want %s", fault, held, ReasonCandidateMismatch)
			}
			return nil
		})
	})
}

func TestPreGateNonAncestorDisallowedReplayHolds(t *testing.T) {
	assertHeldMismatch := func(t *testing.T, f refusalLoopFixture, itemID, baseSHA, headSHA string) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, held := faults[itemID]
			if !held || fault.Reason != ReasonCandidateMismatch {
				t.Fatalf("item %s fault = %+v (held %v), want %s", itemID, fault, held, ReasonCandidateMismatch)
			}
			for _, want := range []string{baseSHA, headSHA, "restage", "tillr drain retry"} {
				if !strings.Contains(fault.Detail, want) {
					t.Errorf("fault detail %q missing %q", fault.Detail, want)
				}
			}
			var waits int
			if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id=? AND reason=?`, itemID, ReasonGateNoVerdict).Scan(&waits); err != nil {
				return err
			}
			if waits != 0 {
				t.Errorf("recorded %d gate-no-verdict wait(s), want 0", waits)
			}
			return nil
		})
	}

	t.Run("WorkerHeadSHA set", func(t *testing.T) {
		f, l, steps, c, _, _ := ordinaryCandidateFixture(t)
		writeForkFile(t, filepath.Join(f.root, "later-worker.txt"), "base moved\n")
		runGit(t, f.root, "add", "later-worker.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		c.BaseSHA = runGit(t, f.root, "rev-parse", TrunkRef)
		c.WorkerHeadSHA = c.HeadSHA
		writeForkFile(t, filepath.Join(c.Worktree, "retire.txt"), "retired\n")
		runGit(t, c.Worktree, "add", "retire.txt")
		runGit(t, c.Worktree, "commit", "-qm", "chore: retire")
		c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
		c.RetirementTreeSHA = runGit(t, c.Worktree, "rev-parse", c.HeadSHA+"^{tree}")

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if !errors.Is(err, errItemFaultHeld) || landed {
			t.Fatalf("Verify = landed %v, err %v, want errItemFaultHeld", landed, err)
		}
		if len(steps.gated) != 0 {
			t.Fatalf("gate ran %d time(s), want 0", len(steps.gated))
		}
		assertHeldMismatch(t, f, c.ItemID, c.BaseSHA, c.HeadSHA)
	})

	t.Run("fork lane", func(t *testing.T) {
		f, l, steps, c, _, _ := ordinaryCandidateFixture(t)
		if err := os.WriteFile(filepath.Join(l.laneDirPath(c.LaneID), TargetFile), []byte(c.Worktree+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fencePath, err := l.itemFencePath(c.LaneID)
		if err != nil {
			t.Fatal(err)
		}
		relTarget, err := filepath.Rel(f.root, c.Worktree)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fencePath, []byte(filepath.ToSlash(relTarget)+"/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := l.laneForkTarget(c.LaneID); got == "" {
			t.Fatalf("laneForkTarget(%q) = empty, want %q", c.LaneID, c.Worktree)
		}
		writeForkFile(t, filepath.Join(f.root, "later-fork.txt"), "base moved\n")
		runGit(t, f.root, "add", "later-fork.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		c.BaseSHA = runGit(t, f.root, "rev-parse", TrunkRef)

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if !errors.Is(err, errItemFaultHeld) || landed {
			t.Fatalf("Verify = landed %v, err %v, want errItemFaultHeld", landed, err)
		}
		if len(steps.gated) != 0 {
			t.Fatalf("gate ran %d time(s), want 0", len(steps.gated))
		}
		assertHeldMismatch(t, f, c.ItemID, c.BaseSHA, c.HeadSHA)
	})

	t.Run("reattaching", func(t *testing.T) {
		f, l, _, c, _, _ := ordinaryCandidateFixture(t)
		writeForkFile(t, filepath.Join(f.root, "later-reattach.txt"), "base moved\n")
		runGit(t, f.root, "add", "later-reattach.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		c.BaseSHA = runGit(t, f.root, "rev-parse", TrunkRef)

		if err := l.verifyPreGateAncestry(context.Background(), c, "reattaching to a detached gate"); !errors.Is(err, errItemFaultHeld) {
			t.Fatalf("verifyPreGateAncestry = %v, want errItemFaultHeld", err)
		}
		assertHeldMismatch(t, f, c.ItemID, c.BaseSHA, c.HeadSHA)
	})

	t.Run("context canceled", func(t *testing.T) {
		f, l, _, c, _, _ := ordinaryCandidateFixture(t)
		writeForkFile(t, filepath.Join(f.root, "later-cancel.txt"), "base moved\n")
		runGit(t, f.root, "add", "later-cancel.txt")
		runGit(t, f.root, "commit", "-qm", "chore: move base")
		c.BaseSHA = runGit(t, f.root, "rev-parse", TrunkRef)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := l.verifyPreGateAncestry(ctx, c, "reattaching to a detached gate")
		if err != context.Canceled {
			t.Fatalf("verifyPreGateAncestry err = %v, want context.Canceled", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if _, held := faults[c.ItemID]; held {
				t.Errorf("canceled context should not hold %s as candidate-record-mismatch", c.ItemID)
			}
			return nil
		})
	})
}

func TestBaseReplayCandidateIntroducedCheckAttributesToCandidate(t *testing.T) {
	f, l, _, c, _, _ := ordinaryCandidateFixture(t)

	// Declare only "existing" on base.
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/existing.json"), `{"id":"existing","scope":"tree","tier":"fast","reads":["."]}`)
	runGit(t, f.root, "add", "tools/gate/checks/existing.json")
	runGit(t, f.root, "commit", "-qm", "chore: add existing check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	// Candidate introduces a new check "frontend-unit-components" on its branch.
	runGit(t, c.Worktree, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Join(c.Worktree, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(c.Worktree, "tools/gate/checks/frontend-unit-components.json"), `{"id":"frontend-unit-components","scope":"tree","tier":"fast","reads":["."]}`)
	runGit(t, c.Worktree, "add", "tools/gate/checks/frontend-unit-components.json")
	runGit(t, c.Worktree, "commit", "-qm", "feat: add frontend-unit-components check")
	c.BaseSHA = base
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	replay := &acquittalRegateSteps{
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Known: false, Detail: "named check could not judge: frontend-unit-components is not a whole-tree declaration in tools/gate/checks"},
		},
	}
	l.cfg.Steps = replay

	reading, err := l.trunkAlreadyRed(context.Background(), c, GateOutcome{
		Outcome:       GateFailed,
		FailingChecks: []string{"frontend-unit-components"},
	})
	if err != nil {
		t.Fatalf("trunkAlreadyRed err = %v", err)
	}
	if reading.ReplayUnjudged != "" {
		t.Fatalf("trunkAlreadyRed ReplayUnjudged = %q, want empty (attributed to candidate)", reading.ReplayUnjudged)
	}
	if len(reading.Red) != 0 || reading.Confirmed {
		t.Fatalf("trunkAlreadyRed = %+v, want not red on base", reading)
	}
}
