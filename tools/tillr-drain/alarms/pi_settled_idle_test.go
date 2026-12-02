package alarms

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPiSettledIdleAlarm(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	piID := "pi"
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	detail := "pi exit defect on run-1 (pi-build): ended at agent_settled; pi did not exit after its session settled"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       PiSettledIdleKind,
			ObjectType: "backend",
			ObjectID:   &piID,
			Payload:    []byte(`{"run_id":"run-1","detail":"` + detail + `"}`),
			At:         now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var active []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		active, err = Read(r, now, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].Kind != PiSettledIdle || active[0].Backend != "pi" {
		t.Fatalf("alarms = %+v, want one %s (pi)", active, PiSettledIdle)
	}
	rendered := active[0].String()
	for _, want := range []string{PiSettledIdle, "run-1", "agent_settled", "pi run exits cleanly"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("alarm %q missing %q", rendered, want)
		}
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       PiSettledIdleClearedKind,
			ObjectType: "backend",
			ObjectID:   &piID,
			Payload:    []byte(`{}`),
			At:         now.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		active, err = Read(r, now.Add(time.Minute), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("expected %s alarm to clear, got %+v", PiSettledIdle, active)
	}
}
