package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type perItemENAMETOOLONGStager struct {
	failingItem string
}

func (s *perItemENAMETOOLONGStager) Stage(_ context.Context, spec StageSpec) error {
	if spec.ItemID == s.failingItem {
		return &os.PathError{
			Op:   "mkdir",
			Path: filepath.Join("/lanes", spec.LaneID, "durable", spec.RunID),
			Err:  syscall.ENAMETOOLONG,
		}
	}
	return nil
}

// A per-item staging wrapper failure (blocking RunDir for item-a with a regular file so
// pipelineStart fails) holds only item-a with ReasonStageFailed and a named operator mover,
// retracts item-a's unlaunched claim, frees lane-1, counts zero infrastructure failures,
// and dispatches item-b on lane-1 in the same pass without ending the loop.
func TestStagingRunDirWrapperFailureHoldsItemWithNamedMoverAndKeepsLoopRunning(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b")
	steps := &recordingSteps{}
	loop := f.loop(t, steps, stubStager{})
	loop.cfg.Lanes = []string{"lane-1"}
	var report bytes.Buffer
	loop.cfg.Report = &report

	blockedRunDir := RunDir(f.root, "run-item-a-a1-n1")
	if err := os.MkdirAll(filepath.Dir(blockedRunDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockedRunDir, []byte("not-a-dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	stop, err := loop.pass(context.Background(), &result)
	for len(loop.active) > 0 {
		completion := receiveHandoffCompletion(t, loop)
		if _, cErr := loop.takeCompletion(completion, &result); cErr != nil {
			t.Fatalf("takeCompletion failed: %v", cErr)
		}
	}
	if err != nil {
		t.Fatalf("staging failure on item-a ended the loop: %v", err)
	}
	if stop != "" {
		t.Fatalf("loop stopped %q, want empty stop so the loop keeps running", stop)
	}
	if result.InfraFailures != 0 {
		t.Fatalf("InfraFailures = %d, want 0", result.InfraFailures)
	}
	if got := steps.items(); !reflect.DeepEqual(got, []string{"item-b"}) {
		t.Fatalf("dispatched items = %v, want [item-b] on the freed lane\n%s", got, report.String())
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults["item-a"]
		if !ok || fault.Reason != ReasonStageFailed || fault.RunID != "run-item-a-a1-n1" || fault.LaneID != "lane-1" {
			t.Fatalf("item-a fault = %+v (ok=%v), want stage-failed on run-item-a-a1-n1 / lane-1", fault, ok)
		}
		wantMover := "loop: item-a mover: drain; retry staging or file a deduplicated defect item\n"
		if !strings.Contains(report.String(), wantMover) {
			t.Fatalf("loop report missing named mover %q: %s", wantMover, report.String())
		}
		if !strings.Contains(fault.Detail, "start stage pipeline") {
			t.Fatalf("item-a fault detail = %q, want start stage pipeline detail", fault.Detail)
		}
		if _, heldB := faults["item-b"]; heldB {
			t.Fatalf("sibling item-b unexpectedly held: %+v", faults["item-b"])
		}

		var dispatchesA int
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id='item-a'`).Scan(&dispatchesA); err != nil {
			return err
		}
		if dispatchesA != 0 {
			t.Fatalf("item-a retained %d unlaunched dispatch rows, want 0", dispatchesA)
		}

		answer, err := Why(r, Pass{StorePath: f.storePath, Now: loop.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &loop.cfg.Lanes}, loop.cfg.Policy, nil)
		if err != nil {
			return err
		}
		rule := holdrules.For(ReasonStageFailed)
		found := false
		for _, row := range answer.Rows {
			if row.ItemID != "item-a" {
				continue
			}
			found = true
			if row.Reason != ReasonStageFailed || row.Class != rule.Class || row.Where != rule.Where || row.Mover != rule.Mover {
				t.Fatalf("why row = (%q, %q, %q, %q), want rule %+v", row.Reason, row.Class, row.Where, row.Mover, rule)
			}
			if !strings.Contains(row.Why, fault.Detail) || !strings.Contains(row.Why, "; run "+fault.RunID) {
				t.Fatalf("why = %q, missing fault detail %q or run %q", row.Why, fault.Detail, fault.RunID)
			}
		}
		if !found {
			t.Fatal("Why() returned no row for held item-a")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// An ENAMETOOLONG staging error on one item holds only that item with ReasonStageFailed and
// a named operator mover, leaves the loop running so its sibling dispatches in the same pass,
// and releases the item once the fault is cleared.
func TestStagingENAMETOOLONGFailureHoldsOnlyThatItemAndContinuesLoop(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a", "item-b")
	steps := &recordingSteps{}
	stager := &perItemENAMETOOLONGStager{failingItem: "item-a"}
	loop := f.loop(t, steps, stager)
	// Start with only lane-1 so item-b can dispatch in pass 1 only if item-a's failed
	// staging retracts its claim and frees lane-1.
	loop.cfg.Lanes = []string{"lane-1"}

	drainActive := func(res *LoopResult) {
		for len(loop.active) > 0 {
			completion := receiveHandoffCompletion(t, loop)
			if _, cErr := loop.takeCompletion(completion, res); cErr != nil {
				t.Fatalf("takeCompletion failed: %v", cErr)
			}
		}
	}
	var res1 LoopResult
	stop, err := loop.pass(context.Background(), &res1)
	drainActive(&res1)
	if err != nil || stop != "" {
		t.Fatalf("pass 1 = (%q, %v), want empty stop and nil error", stop, err)
	}
	if res1.InfraFailures != 0 {
		t.Fatalf("pass 1 InfraFailures = %d, want 0", res1.InfraFailures)
	}
	if got := steps.items(); !reflect.DeepEqual(got, []string{"item-b"}) {
		t.Fatalf("pass 1 dispatched = %v, want [item-b]", got)
	}

	// Offer free lane-2: item-a must remain held until clear-fault acknowledges the fault,
	// even after the underlying staging error is repaired.
	loop.cfg.Lanes = []string{"lane-1", "lane-2"}
	stager.failingItem = ""
	var res2 LoopResult
	if _, err := loop.pass(context.Background(), &res2); err != nil {
		t.Fatalf("pass 2 failed: %v", err)
	}
	drainActive(&res2)
	if got := steps.items(); !reflect.DeepEqual(got, []string{"item-b"}) {
		t.Fatalf("held item-a dispatched before clear-fault: %v", got)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		fault, ok := faults["item-a"]
		if !ok || fault.Reason != ReasonStageFailed {
			t.Fatalf("item-a fault before clear = %+v (ok=%v)", fault, ok)
		}
		return ClearItemFault(tx, "item-a", fault.Seq, loop.cfg.Now())
	})

	var res3 LoopResult
	if _, err := loop.pass(context.Background(), &res3); err != nil {
		t.Fatalf("pass 3 after clear-fault failed: %v", err)
	}
	drainActive(&res3)
	got := steps.items()
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"item-a", "item-b"}) {
		t.Fatalf("after clear-fault, dispatched = %v, want [item-a item-b]", got)
	}
}

type busyTwiceStager struct {
	storePath string
	calls     atomic.Int32
}

func (s *busyTwiceStager) Stage(ctx context.Context, spec StageSpec) error {
	if s.calls.Add(1) <= 2 {
		holder, err := store.Open(ctx, s.storePath, false)
		if err != nil {
			return err
		}
		defer holder.Close()
		holding, release := make(chan struct{}), make(chan struct{})
		held := make(chan error, 1)
		go func() {
			held <- holder.WriteTx(context.Background(), func(*store.Tx) error {
				close(holding)
				<-release
				return nil
			})
		}()
		<-holding

		contender, err := store.Open(ctx, s.storePath, false, store.WithBusyTimeout(0))
		if err != nil {
			close(release)
			<-held
			return err
		}
		busyErr := contender.WriteTx(ctx, func(*store.Tx) error { return nil })
		contender.Close()
		close(release)
		if hErr := <-held; hErr != nil {
			return hErr
		}
		// Include item ID so isPerItemStageFailure would match if store.IsBusy were not guarded.
		return fmt.Errorf("staging %s: %w", spec.ItemID, busyErr)
	}
	return nil
}

// A SQLITE_BUSY error during staging is transient store contention, not a per-item
// staging fault: holdStageFailed returns the busy error without recording stage-failed,
// and Loop.Run retries staging once the lock clears without holding the item.
func TestStagingSQLiteBusyRetriesWithoutStageFailedHold(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	holdWALKeeper(t, f.storePath)
	// Stop on dispatch, not on a deadline that can expire between busy retries.
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	var dispatches atomic.Int32
	steps := &callbackRunSteps{}
	steps.run = func(req run.Request) (run.Record, string, error) {
		dispatches.Add(1)
		defer cancelRun()
		return steps.recordingSteps.Run(runCtx, req)
	}
	stager := &busyTwiceStager{storePath: f.storePath}
	loop := f.loop(t, steps, stager)
	loop.cfg.Lanes = []string{"lane-1"}
	loop.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[]}}'`}
	loop.cfg.BackoffBase = time.Millisecond
	var report bytes.Buffer
	loop.cfg.Report = &report

	// Direct holdStageFailed must not record stage-failed for a SQLITE_BUSY error.
	busyProbeErr := stager.Stage(context.Background(), StageSpec{ItemID: "item-a", RunID: "run-item-a-a1"})
	if !store.IsBusy(busyProbeErr) {
		t.Fatalf("busyProbeErr = %v, want store.IsBusy", busyProbeErr)
	}
	holdErr := loop.holdStageFailed(context.Background(), Decision{
		ItemID:     "item-a",
		LaneID:     "lane-1",
		RunRequest: &run.Request{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"},
	}, "stage", busyProbeErr)
	if !store.IsBusy(holdErr) {
		t.Fatalf("holdStageFailed(SQLITE_BUSY) = %v, want store.IsBusy error returned without holding", holdErr)
	}
	s := openFixture(t, f.storePath)
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			t.Fatalf("holdStageFailed recorded fault %+v for SQLITE_BUSY", f)
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Reset stager so the first two Loop.Run staging attempts hit SQLITE_BUSY
	// (reaching the repeated-failure holdStageFailed path) and the third succeeds.
	stager.calls.Store(0)
	done := make(chan struct{})
	var res LoopResult
	var err error
	go func() {
		defer close(done)
		res, err = loop.Run(runCtx)
	}()
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatalf("Loop.Run hung after %d staging attempts and %d dispatches", stager.calls.Load(), dispatches.Load())
	}
	if err != nil {
		t.Fatalf("Loop.Run failed: %v\n%s", err, report.String())
	}
	if res.Stop != StopOperatorStop && res.Stop != StopQueueDrained {
		t.Fatalf("Loop.Run stop = %q (detail=%q)\n%s", res.Stop, res.Detail, report.String())
	}
	if got := stager.calls.Load(); got != 3 {
		t.Fatalf("staging attempts = %d, want two busy attempts and one success\n%s", got, report.String())
	}
	if got := dispatches.Load(); got != 1 {
		t.Fatalf("dispatches = %d, want 1\n%s", got, report.String())
	}
	if got := steps.items(); !reflect.DeepEqual(got, []string{"item-a"}) {
		t.Fatalf("dispatched items = %v, want [item-a]\n%s", got, report.String())
	}
	if !strings.Contains(report.String(), "store busy during pass; will retry on a later pass") {
		t.Fatalf("report missing store-busy retry line:\n%s", report.String())
	}
	s2 := openFixture(t, f.storePath)
	defer s2.Close()
	if err := s2.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			t.Fatalf("item-a unexpectedly held with fault %+v", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A contended worktree-registry.lock wait is transient infrastructure contention: the
// stage claim is retried without recording stage-failed or holding the source item.
func TestStagingRegistryLockContentionRetriesWithoutStageFailedHold(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	loop := f.loop(t, &recordingSteps{}, noopStager{})
	path := filepath.Join(t.TempDir(), "worktree-registry.lock")
	guard, err := os.OpenFile(path+".guard", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(guard.Fd()), syscall.LOCK_UN) }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, waitErr := boundary.AcquireRegistryLock(ctx, path)
	if !boundary.IsRegistryLockWaitError(waitErr) {
		t.Fatalf("AcquireRegistryLock error = %T %v, want registry wait error", waitErr, waitErr)
	}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-1",
		RunRequest: &run.Request{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"},
	}
	if err := loop.holdStageFailed(context.Background(), d, "stage", waitErr); err != waitErr {
		t.Fatalf("holdStageFailed(registry contention) = %v, want original retryable error", err)
	}
	if !loop.holdSettleFailure(runCompletion{
		itemID: "item-a", id: "run-item-a-a1", laneID: "lane-1", step: "start",
		outcome: laneOutcome{err: fmt.Errorf("start item-a: %w", waitErr)},
	}) {
		t.Fatal("registry contention completion was not consumed for retry")
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, ok := faults["item-a"]; ok {
			t.Fatalf("registry contention recorded stage-failed hold: %+v", fault)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A SQLITE_BUSY error during examination is transient store contention, not a per-item
// settlement fault: holdExaminationFailure returns the busy error without recording
// settle-failed so the loop retries examination on a later pass.
func TestExaminationSQLiteBusyReturnsBusyWithoutSettleFailedHold(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	loop := f.loop(t, &recordingSteps{}, noopStager{})
	stager := &busyTwiceStager{storePath: f.storePath}
	busyProbeErr := stager.Stage(context.Background(), StageSpec{ItemID: "item-a", RunID: "run-item-a-a1"})
	if !store.IsBusy(busyProbeErr) {
		t.Fatalf("busyProbeErr = %v, want store.IsBusy", busyProbeErr)
	}
	d := Decision{
		ItemID:     "item-a",
		LaneID:     "lane-1",
		RunRequest: &run.Request{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"},
	}
	holdErr := loop.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionSettle, busyProbeErr)
	if !store.IsBusy(holdErr) {
		t.Fatalf("holdExaminationFailure(SQLITE_BUSY) = %v, want store.IsBusy error returned without holding", holdErr)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			t.Fatalf("holdExaminationFailure recorded fault %+v for SQLITE_BUSY", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A SQLITE_BUSY error reported in a child process exit message (such as the verdict
// program exiting 5 with "database is locked (5) (SQLITE_BUSY)") is also transient store
// contention: holdExaminationFailure returns the busy error without recording settle-failed.
func TestExaminationSubprocessSQLiteBusyReturnsBusyWithoutSettleFailedHold(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	loop := f.loop(t, &recordingSteps{}, noopStager{})
	d := Decision{
		ItemID:     "item-a",
		LaneID:     "lane-1",
		RunRequest: &run.Request{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"},
	}
	verdictBusyErr := Externalf("the verdict program answered exit 5 for item-a (pass): tillr-item: store: beginning the write transaction: database is locked (5) (SQLITE_BUSY)")
	holdErr := loop.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionJudge, verdictBusyErr)
	if !isStoreBusyError(holdErr) {
		t.Fatalf("holdExaminationFailure(verdict SQLITE_BUSY) = %v, want isStoreBusyError without holding", holdErr)
	}
	settleBusyErr := Externalf("the verdict program answered exit 5 for item-a (pass): tillr-item: store: WAL locking protocol")
	holdSettleErr := loop.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionSettle, settleBusyErr)
	if !isStoreBusyError(holdSettleErr) {
		t.Fatalf("holdExaminationFailure(settle locking protocol) = %v, want isStoreBusyError without holding", holdSettleErr)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			t.Fatalf("holdExaminationFailure recorded fault %+v for verdict SQLITE_BUSY", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// releaseExaminationBusySettleFaults automatically clears pre-fix settle-failed holds
// written when an examination child process (such as the verdict program) exited with
// SQLITE_BUSY, while leaving run-start SQLITE_BUSY holds and unrelated settle-failed
// holds intact.
func TestReleaseExaminationBusySettleFaultsClearsVerdictBusyHoldAndKeepsUnrelated(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b", "item-c")
	loop := f.loop(t, &recordingSteps{}, noopStager{})
	ctx := context.Background()
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-a1", LaneID: "lane-1"}, ReasonSettleFailed, "judge: the verdict program answered exit 5 for item-a (pass): tillr-item: store: beginning the write transaction: database is locked (5) (SQLITE_BUSY)"); err != nil {
		t.Fatal(err)
	}
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-b1", LaneID: "lane-2"}, ReasonSettleFailed, "run: tillr-run exec could not run run-b1: exit status 5: tillr-run: store: beginning the write transaction: database is locked (5) (SQLITE_BUSY)"); err != nil {
		t.Fatal(err)
	}
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-c", RunID: "run-c1", LaneID: "lane-3"}, ReasonSettleFailed, "judge: unrelated settlement failure"); err != nil {
		t.Fatal(err)
	}
	if err := loop.releaseExaminationBusySettleFaults(ctx); err != nil {
		t.Fatalf("releaseExaminationBusySettleFaults: %v", err)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("item-a settle-failed hold was not cleared: %+v", faults["item-a"])
		}
		if _, ok := faults["item-b"]; !ok {
			t.Fatal("item-b run-start SQLITE_BUSY hold was unexpectedly cleared")
		}
		if _, ok := faults["item-c"]; !ok {
			t.Fatal("item-c unrelated settle-failed hold was unexpectedly cleared")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
