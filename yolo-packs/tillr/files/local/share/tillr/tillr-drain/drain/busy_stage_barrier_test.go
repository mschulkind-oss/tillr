package drain

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPendingRestartAdmittedDuringBusyStageRetry: while staging waits between busy-store
// retries, the restart barrier is free, so a pending restart can take it. A second
// connection holds the write lock until the barrier is observed free; the retry that
// follows must then commit.
func TestPendingRestartAdmittedDuringBusyStageRetry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	work := scratchUnderDurable(t)
	s, err := store.InitFixture(ctx, filepath.Join(work, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	holderDB, err := sql.Open("sqlite", "file:"+s.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer holderDB.Close()
	holder, err := holderDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_, _ = holder.ExecContext(ctx, `ROLLBACK`)
			_ = holder.Close()
		}
	}
	defer release()

	binPath := filepath.Join(work, "tillr-drain.bin")
	if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A short lock wait makes each busy attempt refuse in milliseconds, not the default 30s.
	l := &Loop{sessionOptions: []store.OpenOption{store.WithBusyTimeout(50 * time.Millisecond)}, cfg: LoopConfig{
		Root:     work,
		Store:    s.Path(),
		LaneRoot: work,
		Now:      time.Now,
		Report:   io.Discard,
		Restart:  fixtureRestartConfig(t, binPath, nil, nil),
	}}
	d := Decision{ItemID: "item-busy", LaneID: "lane-a", RunRequest: &run.Request{RunID: "run-busy", ItemID: "item-busy"}}

	type outcome struct {
		committed bool
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		committed, err := l.recordDispatchStaged(ctx, d, "base", "request.json", time.Now())
		done <- outcome{committed, err}
	}()
	sawHeld := false
	for {
		select {
		case out := <-done:
			if !released {
				t.Fatalf("staging returned (committed=%v, err=%v) without a barrier-free busy retry window", out.committed, out.err)
			}
			if out.err != nil {
				t.Fatalf("staging retry after the busy store was released = (committed=%v, err=%v), want no error", out.committed, out.err)
			}
			return
		case <-time.After(time.Millisecond):
			if barrierFree(l) {
				// Free only after the first attempt took the barrier: that is the busy wait
				// between attempts. Release the holder so the next attempt can commit.
				if sawHeld {
					release()
				}
			} else {
				sawHeld = true
			}
		case <-ctx.Done():
			t.Fatalf("staging never reached a barrier-free busy retry window: %v", ctx.Err())
		}
	}
}
