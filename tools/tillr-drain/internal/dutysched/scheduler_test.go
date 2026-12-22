package dutysched

import (
	"context"
	"errors"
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

func TestEvaluateDutyRetriesFailedAndSuppressedDelivery(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	in := Input{Definition: Definition{Responsibility: "drain-health", Responder: "operator-session", Cadence: time.Minute},
		Facts: []Fact{{Subject: "blocked-fixer", ActionableAt: now.Add(-time.Hour)}}, Now: now, ResponderAttached: true}
	if _, err := Evaluate(ctx, s, in, nil); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("handoff unavailable")
	if _, err := Evaluate(ctx, s, in, func(context.Context, Output) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("suppressed pass silenced delivery, error = %v", err)
	}
	var quietUntil int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT quiet_until FROM whale_duties WHERE responsibility=?`, in.Definition.Responsibility).Scan(&quietUntil)
	}); err != nil || quietUntil != 0 {
		t.Fatalf("failed or suppressed delivery advanced quiet_until to %d (err=%v)", quietUntil, err)
	}
	calls := 0
	deliver := func(context.Context, Output) error { calls++; return nil }
	if _, err := Evaluate(ctx, s, in, deliver); err != nil || calls != 1 {
		t.Fatalf("failed handoff did not stay outstanding: calls=%d err=%v", calls, err)
	}
	in.Now = now.Add(time.Hour)
	in.AcknowledgedAt = now.Add(time.Minute)
	in.Facts = append(in.Facts, Fact{Subject: "new-ticket", ActionableAt: now.Add(time.Second)})
	in.ResponderAttached = false
	if _, err := Evaluate(ctx, s, in, deliver); err != nil {
		t.Fatal(err)
	}
	in.ResponderAttached = true
	if out, err := Evaluate(ctx, s, in, deliver); err != nil || calls != 1 || out.Decision != Escalate {
		t.Fatalf("unchanged escalation flooded or cleared: calls=%d output=%+v err=%v", calls, out, err)
	}
}

func TestRecordProgressOnlyResetsItsOwnSubject(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	in := Input{Definition: Definition{Responsibility: "drain-health", Responder: "operator-session", Cadence: time.Minute},
		Facts: []Fact{{Subject: "blocked-fixer", ActionableAt: now.Add(-time.Hour)}}, Now: now, ResponderAttached: true}
	record := func(subject string, advances bool) {
		t.Helper()
		if err := RecordProgress(ctx, s, in.Definition.Responsibility, subject, now, advances); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want Decision) {
		t.Helper()
		if out, err := Evaluate(ctx, s, in, nil); err != nil || out.Decision != want {
			t.Fatalf("decision=%+v want=%s err=%v", out, want, err)
		}
	}
	record("blocked-fixer", false)
	check(Escalate)
	record("another-fixer", true)
	in.LastProgress = now // Legacy responsibility-wide read of the other fixer's progress.
	check(Escalate)
	record("blocked-fixer", true)
	record("blocked-fixer", true)
	check(Observe)
	var facts int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM whale_duty_progress`).Scan(&facts)
	}); err != nil || facts != 2 {
		t.Fatalf("want one recorded advance per subject, got %d facts, error=%v", facts, err)
	}
}
