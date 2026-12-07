package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanDispatchIntakeSourcesFilter(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			source  string
			seat    string
			rank    string
			express int
		}{
			{id: "item-design-roadmap", source: definition.IntakeSourceSyncDesign, seat: "build", rank: "r-00010"},
			{id: "item-plan-task", source: definition.IntakeSourceSyncPlan, seat: "build", rank: "r-00020"},
			{id: "item-request-ordinary", source: definition.IntakeSourceRequest, seat: "build", rank: "r-00030"},
			{id: "item-idea-ticket", source: definition.IntakeSourceIdea, seat: "build", rank: "r-00040", express: 1},
			{id: "fixer-main-abc123", source: definition.IntakeSourceGenerated, seat: "build", rank: "a-00010", express: 1},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, updated_at) VALUES (?, ?, 'in-queue', ?, ?, ?, ?, 1)`,
				r.id, r.id, r.seat, r.rank, r.express, r.source); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		for _, lane := range []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5"} {
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root:     dir,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
		Seats:    map[string]string{"build": "pi", "design": "pi"},
	}

	planMap := func() map[string]Decision {
		t.Helper()
		var decisions map[string]Decision
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			envs, err := Plan(r, Pass{Now: "2026-12-07T15:00:00Z"}, pol, nil)
			if err != nil {
				return err
			}
			decisions = make(map[string]Decision, len(envs))
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				decisions[d.ItemID] = d
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return decisions
	}

	// Set interrupt-driven scope: sync-design and sync-plan are paused, requests/ideas/generated run.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.InterruptIntakeSources, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	got := planMap()
	if d := got["item-design-roadmap"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncDesign {
		t.Fatalf("item-design-roadmap = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncDesign)
	}
	if d := got["item-plan-task"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncPlan {
		t.Fatalf("item-plan-task = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncPlan)
	}
	if d := got["item-request-ordinary"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-request-ordinary = %+v, want dispatch", d)
	}
	if d := got["item-idea-ticket"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-idea-ticket = %+v, want dispatch", d)
	}
	if d := got["fixer-main-abc123"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("fixer-main-abc123 = %+v, want dispatch", d)
	}

	// Even when "generated" is omitted from dispatch_intake_sources, generated/fixer repairs are exempt.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	got = planMap()
	if d := got["fixer-main-abc123"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("fixer-main-abc123 with request-only scope = %+v, want dispatch", d)
	}
	if d := got["item-idea-ticket"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceIdea {
		t.Fatalf("item-idea-ticket with request-only scope = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceIdea)
	}

	// Clearing dispatch_intake_sources unpauses sync-design and sync-plan.
	if _, err := runtimeconfig.Reset(ctx, storePath, []string{runtimeconfig.DispatchIntakeSources}, "whale", now.Add(2*time.Second), false); err != nil {
		t.Fatal(err)
	}
	got = planMap()
	if d := got["item-design-roadmap"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-design-roadmap after reset = %+v, want dispatch", d)
	}
	if d := got["item-plan-task"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-plan-task after reset = %+v, want dispatch", d)
	}
}

func TestPlanDispatchScopeTransitiveClosureAndSplits(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	reqSplitChildID := item.SplitPartID("item-request-split", "p1")
	pausedSplitChildID := item.SplitPartID("item-plan-paused-split", "p1")

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id     string
			state  string
			source string
			rank   string
		}{
			{id: "item-request-main", state: "in-queue", source: definition.IntakeSourceRequest, rank: "r-00010"},
			{id: "item-plan-prereq", state: "in-queue", source: definition.IntakeSourceSyncPlan, rank: "r-00020"},
			{id: "item-design-prereq", state: "in-queue", source: definition.IntakeSourceSyncDesign, rank: "r-00030"},
			{id: "item-design-paused", state: "in-queue", source: definition.IntakeSourceSyncDesign, rank: "r-00040"},
			{id: "item-request-split", state: "blocked", source: definition.IntakeSourceRequest, rank: "r-00050"},
			{id: reqSplitChildID, state: "in-queue", source: definition.IntakeSourceSplit, rank: "r-00051"},
			{id: "item-plan-paused-split", state: "blocked", source: definition.IntakeSourceSyncPlan, rank: "r-00060"},
			{id: pausedSplitChildID, state: "in-queue", source: definition.IntakeSourceSplit, rank: "r-00061"},
			{id: "item-followup-admitted", state: "in-queue", source: definition.IntakeSourceSyncPlan, rank: "r-00070"},
			{id: "item-followup-paused", state: "in-queue", source: definition.IntakeSourceSyncPlan, rank: "r-00080"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 0, ?, 1)`,
				r.id, r.id, r.rank, r.source); err != nil {
				return err
			}
			if r.state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, r.state, r.id); err != nil {
					return err
				}
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": r.state}, now); err != nil {
				return err
			}
		}
		// Transitive upstream closure: request -> (blocked_by) sync-plan -> (after) sync-design.
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-request-main', 'item-plan-prereq', 'blocked_by'), ('item-plan-prereq', 'item-design-prereq', 'after')`); err != nil {
			return err
		}
		// Splits: one under an admitted request parent, one under a paused sync-plan parent.
		for _, parentID := range []string{"item-request-split", "item-plan-paused-split"} {
			stmt, err := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "p1", Title: "part 1"}}})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_splits (parent_id, statement) VALUES (?, ?)`, parentID, stmt); err != nil {
				return err
			}
		}
		// Followups: one from admitted request, one from paused sync-design.
		if _, err := tx.Exec(`INSERT INTO item_followups (followup_link_id, source_item_id, source_run_id, entry_hash, title, words, disposition, target_item_id, created_at, updated_at) VALUES
			('fl-1', 'item-request-main', 'run-1', 'h1', 'followup 1', X'00', 'filed', 'item-followup-admitted', '2026-12-07T15:00:00Z', '2026-12-07T15:00:00Z'),
			('fl-2', 'item-design-paused', 'run-2', 'h2', 'followup 2', X'00', 'filed', 'item-followup-paused', '2026-12-07T15:00:00Z', '2026-12-07T15:00:00Z')`); err != nil {
			return err
		}
		for i := 1; i <= 10; i++ {
			lane := "lane-" + string(rune('a'+i-1))
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.InterruptIntakeSources, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root:     dir,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
		Seats:    map[string]string{"build": "pi"},
	}

	decisions := make(map[string]Decision)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: "2026-12-07T15:00:00Z"}, pol, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Upstream closure: request -> sync-plan (blocked by design, NOT intake-source-paused) -> sync-design (dispatched).
	if d := decisions["item-request-main"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonBlocked {
		t.Fatalf("item-request-main = %+v, want hold %s", d, drainmodel.ReasonBlocked)
	}
	if d := decisions["item-plan-prereq"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonBlocked {
		t.Fatalf("item-plan-prereq = %+v, want hold %s (admitted, waiting on after-edge)", d, drainmodel.ReasonBlocked)
	}
	if d := decisions["item-design-prereq"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-design-prereq = %+v, want dispatch", d)
	}
	if d := decisions["item-design-paused"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncDesign {
		t.Fatalf("item-design-paused = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncDesign)
	}

	// Split closure: child of admitted request dispatches; child of paused roadmap parent stays paused.
	if d := decisions[reqSplitChildID]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("reqSplitChild = %+v, want dispatch", d)
	}
	if d := decisions[pausedSplitChildID]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSplit {
		t.Fatalf("pausedSplitChild = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSplit)
	}

	// Followup closure: target of admitted request dispatches; target of paused roadmap item stays paused.
	if d := decisions["item-followup-admitted"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-followup-admitted = %+v, want dispatch", d)
	}
	if d := decisions["item-followup-paused"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncPlan {
		t.Fatalf("item-followup-paused = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncPlan)
	}
}

func TestPlanDispatchScopeSafetyRepairsVsSlowCheck(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	safetyIDs := []string{
		"fixer-main-1",
		"defect-1",
		"flaky-1",
		"heavy-repair-1",
		"sync-remote-1",
		"repair-disabled-1",
	}
	allIDs := append(append([]string(nil), safetyIDs...), "slow-check-1")
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i, id := range allIDs {
			rank := "a-000" + string(rune('1'+i)) + "0"
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 1, 'generated', 1)`,
				id, id, rank); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", id, map[string]any{"item_id": id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		for i := range allIDs {
			lane := "lane-" + string(rune('a'+i))
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root:     dir,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
		Seats:    map[string]string{"build": "pi"},
	}
	planMap := func() map[string]Decision {
		t.Helper()
		decisions := make(map[string]Decision)
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			envs, err := Plan(r, Pass{Now: "2026-12-07T15:00:00Z"}, pol, nil)
			if err != nil {
				return err
			}
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				decisions[d.ItemID] = d
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return decisions
	}

	// In --interrupt mode, safety repairs dispatch while slow-check-* stays paused.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.InterruptIntakeSources, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	got := planMap()
	for _, id := range safetyIDs {
		if d := got[id]; d.Action != drainmodel.ActionDispatch {
			t.Fatalf("%s in --interrupt = %+v, want dispatch", id, d)
		}
	}
	if d := got["slow-check-1"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceGenerated {
		t.Fatalf("slow-check-1 in --interrupt = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceGenerated)
	}

	// Explicitly adding generated to dispatch_intake_sources admits slow-check-*.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceGenerated}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	got = planMap()
	if d := got["slow-check-1"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("slow-check-1 with generated enabled = %+v, want dispatch", d)
	}
}
