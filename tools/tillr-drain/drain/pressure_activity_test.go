package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestPressureActivitySnapshotProviderTracksExecutorTransitions(t *testing.T) {
	l := &Loop{}
	snapshot := l.ActivitySnapshotProvider()
	if snapshot().OK {
		t.Fatal("startup activity must be unknown")
	}
	l.activity.ready = true
	idle := snapshot()
	if !idle.OK || idle.Workers != 0 || idle.Gates != 0 {
		t.Fatalf("startup completed with unexpected activity: %+v", idle)
	}
	workerDone := l.trackPressureActivity(&l.activity.workers)
	gateDone := l.trackPressureActivity(&l.activity.otherGates)
	if busy := snapshot(); !busy.OK || busy.Workers != 1 || busy.Gates != 1 {
		t.Fatalf("missing active worker or gate: %+v", busy)
	}
	workerDone()
	gateDone()
	if after := snapshot(); !after.OK || after.Workers != 0 || after.Gates != 0 || after.Generation == idle.Generation {
		t.Fatalf("idle snapshots must distinguish intervening activity: before %+v, after %+v", idle, after)
	}
}

func TestPressureActivityDirectStepsRunTracksWorkerUntilExit(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	dir := t.TempDir()
	ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	bin := executable(t, `touch `+strconv.Quote(ready)+`
while [ ! -e `+strconv.Quote(release)+` ]; do sleep 0.01; done`)
	s := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, RunBin: bin, Now: time.Now}
	l := f.loop(t, s, &itemContentStager{})
	l.activity.ready = true
	snapshot := l.ActivitySnapshotProvider()
	before := snapshot()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = os.WriteFile(release, nil, 0o600) }()
	done := make(chan error, 1)
	go func() {
		_, _, err := l.cfg.Steps.Run(ctx, run.Request{RunID: "run-direct", ItemID: "item-a", LaneID: "lane-1", WorkingDir: f.root})
		done <- err
	}()
	waitForPath(t, ready, done)
	busy := snapshot()
	if !busy.OK || busy.Workers != 1 || busy.Generation <= before.Generation {
		t.Fatalf("direct Steps.Run did not track its worker: before %+v, running %+v", before, busy)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Steps.Run returned %v, want cancellation", err)
	}
	if got := snapshot(); got != busy {
		t.Fatalf("worker activity changed before the process exited: before %+v, after %+v", busy, got)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitPressureActivityExit(t, func() bool {
		got := snapshot()
		return got.OK && got.Workers == 0 && got.Generation > busy.Generation
	})
}

func TestPressureActivityDetachedGateWaitCanceledBeforeSupervisorExit(t *testing.T) {
	f, setup := passFixture(t, "item-a")
	candidate := prepareReadyCandidate(t, f, setup, "item-a")
	ready := filepath.Join(t.TempDir(), "gate-ready")
	bin := executable(t, `touch `+strconv.Quote(ready)+`
exec sleep 300`)
	s := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: time.Now, GateProgram: bin}
	l := f.loop(t, s, &itemContentStager{})
	l.activity.ready = true
	snapshot := l.ActivitySnapshotProvider()
	before := snapshot()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := l.Verify(ctx, candidate, &LoopResult{}, &PassTiming{})
		done <- err
	}()
	waitForPath(t, ready, done)
	dir := RunDir(f.root, candidate.RunID)
	face, ok := readDetachedGateFace(dir)
	if !ok {
		t.Fatal("running gate supervisor did not publish its face")
	}
	handle := detachedGateHandle{dir: dir, face: face}
	defer s.stopDetachedGate(handle)
	busy := snapshot()
	if !busy.OK || busy.Gates != 1 || busy.Generation <= before.Generation {
		t.Fatalf("gate supervisor did not register activity: before %+v, running %+v", before, busy)
	}

	// A restart relinquishes the waiter without stopping the supervisor.
	l.restartReplaced.Store(true)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, errRestartPending) {
			t.Fatalf("gate wait returned %v, want cancellation or restart", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("verification kept waiting after cancellation")
	}
	if got := snapshot(); got != busy {
		t.Fatalf("gate activity changed before the supervisor exited: before %+v, after %+v", busy, got)
	}
	s.stopDetachedGate(handle)
	waitPressureActivityExit(t, func() bool {
		got := snapshot()
		return got.OK && got.Gates == 0 && got.Generation > busy.Generation
	})
}

func waitPressureActivityExit(t *testing.T, exited func() bool) {
	t.Helper()
	guard := time.NewTimer(hangGuard)
	defer guard.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !exited() {
		select {
		case <-guard.C:
			t.Fatal("process exit was not reflected in activity")
		case <-ticker.C:
		}
	}
}
