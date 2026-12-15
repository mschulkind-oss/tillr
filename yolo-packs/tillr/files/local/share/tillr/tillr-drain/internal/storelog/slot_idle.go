package storelog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
)

const (
	// SlotIdleKind records that a worker slot is free while at least one ready item waits.
	SlotIdleKind = "drain.slot-idle"
	// SlotIdleClearedKind records that the slot-idle-with-ready-work condition cleared.
	SlotIdleClearedKind = "drain.slot-idle-cleared"
)

func init() {
	for _, kind := range []string{SlotIdleKind, SlotIdleClearedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// SlotIdleFact is the payload of a drain.slot-idle event.
type SlotIdleFact struct {
	SessionID   string   `json:"session_id,omitempty"`
	FreeSlots   int      `json:"free_slots"`
	ActiveSlots int      `json:"active_slots"`
	SlotLimit   int      `json:"slot_limit"`
	ReadyItems  []string `json:"ready_items,omitempty"`
	Reasons     []string `json:"reasons,omitempty"`
}

// SlotIdleClearedFact is the payload of a drain.slot-idle-cleared event.
type SlotIdleClearedFact struct {
	SessionID   string `json:"session_id,omitempty"`
	FreeSlots   int    `json:"free_slots"`
	ActiveSlots int    `json:"active_slots"`
	SlotLimit   int    `json:"slot_limit"`
}

// RecordSlotIdle records a drain.slot-idle or drain.slot-idle-cleared transition sample
// in telemetry.db when the state changes from the latest slot-idle sample. It never
// writes state.db, so it takes no state.db write lock. The loop is the only writer of
// these kinds, so the read-then-append transition check needs no cross-process lock.
func RecordSlotIdle(ctx context.Context, storePath, sessionID string, idle bool, fact SlotIdleFact, at time.Time) (bool, error) {
	if storePath == "" {
		return false, nil
	}
	id := sessionID
	if id == "" {
		id = "loop"
	}
	if fact.SessionID == "" {
		fact.SessionID = id
	}
	lastKind, err := latestSlotIdleKind(ctx, storePath)
	if err != nil {
		return false, err
	}
	currentlyIdle := lastKind == SlotIdleKind
	if idle == currentlyIdle {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var (
		kind string
		body []byte
	)
	if idle {
		kind = SlotIdleKind
		body, err = json.Marshal(fact)
	} else {
		kind = SlotIdleClearedKind
		body, err = json.Marshal(SlotIdleClearedFact{
			SessionID:   fact.SessionID,
			FreeSlots:   fact.FreeSlots,
			ActiveSlots: fact.ActiveSlots,
			SlotLimit:   fact.SlotLimit,
		})
	}
	if err != nil {
		return false, err
	}
	if _, err := telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
		TS:         at.UTC().UnixMilli(),
		Kind:       kind,
		ObjectType: "session",
		ObjectID:   id,
		SubjectKey: id,
		Payload:    body,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// latestSlotIdleKind returns the kind of the newest slot-idle or slot-idle-cleared
// sample, or "" when neither exists. A missing telemetry.db has no prior sample.
func latestSlotIdleKind(ctx context.Context, storePath string) (string, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return "", err
	}
	defer r.Close()
	var (
		lastKind string
		lastSeq  int64 = -1
	)
	for _, kind := range []string{SlotIdleKind, SlotIdleClearedKind} {
		sample, ok, err := r.Latest(ctx, kind)
		if err != nil {
			return "", err
		}
		if ok && sample.Seq > lastSeq {
			lastKind, lastSeq = kind, sample.Seq
		}
	}
	return lastKind, nil
}
