package readystephold_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	s.Close()
	return ctx, storePath
}

func readAllRows(t *testing.T, ctx context.Context, storePath string) map[string]readystephold.Row {
	t.Helper()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()
	out := map[string]readystephold.Row{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id FROM ready_step_holds`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row readystephold.Row
			if err := rows.Scan(&row.ItemID, &row.RunID, &row.Node, &row.Seat, &row.Reason, &row.DeferredBy, &row.ContendedPathsJSON, &row.FirstHeldAt, &row.LastPassID); err != nil {
				return err
			}
			out[row.ItemID] = row
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("query ready_step_holds: %v", err)
	}
	return out
}

func readHeldEvents(t *testing.T, ctx context.Context, storePath, itemID string) []readystephold.EventPayload {
	t.Helper()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()
	var out []readystephold.EventPayload
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		evs, err := r.EventsForObjects(0, []string{itemID}, storelog.ReadyStepHeldKind)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			var p readystephold.EventPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("query events: %v", err)
	}
	return out
}

func TestReadyStepHoldTransitionOnlyReconciliation(t *testing.T) {
	t.Parallel()
	ctx, storePath := openTestStore(t)
	t0 := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)

	// Pass 1: ready step held on ReasonPathHeld with unsorted contended_paths.
	obs1 := readystephold.Observation{
		ItemID:         "item-1",
		RunID:          "run-1-a1-n2",
		Node:           "work",
		Seat:           "build",
		Backend:        "claude-build",
		PassID:         "gen-1",
		Ready:          true,
		Action:         drainmodel.ActionHold,
		Reason:         drainmodel.ReasonPathHeld,
		DeferredBy:     "item-other",
		ContendedPaths: []string{"z/file.go", "a/file.go", "a/file.go"},
	}
	if err := readystephold.ReconcilePass(ctx, storePath, []readystephold.Observation{obs1}, t0, "gen-1"); err != nil {
		t.Fatalf("pass 1: %v", err)
	}

	rows := readAllRows(t, ctx, storePath)
	row, ok := rows["item-1"]
	if !ok {
		t.Fatalf("expected ready_step_holds row for item-1")
	}
	if row.Reason != drainmodel.ReasonPathHeld || row.DeferredBy != "item-other" ||
		row.ContendedPathsJSON != `["a/file.go","z/file.go"]` ||
		row.FirstHeldAt != t0.UnixMilli() || row.LastPassID != "gen-1" ||
		row.RunID != "run-1-a1-n2" || row.Node != "work" || row.Seat != "build" {
		t.Fatalf("unexpected row after pass 1: %+v", row)
	}
	evs := readHeldEvents(t, ctx, storePath, "item-1")
	if len(evs) != 1 {
		t.Fatalf("events after pass 1 = %d, want 1", len(evs))
	}
	if !slices.Equal(evs[0].ContendedPaths, []string{"a/file.go", "z/file.go"}) ||
		evs[0].PassID != "gen-1" || evs[0].Node != "work" || evs[0].Seat != "build" || evs[0].Backend != "claude-build" {
		t.Fatalf("unexpected event payload after pass 1: %+v", evs[0])
	}

	// Pass 2 & 3: unchanged (reason, deferred_by) across consecutive passes -> zero new events, zero row update.
	obs2 := obs1
	obs2.PassID = "gen-2"
	obs2.ContendedPaths = []string{"z/file.go", "a/file.go"}
	t1 := t0.Add(30 * time.Second)
	if err := readystephold.ReconcilePass(ctx, storePath, []readystephold.Observation{obs2}, t1, "gen-2"); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	obs3 := obs1
	obs3.PassID = "gen-3"
	t2 := t1.Add(30 * time.Second)
	if err := readystephold.ReconcilePass(ctx, storePath, []readystephold.Observation{obs3}, t2, "gen-3"); err != nil {
		t.Fatalf("pass 3: %v", err)
	}

	if got := len(readHeldEvents(t, ctx, storePath, "item-1")); got != 1 {
		t.Fatalf("events after unchanged passes = %d, want 1 (zero duplicate events)", got)
	}
	if gotRow := readAllRows(t, ctx, storePath)["item-1"]; gotRow.LastPassID != "gen-1" {
		t.Fatalf("steady-state pass mutated last_pass_id to %q, want %q", gotRow.LastPassID, "gen-1")
	}

	// Pass 4: (reason, deferred_by) transitions to ReasonAgentLimit -> updates row & emits new event, preserving first_held_at.
	obs4 := obs1
	obs4.PassID = "gen-4"
	obs4.Reason = drainmodel.ReasonAgentLimit
	obs4.DeferredBy = "run-active-a1"
	obs4.ContendedPaths = nil
	t3 := t2.Add(30 * time.Second)
	if err := readystephold.ReconcilePass(ctx, storePath, []readystephold.Observation{obs4}, t3, "gen-4"); err != nil {
		t.Fatalf("pass 4: %v", err)
	}

	evs = readHeldEvents(t, ctx, storePath, "item-1")
	if len(evs) != 2 {
		t.Fatalf("events after transition = %d, want 2", len(evs))
	}
	if evs[1].Reason != drainmodel.ReasonAgentLimit || evs[1].DeferredBy != "run-active-a1" || evs[1].PassID != "gen-4" {
		t.Fatalf("unexpected transition event: %+v", evs[1])
	}
	row = readAllRows(t, ctx, storePath)["item-1"]
	if row.Reason != drainmodel.ReasonAgentLimit || row.DeferredBy != "run-active-a1" ||
		row.ContendedPathsJSON != "[]" || row.FirstHeldAt != t0.UnixMilli() || row.LastPassID != "gen-4" {
		t.Fatalf("unexpected row after transition: %+v", row)
	}

	// Pass 5: dispatched -> row is deleted immediately.
	obs5 := obs4
	obs5.Action = drainmodel.ActionDispatch
	obs5.Reason = "workflow-next-node"
	obs5.DeferredBy = ""
	if err := readystephold.ReconcilePass(ctx, storePath, []readystephold.Observation{obs5}, t3.Add(10*time.Second), "gen-5"); err != nil {
		t.Fatalf("pass 5: %v", err)
	}
	if rows := readAllRows(t, ctx, storePath); len(rows) != 0 {
		t.Fatalf("expected row deleted on dispatch, got %+v", rows)
	}
}

func TestReadyStepHoldDeletesOnReadinessLossAndCancellation(t *testing.T) {
	t.Parallel()
	ctx, storePath := openTestStore(t)
	t0 := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)

	reasons := []string{
		drainmodel.ReasonPathHeld,
		drainmodel.ReasonAgentLimit,
		drainmodel.ReasonBackendCapped,
		drainmodel.ReasonSeatCapped,
		drainmodel.ReasonWorkCapped,
		drainmodel.ReasonNoLane,
		drainmodel.ReasonWorktreeBound,
		drainmodel.ReasonForkHeld,
		drainmodel.ReasonBackendWindow,
	}
	var initial []readystephold.Observation
	for i, reason := range reasons {
		id := "item-" + reason
		initial = append(initial, readystephold.Observation{
			ItemID:     id,
			RunID:      "run-" + id,
			Node:       "work",
			Seat:       "build",
			Backend:    "claude-build",
			PassID:     "gen-10",
			Ready:      true,
			Action:     drainmodel.ActionHold,
			Reason:     reason,
			DeferredBy: "holder-" + string(rune('a'+i)),
		})
	}
	if err := readystephold.ReconcilePass(ctx, storePath, initial, t0, "gen-10"); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	if got := len(readAllRows(t, ctx, storePath)); got != len(reasons) {
		t.Fatalf("rows = %d, want %d", got, len(reasons))
	}

	// Item 0 loses readiness (Ready: false); item 1 is cancelled (absent from pass).
	next := slices.Clone(initial[1:])
	next[0] = initial[0]
	next[0].Ready = false
	if err := readystephold.ReconcilePass(ctx, storePath, next, t0.Add(time.Minute), "gen-11"); err != nil {
		t.Fatalf("reconcile readiness loss/cancel: %v", err)
	}
	rows := readAllRows(t, ctx, storePath)
	if _, ok := rows[initial[0].ItemID]; ok {
		t.Fatalf("expected %s deleted when Ready=false", initial[0].ItemID)
	}
	if _, ok := rows[initial[1].ItemID]; ok {
		t.Fatalf("expected %s deleted when absent/cancelled", initial[1].ItemID)
	}
	if len(rows) != len(reasons)-2 {
		t.Fatalf("remaining rows = %d, want %d", len(rows), len(reasons)-2)
	}

	// Non-ready hold must never insert a row.
	notReady := readystephold.Observation{
		ItemID: "item-unready",
		Node:   "plan",
		Seat:   "plan",
		Ready:  false,
		Action: drainmodel.ActionHold,
		Reason: drainmodel.ReasonNoLane,
	}
	if err := readystephold.ReconcileItem(ctx, storePath, notReady, t0.Add(2*time.Minute)); err != nil {
		t.Fatalf("ReconcileItem notReady: %v", err)
	}
	if _, ok := readAllRows(t, ctx, storePath)["item-unready"]; ok {
		t.Fatalf("non-ready item should not be inserted into ready_step_holds")
	}
}
