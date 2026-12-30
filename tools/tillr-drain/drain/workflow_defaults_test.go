package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr-run/run"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// defaultWorkflowSteps also supports the legacy one-run path; workflowSteps
// deliberately checks the two-node handoff and is not a single-run fixture.
type defaultWorkflowSteps struct{ *workflowSteps }

func (s *defaultWorkflowSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.Workflow != singleWorkerWorkflow && strings.Contains(req.RunID, "-n") {
		return s.workflowSteps.Run(ctx, req)
	}
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "built\n")
	runGit(s.t, target, "add", ".")
	runGit(s.t, target, "commit", "-qm", "build")
	report := "RESULT: done\n"
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(path, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}
func defaultWorkflowFixture(t *testing.T) (refusalLoopFixture, *Loop, *defaultWorkflowSteps) {
	f, l, old := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		return err
	})
	steps := &defaultWorkflowSteps{old}
	l.cfg.Steps = steps
	return f, l, steps
}

func TestSeatWorkflowDefaults(t *testing.T) {
	for _, tc := range []struct {
		block, want, source string
		nodes               int
	}{
		{"", "scout-then-build@v1", "default", 2},
		{"scout-then-build@v1", "scout-then-build@v1", "block", 2},
		{"single-worker@v1", "single-worker@v1", "block", 1},
	} {
		t.Run(tc.block, func(t *testing.T) {
			f, l, steps := defaultWorkflowFixture(t)
			l.cfg.WorkflowDefaults = map[string]string{"build": "scout-then-build@v1"}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='build', workflow=? WHERE item_id='item-a'`, tc.block)
				return err
			})
			result := &LoopResult{}
			for i := 0; i < 8; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			if len(steps.runs) != tc.nodes {
				t.Fatalf("runs: %d want %d", len(steps.runs), tc.nodes)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				env, err := item.Show(tx.Reader(), "item-a", f.root)
				if err != nil {
					return err
				}
				var payload struct {
					SelectedWorkflow string `json:"selected_workflow"`
					WorkflowSource   string `json:"workflow_source"`
				}
				if err = json.Unmarshal(env.Payload, &payload); err != nil {
					return err
				}
				if payload.SelectedWorkflow != tc.want || payload.WorkflowSource != tc.source {
					t.Fatalf("selection: %+v", payload)
				}
				return nil
			})
		})
	}
}

func TestSeatWorkflowDefaultInvalid(t *testing.T) {
	for _, tc := range []struct {
		ref, body string
		tracked   bool
		// startupErr is set when a tracked declared workflow fails compilation, which
		// NewLoop rejects at startup before any item is planned.
		startupErr string
	}{
		{"missing@v1", "", false, ""},
		{"untracked@v1", strings.ReplaceAll(workflowFixture, "scout-then-build", "untracked"), false, ""},
		{"invalid@v1", `{"name":"invalid","version":1,"stages":[],"edges":[]}`, true, "workflow-empty-stages"},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			f, l, _ := defaultWorkflowFixture(t)
			if tc.body != "" {
				writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows", tc.ref+".json"), tc.body)
			}
			if tc.tracked {
				runGit(t, f.root, "add", ".")
				runGit(t, f.root, "commit", "-qm", "invalid workflow")
			}
			l.cfg.WorkflowDefaults = map[string]string{"build": tc.ref}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='build',workflow='' WHERE item_id='item-a'`)
				return err
			})
			var startup bytes.Buffer
			cfg := l.cfg
			cfg.Report = &startup
			if tc.startupErr != "" {
				if _, err := NewLoop(cfg); err == nil || !strings.Contains(err.Error(), tc.startupErr) {
					t.Fatalf("startup error = %v, want %s", err, tc.startupErr)
				}
				return
			}
			if _, err := NewLoop(cfg); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(startup.String(), "workflow-invalid: workflows.default.build") {
				t.Fatalf("startup: %s", startup.String())
			}
			for _, p := range mustPlan(t, l) {
				if p.decision.ItemID == "item-a" && (p.decision.Action != ActionHold || !strings.Contains(p.decision.Reason, "workflow-invalid: workflows.default.build")) {
					t.Fatalf("hold: %+v", p.decision)
				}
			}
		})
	}
}

func TestSeatWorkflowDefaultPinned(t *testing.T) {
	f, l, steps := defaultWorkflowFixture(t)
	l.cfg.WorkflowDefaults = map[string]string{"build": "scout-then-build@v1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='build',workflow='' WHERE item_id='item-a'`)
		return err
	})
	result := &LoopResult{}
	if _, err := l.pass(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	l.cfg.WorkflowDefaults["build"] = "missing@v1"
	// Construct a fresh loop: the graph and selection must come from the store,
	// not from the old loop's memory or the repository's new default.
	var err error
	l, err = NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 2 {
		t.Fatalf("default changed graph: %+v", steps.runs)
	}
}

func TestSeatWorkflowTrunkFixerIsOneNode(t *testing.T) {
	f, l, steps := defaultWorkflowFixture(t)
	l.cfg.WorkflowDefaults = map[string]string{"build": "scout-then-build@v1"}
	id := TrunkFixerID(runGit(t, f.root, "rev-parse", "HEAD"))
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, id)
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat='build',allowed_paths='["tools/item-a/"]',body_ref='briefs/item-a.md' WHERE item_id=?`, id); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`)
		return err
	})
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == id {
			if p.decision.Action != ActionDispatch || p.decision.Workflow == nil || p.decision.Workflow.Name != "single-worker" || p.decision.WorkflowSource != "repair" {
				t.Fatalf("fixer graph: %+v", p.decision)
			}
		}
	}
	result := &LoopResult{}
	if _, err := l.pass(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if len(steps.runs) != 1 || !strings.HasSuffix(steps.runs[0].RunID, "-n1") {
		t.Fatalf("fixer runs: %+v", steps.runs)
	}
}

func TestSeatWorkflowNoDefault(t *testing.T) {
	f, l, steps := defaultWorkflowFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='build',workflow='' WHERE item_id='item-a'`)
		return err
	})
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 1 {
		t.Fatalf("legacy runs: %+v", steps.runs)
	}
}

func TestSplitPartWorkflowShortCircuitAndPreservation(t *testing.T) {
	defaults := map[string]string{"build": "planned-build@v1"}
	row := itemRow{
		ItemID:   "item-part-abc",
		Seat:     "build",
		Workflow: "planned-build@v1",
	}

	// Unstarted split part with no workflow_selections row short-circuits to single-worker@v1.
	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, t.TempDir(), row, defaults, nil)
	if err != nil || w == nil || w.Name != "single-worker" || len(w.Stages) != 1 || w.Stages[0].ID != "work" || selected != singleWorkerWorkflow || source != "split-part" {
		t.Fatalf("unstarted split part = (%v, %q, %q, %v), want (single-worker, %q, %q, nil)", w, selected, source, err, singleWorkerWorkflow, "split-part")
	}

	// In-flight split part with a recorded workflow_selections row preserves its graph.
	recordedGraph := `{"name":"planned-build","version":1,"stages":[{"id":"plan","kind":"agent","access":"read_only","seat":"plan"},{"id":"work","kind":"agent","access":"write","seat":"build"}],"edges":[{"from":"plan","to":"work"}]}`
	w, selected, source, err = selectWorkflowFromStored(storedWorkflowSelection{
		selected: "planned-build@v1",
		source:   "default",
		graph:    recordedGraph,
	}, t.TempDir(), row, defaults, nil)
	if err != nil || w == nil || len(w.Stages) != 2 || selected != "planned-build@v1" || source != "default" {
		t.Fatalf("in-flight split part = (%+v, %q, %q, %v), want preserved graph", w, selected, source, err)
	}
}

func TestCommentItemPinnedToSingleWorkerAheadOfDefaults(t *testing.T) {
	defaults := map[string]string{"design": "scouted-design@v1"}
	row := itemRow{ItemID: "item-comments-doc-1", Seat: "design"}
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		w, selected, source, err := selectWorkflow(tx.Reader(), f.root, row, defaults, l.cfg.Policy)
		if err != nil || w == nil || w.Name != "single-worker" || selected != singleWorkerWorkflow || source != "comment" {
			t.Fatalf("selectWorkflow comment pin = (%v, %q, %q, %v), want single-worker %q from comment", w, selected, source, err, singleWorkerWorkflow)
		}
		return nil
	})
	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{selected: "scouted-design@v1", source: "default"}, t.TempDir(), row, defaults, nil)
	if err != nil || w == nil || w.Name != "single-worker" || selected != singleWorkerWorkflow || source != "comment" {
		t.Fatalf("comment pin = (%v, %q, %q, %v), want single-worker %q from comment", w, selected, source, err, singleWorkerWorkflow)
	}
}

func TestCommentItemsQueueFIFOAfterFixerAheadOfRewriteAndExpress(t *testing.T) {
	f, _ := passFixture(t, "item-ordinary", "item-express", "rewrite-item-x", "item-comments-b-1", "fixer-main-z", "item-comments-a-1")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET express=1 WHERE item_id='item-express'; UPDATE items SET rank='000' WHERE item_id IN ('item-ordinary','item-express','rewrite-item-x')`); err != nil {
			return err
		}
		rows, err := readItems(tx.Reader())
		if err != nil {
			return err
		}
		var got []string
		for _, r := range rows {
			switch r.ItemID {
			case "item-ordinary", "item-express", "rewrite-item-x", "item-comments-b-1", "fixer-main-z", "item-comments-a-1":
				got = append(got, r.ItemID)
			}
		}
		// FIFO by creation (rowid), not by name: b-1 was filed before a-1.
		want := []string{"fixer-main-z", "item-comments-b-1", "item-comments-a-1", "rewrite-item-x", "item-express", "item-ordinary"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("queue order = %v, want %v", got, want)
		}
		return nil
	})
}

func TestWorkflowDefaultsDesignSingleWorkerAndInFlightScouted(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	for _, ref := range []string{"scouted-design@v1", "design-from-scouts@v1"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "workflows", ref+".json"))
		if err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows", ref+".json"), string(raw))
	}
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "tracked design workflows")

	// 1. A new design item with no explicit workflow defaults to single-worker@v1.
	designRow := itemRow{ItemID: "item-design-default", Seat: "design"}
	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, f.root, designRow, map[string]string{}, l.cfg.Policy)
	if err != nil || w == nil || w.Name != "single-worker" || selected != singleWorkerWorkflow || source != "implicit" {
		t.Fatalf("new design item default = (%v, %q, %q, %v), want single-worker@v1 (implicit)", w, selected, source, err)
	}

	// 2. Explicit opt-in to scouted-design@v1 still resolves scouted-design@v1.
	optInRow := itemRow{ItemID: "item-design-opt-in", Seat: "design", Workflow: "scouted-design@v1"}
	w, selected, source, err = selectWorkflowFromStored(storedWorkflowSelection{}, f.root, optInRow, map[string]string{}, l.cfg.Policy)
	if err != nil || w == nil || w.Name != "scouted-design" || len(w.Stages) != 2 || selected != "scouted-design@v1" || source != "block" {
		t.Fatalf("opt-in scouted-design = (%v, %q, %q, %v), want 2-stage scouted-design@v1", w, selected, source, err)
	}

	// 3. Stored in-flight items on scouted-design@v1 or design-from-scouts@v1 preserve their persisted graphs.
	scoutedW, err := loadWorkflow(f.root, "scouted-design@v1", l.cfg.Policy)
	if err != nil {
		t.Fatal(err)
	}
	scoutedGraph, err := json.Marshal(scoutedW)
	if err != nil {
		t.Fatal(err)
	}
	w, selected, source, err = selectWorkflowFromStored(storedWorkflowSelection{
		selected: "scouted-design@v1",
		source:   "default",
		graph:    string(scoutedGraph),
	}, f.root, designRow, map[string]string{}, l.cfg.Policy)
	if err != nil || w == nil || w.Name != "scouted-design" || len(w.Stages) != 2 || selected != "scouted-design@v1" {
		t.Fatalf("in-flight scouted-design = (%v, %q, %q, %v), want preserved 2-stage graph", w, selected, source, err)
	}

	fromScoutsW, err := loadWorkflowWith(f.root, "design-from-scouts@v1", l.cfg.Policy, map[string]any{"prompts": []any{"p1", "p2"}})
	if err != nil {
		t.Fatal(err)
	}
	fromScoutsGraph, err := json.Marshal(fromScoutsW)
	if err != nil {
		t.Fatal(err)
	}
	w, selected, source, err = selectWorkflowFromStored(storedWorkflowSelection{
		selected: "design-from-scouts@v1",
		source:   "default",
		graph:    string(fromScoutsGraph),
	}, f.root, designRow, map[string]string{}, l.cfg.Policy)
	if err != nil || w == nil || w.Name != "design-from-scouts" || len(w.Stages) != 3 || selected != "design-from-scouts@v1" {
		t.Fatalf("in-flight design-from-scouts = (%v, %q, %q, %v), want preserved 3-stage graph", w, selected, source, err)
	}
}

func TestSelectWorkflowRefreshesSingleWorkerSeatOnReopen(t *testing.T) {
	policy := &Policy{Seats: map[string]string{"design": "fixture", "plan": "fixture", "classify": "fixture"}}
	reopenedRow := itemRow{ItemID: "item-design-seat-profiles", Seat: "plan"}

	// 1. Frozen single-stage single-worker@v1 graph from Attempt 1 (seat=design) refreshes to row.Seat=plan.
	singleStageGraph := `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"design","access":"write"}],"edges":[]}`
	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{
		selected: singleWorkerWorkflow,
		source:   "implicit",
		graph:    singleStageGraph,
	}, t.TempDir(), reopenedRow, map[string]string{}, policy)
	if err != nil || w == nil || selected != singleWorkerWorkflow || source != "implicit" {
		t.Fatalf("single-stage reopened = (%v, %q, %q, %v), want single-worker@v1", w, selected, source, err)
	}
	if len(w.Stages) != 1 || w.Stages[0].ID != "work" || w.Stages[0].Seat != "plan" {
		t.Fatalf("single-stage reopened stages = %+v, want work stage with seat=plan", w.Stages)
	}

	// 2. Frozen two-stage single-worker@v1 graph (classify -> work) refreshes only the work stage seat to plan.
	twoStageGraph := `{"name":"single-worker","version":1,"stages":[{"id":"classify","kind":"agent","seat":"classify","access":"read_only"},{"id":"work","kind":"agent","seat":"design","access":"write"}],"edges":[{"from":"classify","to":"work"}]}`
	w, _, _, err = selectWorkflowFromStored(storedWorkflowSelection{
		selected: singleWorkerWorkflow,
		source:   "implicit",
		graph:    twoStageGraph,
	}, t.TempDir(), reopenedRow, map[string]string{}, policy)
	if err != nil || w == nil || len(w.Stages) != 2 {
		t.Fatalf("two-stage reopened = (%v, %v), want 2 stages", w, err)
	}
	if w.Stages[0].Seat != "classify" || w.Stages[1].Seat != "plan" {
		t.Fatalf("two-stage reopened seats = (%q, %q), want (classify, plan)", w.Stages[0].Seat, w.Stages[1].Seat)
	}

	// 3. Unmapped refreshed seat fails closed with workflow-unknown-seat.
	unmappedPolicy := &Policy{Seats: map[string]string{"design": "fixture"}}
	if _, _, _, err := selectWorkflowFromStored(storedWorkflowSelection{
		selected: singleWorkerWorkflow,
		source:   "implicit",
		graph:    singleStageGraph,
	}, t.TempDir(), reopenedRow, map[string]string{}, unmappedPolicy); err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat") {
		t.Fatalf("unmapped seat err = %v, want workflow-unknown-seat", err)
	}

	// 4. Non-single-worker graphs keep their stored stage seats.
	scoutedGraph := `{"name":"scouted-design","version":1,"stages":[{"id":"scout","kind":"agent","seat":"scout","access":"read_only"},{"id":"work","kind":"agent","seat":"design","access":"write"}],"edges":[{"from":"scout","to":"work"}]}`
	w, _, _, err = selectWorkflowFromStored(storedWorkflowSelection{
		selected: "scouted-design@v1",
		source:   "default",
		graph:    scoutedGraph,
	}, t.TempDir(), reopenedRow, map[string]string{}, policy)
	if err != nil || w == nil || len(w.Stages) != 2 || w.Stages[1].Seat != "design" {
		t.Fatalf("scouted-design seats = %+v, err=%v, want preserved design seat", w, err)
	}
}

func TestSelectWorkflowRefreshesDefaultAndPreservesExplicit(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["build"] = "fixture"
	l.cfg.Policy.Seats["scout"] = "fixture"

	oldGraph := `{"name":"planned-build","version":1,"stages":[{"id":"plan","kind":"agent","seat":"plan","access":"read_only"},{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[{"from":"plan","to":"work"}]}`
	singleGraph := `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`
	queuedRow := itemRow{ItemID: "item-a", Seat: "build", State: StateInQueue}

	// (a) Stored "default" or "implicit" selections re-route when [workflows.default] changes.
	for _, tc := range []struct {
		name           string
		stored         storedWorkflowSelection
		newDefault     string
		wantName       string
		wantStageCount int
	}{
		{
			name:           "default_to_new_workflow",
			stored:         storedWorkflowSelection{selected: "planned-build@v1", source: "default", graph: oldGraph},
			newDefault:     "scout-then-build@v1",
			wantName:       "scout-then-build",
			wantStageCount: 2,
		},
		{
			name:           "implicit_to_new_workflow",
			stored:         storedWorkflowSelection{selected: singleWorkerWorkflow, source: "implicit", graph: singleGraph},
			newDefault:     "scout-then-build@v1",
			wantName:       "scout-then-build",
			wantStageCount: 2,
		},
		{
			name:           "default_to_single_worker",
			stored:         storedWorkflowSelection{selected: "planned-build@v1", source: "default", graph: oldGraph},
			newDefault:     singleWorkerWorkflow,
			wantName:       "single-worker",
			wantStageCount: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, selected, source, err := selectWorkflowFromStored(tc.stored, f.root, queuedRow, map[string]string{"build": tc.newDefault}, l.cfg.Policy)
			if err != nil || w == nil {
				t.Fatalf("selectWorkflowFromStored = (%v, %q, %q, %v), want %s", w, selected, source, err, tc.newDefault)
			}
			if selected != tc.newDefault || source != "default" || w.Name != tc.wantName || len(w.Stages) != tc.wantStageCount {
				t.Fatalf("got (name=%q stages=%d selected=%q source=%q), want (name=%q stages=%d selected=%q source=default)",
					w.Name, len(w.Stages), selected, source, tc.wantName, tc.wantStageCount, tc.newDefault)
			}
		})
	}

	// (b) Explicit stored selections stay pinned even when [workflows.default] changes.
	for _, explicitSource := range []string{"override", "block", "request", "item", "manual"} {
		t.Run("explicit_"+explicitSource, func(t *testing.T) {
			w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{
				selected: "planned-build@v1",
				source:   explicitSource,
				graph:    oldGraph,
			}, f.root, queuedRow, map[string]string{"build": "scout-then-build@v1"}, l.cfg.Policy)
			if err != nil || w == nil {
				t.Fatalf("selectWorkflowFromStored = (%v, %q, %q, %v), want pinned planned-build@v1", w, selected, source, err)
			}
			if selected != "planned-build@v1" || source != explicitSource || w.Name != "planned-build" {
				t.Fatalf("explicit selection drifted: (name=%q selected=%q source=%q), want (planned-build, planned-build@v1, %q)",
					w.Name, selected, source, explicitSource)
			}
		})
	}

	// (c) In-flight items stay pinned even when source is "default".
	inFlightRow := itemRow{ItemID: "item-a", Seat: "build", State: StateInProgress}
	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{
		selected: "planned-build@v1",
		source:   "default",
		graph:    oldGraph,
	}, f.root, inFlightRow, map[string]string{"build": "scout-then-build@v1"}, l.cfg.Policy)
	if err != nil || w == nil || selected != "planned-build@v1" || source != "default" || w.Name != "planned-build" {
		t.Fatalf("in-flight item drifted: (%v, %q, %q, %v), want pinned planned-build@v1", w, selected, source, err)
	}

	// (d) recordWorkflowSelection updates a stored default/implicit row when re-routed,
	// without overwriting an explicit row.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-a','planned-build@v1','default',?)`, oldGraph); err != nil {
			return err
		}
		newW, err := loadDefaultWorkflow(f.root, "build", "scout-then-build@v1", l.cfg.Policy)
		if err != nil {
			return err
		}
		if err := recordWorkflowSelection(tx, Decision{ItemID: "item-a", SelectedWorkflow: "scout-then-build@v1", WorkflowSource: "default", Workflow: newW, Attempt: 1}); err != nil {
			return err
		}
		wf, src, _, err := item.ReadWorkflowSelection(tx.Reader(), "item-a")
		if err != nil {
			return err
		}
		if wf != "scout-then-build@v1" || src != "default" {
			t.Fatalf("updated default selection = (%q, %q), want (scout-then-build@v1, default)", wf, src)
		}
		return nil
	})
}

func TestSelectWorkflowRefreshesLegacyRequestBlockSelection(t *testing.T) {
	f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	const newDefault = "work-then-judge@v1"
	legacyGraph := `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","timeout_ms":900000}],"edges":[]}`

	for _, tc := range []struct {
		name   string
		row    itemRow
		stored storedWorkflowSelection
	}{
		{
			name: "request intake source",
			row: itemRow{ItemID: "item-a", Seat: "build", State: StateInQueue,
				Workflow: singleWorkerWorkflow, IntakeSource: item.IntakeSourceRequest},
			stored: storedWorkflowSelection{selected: singleWorkerWorkflow, source: "block", graph: legacyGraph},
		},
		{
			name: "legacy request without intake source",
			row: itemRow{ItemID: "item-request-legacy", Seat: "build", State: StateInQueue,
				Workflow: singleWorkerWorkflow},
			stored: storedWorkflowSelection{selected: singleWorkerWorkflow, source: "block", graph: legacyGraph},
		},
		{
			name: "legacy request never planned",
			row: itemRow{ItemID: "item-request-unplanned", Seat: "build", State: StateInQueue,
				Workflow: singleWorkerWorkflow},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, selected, source, err := selectWorkflowFromStored(tc.stored, f.root, tc.row, map[string]string{"build": newDefault}, l.cfg.Policy)
			if err != nil {
				t.Fatal(err)
			}
			if w == nil || selected != newDefault || source != "default" || len(w.Stages) != 2 {
				t.Fatalf("selection = (%+v, %q, %q), want two-stage %s default", w, selected, source, newDefault)
			}
		})
	}

	t.Run("in flight remains pinned", func(t *testing.T) {
		row := itemRow{ItemID: "item-request-running", Seat: "build", State: StateInProgress,
			Workflow: singleWorkerWorkflow, IntakeSource: item.IntakeSourceRequest}
		w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{
			selected: singleWorkerWorkflow, source: "block", graph: legacyGraph,
		}, f.root, row, map[string]string{"build": newDefault}, l.cfg.Policy)
		if err != nil || w == nil || selected != singleWorkerWorkflow || source != "block" || len(w.Stages) != 1 {
			t.Fatalf("in-flight request drifted: (%+v, %q, %q, %v)", w, selected, source, err)
		}
	})

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow=?,intake_source=? WHERE item_id='item-a'`,
			singleWorkerWorkflow, item.IntakeSourceRequest); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-a',?,?,?)`,
			singleWorkerWorkflow, "block", legacyGraph)
		return err
	})
	l.cfg.WorkflowDefaults = map[string]string{"build": newDefault}
	l.cfg.DefaultNodeTimeoutMS = 2700000
	planned := mustPlanItem(t, l, "item-a").decision
	if planned.WorkflowSource == "block" || planned.RunRequest == nil {
		t.Fatalf("planned legacy request = %+v, want re-resolved charter default dispatch", planned)
	}
	if planned.RunRequest.TimeoutMS != 2700000 {
		t.Fatalf("legacy request timeout = %d, want 2700000 (charter default)", planned.RunRequest.TimeoutMS)
	}
}

func TestRecordWorkflowSelectionReclassifiesLegacyRequestBlock(t *testing.T) {
	f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	const newDefault = "work-then-judge@v1"
	oldGraph := `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-a',?,?,?)`,
			singleWorkerWorkflow, "block", oldGraph); err != nil {
			return err
		}
		w, err := loadDefaultWorkflow(f.root, "build", newDefault, l.cfg.Policy)
		if err != nil {
			return err
		}
		if err := recordWorkflowSelection(tx, Decision{ItemID: "item-a", SelectedWorkflow: newDefault,
			WorkflowSource: "default", Workflow: w}); err != nil {
			return err
		}
		var selected, source, graph string
		if err := tx.Reader().QueryRow(`SELECT workflow,source,graph FROM workflow_selections WHERE item_id='item-a'`).Scan(&selected, &source, &graph); err != nil {
			return err
		}
		if selected != newDefault || source != "default" || graph == oldGraph {
			t.Fatalf("recorded selection = (%q, %q, %q), want refreshed %s graph", selected, source, graph, newDefault)
		}
		return nil
	})
}

func judgedDefaultFixture(t *testing.T, allowed string) (refusalLoopFixture, *Loop, *workThenJudgeNormalFailSteps) {
	t.Helper()
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	l.cfg.WorkflowDefaults = map[string]string{"build": "work-then-judge@v1", "tricky": "work-then-judge@v1"}
	l.cfg.Policy.Seats["tricky"] = "fixture"
	setAllowedPaths(t, f, allowed)
	steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base}
	l.cfg.Steps = steps
	return f, l, steps
}

func setAllowedPaths(t *testing.T, f refusalLoopFixture, allowed string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths=?, body_ref='' WHERE item_id='item-a'`, allowed)
		return err
	})
}

func passUntilRuns(t *testing.T, l *Loop, steps *workThenJudgeNormalFailSteps, want int) []string {
	t.Helper()
	result := &LoopResult{}
	var nodes []string
	for i := 0; i < 8 && len(nodes) < want; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
		steps.mu.Lock()
		nodes = nodes[:0]
		for _, req := range steps.runs {
			nodes = append(nodes, req.NodeID)
		}
		steps.mu.Unlock()
	}
	return nodes
}

// TestWorkflowDefaultJudgedBuildDispatch checks the planned graph for a work-then-judge
// default: a routine anchored build gets one worker, and every judged selection keeps both
// stages.
func TestWorkflowDefaultJudgedBuildDispatch(t *testing.T) {
	const ref = "work-then-judge@v1"
	for _, tc := range []struct {
		name, seat, block, allowed, selected, source string
		stages                                       int
	}{
		{"routine build", "build", "", `["tools/item-a/"]`, singleWorkerWorkflow, "implicit", 1},
		{"unanchored build", "build", "", `[]`, ref, "default", 2},
		{"explicit build", "build", ref, `["tools/item-a/"]`, ref, "block", 2},
		{"tricky", "tricky", "", `["tools/item-a/"]`, ref, "default", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := judgedDefaultFixture(t, tc.allowed)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat=?, workflow=? WHERE item_id='item-a'`, tc.seat, tc.block)
				return err
			})
			d := mustPlanItem(t, l, "item-a").decision
			if d.SelectedWorkflow != tc.selected || d.WorkflowSource != tc.source || len(d.Workflow.Stages) != tc.stages {
				t.Fatalf("selection = (%q, %q, %d stages), want (%q, %q, %d)", d.SelectedWorkflow, d.WorkflowSource, len(d.Workflow.Stages), tc.selected, tc.source, tc.stages)
			}
			if d.Workflow.Stages[0].ID != "work" || d.Workflow.Stages[0].Seat != tc.seat {
				t.Fatalf("first stage = %+v, want work on %s", d.Workflow.Stages[0], tc.seat)
			}
		})
	}
}

// TestWorkflowDefaultFastPathSurvivesRestart checks that the stored one-worker graph is the
// one a restarted loop reads for the in-progress item, although the default is still judged.
func TestWorkflowDefaultFastPathSurvivesRestart(t *testing.T) {
	f, l, steps := judgedDefaultFixture(t, `["tools/item-a/"]`)
	if nodes := passUntilRuns(t, l, steps, 1); len(nodes) != 1 || nodes[0] != "work" {
		t.Fatalf("runs = %v, want [work]", nodes)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		row := itemRow{ItemID: "item-a", Seat: "build", State: StateInProgress}
		w, selected, source, err := selectWorkflow(r, f.root, row, l.cfg.WorkflowDefaults, l.cfg.Policy)
		if err != nil || w == nil || len(w.Stages) != 1 || selected != singleWorkerWorkflow || source != "implicit" {
			t.Fatalf("restarted selection = (%+v, %q, %q, %v), want the stored one-worker graph", w, selected, source, err)
		}
		return nil
	})
}

// TestWorkflowDefaultJudgedGraphStaysFrozen dispatches an unanchored item on the judged
// default, then makes it look routine. A restarted loop must still run the judge, and a
// rejection must return to the judged graph rather than collapse to one worker.
func TestWorkflowDefaultJudgedGraphStaysFrozen(t *testing.T) {
	f, l, steps := judgedDefaultFixture(t, `[]`)
	steps.rejectAttempts = 1
	if nodes := passUntilRuns(t, l, steps, 1); len(nodes) != 1 || nodes[0] != "work" {
		t.Fatalf("runs = %v, want [work]", nodes)
	}
	setAllowedPaths(t, f, `["tools/item-a/"]`)
	l, err := NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if nodes := passUntilRuns(t, l, steps, 4); strings.Join(nodes, ",") != "work,judge,work,judge" {
		t.Fatalf("runs = %v, want the judged graph on both attempts", nodes)
	}
}

const poisonedWorkflowSelectionGraph = `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`

func TestRecordWorkflowSelectionRejectsMismatchedGraph(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	var w Workflow
	if err := json.Unmarshal([]byte(poisonedWorkflowSelectionGraph), &w); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := Decision{ItemID: "item-a", SelectedWorkflow: "work-then-judge@v1", WorkflowSource: "default", Workflow: &w}
		if err := recordWorkflowSelection(tx, d); err == nil || !strings.Contains(err.Error(), "does not match selection") {
			t.Fatalf("recordWorkflowSelection = %v, want identity error", err)
		}
		var rows int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM workflow_selections WHERE item_id='item-a'`).Scan(&rows); err != nil {
			return err
		}
		if rows != 0 {
			t.Fatalf("stored %d selections after rejecting the graph", rows)
		}
		return nil
	})
}

func TestWorkflowSelectionRepairsPoisonedSameLabelGraph(t *testing.T) {
	f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	l.cfg.Policy.Seats["tricky"] = "fixture"
	const ref = "work-then-judge@v1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-a',?,'default',?)`, ref, poisonedWorkflowSelectionGraph)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		selected, source, graph, err := item.ReadWorkflowSelection(tx.Reader(), "item-a")
		if err != nil {
			return err
		}
		stored := storedWorkflowSelection{selected: selected, source: source, graph: graph}
		row := itemRow{ItemID: "item-a", Seat: "tricky", State: StateInQueue}
		w, selected, source, err := selectWorkflowFromStored(stored, f.root, row, map[string]string{"tricky": ref}, l.cfg.Policy)
		if err != nil || w == nil || selected != ref || source != "default" || w.Name != "work-then-judge" || w.Version != 1 || w.Stages[0].ID != "work" || w.Stages[0].Seat != "tricky" {
			t.Fatalf("reloaded selection = (%+v, %q, %q, %v), want %s on tricky", w, selected, source, err, ref)
		}
		return recordWorkflowSelection(tx, Decision{ItemID: row.ItemID, SelectedWorkflow: selected, WorkflowSource: source, Workflow: w, Attempt: 2})
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		selected, source, graph, err := item.ReadWorkflowSelection(tx.Reader(), "item-a")
		if err != nil {
			return err
		}
		var w Workflow
		if err := json.Unmarshal([]byte(graph), &w); err != nil {
			return err
		}
		if selected != ref || source != "default" || w.Name != "work-then-judge" || w.Version != 1 || w.Stages[0].ID != "work" || w.Stages[0].Seat != "tricky" {
			t.Fatalf("persisted selection = (%q, %q, %s), want %s on tricky", selected, source, graph, ref)
		}
		return nil
	})
}

func TestSelectWorkflowFromStoredReloadsPoisonedPinnedSelection(t *testing.T) {
	f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	l.cfg.Policy.Seats["tricky"] = "fixture"
	row := itemRow{ItemID: "item-a", Seat: "tricky", State: StateInQueue}
	defaults := map[string]string{"tricky": singleWorkerWorkflow}
	for _, source := range []string{"block", "item"} {
		stored := storedWorkflowSelection{selected: "work-then-judge@v1", source: source, graph: poisonedWorkflowSelectionGraph}
		w, selected, gotSource, err := selectWorkflowFromStored(stored, f.root, row, defaults, l.cfg.Policy)
		if err != nil || w == nil || selected != stored.selected || gotSource != source || w.Name != "work-then-judge" || w.Stages[0].Seat != "tricky" {
			t.Fatalf("pinned %s selection = (%+v, %q, %q, %v), want work-then-judge on tricky", source, w, selected, gotSource, err)
		}
	}
	stored := storedWorkflowSelection{selected: "unavailable-workflow@v1", source: "item", graph: poisonedWorkflowSelectionGraph}
	if w, _, _, err := selectWorkflowFromStored(stored, f.root, row, defaults, l.cfg.Policy); w != nil || err == nil || !strings.Contains(err.Error(), "cannot be reloaded") {
		t.Fatalf("unrecoverable pin = (%+v, %v), want reload error", w, err)
	}
}
