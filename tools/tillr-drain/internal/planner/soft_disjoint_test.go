package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type disjointRow struct {
	id        string
	allowed   []string
	title     string
	express   bool
	exclusive bool
	running   bool
	blockedBy string
}

// planDisjoint seeds rows in rank order, plans one pass over lanes free lanes and answers
// the decisions in the order the planner returned them.
func planDisjoint(t *testing.T, lanes int, derived DerivedPathInputs, rows ...disjointRow) []Decision {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pid := os.Getpid()
	start, err := run.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var free []string
	for i := range lanes {
		free = append(free, fmt.Sprintf("lane-%d", i+1))
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i, row := range rows {
			allowed := ""
			if row.allowed != nil {
				raw, err := json.Marshal(row.allowed)
				if err != nil {
					return err
				}
				allowed = string(raw)
			}
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, exclusive, allowed_paths, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, ?, ?, ?, 1)`,
				row.id, row.title, fmt.Sprintf("r-%05d", i), row.express, row.exclusive, allowed); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", row.id, map[string]any{"item_id": row.id, "state": "in-queue"}, now); err != nil {
				return err
			}
			if row.blockedBy != "" {
				if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, 'blocked_by')`, row.id, row.blockedBy); err != nil {
					return err
				}
			}
			if !row.running {
				continue
			}
			runID, lane := "run-"+row.id, fmt.Sprintf("lane-%d", 90+i)
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'pi', 'build', ?, 'running', ?, 0, 'running', ?, ?)`,
				runID, row.id, lane, now.UnixMilli()-1000, pid, start); err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]any{"decision": map[string]any{
				"item_id": row.id, "lane_id": lane, "run_request": map[string]any{"run_id": runID, "backend": "pi"},
			}})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(?, 'drain.started', 'run', ?, ?)`, now.UnixMilli(), runID, string(payload)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pol := &policyPkg.Policy{
		Root:     dir,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "./pi"}},
		Seats:    map[string]string{"build": "pi"},
	}
	var out []Decision
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: now.Format(time.RFC3339), Root: dir, AvailableLanes: &free, DerivedPaths: derived}, pol, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func dispatchedIDs(decisions []Decision) []string {
	var ids []string
	for _, d := range decisions {
		if d.Action == drainmodel.ActionDispatch {
			ids = append(ids, d.ItemID)
		}
	}
	return ids
}

func decisionFor(t *testing.T, decisions []Decision, id string) Decision {
	t.Helper()
	for _, d := range decisions {
		if d.ItemID == id {
			return d
		}
	}
	t.Fatalf("no decision for %s", id)
	return Decision{}
}

func TestDisjointPreferenceSelectsAmongReadyPeers(t *testing.T) {
	t.Parallel()
	hot, other, third := []string{"src/hot.go"}, []string{"src/other.go"}, []string{"src/third.go"}
	running := disjointRow{id: "item-running", allowed: hot, running: true}
	for _, tc := range []struct {
		name  string
		lanes int
		rows  []disjointRow
		want  []string
	}{
		{"the first disjoint peer passes an overlap with a running item", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2", allowed: other}, {id: "item-3", allowed: third}}, []string{"item-2"}},
		{"with no disjoint peer the queue-first overlap dispatches", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2", allowed: hot}}, []string{"item-1"}},
		{"one pass does not plan two overlapping items while a disjoint one waits", 2,
			[]disjointRow{{id: "item-1", allowed: hot}, {id: "item-2", allowed: hot}, {id: "item-3", allowed: other}}, []string{"item-1", "item-3"}},
		{"a free lane is never left idle for an overlap", 3,
			[]disjointRow{{id: "item-1", allowed: hot}, {id: "item-2", allowed: hot}, {id: "item-3", allowed: other}}, []string{"item-1", "item-2", "item-3"}},
		{"an unknown touch-set keeps its place", 1,
			[]disjointRow{running, {id: "item-1"}, {id: "item-2", allowed: other}}, []string{"item-1"}},
		{"an unknown touch-set is not a disjoint peer", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2"}}, []string{"item-1"}},
		{"a directory fence predicts no file", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2", allowed: []string{"src/"}}}, []string{"item-1"}},
		{"files named in the title are a touch-set", 1,
			[]disjointRow{running, {id: "item-1", title: "fix `src/hot.go`."}, {id: "item-2", title: "fix src/other.go"}}, []string{"item-2"}},
		{"a peer whose dependency is unmet takes no slot", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2", allowed: other, blockedBy: "item-running"}, {id: "item-3", allowed: third}}, []string{"item-3"}},
		{"a trunk fixer is not passed over", 1,
			[]disjointRow{running, {id: "fixer-main-abc123", allowed: hot}, {id: "item-2", allowed: other}}, []string{"fixer-main-abc123"}},
		{"an express item is not passed over", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot, express: true}, {id: "item-2", allowed: other}}, []string{"item-1"}},
		{"ordinary work does not pass a dependency blocker", 1,
			[]disjointRow{running, {id: "item-1", allowed: hot}, {id: "item-2", allowed: hot, blockedBy: "item-1"}, {id: "item-3", allowed: other}}, []string{"item-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decisions := planDisjoint(t, tc.lanes, DerivedPathInputs{}, tc.rows...)
			if got := dispatchedIDs(decisions); !slices.Equal(got, tc.want) {
				t.Fatalf("dispatched %v, want %v", got, tc.want)
			}
			if len(decisions) != len(tc.rows) {
				t.Fatalf("%d decisions for %d items", len(decisions), len(tc.rows))
			}
			for _, d := range decisions {
				if d.Reason == drainmodel.ReasonPathHeld {
					t.Fatalf("%s is held on %s: the preference must never hold", d.ItemID, d.Reason)
				}
			}
		})
	}
}

func TestDisjointPreferenceRecordsWhatItSaw(t *testing.T) {
	t.Parallel()
	rows := []disjointRow{
		{id: "item-running", allowed: []string{"src/hot.go"}, running: true},
		{id: "item-1", allowed: []string{"src/hot.go"}},
		{id: "item-2", allowed: []string{"src/other.go"}},
	}
	decisions := planDisjoint(t, 1, DerivedPathInputs{}, rows...)
	got := decisionFor(t, decisions, "item-2").AntiCollision
	if got == nil || got.Source != TouchSourceRequest || got.Confidence != TouchConfidenceInferred || got.Contended != nil ||
		got.Skipped == nil || got.Skipped.ItemID != "item-1" || got.Skipped.Holder != "item-running" || !slices.Equal(got.Skipped.Paths, []string{"src/hot.go"}) {
		t.Fatalf("preferred dispatch recorded %+v", got)
	}
	skipped := decisionFor(t, decisions, "item-1")
	if skipped.Action != drainmodel.ActionHold || skipped.Position != "queued" || skipped.AntiCollision != nil {
		t.Fatalf("skipped item = %s/%s position %s, want an ordinary queued capacity wait", skipped.Action, skipped.Reason, skipped.Position)
	}
	// The running item's decision comes first and is blank here: package drain registers the
	// hook that fills it in.
	if ids := []string{decisions[1].ItemID, decisions[2].ItemID}; len(decisions) != 3 || !slices.Equal(ids, []string{"item-1", "item-2"}) {
		t.Fatalf("decisions are returned as %v, want queue order", ids)
	}

	fallback := decisionFor(t, planDisjoint(t, 1, DerivedPathInputs{}, rows[:2]...), "item-1").AntiCollision
	if fallback == nil || fallback.Skipped != nil || fallback.Contended == nil || fallback.Contended.Holder != "item-running" {
		t.Fatalf("fallback dispatch recorded %+v", fallback)
	}
	unknown := decisionFor(t, planDisjoint(t, 1, DerivedPathInputs{}, rows[0], disjointRow{id: "item-1"}), "item-1").AntiCollision
	if unknown == nil || unknown.Source != TouchSourceUnknown || unknown.Confidence != TouchConfidenceNone {
		t.Fatalf("unknown dispatch recorded %+v", unknown)
	}
}

func TestDisjointPreferenceIgnoresTrustedDerivedPaths(t *testing.T) {
	t.Parallel()
	rows := []disjointRow{
		{id: "item-running", allowed: []string{"src/a.go", "gen/out.go"}, running: true},
		{id: "item-1", allowed: []string{"src/b.go", "gen/out.go"}},
		{id: "item-2", allowed: []string{"src/c.go"}},
	}
	for _, tc := range []struct {
		name    string
		derived DerivedPathInputs
		want    string
	}{
		{"both sides loaded one revision", DerivedPathInputs{PlannerRevision: "r1", LanderRevision: "r1", Patterns: []string{"gen/**"}}, "item-1"},
		{"the revisions differ", DerivedPathInputs{PlannerRevision: "r1", LanderRevision: "r2", Patterns: []string{"gen/**"}}, "item-2"},
		{"nothing is configured", DerivedPathInputs{}, "item-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := dispatchedIDs(planDisjoint(t, 1, tc.derived, rows...)); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("dispatched %v, want %s", got, tc.want)
			}
		})
	}
}

func TestTouchSetSourcePrecedenceAndDerivedCandidate(t *testing.T) {
	t.Parallel()
	it := ItemRow{ItemID: "item-1", Seat: "design", Title: "fix src/title.go", DesignDoc: "docs/a.md"}
	p := &planner{Root: t.TempDir(), OwnPaths: map[string][]string{}, committedBase: map[string]bool{}}
	p.Tick.DerivedPaths = DerivedPathInputs{PlannerRevision: "r1", LanderRevision: "r1", Patterns: []string{"gen/*"}}
	check := func(source string, want ...string) {
		t.Helper()
		got := p.newSoftDisjoint(nil, nil, nil, nil, nil).predict(it, Decision{})
		if got.source != source || !slices.Equal(got.paths, want) {
			t.Fatalf("touch-set = %+v, want %s %v", got, source, want)
		}
	}
	check(TouchSourceStatic, "docs/a.md")
	it.Delivery.Kind, it.Delivery.WritePaths = "repo", []string{"src/declared.go", "gen/declared.go"}
	check(TouchSourceDelivery, "src/declared.go")
	p.OwnPaths[it.ItemID], p.committedBase[it.ItemID] = []string{"src/committed.go", "gen/committed.go"}, true
	check(TouchSourceCandidate, "src/committed.go")
}
