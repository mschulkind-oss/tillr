package alarms

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSideDutyAlarms(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	appendEv := func(kind, duty string, at time.Time, detail string) {
		t.Helper()
		payload := []byte("{}")
		if detail != "" {
			b, err := json.Marshal(map[string]any{"duty": duty, "detail": detail})
			if err != nil {
				t.Fatal(err)
			}
			payload = b
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, ?, 'duty', ?, ?)`,
				at.UnixMilli(), kind, duty, string(payload),
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendEv(SideDutyFailedKind, "gate-spans", t0, "gate spans absent for run r1")
	appendEv(runSideDutyFailedKind, "spend-extract", t0.Add(time.Second), "extractor exited 4")

	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(2*time.Second), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 2 {
		t.Fatalf("active alarms = %d, want 2: %+v", len(active), active)
	}

	// Clearing one duty leaves the other active.
	appendEv(SideDutyClearedKind, "gate-spans", t0.Add(3*time.Second), "")
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(4*time.Second), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].Kind != SideDutyFailed || active[0].Backend != "spend-extract" {
		t.Fatalf("active alarms after clear = %+v, want only spend-extract", active)
	}

	// Clearing the run-scoped duty clears it too.
	appendEv(runSideDutyClearedKind, "spend-extract", t0.Add(5*time.Second), "")
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = Read(r, t0.Add(6*time.Second), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("active alarms after clearing all = %+v, want none", active)
	}
}

func TestReadSideDutyFallbacks(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	rec := sideDutyFallbackRecord{
		Duty:   "roll-failure-record",
		Commit: "abcdef1234567890",
		Step:   "test",
		Detail: "go test failed",
		Error:  "database is locked",
		Ts:     time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC).UnixMilli(),
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollSideDutyFallbackPath(storePath), body, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSideDutyFallbacks(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Kind != SideDutyFailed || got[0].Backend != "roll-failure-record" {
		t.Fatalf("ReadSideDutyFallbacks = %+v, want roll-failure-record alarm", got)
	}
	if err := ClearRollSideDutyFallback(storePath); err != nil {
		t.Fatal(err)
	}
	got, err = ReadSideDutyFallbacks(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ReadSideDutyFallbacks after clear = %+v, want none", got)
	}
}
