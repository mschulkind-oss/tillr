package storelog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// PerfPressureBreachKind records sustained flight-recorder perf pressure.
	PerfPressureBreachKind = "perf.pressure.breach"
	// PerfPressureClearedKind records that sustained perf pressure cleared.
	PerfPressureClearedKind = "perf.pressure.cleared"
)

func init() {
	for _, kind := range []string{PerfPressureBreachKind, PerfPressureClearedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// RecordPerfPressure appends a perf.pressure.breach or perf.pressure.cleared event
// to state.db for the flight recorder.
func RecordPerfPressure(ctx context.Context, storePath string, breach *pprofsock.PressureBreach, at time.Time) error {
	if storePath == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	kind := PerfPressureClearedKind
	payload := []byte("{}")
	if breach != nil {
		kind = PerfPressureBreachKind
		body, err := json.Marshal(breach)
		if err != nil {
			return err
		}
		payload = body
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	id := "flight-recorder"
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: "drain",
			ObjectID:   &id,
			At:         at.UTC(),
			Payload:    payload,
		})
		return err
	})
}
