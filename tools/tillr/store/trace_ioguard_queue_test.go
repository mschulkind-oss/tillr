package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// blockedTraceFixture makes the default trace sink, os.Stderr, a full pipe that nothing reads:
// every write to it blocks until the test releases it. Tracing is on, on a private observer.
// A diagnostic that writes the sink on the writer's goroutine therefore stalls the write; one
// that only queues returns at once. release is registered first to run last, so the stalled
// delivery goroutine is drained before the observer's exit flush waits on it.
func blockedTraceFixture(t *testing.T) {
	t.Helper()
	t.Setenv("TILLR_SQLITE_TRACE", "1")
	privateSQLiteTraceObserver(t, sqliteTraceQueueLimit)
	block, release, _ := capturedStalledSQLiteStderr(t)
	block()
	t.Cleanup(release)
}

// openTraceStore opens a store whose connections are private, so a second handle on the
// same file contends for the real SQLite write lock rather than an in-process queue.
func openTraceStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path, true, WithPrivateConnections())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func insertMeta(tx *Tx, key string) error {
	_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, 'yes')`, key)
	return err
}

// Under TILLR_SQLITE_TRACE=1 with a blocked sink, a write that calls ReportIO and a whole-log
// read commits promptly: the diagnostics are queued, never written on the writer's goroutine.
func TestAWriteTxUnderTraceWithABlockedSinkCommitsPromptly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	blockedTraceFixture(t)
	s := openTraceStore(t, path)
	done := make(chan error, 1)
	go func() {
		done <- s.WriteTx(context.Background(), func(tx *Tx) error {
			if err := insertMeta(tx, "traced"); err != nil {
				return err
			}
			ReportIO("git rev-parse")
			_, err := tx.Reader().Events(0)
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the traced write failed: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("the traced write did not commit; it waited on the blocked trace sink")
	}
	if v, err := s.Meta("traced"); err != nil || v == nil || *v != "yes" {
		t.Fatalf("the traced write's row reads %v, %v; want yes", v, err)
	}
}

// A competing control write from another handle completes once the traced write commits, and
// does not wait on the blocked sink: the traced write holds the lock, reports, and then waits
// for the test, so the control write must queue behind the lock until that commit.
func TestAControlWriteCompletesAroundATracedWriteWithABlockedSink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	blockedTraceFixture(t)
	s := openTraceStore(t, path)
	control := openTraceStore(t, path)
	held, proceed := make(chan struct{}), make(chan struct{})
	traced := make(chan error, 1)
	go func() {
		traced <- s.WriteTx(context.Background(), func(tx *Tx) error {
			if err := insertMeta(tx, "held"); err != nil {
				return err
			}
			ReportIO("git update-ref")
			close(held)
			<-proceed
			_, err := tx.Reader().Events(0)
			return err
		})
	}()
	<-held
	controlDone := make(chan error, 1)
	go func() {
		controlDone <- control.WriteTx(context.Background(), func(tx *Tx) error { return insertMeta(tx, "control") })
	}()
	close(proceed)
	if err := <-traced; err != nil {
		t.Fatalf("the traced write failed: %v", err)
	}
	select {
	case err := <-controlDone:
		if err != nil {
			t.Fatalf("the control write failed: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("the control write never completed; the blocked trace sink held the store")
	}
	for _, key := range []string{"held", "control"} {
		if v, err := s.Meta(key); err != nil || v == nil || *v != "yes" {
			t.Fatalf("row %q reads %v, %v; want yes", key, v, err)
		}
	}
}

// A traced write that fails after ReportIO rolls back whole: the diagnostic does not commit a
// partial write, and the guard is released.
func TestATracedWriteThatFailsAfterReportIORollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	blockedTraceFixture(t)
	s := openTraceStore(t, path)
	boom := errors.New("refused")
	err := s.WriteTx(context.Background(), func(tx *Tx) error {
		if err := insertMeta(tx, "rolled"); err != nil {
			return err
		}
		ReportIO("git status")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("the traced write returned %v, want the refusal", err)
	}
	if v, err := s.Meta("rolled"); err != nil || v != nil {
		t.Fatalf("a rolled-back traced write left row %v, %v", v, err)
	}
	if OpenWriteTransactions() != 0 {
		t.Fatal("a rolled-back traced write left a write transaction open")
	}
}
