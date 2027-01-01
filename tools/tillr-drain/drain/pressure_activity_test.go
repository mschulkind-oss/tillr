package drain

import "testing"

func TestActivitySnapshotProviderTracksExecutorTransitions(t *testing.T) {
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
