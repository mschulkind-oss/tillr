package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A closed item whose dead worker left an ended runs row and an unbounded
// (leased_until IS NULL) lane lease, with its pending claim still open, must have
// that lease released by reap: the item is terminal, so nothing can finish the claim.
func TestReapReleasesDeadPIDUnboundedLeaseOnClosedItemWithEndedRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE runs SET runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			os.Getpid(), "999999999-recycled", runID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %q after reap of closed item, want free", laneID, holder)
	}
	var runState string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, runID).Scan(&runState)
	})
	if runState != run.StateExited {
		t.Fatalf("runs.state = %q, want %q (ended run must keep its state)", runState, run.StateExited)
	}
}

// A closed item's unbounded lease whose runner process is still alive must not be
// released by reap, even though its run row is ended.
func TestReapKeepsUnboundedLeaseOnClosedItemWhenRunnerPIDIsLive(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	selfPID := os.Getpid()
	selfStart, err := run.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}
	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE runs SET runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			selfPID, selfStart, runID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if holder := laneHolder(t, f, laneID); holder != runID {
		t.Fatalf("lane %s holder = %q, want %q: live runner PID must keep its lease", laneID, holder, runID)
	}
}

type gateFuncSteps struct {
	recordingSteps
	gateFn func(ctx context.Context, c Candidate) (GateOutcome, error)
}

func (s *gateFuncSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if s.gateFn != nil {
		return s.gateFn(ctx, c)
	}
	return s.recordingSteps.Gate(ctx, c)
}

// A closed item holding a pending examination lease and a reviewed candidate must
// have its examination claim and unbounded lane lease reaped without dispatching
// a gate examination.
func TestReapPendingExaminationLeaseOnClosedItemWithReviewedCandidate(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	var gateCalls sync.Map
	l.cfg.Steps = &gateFuncSteps{
		gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			gateCalls.Store(c.ItemID, true)
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	laneDir := l.laneDirPath(laneID)
	_ = os.RemoveAll(laneDir)
	runGit(t, f.root, "worktree", "add", "--detach", laneDir, base)
	writeForkFile(t, filepath.Join(laneDir, "work.txt"), "reviewed change\n")
	runGit(t, laneDir, "add", "work.txt")
	runGit(t, laneDir, "commit", "-qm", "reviewed change")
	head := runGit(t, laneDir, "rev-parse", "HEAD")

	owner, err := currentLoopOwner()
	if err != nil {
		t.Fatalf("currentLoopOwner: %v", err)
	}
	cand := Candidate{
		ItemID:   p.decision.ItemID,
		RunID:    runID,
		LaneID:   laneID,
		Worktree: laneDir,
		BaseSHA:  base,
		HeadSHA:  head,
		Judge: &JudgeReceipt{
			Raw: json.RawMessage(`{"verdict":"pass"}`),
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		now := l.cfg.Now().UTC()
		if err := appendEffect(tx, candidateReadyKind, runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationClaimedKind, runID, owner, now); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationOwnerKind, runID, owner, now); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	reaped, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatal("reapDeadAndExpired = false, want true for closed item with pending examination lease")
	}
	if err := l.reclaimDetachedGateExaminations(ctx); err != nil {
		t.Fatalf("reclaimDetachedGateExaminations: %v", err)
	}
	if _, called := gateCalls.Load("item-a"); called {
		t.Fatal("gate was dispatched for closed item-a")
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %q after reap, want free", laneID, holder)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works["item-a"]
		if w != nil && (w.Examining || w.Examiner != nil) {
			t.Fatalf("pending work still holds examination lease after reap: examining=%v examiner=%+v", w.Examining, w.Examiner)
		}
		return nil
	})
}

// When an item waiting for --max-concurrent-gates 1 is closed before acquiring the
// gate slot, it must skip gating instead of dispatching into Steps.Gate.
// When an item is closed while Steps.Gate is running, its gate context must be
// canceled promptly.
func TestSkipOrCancelGatingWhenItemIsClosed(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.MaxConcurrentGates = 1
	l.gateLand.GateSem = gateland.NewGateSemaphoreWithPools(1, 0, 0)

	plans := mustPlan(t, l)
	if len(plans) < 2 {
		t.Fatalf("initial plans = %d, want 2", len(plans))
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = '', judge_mode = ''`)
		return err
	})
	cands := map[string]Candidate{}
	for _, p := range plans {
		if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
			t.Fatalf("applyPlan(%s): ok=%v err=%v", p.decision.ItemID, ok, err)
		}
		runStreams(t, f, p.decision.RunRequest.RunID)
		writeForkFile(t, filepath.Join(RunDir(f.root, p.decision.RunRequest.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		writeForkFile(t, filepath.Join(l.laneDirPath(p.decision.LaneID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		writeForkFile(t, filepath.Join(RunDir(f.root, p.decision.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(l.laneDirPath(p.decision.LaneID), ItemBaseSHAFile), base+"\n")
		laneDir := l.laneTarget(p.decision.LaneID)
		runGit(t, laneDir, "reset", "-q", "--hard", base)
		writeForkFile(t, filepath.Join(laneDir, p.decision.ItemID+".txt"), p.decision.ItemID+"\n")
		runGit(t, laneDir, "add", p.decision.ItemID+".txt")
		runGit(t, laneDir, "commit", "-qm", p.decision.ItemID)
		head := runGit(t, laneDir, "rev-parse", "HEAD")
		cands[p.decision.ItemID] = Candidate{
			ItemID:   p.decision.ItemID,
			RunID:    p.decision.RunRequest.RunID,
			LaneID:   p.decision.LaneID,
			Worktree: laneDir,
			BaseSHA:  base,
			HeadSHA:  head,
		}
	}

	gateAStarted := make(chan struct{})
	gateACancelled := make(chan struct{})
	var gateBCalled sync.Map
	l.cfg.Steps = &gateFuncSteps{
		gateFn: func(gateCtx context.Context, c Candidate) (GateOutcome, error) {
			if c.ItemID == "item-a" {
				close(gateAStarted)
				<-gateCtx.Done()
				close(gateACancelled)
				return GateOutcome{}, gateCtx.Err()
			}
			gateBCalled.Store(c.ItemID, true)
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}

	candA := cands["item-a"]
	candB := cands["item-b"]
	errACh := make(chan error, 1)
	go func() {
		_, _, err := l.verifyStepOnce(ctx, &candA, &LoopResult{}, &PassTiming{TickID: "t1"}, false, false)
		errACh <- err
	}()

	select {
	case <-gateAStarted:
	case errA := <-errACh:
		var faults map[string]ItemFault
		fixtureRead(t, f, func(r *store.Reader) error {
			var ferr error
			faults, ferr = ReadItemFaults(r)
			return ferr
		})
		t.Fatalf("item-a verifyStepOnce exited early before starting gate: %v (faults=%+v)", errA, faults)
	case <-time.After(hangGuard):
		t.Fatal("item-a gate did not start in time")
	}

	// Start item-b: it will block waiting for the single gate slot held by item-a.
	errBCh := make(chan error, 1)
	go func() {
		_, _, err := l.verifyStepOnce(ctx, &candB, &LoopResult{}, &PassTiming{TickID: "t2"}, false, false)
		errBCh <- err
	}()
	// Wait deterministically until item-b is actually queued on GateSem.
	waitDeadline := time.NewTimer(hangGuard)
	defer waitDeadline.Stop()
	waitTicker := time.NewTicker(10 * time.Millisecond)
	defer waitTicker.Stop()
	for {
		snap := l.gateLand.GateSem.Snapshot()
		if snap.HeavyQueued+snap.FastQueued > 0 {
			break
		}
		select {
		case errB := <-errBCh:
			t.Fatalf("item-b verifyStepOnce exited before queuing on GateSem: %v", errB)
		case <-waitDeadline.C:
			t.Fatalf("item-b did not queue on GateSem in time (snapshot=%+v)", l.gateLand.GateSem.Snapshot())
		case <-waitTicker.C:
		}
	}

	// Close both items: item-b (queued) must skip gating, and item-a (running) must cancel.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id IN ('item-a', 'item-b')`); err != nil {
			return err
		}
		return nil
	})

	select {
	case <-gateACancelled:
	case <-time.After(hangGuard):
		t.Fatal("active gate for closed item-a was not canceled in time")
	}
	if errA := <-errACh; asItemTerminal(errA) == nil {
		t.Fatalf("item-a verifyStepOnce err = %v, want *itemTerminalError", errA)
	}
	select {
	case errB := <-errBCh:
		if asItemTerminal(errB) == nil {
			t.Fatalf("item-b verifyStepOnce err = %v, want *itemTerminalError", errB)
		}
	case <-time.After(hangGuard):
		t.Fatal("queued item-b did not finish in time")
	}
	if _, called := gateBCalled.Load("item-b"); called {
		t.Fatal("Steps.Gate was called for closed item-b after waiting in gate queue")
	}
}

// Even when an item is closed, reclaimDetachedGateExaminations must keep the
// examination claim and unbounded lane lease while a run worker or face is live.
func TestReclaimDetachedGateKeepsLeaseOnClosedItemWhenProcessIsLive(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)

	laneDir := l.laneDirPath(laneID)
	_ = os.RemoveAll(laneDir)
	runGit(t, f.root, "worktree", "add", "--detach", laneDir, base)
	writeForkFile(t, filepath.Join(laneDir, "work.txt"), "reviewed change\n")
	runGit(t, laneDir, "add", "work.txt")
	runGit(t, laneDir, "commit", "-qm", "reviewed change")
	head := runGit(t, laneDir, "rev-parse", "HEAD")

	owner, err := currentLoopOwner()
	if err != nil {
		t.Fatalf("currentLoopOwner: %v", err)
	}
	cand := Candidate{
		ItemID:   p.decision.ItemID,
		RunID:    runID,
		LaneID:   laneID,
		Worktree: laneDir,
		BaseSHA:  base,
		HeadSHA:  head,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		now := l.cfg.Now().UTC()
		if err := appendEffect(tx, candidateReadyKind, runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationClaimedKind, runID, owner, now); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationOwnerKind, runID, owner, now); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, p.decision.ItemID)
		return err
	})

	// Seed a finished detached gate marker on disk so done == true while !live.
	// The live-process guard must still run and keep the lease while a worker lives.
	dir := detachedGateDir(l.cfg.Root, l.cfg.Store, laneDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}
	donePayload, err := json.Marshal(detachedGateDone{
		RunID:   runID,
		BaseSHA: base,
		HeadSHA: head,
	})
	if err != nil {
		t.Fatalf("marshal detachedGateDone: %v", err)
	}
	writeForkFile(t, filepath.Join(dir, GateDoneFile), string(donePayload))

	origWorkers := liveRunWorkers
	t.Cleanup(func() { liveRunWorkers = origWorkers })
	liveRunWorkers = func(path, id string, here *LoopOwner) ([]*runFaceOwner, error) {
		if id == runID {
			return []*runFaceOwner{{LoopOwner: *owner}}, nil
		}
		return nil, nil
	}

	if err := l.reclaimDetachedGateExaminations(ctx); err != nil {
		t.Fatalf("reclaimDetachedGateExaminations: %v", err)
	}
	if holder := laneHolder(t, f, laneID); holder != runID {
		t.Fatalf("lane %s holder = %q, want %q while worker is live", laneID, holder, runID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works["item-a"]
		if w == nil || !w.Examining || w.Examiner == nil {
			t.Fatalf("pending work lost examination lease while worker is live: %+v", w)
		}
		return nil
	})
}
