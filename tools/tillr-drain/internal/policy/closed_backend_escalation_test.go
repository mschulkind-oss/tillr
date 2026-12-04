package policy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSelfRepairReachability(t *testing.T) {
	p := &Policy{
		Backends: map[string]Backend{
			"pi":        {Adapter: "pi"},
			"pi-build":  {Adapter: "pi"},
			"pi-scout":  {Adapter: "pi"},
			"pi-tricky": {Adapter: "pi"},
		},
		Seats: map[string]string{
			item.SeatTriage: "pi-scout",
			"plan":          "pi",
			item.SeatBuild:  "pi-build",
			item.SeatReview: "pi",
			"verify":        "pi",
			"tricky":        "pi-tricky",
		},
	}

	if got := SelfRepairBlockedSeats(p, "pi-tricky", nil); len(got) != 0 {
		t.Fatalf("pi-tricky closed should leave self-repair reachable, got blocked=%v", got)
	}
	if got := SelfRepairBlockedSeats(p, "pi", nil); !slices.Equal(got, []string{"plan", item.SeatReview, "verify"}) {
		t.Fatalf("pi closed blocked=%v, want [plan review verify]", got)
	}
	if got := SelfRepairBlockedSeats(p, "pi-build", nil); !slices.Equal(got, []string{item.SeatBuild}) {
		t.Fatalf("pi-build closed blocked=%v, want [build]", got)
	}
	if got := SelfRepairBlockedSeats(p, "pi-scout", nil); !slices.Equal(got, []string{item.SeatTriage}) {
		t.Fatalf("pi-scout closed blocked=%v, want [triage]", got)
	}
}

func TestFailedProbeEscalationPacket(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	runID := "run-item-1-a1"
	backend := "pi"
	exit1 := 1
	finishPayload, _ := json.Marshal(map[string]any{
		"run_id":     runID,
		"item_id":    "item-1",
		"backend":    backend,
		"state":      "exited",
		"end_cause":  "normal-exit",
		"exit_code":  exit1,
		"started_at": now.Add(-time.Minute).Format(time.RFC3339),
	})
	probePayload, _ := json.Marshal(BackendProbePayload{
		Success:           false,
		Actor:             ProbeActorDrain,
		Trigger:           ProbeTriggerClosingOutcome,
		ClosingOutcomeSeq: 1,
		ClosingRunID:      runID,
		InputsDigest:      "digest-abc",
		Route:             "anthropic/claude",
		ExitCode:          1,
		DurationMS:        420,
		Summary:           "probe failed: exit 1",
		EvidencePath:      "/tmp/evidence/probe.log",
	})

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{Kind: run.FinishKind, ObjectType: "run", ObjectID: &runID, At: now, Payload: finishPayload}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO backend_outcomes (terminal_seq, class, closes) VALUES (1, 'infrastructure', 1)`); err != nil {
			return err
		}
		outcomePayload, _ := json.Marshal(map[string]any{
			"terminal_seq": 1,
			"class":        "infrastructure",
			"closes":       true,
			"cause":        "socket reset",
		})
		if _, err := tx.Append(event.Event{Kind: BackendOutcomeKind, ObjectType: "run", ObjectID: &backend, At: now, Payload: outcomePayload}); err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: BackendProbeKind, ObjectType: "run", ObjectID: &backend, At: now.Add(time.Second), Payload: probePayload}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, kind, state, updated_at) VALUES ('item-1', 'Held work', 'work', 'in-progress', ?)`, now.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO dispatches (item_id, lane_id, run_id, seat, action, reason, deferred_by, dispatched_at) VALUES ('item-1', 'lane-1', ?, 'review', 'hold', 'backend-closed', ?, ?)`, runID, backend, now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	p := &Policy{
		Backends: map[string]Backend{
			"pi":       {Adapter: "pi"},
			"pi-build": {Adapter: "pi"},
			"pi-scout": {Adapter: "pi"},
		},
		Seats: map[string]string{
			item.SeatTriage: "pi-scout",
			"plan":          "pi",
			item.SeatBuild:  "pi-build",
			item.SeatReview: "pi",
			"verify":        "pi",
		},
	}

	var plan ClosedBackendAlertPlan
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var pErr error
		plan, pErr = PrepareClosedBackendAlert(ctx, rd, p, backend, "alert-1", "item-repair-1", nil, now.Add(2*time.Second))
		return pErr
	}); err != nil {
		t.Fatal(err)
	}
	if plan.WaitingBackoff {
		t.Fatal("non-transient probe failure should not wait on backoff")
	}
	if !slices.Equal(plan.BlockedRepairSeats, []string{"plan", item.SeatReview, "verify"}) {
		t.Fatalf("blocked seats=%v, want [plan review verify]", plan.BlockedRepairSeats)
	}
	formatted := plan.Packet.Format()
	for _, want := range []string{
		"closed_backend=pi",
		"route=anthropic/claude",
		"affected_seats=[plan, review, verify]",
		"held_items=[item-1]",
		"closing_run_id=run-item-1-a1",
		"closing_cause=socket reset",
		"probe_trigger=closing-outcome",
		"probe_digest=digest-abc",
		"probe_exit_code=1",
		"probe_duration_ms=420",
		"probe_summary=probe failed: exit 1",
		"probe_evidence_path=/tmp/evidence/probe.log",
		"linked_item_id=item-repair-1",
		"blocked_repair_seats=[plan, review, verify]",
		"action_needed=",
	} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("formatted packet missing %q in:\n%s", want, formatted)
		}
	}
}
