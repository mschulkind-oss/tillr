package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type earlyDesignSteps struct {
	recordingSteps
	t             *testing.T
	f             refusalLoopFixture
	l             *Loop
	mu            sync.Mutex
	gates         int
	lands         int
	landedKinds   []string
	returnedCalls int
	gateHook      func(Candidate)
	landHook      func(Candidate) (LandOutcome, bool)
}

func (s *earlyDesignSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gates++
	hook := s.gateHook
	s.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *earlyDesignSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.mu.Lock()
	s.lands++
	s.landedKinds = append(s.landedKinds, c.LandingKind)
	hook := s.landHook
	s.mu.Unlock()
	if hook != nil {
		if out, handled := hook(c); handled {
			return out, nil
		}
	}
	runGit(s.t, s.f.root, "merge", "--ff-only", c.HeadSHA)
	after := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	return LandOutcome{Result: LandLanded, TrunkAfter: after}, nil
}

func (s *earlyDesignSteps) ReturnLanded(_ context.Context, _, _, _ string) error {
	s.mu.Lock()
	s.returnedCalls++
	s.mu.Unlock()
	return nil
}

func (s *earlyDesignSteps) Run(_ context.Context, r run.Request) (run.Record, string, error) {
	rec := run.Record{
		RunID:        r.RunID,
		ItemID:       r.ItemID,
		LaneID:       r.LaneID,
		Backend:      r.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    s.l.cfg.Now().Format(time.RFC3339),
		FinishedAt:   s.l.cfg.Now().Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "", nil
}

func seedEarlyRunDir(t *testing.T, f refusalLoopFixture, root, itemID, laneID, runID, sessionID, baseSHA string) {
	t.Helper()
	dir := RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(dir, SessionIDFile), sessionID+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), baseSHA+"\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, dispatchStartedKind, "run", runID, pendingWork{
			Decision: Decision{
				ItemID:     itemID,
				LaneID:     laneID,
				Seat:       "design",
				RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: laneID, Backend: "fixture"},
			},
			BaseSHA: baseSHA,
		}, time.Now().UTC())
	})
}

func TestEarlyDesignAnswerAsyncCutDoesNotHoldObjector(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	l.cfg.ItemWorktrees = true
	steps := &earlyDesignSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	// Hold the cut at the gate and verify the objector's resume still gets released.
	gateEntered := make(chan struct{})
	releaseGate := make(chan struct{})
	steps.gateHook = func(c Candidate) {
		if c.LandingKind == "early" {
			close(gateEntered)
			<-releaseGate
		}
	}

	lane := "item-a"
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	t.Cleanup(func() { _, _ = l.git(context.Background(), f.root, "worktree", "remove", "--force", wt) })

	// Worker commit W_n on the item branch.
	writeForkFile(t, filepath.Join(wt, "work.txt"), "worker code\n")
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-qm", "wip: worker")
	wn := runGit(t, wt, "rev-parse", "HEAD")

	// Designer commit D_1 changing a document_paths file.
	writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** updated criterion\n")
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "docs: design answer")
	d1 := runGit(t, wt, "rev-parse", "HEAD")

	conflict := item.Conflict{
		ConflictID:        "conflict-1",
		ItemID:            "item-a",
		RunID:             "run-worker-1",
		BodyRef:           "docs/design/item-a.md#spec",
		Text:              "worker objected to criterion c1",
		Status:            "raised",
		WaitingOn:         "design",
		ObjectorHeadSHA:   wn,
		LastTakeInSHA:     base,
		ObjectorSessionID: "sess-worker-1",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, conflict, time.Now().UTC()); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		return applyTerminal(tx, run.Record{RunID: "run-design-1", ItemID: "item-a", LaneID: lane, Backend: "pi", State: run.StateExited, ExitCode: countPtr(0), StartedAt: now, FinishedAt: now})
	})

	seedEarlyRunDir(t, f, f.root, "item-a", lane, "run-design-1", "11111111-1111-4111-8111-111111111111", base)
	req := run.Request{RunID: "run-design-1", ItemID: "item-a", LaneID: lane}
	cand := Candidate{
		ItemID:        "item-a",
		LaneID:        lane,
		RunID:         "run-design-1",
		Worktree:      wt,
		BaseSHA:       base,
		HeadSHA:       d1,
		Request:       &req,
		Seat:          "design",
		BlockConflict: &conflict,
	}
	// Simulate recordBlockAnswer + queueAsyncEarlyCut as in settleRun.
	if err := l.recordBlockAnswer(context.Background(), cand); err != nil {
		t.Fatal(err)
	}
	l.queueAsyncEarlyCut(context.Background(), bgactors.EarlyCutRequest{
		ItemID:      "item-a",
		LaneID:      lane,
		RunID:       "run-design-1",
		BranchHead:  d1,
		LastTakeIn:  base,
		TriggerBase: wn,
		ConflictID:  conflict.ConflictID,
		DesignRunID: "run-design-1",
	})

	// Wait until the cut is held at the gate.
	select {
	case <-gateEntered:
	case <-time.After(5 * time.Minute):
		t.Fatal("early cut did not reach Gate")
	}

	// While the cut is STILL held at the gate, conflict must already be answered for build.
	latest, ok := l.latestItemConflict(context.Background(), "item-a")
	if !ok || latest.Status != "answered" || latest.WaitingOn != "build" {
		t.Fatalf("conflict while cut held = %+v (ok=%v), want status=answered waiting_on=build", latest, ok)
	}

	// Release the gate and wait for the async cut to finish landing.
	close(releaseGate)
	l.actors.WaitEarlyCuts()

	steps.mu.Lock()
	lands := steps.lands
	kinds := append([]string(nil), steps.landedKinds...)
	steps.mu.Unlock()
	if lands != 1 || len(kinds) != 1 || kinds[0] != "early" {
		t.Fatalf("lands=%d kinds=%v, want 1 early landing", lands, kinds)
	}
}

func TestEarlyDesignZeroDocsAndDesignDeliverableQueueNoCut(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	l.cfg.ItemWorktrees = true
	steps := &earlyDesignSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	lane := "item-a"
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	t.Cleanup(func() { _, _ = l.git(context.Background(), f.root, "worktree", "remove", "--force", wt) })

	// Commit that changes only non-document_paths.
	writeForkFile(t, filepath.Join(wt, "code.go"), "package main\n")
	runGit(t, wt, "add", "code.go")
	runGit(t, wt, "commit", "-qm", "chore: non-doc change")
	head := runGit(t, wt, "rev-parse", "HEAD")

	l.queueAsyncEarlyCut(context.Background(), bgactors.EarlyCutRequest{
		ItemID:      "item-a",
		LaneID:      lane,
		RunID:       "run-design-zero",
		BranchHead:  head,
		LastTakeIn:  base,
		TriggerBase: base,
		DesignRunID: "run-design-zero",
	})
	l.actors.WaitEarlyCuts()
	if steps.gates != 0 || steps.lands != 0 {
		t.Fatalf("expected 0 gates/lands for zero-doc change, got gates=%d lands=%d", steps.gates, steps.lands)
	}

	// Design deliverable workflows must never trigger cuts.
	for _, name := range []string{"scouted-design", "design-from-scouts", "doc-triage"} {
		if !isDesignDeliverableWorkflow(&Workflow{Name: name}) {
			t.Fatalf("isDesignDeliverableWorkflow(%q) = false, want true", name)
		}
	}
	if isDesignDeliverableWorkflow(&Workflow{Name: "custom-build-with-design"}) {
		t.Fatal("isDesignDeliverableWorkflow(custom-build-with-design) = true, want false")
	}
}

func TestEarlyDesignCutSerializesSecondCutAndCancelsOnSubmit(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	var logBuf bytes.Buffer
	l.cfg.Report = &logBuf
	l.cfg.ItemWorktrees = true
	steps := &earlyDesignSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	gateEntered := make(chan struct{})
	releaseGate := make(chan struct{})
	var once sync.Once
	steps.gateHook = func(c Candidate) {
		once.Do(func() {
			close(gateEntered)
			<-releaseGate
		})
	}

	lane := "item-a"
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	t.Cleanup(func() { _, _ = l.git(context.Background(), f.root, "worktree", "remove", "--force", wt) })

	writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n- **c1:** v1\n")
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "docs: v1")
	d1 := runGit(t, wt, "rev-parse", "HEAD")
	seedEarlyRunDir(t, f, f.root, "item-a", lane, "run-d1", "22222222-2222-4222-8222-222222222222", base)

	l.queueAsyncEarlyCut(context.Background(), bgactors.EarlyCutRequest{
		ItemID:      "item-a",
		LaneID:      lane,
		RunID:       "run-d1",
		BranchHead:  d1,
		LastTakeIn:  base,
		TriggerBase: base,
		DesignRunID: "run-d1",
	})
	select {
	case <-gateEntered:
	case <-time.After(5 * time.Minute):
		close(releaseGate)
		t.Fatal("timed out waiting for first cut to enter Gate")
	}

	// Queue a second cut while first is at the gate; it must wait and NOT enter Gate yet.
	l.queueAsyncEarlyCut(context.Background(), bgactors.EarlyCutRequest{
		ItemID:      "item-a",
		LaneID:      lane,
		RunID:       "run-d2",
		BranchHead:  d1,
		LastTakeIn:  base,
		TriggerBase: base,
		DesignRunID: "run-d2",
	})
	steps.mu.Lock()
	gatesWhileHeld := steps.gates
	steps.mu.Unlock()
	if gatesWhileHeld != 1 {
		t.Fatalf("gates while first cut held = %d, want 1", gatesWhileHeld)
	}

	// Cancel unstarted queued cut when final deliverable is submitted.
	if !l.actors.CancelPendingEarlyCut("item-a") {
		t.Fatal("CancelPendingEarlyCut returned false, want true")
	}
	close(releaseGate)
	l.actors.WaitEarlyCuts()
	if steps.gates != 1 || steps.lands != 1 {
		t.Fatalf("after cancel: gates=%d lands=%d, want 1/1; log:\n%s", steps.gates, steps.lands, logBuf.String())
	}
}

func TestEarlyDesignRepairWaitsForRunningWriterAndRevertRestoresD1(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	l.cfg.ItemWorktrees = true
	steps := &earlyDesignSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	lane := "item-a"
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	t.Cleanup(func() { _, _ = l.git(context.Background(), f.root, "worktree", "remove", "--force", wt) })

	// Designer D_1 updates docs/design/item-a.md on branch.
	d1Content := "# Item A\n\n### Spec\n\n- **c1:** early landed criterion\n"
	writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), d1Content)
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "docs: d1")
	d1 := runGit(t, wt, "rev-parse", "HEAD")

	// Simulate early landing on trunk + revert on trunk.
	writeForkFile(t, filepath.Join(f.root, "docs/design/item-a.md"), d1Content)
	runGit(t, f.root, "add", "docs/design/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: early land")
	earlyTrunk := runGit(t, f.root, "rev-parse", TrunkRef)

	runGit(t, f.root, "revert", "--no-edit", earlyTrunk)
	revertTrunk := runGit(t, f.root, "rev-parse", TrunkRef)

	// Simulate branch having pulled the revert (so doc in wt is back to base content).
	writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** initial criterion\n")
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "merge revert")

	// Record a running writer on item-a and an early landing row.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES(?, 'busy')`, lane); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES('run-writer-1', 'item-a', ?, 'pi', 'running', 1, 0)`, lane); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, kind, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('land-early-1', 'item-a', 'run-d1', 'v1', 'landed', 'early', ?, ?, ?, ?, 1)`, base, d1, base, earlyTrunk); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:          "conflict-1",
			ItemID:              "item-a",
			RunID:               "run-writer-0",
			Text:                "worker objected",
			Status:              "answered",
			WaitingOn:           "build",
			DesignRunID:         "run-d1",
			DesignBranchHeadSHA: d1,
		}, time.Now().UTC())
	})

	// returnReverted on an early landing of an unlanded item must skip ReturnLanded
	// and queue the repair while the writer is running.
	of := landingOf{itemID: "item-a", runID: "run-d1", kind: "early", headSHA: d1}
	if err := l.returnReverted(context.Background(), of, earlyTrunk, revertTrunk, []string{"tillr-docs"}, "tillr-docs failed"); err != nil {
		t.Fatal(err)
	}
	if steps.returnedCalls != 0 {
		t.Fatalf("ReturnLanded called %d times, want 0 for early landing", steps.returnedCalls)
	}
	if items := l.actors.ItemsWithEarlyCutRepairs(); len(items) != 1 || items[0] != "item-a" {
		t.Fatalf("pending repairs = %v, want [item-a]", items)
	}
	if got := earlyCutRepairEventCount(t, l, earlyCutRepairQueuedKind); got != 1 {
		t.Fatalf("queued events = %d, want 1", got)
	}
	// Flushing while writer is still running must keep repair queued.
	l.flushPendingEarlyCutRepairs(context.Background())
	if items := l.actors.ItemsWithEarlyCutRepairs(); len(items) != 1 {
		t.Fatalf("repair flushed while writer still running: %v", items)
	}

	// End the running writer and flush repairs.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET state = 'exited', finished_at = 2 WHERE run_id = 'run-writer-1'`)
		return err
	})
	l.flushPendingEarlyCutRepairs(context.Background())
	if items := l.actors.ItemsWithEarlyCutRepairs(); len(items) != 0 {
		t.Fatalf("pending repairs after writer ended = %v, want empty", items)
	}

	if got := earlyCutRepairEventCount(t, l, earlyCutRepairClearedKind); got != 1 {
		t.Fatalf("cleared events = %d, want 1", got)
	}
	// Document in wt must be restored from D_1 and conflict raised for design.
	gotDoc, err := os.ReadFile(filepath.Join(wt, "docs/design/item-a.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDoc) != d1Content {
		t.Fatalf("restored doc = %q, want %q", string(gotDoc), d1Content)
	}
	c, ok := l.latestItemConflict(context.Background(), "item-a")
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || !strings.Contains(c.Text, "RestoreRevertedDocuments") {
		t.Fatalf("conflict after revert repair = %+v (ok=%v)", c, ok)
	}
}

func earlyCutRepairEventCount(t *testing.T, l *Loop, kind string) int {
	t.Helper()
	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := 0
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_type = 'item' AND object_id = 'item-a'`, kind).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestItemFinalLandingFiltersIgnoreEarlyLandings(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, kind, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('land-early', 'item-a', 'run-d1', 'v1', 'landed', 'early', ?, ?, ?, ?, 10)`, base, base, base, base); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'run-final-1', '{"step":"reverted","item_id":"item-a","failing_checks":["go-test-tillr"]}', 5)`, RefusalKind); err != nil {
			return err
		}
		return nil
	})
	ids, _, err := l.requiredChecks(context.Background(), "item-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "go-test-tillr" {
		t.Fatalf("requiredChecks = %v, want [go-test-tillr] (early landing must not mask revert)", ids)
	}

	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if got, err := lanepool.LatestLandedTrunkAfter(r, "item-a"); err != nil || got != "" {
			t.Fatalf("LatestLandedTrunkAfter = %q, %v; want empty for early-only item", got, err)
		}
		if got, err := landedBlockerSHA(r, "item-a"); err != nil || got != "" {
			t.Fatalf("landedBlockerSHA = %q, %v; want empty for early-only item", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A pre-rebased candidate or branch design answer cut has no worker session
// file in its run directory; the early landing must not hold the item for it.
func TestEarlyCutCandidateWithoutSessionIDIsNotIncomplete(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	runID := "run-early-nosession"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, dispatchStartedKind, "run", runID, pendingWork{
			Decision: Decision{
				ItemID:     "item-a",
				LaneID:     "item-a",
				Seat:       "build",
				RunRequest: &run.Request{RunID: runID, ItemID: "item-a", LaneID: "item-a", Backend: "fixture"},
			},
			BaseSHA: base,
		}, time.Now().UTC())
	})
	if err := os.MkdirAll(RunDir(f.root, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ItemID: "item-a", LaneID: "item-a", RunID: runID, BaseSHA: base, HeadSHA: base, LandingKind: "early"}
	s, err := l.captureWorkerSession(context.Background(), c)
	if err != nil || s != nil {
		t.Fatalf("captureWorkerSession(early) = %+v, %v; want nil, nil", s, err)
	}
}
