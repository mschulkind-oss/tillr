package dutysched

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEvaluateDutyWithoutResponderDoesNotDeliver(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	calls := 0
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	out, err := Evaluate(context.Background(), s, Input{Definition: Definition{Responsibility: "watch-alerts", Cadence: time.Minute}, Facts: []Fact{{Subject: "watch-1", ActionableAt: now.Add(-time.Hour)}}, Now: now}, func(context.Context, Output) error { calls++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || !out.Payload.Unattended {
		t.Fatalf("delivery calls=%d output=%+v", calls, out)
	}
}

func TestEvaluateDutyRecordsAndDeliversOnce(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	in := Input{Definition: Definition{Responsibility: "drain-health", Responder: "whale", Cadence: 2 * time.Minute}, Facts: []Fact{{Subject: "stalled", ActionableAt: now.Add(-3 * time.Minute)}}, ResponderAttached: true, Now: now}
	calls := 0
	out, err := Evaluate(context.Background(), s, in, func(_ context.Context, got Output) error {
		if got.Decision != Nudge {
			t.Fatalf("delivered %s", got.Decision)
		}
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("delivery calls=%d", calls)
	}
	if _, err := Evaluate(context.Background(), s, in, func(context.Context, Output) error { calls++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("identical replay coalescing calls=%d, want 1", calls)
	}
	var decisions, deliveries int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, EventDutyDecided).Scan(&decisions); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, EventDutyDelivered).Scan(&deliveries)
	}); err != nil {
		t.Fatal(err)
	}
	if out.Decision != Nudge || decisions != 2 || deliveries != 1 {
		t.Fatalf("decision=%+v events=%d/%d", out, decisions, deliveries)
	}
}
