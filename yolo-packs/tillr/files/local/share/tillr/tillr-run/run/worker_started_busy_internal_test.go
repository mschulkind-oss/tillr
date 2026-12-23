package run

import (
	"context"
	"testing"
)

// A busy store at the worker's start must not fail a worker that already started cleanly:
// run.worker-started retries a busy write as the other startup writes do, instead of
// answering settle-failed (incident 2026-12-23, "recording the run.worker-started event").
func TestRecordWorkerStartedRetriesBusyStore(t *testing.T) {
	attempts := 0
	appendWorkerStarted = func(context.Context, *workerRecords, workerStarted) error {
		attempts++
		if attempts <= 3 {
			return busyError{}
		}
		return nil
	}
	t.Cleanup(func() {
		appendWorkerStarted = func(ctx context.Context, w *workerRecords, started workerStarted) error {
			return w.append(ctx, WorkerStartedKind, started)
		}
	})
	if err := recordWorkerStarted(context.Background(), &workerRecords{}, workerStarted{RunID: "run-busy"}); err != nil {
		t.Fatalf("recordWorkerStarted failed instead of retrying the busy store: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("recordWorkerStarted attempted the write %d times, want 4 (three busy, one clean)", attempts)
	}
}
