package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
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
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run.report.md")
	if err := os.WriteFile(path, []byte("# run report\n\nbackend: pi-build\nresult: done\n\n---\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := run.Record{Backend: "pi-build", State: run.StateExited, ExitCode: countPtr(0), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	if agentReportMissing(rec) {
		t.Fatal("a worker's bare RESULT: done report was read as a missing report")
	}
}

func TestDeliveryRecordedSettleFaultClears(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a1-n1", LaneID: "lane-1"}, ReasonSettleFailed, "settle: delivery for item-a is already recorded"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-item-b-a1-n1", LaneID: "lane-2"}, ReasonSettleFailed, "settle: some other failure"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseDeliveryRecordedSettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("delivery-recorded fault still active: %+v", faults["item-a"])
		}
		if _, ok := faults["item-b"]; !ok {
			t.Fatal("unrelated settle-failed fault was cleared")
		}
		return err
	})
}

func TestRebasedBaseStagedAncestorSettleFaultClears(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a2-n2", LaneID: "lane-1"}, ReasonSettleFailed, "settle: rebased-base.json staged_base_sha c5aa5652bf255bcc98018876eff2f1ae8ad840a3 is not an ancestor of effective_base_sha ced84880a3904176a3decf637855c2584546e301"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-item-b-a1-n1", LaneID: "lane-2"}, ReasonSettleFailed, "settle: some other failure"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("rebased-base staged_base_sha fault still active: %+v", faults["item-a"])
		}
		if _, ok := faults["item-b"]; !ok {
			t.Fatal("unrelated settle-failed fault was cleared")
		}
		return err
	})
}

type bareObstacleRetrySteps struct {
	*workflowSteps
	fired   bool
	bareRun string
}

func (s *bareObstacleRetrySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.fired = true
	s.bareRun = req.RunID
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	head := runGit(s.t, target, "rev-parse", "HEAD")
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	durable := run.DurableDir(laneDir, req.RunID)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		return run.Record{}, "", err
	}
	offer := landingOffer{
		CallID:   "call-" + req.RunID,
		Tool:     "obstacle",
		Base:     head,
		Obstacle: &landingOfferObstacle{Kind: ObstacleOwner, Fields: map[string]string{"question": "Proceed with kept work?"}},
	}
	raw, err := json.Marshal(offer)
	if err != nil {
		return run.Record{}, "", err
	}
	if err := os.WriteFile(filepath.Join(durable, landingOfferFile), raw, 0o644); err != nil {
		return run.Record{}, "", err
	}
	reportPath := filepath.Join(durable, "run.report.md")
	report := "# run report\n\nbackend: pi-build\nexit code: 0\n\n---\n"
	if err := os.WriteFile(reportPath, []byte(report), 0o644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{
			{Kind: "lane-root", Ref: laneDir},
			{Kind: "scratch", Ref: durable},
			{Kind: "report", Ref: reportPath},
		},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	return rec, report, st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
}

func TestRetriedPieceWithToolObstacleRoutesObstacle(t *testing.T) {
	f, l, base := workflowLoopFixture(t, "")
	raw := `{"name":"build-only","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write"}],"edges":[]}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/build-only@v1.json"), raw)
	runGit(t, f.root, "add", "config")
	runGit(t, f.root, "commit", "-qm", "build-only workflow")
	trunk := runGit(t, f.root, "rev-parse", "HEAD")
	kept := conflictTestCommit(t, f.root, "kept.txt", "kept\n", "kept work")
	runGit(t, f.root, "update-ref", drainmodel.ItemPinRef("item-a"), kept)
	runGit(t, f.root, "reset", "--hard", trunk)
	runGit(t, f.root, "update-ref", TrunkRef, trunk)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET workflow='build-only@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES(?,?,?,?,?,?)`,
			"retry-item-a-a1-n1", "item-a", "run-item-a-a1-n1", "operator", "retry", l.cfg.Now().UnixMilli())
		return err
	})
	steps := &bareObstacleRetrySteps{workflowSteps: base}
	l.cfg.Steps = steps
	result := passUntil(t, l, 6, func(r *LoopResult) bool { return steps.fired })
	if !steps.fired {
		t.Fatalf("the bare obstacle retry run never ran: %+v", result)
	}
	if result.RefusedSteps[RefusalReportMissing] != 0 {
		t.Fatalf("refused steps = %+v, want no %s", result.RefusedSteps, RefusalReportMissing)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, steps.bareRun).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "blocked" {
			t.Fatalf("node_runs outcome = %q, want blocked (refused=%+v)", outcome, result.RefusedSteps)
		}
		var conflictPayload string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='item-a' ORDER BY seq DESC LIMIT 1`, item.ConflictKind).Scan(&conflictPayload); err != nil {
			return err
		}
		if !strings.Contains(conflictPayload, "Proceed with kept work?") {
			t.Fatalf("conflict payload = %s, want obstacle question", conflictPayload)
		}
		return nil
	})
}
