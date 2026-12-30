package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
		"sync-remote-1",
		"repair-disabled-1",
		"heavy-repair-flagged",
	}
	pausedByDefaultIDs := []string{
		"slow-check-1",
		"heavy-repair-1",
		"heavy-repair-legacy",
	}
	allIDs := append(append([]string(nil), safetyIDs...), pausedByDefaultIDs...)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i, id := range allIDs {
			rank := "a-000" + string(rune('1'+i)) + "0"
			src := "generated"
			if id == "heavy-repair-legacy" {
				src = ""
			}
			trunkRepair := id == "heavy-repair-flagged"
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, trunk_repair, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 1, ?, ?, 1)`,
				id, id, rank, src, trunkRepair); err != nil {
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

	// In --interrupt mode, safety repairs dispatch while slow-check-* and heavy-repair-* (including empty intake_source) stay paused.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.InterruptIntakeSources, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	got := planMap()
	for _, id := range safetyIDs {
		if d := got[id]; d.Action != drainmodel.ActionDispatch {
			t.Fatalf("%s in --interrupt = %+v, want dispatch", id, d)
		}
	}
	for _, id := range pausedByDefaultIDs {
		if d := got[id]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceGenerated {
			t.Fatalf("%s in --interrupt = %+v, want hold %s: %s", id, d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceGenerated)
		}
	}

	// Manually unpausing heavy-repair-1 admits only heavy-repair-1 without widening dispatch_intake_sources.
	if _, err := runtimeconfig.UnpauseDispatchScopeTargets(ctx, storePath, []string{"heavy-repair-1"}, "whale", now.Add(500*time.Millisecond), false); err != nil {
		t.Fatal(err)
	}
	got = planMap()
	if d := got["heavy-repair-1"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("heavy-repair-1 after manual unpause = %+v, want dispatch", d)
	}
	if d := got["heavy-repair-legacy"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceGenerated {
		t.Fatalf("heavy-repair-legacy after unpausing only heavy-repair-1 = %+v, want hold", d)
	}
	if d := got["slow-check-1"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceGenerated {
		t.Fatalf("slow-check-1 after unpausing only heavy-repair-1 = %+v, want hold", d)
	}
	sources, err := runtimeconfig.ReadDispatchIntakeSources(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != len(runtimeconfig.InterruptIntakeSources) {
		t.Fatalf("dispatch_intake_sources was widened to %v", sources)
	}

	// Explicitly adding generated to dispatch_intake_sources admits slow-check-* and heavy-repair-legacy.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceGenerated}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	got = planMap()
	if d := got["slow-check-1"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("slow-check-1 with generated enabled = %+v, want dispatch", d)
	}
	if d := got["heavy-repair-legacy"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("heavy-repair-legacy with generated enabled = %+v, want dispatch", d)
	}
}

func TestPlanDispatchScopeHoldsBeforeSpecialDecisions(t *testing.T) {
	t.Parallel()
	p := &planner{
		At:                      time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		dispatchScopeActive:     true,
		dispatchIntakeSources:   map[string]bool{definition.IntakeSourceRequest: true},
		admittedByDispatchScope: map[string]bool{},
		Conflicts: map[string]item.Conflict{
			"item-conflict": {ConflictID: "c1", Status: "raised"},
		},
		splitCalls: map[string]item.SplitCall{
			"item-split": {RunID: "r1"},
		},
		rewriteCalls: map[string]item.RewriteCall{
			"item-rewrite": {},
		},
		repeatedUnfixed: map[string]VerifyRepeatedUnfixed{
			"item-repeat": {RunID: "r3"},
		},
		FiledRequests: map[string]bool{
			"item-filing": true,
		},
		FilingReads: map[string]item.FilingRead{},
	}

	cases := []struct {
		name string
		row  ItemRow
	}{
		{name: "conflict", row: ItemRow{ItemID: "item-conflict", State: "blocked", IntakeSource: definition.IntakeSourceSyncPlan, Seat: "build"}},
		{name: "split", row: ItemRow{ItemID: "item-split", State: "in-queue", IntakeSource: definition.IntakeSourceSyncPlan, Seat: "build"}},
		{name: "rewrite", row: ItemRow{ItemID: "item-rewrite", State: "in-queue", IntakeSource: definition.IntakeSourceSyncPlan, Seat: "build"}},
		{name: "repeated-unfixed", row: ItemRow{ItemID: "item-repeat", State: "in-queue", IntakeSource: definition.IntakeSourceSyncPlan, Seat: "build"}},
		{name: "filing-read", row: ItemRow{ItemID: "item-filing", State: "in-queue", IntakeSource: definition.IntakeSourceSyncPlan, Seat: "build"}},
	}
	for _, tc := range cases {
		d := p.decide(tc.row, nil)
		want := drainmodel.ReasonIntakeSourcePaused + ": " + definition.IntakeSourceSyncPlan
		if d.Action != drainmodel.ActionHold || d.Reason != want {
			t.Fatalf("%s: decide() = %+v, want hold %q", tc.name, d, want)
		}
	}
}

func TestRoadmapScopeAdmitsNamedRoadmapClosure(t *testing.T) {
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

	const named = "docs/tillr/roadmap.md"
	const other = "docs/other/roadmap.md"
	namedSplitChildID := item.SplitPartID("item-design-named", "p1")

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			source  string
			roadmap string
			rank    string
		}{
			{id: "item-design-named", source: definition.IntakeSourceSyncDesign, roadmap: named, rank: "r-00010"},
			{id: "item-design-named-leaf", source: definition.IntakeSourceSyncDesign, roadmap: named, rank: "r-00015"},
			{id: "item-plan-named-prereq", source: definition.IntakeSourceSyncPlan, roadmap: other, rank: "r-00020"},
			{id: namedSplitChildID, source: definition.IntakeSourceSplit, roadmap: "", rank: "r-00011"},
			{id: "item-design-other", source: definition.IntakeSourceSyncDesign, roadmap: other, rank: "r-00030"},
			{id: "item-request-ordinary", source: definition.IntakeSourceRequest, roadmap: "", rank: "r-00040"},
			{id: "item-idea-ticket", source: definition.IntakeSourceIdea, roadmap: "", rank: "r-00050"},
			{id: "item-doc-triage-ticket", source: definition.IntakeSourceDocTriage, roadmap: "", rank: "r-00060"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, roadmap_file, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 0, ?, ?, 1)`,
				r.id, r.id, r.rank, r.source, r.roadmap); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		// Upstream closure: the named design is blocked by a sync-plan item from the other roadmap.
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-design-named', 'item-plan-named-prereq', 'blocked_by')`); err != nil {
			return err
		}
		// Descendant closure: a split child of the named design.
		stmt, err := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "p1", Title: "part 1"}}})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_splits (parent_id, statement) VALUES ('item-design-named', ?)`, stmt); err != nil {
			return err
		}
		for _, lane := range []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6"} {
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
	decide := func() map[string]Decision {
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

	// Focus on the named roadmap with no explicit sources: the interrupt doors plus that roadmap run.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchRoadmapFocus, []string{named}, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	got := decide()
	if d := got["item-design-named-leaf"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-design-named-leaf = %+v, want dispatch (named roadmap)", d)
	}
	if d := got["item-design-named"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonBlocked {
		t.Fatalf("item-design-named = %+v, want hold %s (admitted, waiting on its dependency)", d, drainmodel.ReasonBlocked)
	}
	if d := got[namedSplitChildID]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("named split child = %+v, want dispatch (descendant closure)", d)
	}
	if d := got["item-plan-named-prereq"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-plan-named-prereq = %+v, want dispatch (admitted dependency of the named design)", d)
	}
	for _, id := range []string{"item-request-ordinary", "item-idea-ticket", "item-doc-triage-ticket"} {
		if d := got[id]; d.Action != drainmodel.ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch (interrupt door)", id, d)
		}
	}
	if d := got["item-design-other"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncDesign {
		t.Fatalf("item-design-other = %+v, want hold %s: %s", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncDesign)
	}

	// Clearing the roadmap focus restores every roadmap.
	if _, err := runtimeconfig.Reset(ctx, storePath, []string{runtimeconfig.DispatchRoadmapFocus}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	got = decide()
	if d := got["item-design-other"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-design-other after clearing roadmap focus = %+v, want dispatch", d)
	}
}

// A roadmap focus pauses other roadmaps even when their intake source is in the sources list:
// sources seed only the focused roadmap's items and roadmap-less items.
func TestRoadmapFocusPausesOtherRoadmapsDespiteSourcesNegativeControl(t *testing.T) {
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

	const named = "docs/tillr/roadmap.md"
	const other = "docs/other/roadmap.md"

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			source  string
			roadmap string
			rank    string
		}{
			{id: "item-design-named", source: definition.IntakeSourceSyncDesign, roadmap: named, rank: "r-00010"},
			{id: "item-request-other-roadmap", source: definition.IntakeSourceRequest, roadmap: other, rank: "r-00020"},
			{id: "item-sync-design-other-roadmap", source: definition.IntakeSourceSyncDesign, roadmap: other, rank: "r-00030"},
			{id: "item-request-ordinary", source: definition.IntakeSourceRequest, roadmap: "", rank: "r-00040"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, roadmap_file, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 0, ?, ?, 1)`,
				r.id, r.id, r.rank, r.source, r.roadmap); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		for _, lane := range []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6"} {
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
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceSyncDesign}, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchRoadmapFocus, []string{named}, "whale", now, false); err != nil {
		t.Fatal(err)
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

	if d := decisions["item-design-named"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-design-named = %+v, want dispatch (focused roadmap)", d)
	}
	if d := decisions["item-request-ordinary"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-request-ordinary = %+v, want dispatch (roadmap-less item of a listed source)", d)
	}
	if d := decisions["item-request-other-roadmap"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceRequest {
		t.Fatalf("item-request-other-roadmap = %+v, want hold %s: %s (other roadmap paused despite listed source)", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceRequest)
	}
	if d := decisions["item-sync-design-other-roadmap"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceSyncDesign {
		t.Fatalf("item-sync-design-other-roadmap = %+v, want hold %s: %s (other roadmap paused despite listed source)", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceSyncDesign)
	}
}

// Two focused roadmaps admit both; a third roadmap stays held by the dispatch scope.
func TestRoadmapFocusTwoRoadmapsHeldByDispatchScope(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const roadmapA = "docs/a/roadmap.md"
	const roadmapB = "docs/b/roadmap.md"
	const roadmapC = "docs/c/roadmap.md"
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			roadmap string
			rank    string
		}{
			{id: "item-in-a", roadmap: roadmapA, rank: "r-00010"},
			{id: "item-in-b", roadmap: roadmapB, rank: "r-00020"},
			{id: "item-in-c", roadmap: roadmapC, rank: "r-00030"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, roadmap_file, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 0, ?, ?, 1)`,
				r.id, r.id, r.rank, definition.IntakeSourceSyncDesign, r.roadmap); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchRoadmapFocus, []string{roadmapA, roadmapB}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	held := make(map[string]string)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		for _, id := range []string{"item-in-a", "item-in-b", "item-in-c"} {
			reason, err := HeldByDispatchScope(r, id)
			if err != nil {
				return err
			}
			held[id] = reason
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if held["item-in-a"] != "" || held["item-in-b"] != "" {
		t.Fatalf("focused roadmap items held: a=%q b=%q, want none", held["item-in-a"], held["item-in-b"])
	}
	if held["item-in-c"] == "" {
		t.Fatalf("item-in-c (roadmap %s outside focus) not held by dispatch scope", roadmapC)
	}
}

// A doc-triage item on a roadmap outside dispatch_roadmap_focus holds on the dispatch scope
// like other intake sources, while the focused roadmap's doc-triage item is not scope-held.
func TestRoadmapFocusHoldsOtherRoadmapDocTriageDesk(t *testing.T) {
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

	const named = "docs/tillr/roadmap.md"
	const other = "docs/other/roadmap.md"

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id      string
			roadmap string
			doc     string
			rank    string
		}{
			{id: "doc-triage-named", roadmap: named, doc: "docs/design/named.md", rank: "r-00010"},
			{id: "doc-triage-other", roadmap: other, doc: "docs/design/other.md", rank: "r-00020"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, roadmap_file, design_doc, updated_at) VALUES (?, ?, 'in-queue', 'design', ?, 0, ?, ?, ?, 1)`,
				r.id, r.id, r.rank, definition.IntakeSourceDocTriage, r.roadmap, r.doc); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		for _, lane := range []string{"lane-1", "lane-2"} {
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
		Seats:    map[string]string{"design": "pi"},
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceDocTriage}, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchRoadmapFocus, []string{named}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	decisions := make(map[string]Decision)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: "2026-12-07T15:00:00Z", AvailableLanes: &[]string{"lane-1", "lane-2"}}, pol, nil)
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

	if d := decisions["doc-triage-named"]; d.Reason == drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceDocTriage {
		t.Fatalf("doc-triage-named = %+v, focused roadmap must not be scope-held", d)
	}
	if d := decisions["doc-triage-other"]; d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceDocTriage {
		t.Fatalf("doc-triage-other = %+v, want hold %s: %s (other roadmap paused despite listed source)", d, drainmodel.ReasonIntakeSourcePaused, definition.IntakeSourceDocTriage)
	}
}

func TestPlanDispatchScopeExplicitOnlyAndRules(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")

	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	splitChildID := item.SplitPartID("req-ordinary", "p1")
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			id          string
			source      string
			express     int
			trunkRepair bool
		}{
			{"req-express", definition.IntakeSourceRequest, 1, false},
			{"req-ordinary", definition.IntakeSourceRequest, 0, false},
			{"req-other", definition.IntakeSourceRequest, 1, false},
			{"fixer-main-1", definition.IntakeSourceGenerated, 1, false},
			{"heavy-repair-flagged", definition.IntakeSourceGenerated, 1, true},
			{"defect-1", definition.IntakeSourceGenerated, 1, false},
			{"dep-1", definition.IntakeSourceSyncPlan, 0, false},
			{splitChildID, definition.IntakeSourceSplit, 0, false},
			{"followup-1", definition.IntakeSourceSyncDesign, 0, false},
		}
		for i, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, trunk_repair, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, ?, ?, ?, 1)`, r.id, r.id, fmt.Sprintf("r-%05d", i+1), r.express, r.source, r.trunkRepair); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('req-ordinary', 'dep-1', 'blocked_by')`); err != nil {
			return err
		}
		stmt, _ := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "p1", Title: "part 1"}}})
		if _, err := tx.Exec(`INSERT INTO item_splits (parent_id, statement) VALUES ('req-ordinary', ?)`, string(stmt)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_followups (followup_link_id, source_item_id, source_run_id, entry_hash, title, words, disposition, target_item_id, created_at, updated_at) VALUES ('fl-only-1', 'req-ordinary', 'run-1', 'h1', 'followup 1', X'00', 'filed', 'followup-1', '2026-12-16T15:00:00Z', '2026-12-16T15:00:00Z')`); err != nil {
			return err
		}
		for _, lane := range []string{"lane-1", "lane-2", "lane-3", "lane-4"} {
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

	planAndHeld := func() (map[string]Decision, map[string]string) {
		decisions := make(map[string]Decision)
		held := make(map[string]string)
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			envs, err := Plan(r, Pass{Now: "2026-12-16T15:00:00Z", AvailableLanes: &[]string{"lane-1", "lane-2", "lane-3", "lane-4"}}, pol, nil)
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
			for _, id := range []string{"req-express", "req-ordinary", "req-other", "fixer-main-1", "heavy-repair-flagged", "defect-1", "dep-1", splitChildID, "followup-1"} {
				reason, err := HeldByDispatchScope(r, id)
				if err != nil {
					return err
				}
				held[id] = reason
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return decisions, held
	}

	// Explicit pool mode: sources=[], unpaused=[req-express, req-ordinary], rules default false.
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, []string{}, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.SetDispatchScopeUnpaused(ctx, storePath, []string{"req-express", "req-ordinary"}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	decisions, held := planAndHeld()
	if d := decisions["req-express"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("req-express = %+v, want dispatch", d)
	}
	// req-ordinary is blocked by dep-1 (not intake-source-paused), proving it IS admitted to the pool!
	if d := decisions["req-ordinary"]; d.Reason == drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceRequest {
		t.Fatalf("req-ordinary = %+v, must be admitted to the pool", d)
	}
	for _, paused := range []string{"req-other", "defect-1", "dep-1", splitChildID, "followup-1"} {
		if d := decisions[paused]; d.Action != drainmodel.ActionHold || !strings.HasPrefix(d.Reason, drainmodel.ReasonIntakeSourcePaused) {
			t.Fatalf("%s = %+v, want intake-source-paused", paused, d)
		}
		if held[paused] == "" {
			t.Fatalf("HeldByDispatchScope(%s) = empty, want intake-source-paused", paused)
		}
	}
	for _, repair := range []string{"fixer-main-1", "heavy-repair-flagged"} {
		if d := decisions[repair]; d.Reason == drainmodel.ReasonIntakeSourcePaused+": "+definition.IntakeSourceGenerated {
			t.Fatalf("%s = %+v, mandatory trunk repair must bypass explicit-pool scope", repair, d)
		}
		if held[repair] != "" {
			t.Fatalf("HeldByDispatchScope(%s) = %q, want empty for mandatory trunk repair", repair, held[repair])
		}
	}
	if held["req-express"] != "" || held["req-ordinary"] != "" {
		t.Fatalf("HeldByDispatchScope for admitted items = (%q, %q), want empty", held["req-express"], held["req-ordinary"])
	}

	// Enable upstream_deps + split_children + followups + safety_repairs one by one / together.
	tr := true
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchScopeRules, runtimeconfig.DispatchScopeRulesConfig{
		SafetyRepairs: &tr,
		UpstreamDeps:  &tr,
		SplitChildren: &tr,
		Followups:     &tr,
	}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	_, held = planAndHeld()
	for _, admitted := range []string{"fixer-main-1", "defect-1", "heavy-repair-flagged", "dep-1", splitChildID, "followup-1"} {
		if held[admitted] != "" {
			t.Fatalf("HeldByDispatchScope(%s) with all rules enabled = %q, want empty", admitted, held[admitted])
		}
	}
	if held["req-other"] == "" {
		t.Fatal("req-other must still be paused when sources=[] even with all expansion rules enabled")
	}

	// Requests preset with upstream_deps disabled: req-other & fixer-1 admitted, dep-1 paused.
	fl := false
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.RequestIntakeSources, "whale", now.Add(2*time.Second), false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchScopeRules, runtimeconfig.DispatchScopeRulesConfig{
		UpstreamDeps: &fl,
	}, "whale", now.Add(2*time.Second), false); err != nil {
		t.Fatal(err)
	}
	_, held = planAndHeld()
	if held["req-other"] != "" || held["fixer-main-1"] != "" {
		t.Fatalf("requests mode held = (req-other:%q, fixer-main-1:%q), want empty", held["req-other"], held["fixer-main-1"])
	}
	if held["dep-1"] == "" {
		t.Fatal("dep-1 must be paused when upstream_deps=false in requests mode")
	}
}

func TestDispatchScopeUnpauseSyncDesignAdmitsSyncPlanPieces(t *testing.T) {
	t.Parallel()
	_ = event.Register(runtimeconfig.ChangedKind, "tillr-drain")
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC)
	storePath := filepath.Join(t.TempDir(), "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, spec := range []struct {
			id, state, source, designDoc string
		}{
			{"item-design-design-scoped-docs", "resolved-elsewhere", definition.IntakeSourceSyncDesign, "docs/design/scoped-docs.md"},
			{"item-scoped-docs-dr-1", "in-queue", definition.IntakeSourceSyncPlan, "docs/design/scoped-docs.md"},
			{"item-other-plan-p1", "in-queue", definition.IntakeSourceSyncPlan, "docs/design/other.md"},
		} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, design_doc, intake_source, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, ?, ?)`,
				spec.id, spec.id, spec.designDoc, spec.source, now.UnixMilli()); err != nil {
				return err
			}
			if spec.state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, spec.state, spec.id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.DispatchIntakeSources, runtimeconfig.RequestIntakeSources, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.SetDispatchScopeUnpaused(ctx, storePath, []string{"item-design-design-scoped-docs"}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	var heldChild, heldOther string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if heldChild, err = HeldByDispatchScope(r, "item-scoped-docs-dr-1"); err != nil {
			return err
		}
		if heldOther, err = HeldByDispatchScope(r, "item-other-plan-p1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if heldChild != "" {
		t.Fatalf("HeldByDispatchScope(item-scoped-docs-dr-1) = %q, want empty (transitively unpaused via sync-design parent)", heldChild)
	}
	if heldOther == "" {
		t.Fatal("HeldByDispatchScope(item-other-plan-p1) = empty, want intake-source-paused: sync-plan")
	}
}
