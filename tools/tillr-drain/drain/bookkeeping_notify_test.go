package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/notify"
)

// assertBookkeepingWriteSilent runs write against a live relay and fails if the
// write publishes a queue.changed wake hint to subscribers.
func assertBookkeepingWriteSilent(t *testing.T, storePath string, write func(context.Context) error) {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", socketRuntimeDir(t))
	startInProcessRelay(t, storePath)

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	sub, err := notify.Subscribe(ctx, storePath, notify.TopicQueueChanged)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	if err := write(ctx); err != nil {
		t.Fatalf("write: %v", err)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer waitCancel()
	frame, err := sub.Next(waitCtx)
	if err == nil {
		t.Fatalf("bookkeeping write published %s frame %+v, want none", frame.Topic, frame)
	}
}

func TestRecordSettlementSpendDoesNotWakeQueue(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	assertBookkeepingWriteSilent(t, f.storePath, func(ctx context.Context) error {
		return storelog.RecordSettlementSpend(ctx, f.storePath, "session-spend", "pass-spend", "", run.Record{RunID: "run-spend"})
	})
}

func TestEndSessionDoesNotWakeQueue(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.sessionID = "session-end"
	l.sessionInitialized = true
	assertBookkeepingWriteSilent(t, f.storePath, func(context.Context) error {
		l.endSession()
		return nil
	})
}
