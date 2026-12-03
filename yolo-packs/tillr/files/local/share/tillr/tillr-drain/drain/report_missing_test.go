package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// logOnlySteps runs the second node as an agent that exits 0 and leaves only a raw log
// that echoes a RESULT line, with no extracted report.
type logOnlySteps struct {
	*workflowSteps
}

func (s *logOnlySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if strings.HasSuffix(req.RunID, "-n1") {
		return s.workflowSteps.Run(ctx, req)
	}
	s.runs = append(s.runs, req)
	logPath := filepath.Join(s.f.laneRoot, req.LaneID, "raw.log")
	if err := os.WriteFile(logPath, []byte("brief echo\nRESULT: done\n"), 0o644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: logPath}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	return rec, "", st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
}

func TestExitZeroRunWithNoReportIsRefusedAsReportMissing(t *testing.T) {
	f, l, base := workflowLoopFixture(t, "")
	l.cfg.Steps = &logOnlySteps{workflowSteps: base}
	result := &LoopResult{}
	for i := 0; i < 3; i++ {
		graphPass(t, l, result)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
	var detail string
	var faults int
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),'') FROM events WHERE kind=? AND json_extract(payload,'$.step')=? ORDER BY seq DESC LIMIT 1`, RefusalKind, RefusalReportMissing).Scan(&detail); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.item-fault' AND json_extract(payload,'$.reason')='settle-failed'`).Scan(&faults)
	})
	if !strings.Contains(detail, "wrote no report") {
		t.Fatalf("detail = %q, want it to name the missing report", detail)
	}
	if faults != 0 {
		t.Fatalf("settle-failed faults = %d, want 0", faults)
	}
}

func TestUnsettledExaminationFaultClearsWhenRunNowSettles(t *testing.T) {
	f, l, base := workflowLoopFixture(t, "")
	steps := &logOnlySteps{workflowSteps: base}
	l.cfg.Steps = steps
	ctx := context.Background()
	result := &LoopResult{}
	var pending *pendingWork
	for i := 0; i < 4 && pending == nil; i++ {
		// Stop before the second node settles: hold the item as the earlier build did.
		graphPass(t, l, result)
		fixtureRead(t, f, func(r *store.Reader) error {
			works, err := readPending(r)
			if w := works["item-a"]; w != nil && w.Decision.RunRequest != nil && strings.HasSuffix(w.Decision.RunRequest.RunID, "-n2") {
				pending = w
			}
			return err
		})
		if result.RefusedSteps[RefusalReportMissing] > 0 {
			t.Skipf("run settled inline on pass %d; no pending state to hold", i)
		}
	}
	if pending == nil {
		t.Skip("no pending second node observed")
	}
	runID := pending.Decision.RunRequest.RunID
	logPath := filepath.Join(f.laneRoot, "lane-1", "raw.log")
	if err := os.WriteFile(logPath, []byte("RESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: logPath}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: pending.Decision.RunRequest.RunID, LaneID: pending.Decision.LaneID}, ReasonSettleFailed, "examination released run "+pending.Decision.RunRequest.RunID+" without settling it"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseUnsettledExaminationFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if fault, ok := faults["item-a"]; ok {
			t.Fatalf("fault still active: %+v", fault)
		}
		return err
	})
}

// bareNoReportSteps plays the retry the earlier build dispatched onto a bare checkout: the
// first retried run finds the lane at the trunk tip, exits 0 and leaves only a raw log.
type bareNoReportSteps struct {
	*scopedWorkflowSteps
	fired   bool
	bare    string
	bareRun string
}

func (s *bareNoReportSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if !s.retried || s.fired {
		return s.scopedWorkflowSteps.Run(ctx, req)
	}
	s.fired = true
	s.bareRun = req.RunID
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	runGit(s.t, target, "reset", "--hard", runGit(s.t, s.f.root, "rev-parse", TrunkRef))
	s.bare = runGit(s.t, target, "rev-parse", "HEAD")
	// The run's report is the harness's standard shape, which a worker's bare success also has.
	// The harness's report carries only its own summary and the footer it derived.
	logPath := filepath.Join(s.f.laneRoot, req.LaneID, "run.report.md")
	summary := "# run report\n\nbackend: pi-build\nexit code: 0\ncomplete: yes\nresult: done\n\n---\nRESULT: done\n"
	if err := os.WriteFile(logPath, []byte(summary), 0o644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: logPath}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	return rec, "RESULT: done\n", st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
}

func TestRetriedPieceThatWritesNoReportContinuesFromKeptWork(t *testing.T) {
	f, l, old := pieceRetryFixture(t)
	steps := &bareNoReportSteps{scopedWorkflowSteps: old}
	l.cfg.Steps = steps
	passUntil(t, l, 8, func(r *LoopResult) bool { return r.Rejected > 0 })
	if len(old.runs) < 2 {
		t.Fatalf("setup: runs=%d", len(old.runs))
	}
	refused := old.runs[len(old.runs)-1].RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES(?,?,?,?,?,?)`,
			"retry-item-a-"+refused, "item-a", refused, "operator", "scope rule fixed", l.cfg.Now().UnixMilli())
		return err
	})
	old.escapeLast, old.retried = false, true
	// The trunk moves past the kept work's base before the retry runs.
	old.firstHead = conflictTestCommit(t, f.root, "trunk-only.txt", "later trunk\n", "advance trunk")
	l = f.loop(t, steps, l.cfg.Stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"scout": "fixture", "build": "fixture"}
	result := passUntil(t, l, 10, func(r *LoopResult) bool { return r.Landed > 0 })
	if !steps.fired {
		t.Fatalf("the bare retry run never ran: %+v", result)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
	// Only the report-missing return restores the kept candidate for the run after the
	// empty one: the kept work is replayed onto the moved trunk.
	afterBare := ""
	for i, req := range old.runs {
		if req.RunID == steps.bareRun && i+1 < len(old.runs) {
			afterBare = old.runs[i+1].RunID
		}
	}
	var payload string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, inputRecordedKind, afterBare).Scan(&payload)
	})
	var next Decision
	if err := json.Unmarshal([]byte(payload), &next); err != nil {
		t.Fatal(err)
	}
	if next.RetryCandidate == nil || next.RetryCandidate.ReplayedFrom == "" {
		t.Fatalf("the run after the empty one carries no replayed kept candidate: %+v", next.RetryCandidate)
	}
	// The run after the empty one starts on a base that holds the kept first piece.
	last := old.bases[len(old.bases)-1]
	if err := gitRun(f.root, "cat-file", "-e", last+":tools/item-a/one/result.txt"); err != nil {
		t.Fatalf("the run after the empty one started on %s, which lacks the kept first piece", last)
	}
	if result.Landed != 1 {
		t.Fatalf("the item did not land: %+v", result)
	}
}

func TestStandardDoneReportIsNotMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.report.md")
	if err := os.WriteFile(path, []byte("# run report\n\nbackend: pi-build\nresult: done\n\n---\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{Backend: "pi-build", State: run.StateExited, ExitCode: countPtr(0), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	if agentReportMissing(rec) {
		t.Fatal("a worker's bare RESULT: done report was read as a missing report")
	}
}

func TestSingleWorkerCommitWithoutReportRefusesAsReportMissing(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	work := pendingForTest(t, f, "item-a")
	if _, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	wt := l.lanePath("lane-1")
	if err := os.MkdirAll(filepath.Join(wt, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, "tools/item-a/out.txt"), "committed\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "worker commit without report")

	rawLog := filepath.Join(f.laneRoot, "lane-1", "raw.log")
	if err := os.WriteFile(rawLog, []byte("brief echo\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{
		RunID:        work.Decision.RunRequest.RunID,
		ItemID:       "item-a",
		LaneID:       "lane-1",
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: rawLog}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	result := &LoopResult{}
	out := l.settle(ctx, work.Decision, rec, logTail(rec), base, "tick-1", l.cfg.Now(), result, &PassTiming{}, nil, false)
	if out.err != nil {
		t.Fatalf("settle error: %v", out.err)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
}

func TestPinLanePreservesNonBaseItemPinWhenHeadEqualsBase(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.MkdirAll(filepath.Join(wt, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, "tools/item-a/kept.txt"), "kept\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "kept commit")
	kept := runGit(t, wt, "rev-parse", "HEAD")

	if err := writeItemPin(ctx, l.git, f.root, "item-a", kept); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), BaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.pinLane(ctx, "lane-1", "item-a", "run-item-a-a2-n1", base); err != nil {
		t.Fatalf("pinLane: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")+"^{commit}"); got != kept {
		t.Fatalf("item pin = %s, want preserved %s", got, kept)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", pinRef("run-item-a-a2-n1")+"^{commit}"); got != base {
		t.Fatalf("run pin = %s, want %s", got, base)
	}
}

func TestParallelReaderWithNoReportRefusesAsReportMissing(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wf := &Workflow{
		Name:    "parallel-read",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout-a", Seat: "scout", Kind: "agent", Access: "read_only"},
			{ID: "scout-b", Seat: "scout", Kind: "agent", Access: "read_only"},
		},
	}
	reqA := &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", LaneID: "lane-1", NodeID: "scout-a", Backend: "fixture", WorkingDir: WorktreeDir}
	reqB := &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1", NodeID: "scout-b", Backend: "fixture", WorkingDir: WorktreeDir}
	decA := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: wf, NodeIndex: 0, Attempt: 1, NodeBaseSHA: base, RunRequest: reqA}
	decB := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: wf, NodeIndex: 1, Attempt: 1, NodeBaseSHA: base, RunRequest: reqB}
	decA.Parallel = []Decision{decB}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := startNode(tx, decA); err != nil {
			return err
		}
		return startNode(tx, decB)
	})
	rawLog := filepath.Join(f.laneRoot, "lane-1", "raw.log")
	if err := os.WriteFile(rawLog, []byte("RESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{
		RunID:        reqA.RunID,
		ItemID:       "item-a",
		LaneID:       "lane-1",
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: rawLog}},
	}
	work := &pendingWork{Decision: decA, BaseSHA: base}
	result := &LoopResult{}
	_, _, _, ending, out := l.settleParallelReader(ctx, work, decA, rec, logTail(rec), result, &PassTiming{}, nil)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settleParallelReader = (%q, %+v)", ending, out)
	}
	if ending != "refused" {
		t.Fatalf("ending = %q, want refused", ending)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
}

func TestUnsettledExaminationFaultClearsForParallelWriter(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wf := &Workflow{
		Name:    "parallel-write",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "w1", Seat: "build", Kind: "agent", Access: "write"},
			{ID: "w2", Seat: "build", Kind: "agent", Access: "write"},
			{ID: "join", Seat: "command", Kind: "join", Access: "write"},
		},
		Edges: []WorkflowEdge{
			{From: "w1", To: "join"},
			{From: "w2", To: "join"},
		},
	}
	req := &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", LaneID: "lane-1", NodeID: "w1", Backend: "fixture", WorkingDir: "nodes/w1"}
	dec := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: wf, NodeIndex: 0, Attempt: 1, NodeBaseSHA: base, RunRequest: req}
	report := filepath.Join(f.laneRoot, "lane-1", "report.md")
	if err := os.WriteFile(report, []byte("done\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       "item-a",
		LaneID:       "lane-1",
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{Decision: dec, BaseSHA: base}, l.cfg.Now()); err != nil {
			return err
		}
		return applyTerminal(tx, rec)
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: req.RunID, LaneID: "lane-1"}, ReasonSettleFailed, "examination released run "+req.RunID+" without settling it"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseUnsettledExaminationFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if fault, ok := faults["item-a"]; ok {
			t.Fatalf("fault still active: %+v", fault)
		}
		return err
	})
}
