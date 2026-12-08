package storelog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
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

// RecordSlotIdle records a drain.slot-idle or drain.slot-idle-cleared transition event
// when the state changes from the latest slot-idle event in the store.
func RecordSlotIdle(ctx context.Context, storePath, sessionID string, initialized bool, opts []store.OpenOption, idle bool, fact SlotIdleFact, at time.Time) (bool, error) {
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
	s, err := store.Open(ctx, storePath, !initialized, opts...)
	if err != nil {
		return false, err
	}
	defer s.Close()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var wrote bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var lastKind string
		err := tx.QueryRow(`SELECT kind FROM events WHERE kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, SlotIdleKind, SlotIdleClearedKind).Scan(&lastKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		currentlyIdle := lastKind == SlotIdleKind
		if idle == currentlyIdle {
			return nil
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
			return err
		}
		tx.SuppressNotify()
		if _, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: "session",
			ObjectID:   &id,
			Payload:    body,
			At:         at.UTC(),
		}); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	return wrote, err
}
