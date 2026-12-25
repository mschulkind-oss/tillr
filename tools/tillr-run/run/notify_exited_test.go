package run_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

// notifyRuntimeDir returns a short directory for a case's notify socket and
// sets TILLR_NOTIFY_DIR to it. A Unix socket path holds at most 108 bytes on
// Linux, so it nests under the inherited TILLR_NOTIFY_DIR when that is short,
// else under os.TempDir() when that is short, else under /tmp.
func notifyRuntimeDir(t *testing.T) string {
	t.Helper()
	var candidates []string
	if base := os.Getenv("TILLR_NOTIFY_DIR"); base != "" {
		candidates = append(candidates, base)
	}
	candidates = append(candidates, os.TempDir(), "/tmp", "/var/tmp")
	var lastErr error
	for _, base := range candidates {
		if base == "" || len(base) > 40 {
			continue
		}
		if err := os.MkdirAll(base, 0o700); err != nil {
			lastErr = err
			continue
		}
		dir, err := os.MkdirTemp(base, "tn-*")
		if err != nil {
			lastErr = err
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		t.Setenv("TILLR_NOTIFY_DIR", dir)
		return dir
	}
	t.Fatalf("no writable short notify runtime dir: %v", lastErr)
	return ""
}

// exitedHangGuard bounds every wait in TestExecutePublishesRunExitedAfterCommit. It
// is a deadlock guard, not a timing budget: a slow relay or a lost hint under
// CPU contention never fails the test on elapsed time alone.
const exitedHangGuard = 5 * time.Minute

// markerTopic is private to this test. Each attempt publishes one marker frame
// after its run.Exec returns, so a relay that enqueues frames in order shows
// the attempt's run.exited hint was lost when the marker arrives first.
const markerTopic = "test.run-exited-marker"

func TestExecutePublishesRunExitedAfterCommit(t *testing.T) {
	notifyRuntimeDir(t)

	root := t.TempDir()
	db := filepath.Join(root, "state.db")
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), exitedHangGuard)
	defer cancel()

	ready := make(chan string, 1)
	relayCtx, relayCancel := context.WithCancel(context.Background())
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- notify.Serve(relayCtx, notify.ServeConfig{
			StorePath: db,
			IdleExit:  exitedHangGuard,
			Ready:     ready,
		})
	}()
	t.Cleanup(func() {
		relayCancel()
		<-relayDone
	})

	select {
	case <-ready:
	case err := <-relayDone:
		relayDone <- err // hand the result back so the cleanup can still receive it
		t.Fatalf("relay exited before listening: %v", err)
	case <-ctx.Done():
		t.Fatalf("relay did not start within %s: %v", exitedHangGuard, ctx.Err())
	}

	var sub *notify.Subscription
	for {
		// The relay's handshake limit can close a connection under load, so a
		// failed subscribe is retried until exitedHangGuard ends.
		sub, err = notify.Subscribe(ctx, db, notify.TopicRunExited, markerTopic)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("subscribing to relay: %v (last error: %v)", ctx.Err(), err)
		}
		retryPause(ctx)
	}
	defer func() { _ = sub.Close() }()

	for attempt := 1; ; attempt++ {
		runID := fmt.Sprintf("run-notify-exited-%d", attempt)
		req := run.Request{
			RunID:      runID,
			ItemID:     "item-notify-1",
			LaneID:     fmt.Sprintf("lane-%d", attempt),
			Backend:    "fixture",
			Command:    []string{"/bin/sh", "-c", "exit 0"},
			WorkingDir: ".",
			TimeoutMS:  10_000,
		}

		env, err := run.Exec(ctx, s, req, run.ExecOptions{
			LaneRoot: filepath.Join(root, "lanes"),
			Now:      time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("run.Exec: %v", err)
		}
		gotRec := recordOf(t, env)
		if gotRec.State != run.StateExited || gotRec.ExitCode == nil || *gotRec.ExitCode != 0 {
			t.Fatalf("unexpected run record: %+v", gotRec)
		}

		// The marker is acknowledged by the relay before PublishContext returns,
		// so it is queued behind any run.exited hint the relay has already accepted.
		marker := notify.Frame{Topic: markerTopic, ItemID: req.ItemID, RunID: runID}
		if err := publishUntilAcked(ctx, db, marker); err != nil {
			t.Fatalf("publishing marker for %s: %v", runID, err)
		}

		frame, lost, err := awaitRunExited(ctx, sub, runID)
		if err != nil {
			t.Fatalf("waiting for %s frame: %v", notify.TopicRunExited, err)
		}
		if lost {
			// The hint was not delivered in time. Frames for this run are ignored
			// from now on, so start another attempt with a new run.
			t.Logf("run.exited hint for %s was not delivered; retrying as attempt %d", runID, attempt+1)
			continue
		}

		if frame.Topic != notify.TopicRunExited {
			t.Fatalf("frame topic = %q, want %q", frame.Topic, notify.TopicRunExited)
		}
		if frame.RunID != req.RunID || frame.ItemID != req.ItemID {
			t.Fatalf("frame ids = (item=%q, run=%q), want (item=%q, run=%q)", frame.ItemID, frame.RunID, req.ItemID, req.RunID)
		}
		if frame.Seq == 0 || frame.Seq != gotRec.EventSeq {
			t.Fatalf("frame seq = %d, want terminal event seq %d", frame.Seq, gotRec.EventSeq)
		}

		// Verify post-commit visibility: when run.exited arrives, the terminal runs
		// row and run.finish event are already committed and readable in SQLite.
		rs, err := store.OpenRead(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rs.Close() }()
		rec, found := storedRun(t, rs, req.RunID)
		if !found {
			t.Fatalf("terminal run %q not visible in store after %s", req.RunID, notify.TopicRunExited)
		}
		if rec.State != run.StateExited || rec.FinishedAt == "" {
			t.Fatalf("stored run state = %q finished_at = %q, want exited with finished_at", rec.State, rec.FinishedAt)
		}
		if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
			var kind string
			if err := r.QueryRow(`SELECT kind FROM events WHERE seq = ?`, frame.Seq).Scan(&kind); err != nil {
				return err
			}
			if kind != run.FinishKind {
				t.Fatalf("event at seq %d has kind %q, want %q", frame.Seq, kind, run.FinishKind)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
}

// publishUntilAcked publishes f with notify.PublishContext and retries a failed
// attempt until ctx ends. A relay under load can close either connection.
func publishUntilAcked(ctx context.Context, db string, f notify.Frame) error {
	for {
		err := notify.PublishContext(ctx, db, f)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), err)
		}
		retryPause(ctx)
	}
}

// retryPause yields briefly before a failed subscribe or publish is retried, so
// a relay that is gone for good does not spin the loop until exitedHangGuard.
func retryPause(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Millisecond):
	}
}

// awaitRunExited reads frames until it sees the run.exited frame for runID, or
// the marker for runID, which proves the run.exited hint was not delivered in
// time. Frames for other runs are ignored.
func awaitRunExited(ctx context.Context, sub *notify.Subscription, runID string) (notify.Frame, bool, error) {
	for {
		f, err := sub.Next(ctx)
		if err != nil {
			return notify.Frame{}, false, err
		}
		if f.RunID != runID {
			continue
		}
		switch f.Topic {
		case notify.TopicRunExited:
			return f, false, nil
		case markerTopic:
			return notify.Frame{}, true, nil
		}
	}
}
