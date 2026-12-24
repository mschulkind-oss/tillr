package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func readReadyStepHoldRows(t *testing.T, storePath string) map[string]readystephold.Row {
	t.Helper()
	ctx := context.Background()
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

func readReadyStepHeldEvents(t *testing.T, storePath, itemID string) []readystephold.EventPayload {
	t.Helper()
	ctx := context.Background()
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

func TestReadyStepHoldApplyPlanRecordedTransitionAndDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	plans := mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("plans = %d, want 1", len(plans))
	}
	dispatchPlan := plans[0]

	readyWork := &pendingWork{
		Ready: true,
		Decision: Decision{
			ItemID: "item-a",
			Seat:   "build",
			RunRequest: &run.Request{
				RunID:   "run-item-a-a1-n2",
				ItemID:  "item-a",
				Node:    "work",
				NodeID:  "work",
				Seat:    "build",
				Backend: "fixture",
			},
		},
	}

	holdPlan := plannedApplication{
		work: readyWork,
		decision: Decision{
			ItemID:         "item-a",
			Action:         ActionHold,
			Reason:         ReasonPathHeld,
			DeferredBy:     "item-other",
			ContendedPaths: []string{"tools/z.go", "tools/a.go"},
			Seat:           "build",
		},
	}

	gen := "gen-1"
	if ok, _, err := l.applyPlanRecorded(ctx, holdPlan, &tip, l.cfg.Now(), &gen); err != nil || ok {
		t.Fatalf("first hold applyPlanRecorded = (%v, %v), want (false, nil)", ok, err)
	}
	rows := readReadyStepHoldRows(t, f.storePath)
	if row, ok := rows["item-a"]; !ok || row.Reason != ReasonPathHeld || row.ContendedPathsJSON != `["tools/a.go","tools/z.go"]` {
		t.Fatalf("ready_step_holds after first hold = %+v", rows)
	}
	evs := readReadyStepHeldEvents(t, f.storePath, "item-a")
	if len(evs) != 1 || !slices.Equal(evs[0].ContendedPaths, []string{"tools/a.go", "tools/z.go"}) || evs[0].Node != "work" || evs[0].Seat != "build" || evs[0].Backend != "fixture" {
		t.Fatalf("events after first hold = %+v", evs)
	}

	// Unchanged (reason, deferred_by) -> zero new events.
	gen2 := "gen-2"
	if ok, _, err := l.applyPlanRecorded(ctx, holdPlan, &tip, l.cfg.Now().Add(10*time.Second), &gen2); err != nil || ok {
		t.Fatalf("second hold applyPlanRecorded = (%v, %v), want (false, nil)", ok, err)
	}
	if got := len(readReadyStepHeldEvents(t, f.storePath, "item-a")); got != 1 {
		t.Fatalf("events after unchanged hold = %d, want 1", got)
	}

	// Transition (reason, deferred_by) -> new event emitted and row updated.
	holdPlan2 := holdPlan
	holdPlan2.decision.Reason = ReasonAgentLimit
	holdPlan2.decision.DeferredBy = "run-busy-a1"
	holdPlan2.decision.ContendedPaths = nil
	gen3 := "gen-3"
	if ok, _, err := l.applyPlanRecorded(ctx, holdPlan2, &tip, l.cfg.Now().Add(20*time.Second), &gen3); err != nil || ok {
		t.Fatalf("transition hold applyPlanRecorded = (%v, %v), want (false, nil)", ok, err)
	}
	evs = readReadyStepHeldEvents(t, f.storePath, "item-a")
	if len(evs) != 2 || evs[1].Reason != ReasonAgentLimit || evs[1].DeferredBy != "run-busy-a1" {
		t.Fatalf("events after transition = %+v", evs)
	}

	// Dispatch clears the ready_step_holds row immediately, and the claim plus
	// clear must share one write rather than syncing a second transaction per plan.
	gen4 := "gen-4"
	writes := 0
	observeCtx := store.ObserveWrites(ctx, func(_, _ time.Time) { writes++ })
	if ok, _, err := l.applyPlanRecorded(observeCtx, dispatchPlan, &tip, l.cfg.Now().Add(30*time.Second), &gen4); err != nil || !ok {
		t.Fatalf("dispatch applyPlanRecorded = (%v, %v), want (true, nil)", ok, err)
	}
	if writes != 1 {
		t.Fatalf("dispatch applyPlanRecorded made %d write transactions, want 1", writes)
	}
	if rows := readReadyStepHoldRows(t, f.storePath); len(rows) != 0 {
		t.Fatalf("expected ready_step_holds cleared on dispatch, got %+v", rows)
	}
}

func TestReadyStepHoldPassModeZeroDuplicatesTransitionAndClear(t *testing.T) {
	f, l := passFixture(t, "item-b")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	// Seed item-b as a started item with a ready next step (work.Ready == true).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := f.decisions()[0]
		d.Workflow = &Workflow{Stages: []WorkflowStage{
			{ID: "classify", Seat: "plan", Access: "read_only"},
			{ID: "work", Seat: "build", Access: "write"},
		}}
		d.Attempt, d.NodeIndex, d.Seat = 1, 1, "build"
		d.Reason, d.NodeBaseSHA = "workflow-next-node", base
		d.RunRequest.RunID = "run-item-b-a1-n2"
		d.RunRequest.Node = "work"
		d.RunRequest.NodeID = "work"
		d.RunRequest.Seat = "build"
		d.RunRequest.Backend = "fixture"
		return appendEffect(tx, nodeAdvancedKind, d.RunRequest.RunID, pendingWork{
			Decision:     d,
			BaseSHA:      base,
			Ready:        true,
			LaneReleased: true,
			ParentRunID:  "run-item-b-a1-n1",
		}, at)
	})

	// Pass 1: no lanes available -> item-b is ready and held on ReasonNoLane.
	savedLanes := l.cfg.Lanes
	l.cfg.Lanes = nil
	var res LoopResult
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	rows := readReadyStepHoldRows(t, f.storePath)
	if row, ok := rows["item-b"]; !ok || row.Reason != ReasonNoLane || row.Node != "work" || row.Seat != "build" {
		t.Fatalf("ready_step_holds after pass 1 = %+v", rows)
	}
	if got := len(readReadyStepHeldEvents(t, f.storePath, "item-b")); got != 1 {
		t.Fatalf("events after pass 1 = %d, want 1", got)
	}

	// Pass 2: item-b is still held on (ReasonNoLane, "") -> zero duplicate events.
	at = at.Add(30 * time.Second)
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if got := len(readReadyStepHeldEvents(t, f.storePath, "item-b")); got != 1 {
		t.Fatalf("events after unchanged pass 2 = %d, want 1", got)
	}

	// Restore lanes, but close the fixture backend window -> item-b transitions to ReasonBackendWindow.
	l.cfg.Lanes = savedLanes
	reset := at.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{
		RunID:        "run-quota-1",
		ItemID:       "item-other",
		LaneID:       "lane-1",
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     countPtr(1),
		StartedAt:    at.Format(time.RFC3339),
		FinishedAt:   at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatalf("recordBackendWindow: %v", err)
	}

	at = at.Add(30 * time.Second)
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 3 (transition to backend-window): %v", err)
	}
	evs := readReadyStepHeldEvents(t, f.storePath, "item-b")
	if len(evs) != 2 || evs[1].Reason != ReasonBackendWindow || evs[1].DeferredBy != "fixture" {
		t.Fatalf("events after transition = %+v", evs)
	}

	// Reopen backend window -> pass 4 dispatches item-b and clears ready_step_holds immediately.
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatalf("ProbeBackend: %v", err)
	}
	at = at.Add(30 * time.Second)
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 4 (dispatch): %v", err)
	}
	if rows := readReadyStepHoldRows(t, f.storePath); len(rows) != 0 {
		t.Fatalf("expected ready_step_holds cleared on dispatch, got %+v", rows)
	}
}

func TestWhyReadyStepHoldAndTransitions(t *testing.T) {
	f, l := passFixture(t, "item-why-hold")
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	now := t0.Add(5 * time.Minute)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "item-why-hold"
		p1, err := json.Marshal(readystephold.EventPayload{
			ItemID:     id,
			Node:       "work",
			Seat:       "build",
			Backend:    "fixture",
			Reason:     ReasonBackendWindow,
			DeferredBy: "fixture",
			PassID:     "pass-1",
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       storelog.ReadyStepHeldKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    p1,
			At:         t0,
		}); err != nil {
			return err
		}
		p2, err := json.Marshal(readystephold.EventPayload{
			ItemID:         id,
			Node:           "work",
			Seat:           "build",
			Backend:        "fixture",
			Reason:         ReasonPathHeld,
			DeferredBy:     "item-holder",
			ContendedPaths: []string{"tools/a.go", "tools/b.go"},
			PassID:         "pass-2",
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       storelog.ReadyStepHeldKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    p2,
			At:         t1,
		}); err != nil {
			return err
		}
		_, err = tx.Exec(
			`INSERT INTO ready_step_holds (item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, "", "work", "build", ReasonPathHeld, "item-holder", `["tools/a.go","tools/b.go"]`, t0.UnixMilli(), "pass-2",
		)
		return err
	})

	s := openFixture(t, f.storePath)
	defer s.Close()

	var ans WhyAnswer
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why: %v", err)
	}

	var row *WhyRow
	for i := range ans.Rows {
		if ans.Rows[i].ItemID == "item-why-hold" {
			row = &ans.Rows[i]
			break
		}
	}
	if row == nil {
		t.Fatalf("item-why-hold missing from Why rows: %+v", ans.Rows)
	}
	if row.ReadyStepHold == nil {
		t.Fatalf("expected ReadyStepHold populated")
	}
	if row.ReadyStepHold.Reason != ReasonPathHeld || row.ReadyStepHold.DeferredBy != "item-holder" {
		t.Fatalf("ReadyStepHold = %+v", row.ReadyStepHold)
	}
	if !slices.Equal(row.ReadyStepHold.ContendedPaths, []string{"tools/a.go", "tools/b.go"}) {
		t.Fatalf("ContendedPaths = %v", row.ReadyStepHold.ContendedPaths)
	}
	if row.ReadyStepHold.FirstHeldAt != t0.UnixMilli() || row.ReadyStepHold.Duration != "5m0s" || row.ReadyStepHold.HeldSince != t0.Format(time.RFC3339) {
		t.Fatalf("hold timing = %+v", row.ReadyStepHold)
	}
	if row.Since != t0.Format(time.RFC3339) {
		t.Fatalf("row.Since = %q, want %q", row.Since, t0.Format(time.RFC3339))
	}
	if len(row.ReadyStepTransitions) != 2 || row.ReadyStepTransitions[0].Reason != ReasonBackendWindow || row.ReadyStepTransitions[1].Reason != ReasonPathHeld {
		t.Fatalf("ReadyStepTransitions = %+v", row.ReadyStepTransitions)
	}
	if !strings.Contains(row.TableReason(), "item-holder") || !strings.Contains(row.TableReason(), "tools/a.go") || !strings.Contains(row.TableReason(), "5m0s") || !strings.Contains(row.TableReason(), "backend-window(fixture) -> shared-path-held(item-holder)") {
		t.Fatalf("TableReason = %q", row.TableReason())
	}
	rawJSON, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("json.Marshal(row): %v", err)
	}
	if !strings.Contains(string(rawJSON), `"ready_step_hold"`) || !strings.Contains(string(rawJSON), `"ready_step_transitions"`) {
		t.Fatalf("JSON missing ready_step_hold/ready_step_transitions: %s", rawJSON)
	}

	// Missing-table degradation: dropping ready_step_holds still surfaces transitions and does not fail Why.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE ready_step_holds`)
		return err
	})
	var degraded WhyAnswer
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		degraded, err = Why(r, Pass{Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why without ready_step_holds table: %v", err)
	}
	var degradedRow *WhyRow
	for i := range degraded.Rows {
		if degraded.Rows[i].ItemID == "item-why-hold" {
			degradedRow = &degraded.Rows[i]
			break
		}
	}
	if degradedRow == nil || degradedRow.ReadyStepHold != nil || len(degradedRow.ReadyStepTransitions) != 2 {
		t.Fatalf("degradedRow = %+v", degradedRow)
	}
	if got := degradedRow.TableReason(); !strings.Contains(got, "recent pass-overs: backend-window(fixture) -> shared-path-held(item-holder)") {
		t.Fatalf("non-running row lost its historical pass-overs: %q", got)
	}
}
