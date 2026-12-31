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
	SessionID     string   `json:"session_id,omitempty"`
	FreeSlots     int      `json:"free_slots"`
	ActiveSlots   int      `json:"active_slots"`
	ActiveWorkers int      `json:"active_workers"`
	MinLanes      int      `json:"min_lanes"`
	SlotLimit     int      `json:"slot_limit"`
	ReadyCount    int      `json:"ready_count"`
	ReadyItems    []string `json:"ready_items,omitempty"`
	Reasons       []string `json:"reasons,omitempty"`
	WaitingOnDisk bool     `json:"waiting_on_disk,omitempty"`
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
	last, err := latestSlotIdle(ctx, storePath)
	if err != nil {
		return false, err
	}
	currentlyIdle := last.Kind == SlotIdleKind
	if idle && currentlyIdle {
		var previous SlotIdleFact
		if err := json.Unmarshal(last.Payload, &previous); err != nil {
			return false, err
		}
		if previous.WaitingOnDisk == fact.WaitingOnDisk &&
			previous.MinLanes == fact.MinLanes &&
			(previous.ActiveWorkers < previous.MinLanes) == (fact.ActiveWorkers < fact.MinLanes) {
			return false, nil
		}
	} else if idle == currentlyIdle {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	appendFact := func(kind string, payload any) error {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
			TS:         at.UTC().UnixMilli(),
			Kind:       kind,
			ObjectType: "session",
			ObjectID:   id,
			SubjectKey: id,
			Payload:    body,
		})
		return err
	}
	if currentlyIdle {
		if err := appendFact(SlotIdleClearedKind, SlotIdleClearedFact{
			SessionID:   fact.SessionID,
			FreeSlots:   fact.FreeSlots,
			ActiveSlots: fact.ActiveSlots,
			SlotLimit:   fact.SlotLimit,
		}); err != nil {
			return false, err
		}
	}
	if idle {
		if err := appendFact(SlotIdleKind, fact); err != nil {
			return false, err
		}
	}
	return true, nil
}

// latestSlotIdle returns the newest idle transition, or a zero sample if none exists.
func latestSlotIdle(ctx context.Context, storePath string) (telemetrydb.Sample, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return telemetrydb.Sample{}, err
	}
	defer r.Close()
	var last telemetrydb.Sample
	for _, kind := range []string{SlotIdleKind, SlotIdleClearedKind} {
		sample, ok, err := r.Latest(ctx, kind)
		if err != nil {
			return telemetrydb.Sample{}, err
		}
		if ok && sample.Seq > last.Seq {
			last = sample
		}
	}
	return last, nil
}
