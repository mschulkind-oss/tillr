package storelog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// StoreBusyKind records that a drain write was refused as SQLITE_BUSY and the
// loop went on without it, appended on the next successful write.
const StoreBusyKind = "drain.store-busy"

func init() {
	if err := event.Register(StoreBusyKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// StoreBusyFact is the payload of a StoreBusyKind event.
type StoreBusyFact struct {
	Operation string `json:"operation"`
	WaitedMS  int64  `json:"waited_ms"`
	SessionID string `json:"session_id,omitempty"`
	At        string `json:"at"`
}

// AppendBusyTelemetry records pending busy facts as drain.store-busy samples in
// telemetry.db beside storePath. Callers run it only after the state.db write that
// flushed the queue has committed, so no telemetry write nests inside a state.db
// transaction.
func AppendBusyTelemetry(ctx context.Context, storePath string, sessionID string, pending []StoreBusyFact, fallbackAt time.Time) error {
	if sessionID == "" {
		sessionID = "loop"
	}
	for _, fact := range pending {
		raw, err := json.Marshal(fact)
		if err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, fact.At)
		if err != nil {
			at = fallbackAt.UTC()
		}
		if _, err := telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
			TS:         at.UnixMilli(),
			Kind:       StoreBusyKind,
			ObjectType: "session",
			ObjectID:   sessionID,
			SubjectKey: sessionID,
			Payload:    raw,
		}); err != nil {
			return err
		}
	}
	return nil
}

// WriteTxWithBusyFacts runs fn inside a store write transaction. Pending busy facts
// are recorded in telemetry.db only after that transaction commits, and restored when
// the transaction fails. Telemetry is best-effort: a failed telemetry append is reported
// through report (when non-nil) and drops the facts rather than retrying them into the write path.
func WriteTxWithBusyFacts(
	ctx context.Context,
	s *store.Store,
	takePending func() []StoreBusyFact,
	restorePending func([]StoreBusyFact),
	sessionID func() string,
	now func() time.Time,
	report func(format string, args ...any),
	fn func(*store.Tx) error,
) error {
	var pending []StoreBusyFact
	if takePending != nil {
		pending = takePending()
	}
	err := s.WriteTx(ctx, fn)
	if err != nil {
		if len(pending) > 0 && restorePending != nil {
			restorePending(pending)
		}
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	id := ""
	if sessionID != nil {
		id = sessionID()
	}
	fallback := time.Now().UTC()
	if now != nil {
		fallback = now().UTC()
	}
	// The write has committed; a caller that cancels ctx right after must not drop its facts.
	// A failed telemetry append is reported and the facts are dropped; the write stays successful.
	if err := AppendBusyTelemetry(context.WithoutCancel(ctx), s.Path(), id, pending, fallback); err != nil && report != nil {
		report("loop: busy-write telemetry was not recorded: %v\n", err)
	}
	return nil
}
