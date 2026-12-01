package run

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// busyError is what SQLite's driver returns when another connection holds a lock.
type busyError struct{}

func (busyError) Error() string { return "locking protocol (15)" }
func (busyError) Code() int     { return 15 }

// A busy store, on the progress write and on the pause read (the incident's "reading pause request: locking protocol (15)"), is the store's fault. A live worker whose progress write hits it must go
// on running, and the wait must end only with the worker's own exit: ending it left no
// terminal record and let the loop expire the lane's lease as an orphan (2026-11-28).
func TestABusyStoreNeverEndsALiveWorker(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mark := filepath.Join(dir, "survived")
	// The worker outlives two poll ticks, then writes its mark and exits 0.
	cmd := exec.Command("sh", "-c", "sleep 2.5; echo ok > "+mark)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	busy, busyReads := 0, 0
	readPendingPause = func(context.Context, *store.Store, string) (*pauseRequest, error) {
		busyReads++
		return nil, busyError{}
	}
	t.Cleanup(func() { readPendingPause = pendingPause })
	monitor := &settledMonitor{records: func() error { busy++; return busyError{} }}
	waitErr, paused, interrupted, internal := waitForPause(context.Background(), st, cmd, "run", execMark{}, PauseAtGap, filepath.Join(dir, "pause"), nil, monitor, 0)
	if internal != nil || waitErr != nil || paused || interrupted {
		t.Fatalf("waitForPause = %v, %v, %v, %v; want the worker's own clean exit", waitErr, paused, interrupted, internal)
	}
	if busy < 2 {
		t.Fatalf("the busy store was met %d times; the test did not hold it busy across ticks", busy)
	}
	if busyReads < 2 {
		t.Fatalf("the pause read met the busy store %d times; want it held across ticks", busyReads)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("the worker was ended before its own exit: %v", err)
	}
}

func TestWaitBusyWaitsOutLockedStoreWithNoFixedTries(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	st, err := store.Open(context.Background(), dbPath, true, store.WithBusyTimeout(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	locker, err := store.Open(context.Background(), dbPath, false, store.WithBusyTimeout(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()

	locked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- locker.WriteTx(context.Background(), func(tx *store.Tx) error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	req := Request{
		RunID:      "run-locked-start",
		ItemID:     "item-locked",
		LaneID:     "lane-1",
		Backend:    "fixture",
		Command:    []string{"true"},
		WorkingDir: ".",
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- claimLane(context.Background(), st, req, "lane-1", "", time.Now())
	}()

	// Hold the lock across multiple busy_timeout cycles (> 50ms + 100ms + 200ms) so any fixed
	// small retry count would fail, then release it.
	time.Sleep(350 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("claimLane failed instead of waiting out locked store: %v", err)
	}
}
