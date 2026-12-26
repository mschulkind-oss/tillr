package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A run whose run.worker-started write fails after the worker started must not leak the run
// log's descriptor: the failed Exec returns with no open descriptor left on the log.
func TestExecClosesRunLogWhenWorkerStartedWriteFails(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	appendWorkerStarted = func(context.Context, *workerRecords, workerStarted) error {
		return errors.New("store refused the write")
	}
	t.Cleanup(func() {
		appendWorkerStarted = func(ctx context.Context, w *workerRecords, started workerStarted) error {
			return w.append(ctx, WorkerStartedKind, started)
		}
	})

	laneRoot := filepath.Join(dir, "lanes")
	logPath := filepath.Join(laneRoot, "lane-1", "run-leak.log")
	_, err = Exec(ctx, s, Request{
		RunID:      "run-leak",
		ItemID:     "item-1",
		LaneID:     "lane-1",
		Backend:    "command",
		Command:    []string{"/bin/true"},
		WorkingDir: "worktree",
	}, ExecOptions{LaneRoot: laneRoot, Now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)})
	if err == nil {
		t.Fatal("Exec succeeded although the worker-started write failed")
	}
	if _, statErr := os.Stat(logPath); statErr != nil {
		t.Fatalf("the run log was never opened, so the test proves nothing: %v", statErr)
	}
	if held := descriptorsOpenOn(t, logPath); held != 0 {
		t.Fatalf("%d descriptor(s) on the run log stayed open after the failed Exec", held)
	}
}

// descriptorsOpenOn counts this process's open descriptors that name path.
func descriptorsOpenOn(t *testing.T, path string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("cannot list open descriptors: %v", err)
	}
	want, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && target == want {
			count++
		}
	}
	return count
}
