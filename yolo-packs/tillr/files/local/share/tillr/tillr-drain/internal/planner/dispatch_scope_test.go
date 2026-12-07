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
