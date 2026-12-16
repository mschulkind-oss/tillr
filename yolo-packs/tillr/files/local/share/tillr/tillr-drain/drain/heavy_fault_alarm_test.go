package drain

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestHeavyFaultAlarm_ReadsRecordedWriterPayloads drives the real heavy-fault
// and heavy-progress writers into a store and checks the heavy-fault alarm reads
// their payloads and clears only on phase=ended with a green or red outcome.
func TestHeavyFaultAlarm_ReadsRecordedWriterPayloads(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const tip = "0123456789abcdef0123456789abcdef01234567"
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	if err := storelog.RecordHeavyFault(ctx, path, tip, errors.New("supervisor exited 1"), at); err != nil {
		t.Fatal(err)
	}
	heavyAlarm := func() (alarms.Alarm, bool) {
		t.Helper()
		var list []alarms.Alarm
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			list, err = alarms.Read(r, at, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.Kind == alarms.HeavyFault {
				return a, true
			}
		}
		return alarms.Alarm{}, false
	}
	appendProgress := func(fact heavyrun.HeavyProgressFact) {
		t.Helper()
		raw, err := json.Marshal(fact)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			id := tip
			_, err := tx.Append(event.Event{Kind: heavyrun.HeavyProgressKind, ObjectType: "trunk", ObjectID: &id, At: at, Payload: raw})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	fault, ok := heavyAlarm()
	if !ok {
		t.Fatal("heavy-fault alarm missing after RecordHeavyFault")
	}
	if !strings.Contains(fault.Cause, tip[:12]) || !strings.Contains(fault.Cause, "supervisor exited 1") {
		t.Errorf("heavy-fault cause = %q, want tip %s and the recorded detail", fault.Cause, tip[:12])
	}

	appendProgress(heavyrun.HeavyProgressFact{TipSHA: tip, Phase: "progress", Outcome: "green"})
	if _, ok := heavyAlarm(); !ok {
		t.Fatal("heavy-fault alarm cleared by phase=progress, want it raised")
	}
	appendProgress(heavyrun.HeavyProgressFact{TipSHA: tip, Phase: "ended", Outcome: "cancelled"})
	if _, ok := heavyAlarm(); !ok {
		t.Fatal("heavy-fault alarm cleared by phase=ended outcome=cancelled, want it raised")
	}
	appendProgress(heavyrun.HeavyProgressFact{TipSHA: tip, Phase: "ended", Outcome: "red"})
	if _, ok := heavyAlarm(); ok {
		t.Fatal("heavy-fault alarm not cleared by phase=ended outcome=red")
	}
}
