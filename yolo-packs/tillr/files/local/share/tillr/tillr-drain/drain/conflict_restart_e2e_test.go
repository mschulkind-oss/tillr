package drain_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/store"
)

type briefCapturingStager struct {
	t      *testing.T
	inner  drain.Stager
	root   string
	specs  []drain.StageSpec
	briefs []string
	limit  int
	stop   context.CancelFunc
}

func (s *briefCapturingStager) Stage(ctx context.Context, spec drain.StageSpec) error {
	s.specs = append(s.specs, spec)
	if s.stop != nil && len(s.specs) > s.limit {
		s.stop()
	}
	if err := s.inner.Stage(ctx, spec); err != nil {
		if s.t != nil {
			s.t.Logf("stage %s error: %v", spec.RunID, err)
		}
		return err
	}
	raw, err := os.ReadFile(filepath.Join(s.root, spec.LaneID, drain.BriefFile))
	if err == nil {
		s.briefs = append(s.briefs, string(raw))
	} else {
		s.briefs = append(s.briefs, "")
	}
	return nil
}

// TestWorkflowSecondIdenticalConflictRestartsFromFirstStageAndThirdRoutesToDesign tests
// D-JL12 end-to-end through Loop.Run with a two-stage workflow (plan -> build) and real
// LaneStager brief rendering:
//   - stage 2 (build) hits squash-conflict on moved trunk, then two returned build
//     runs conflict with identical evidence;
//   - the loop discards the candidate, resets the lane to trunk, and the planner dispatches
//     a fresh attempt starting at stage 1 (plan), whose rendered brief carries body_ref,
//     states the earlier attempt conflicted twice, names base.txt, and omits conflict-fix
//     instructions and markers;
//   - the fresh attempt's conflict returns to design even with a body_ref, while the
//     fourth charge makes the breaker the binding hold.
func TestWorkflowSecondIdenticalConflictRestartsFromFirstStageAndThirdRoutesToDesign(t *testing.T) {
	adapter := stub(t, "adapter", counting+`case "$TILLR_RUN_ID" in
 *-n1)
  printf 'RESULT: done\n'
  exit 0 ;;
 *)
  echo candidate > base.txt
  git add base.txt
  git -c user.name=stub -c user.email=stub@example.invalid commit -qm "candidate $TILLR_RUN_ID"
  printf 'RESULT: done\n' ;;
esac
`)
	f := newLoopFixture(t, adapter)
	fixtureAt(t, f.store, envelope("item.record", "item-item-041", map[string]any{
		"item_id": "item-041", "title": "the item item-041", "state": "in-queue",
		"allowed_paths": []string{"base.txt"},
		"criteria":      []any{map[string]any{"criterion_id": "c1", "text": "Update base.txt."}},
		"body_ref":      "docs/work.md#work",
	}))
	f.policy.Seats = map[string]string{"plan": "fixture", "build": "fixture", "design": "fixture"}
	// Keep the design route mapped, but leave the breaker investigation queued.
	// The fixture adapter only models the original item's plan and build stages.
	f.policy.SeatCaps = map[string]int{"design": 0}
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.root, "config/tillr/workflows/plan-then-build@v1.json"),
		`{"name":"plan-then-build","version":1,"stages":[{"id":"plan","kind":"agent","seat":"plan","access":"read_only"},{"id":"build","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"plan","to_node":"build"}]}`)
	if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.root, "docs/work.md"), "# Work\n\n## work\n\n<!-- tillr: item id=\"item-041\" paths=\"base.txt\" workflow=\"plan-then-build@v1\" -->\n- **c1:** Update base.txt.\n")
	git(t, f.root, "add", ".")
	git(t, f.root, "commit", "-qm", "workflow and document")

	ctx := context.Background()
	s, err := store.Open(ctx, f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='plan', workflow='plan-then-build@v1', body_ref='docs/work.md#work' WHERE item_id='item-041'`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	conflict := landingEnvelope(t, "squash-conflict", []string{"CONFLICT (content): Merge conflict in base.txt"})
	land := conflictLandScript(t, f.root, conflict, conflict, 1)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stage := &briefCapturingStager{
		t: t,
		inner: &drain.LaneStager{
			Root:     f.root,
			LaneRoot: f.laneRoot,
			Store:    f.store,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		},
		root:  f.laneRoot,
		limit: 9,
		stop:  cancel,
	}
	budget := &conflictBudgetStager{Stager: stage, storePath: f.store}
	steps := f.steps(t, always(t, "gate", 0), land, always(t, "verdict", 0))
	loop, err := drain.NewLoop(drain.LoopConfig{
		ExitWhenDrained: true,
		Root:            f.root,
		Store:           f.store,
		LaneRoot:        f.laneRoot,
		QuestionsCmd:    []string{"sh", "-c", `printf '%s' '{"index":{"documents":[]}}'`},
		Lanes:           []string{"lane-1"},
		Policy:          f.policy,
		Steps:           steps,
		Stage:           budget,
		Now:             steps.Now,
		Report:          os.Stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := loop.Run(runCtx)
	if err != nil {
		t.Fatalf("loop failed: %v (staged %d)", err, len(stage.specs))
	}

	// Expected dispatches:
	// 0: attempt 1 stage 1 (plan)
	// 1: attempt 1 stage 2 (build) -> squash-conflict on moved trunk
	// 2: attempt 2 stage 2 (build, in-place repair per D-TCC2) -> squash-conflict (base == trunk, no markers)
	// 3: attempt 3 stage 2 (build, in-place repair) -> squash-conflict (identical to 2 -> restart!)
	// 4: fresh restart stage 1 (plan)
	// 5: fresh restart stage 2 (build) -> fourth squash-conflict (whale park and breaker hold)
	if len(stage.specs) != 6 {
		var ids []string
		for _, sp := range stage.specs {
			nodeID := ""
			if sp.Node != nil {
				nodeID = sp.Node.ID
			}
			ids = append(ids, fmt.Sprintf("%s(node=%s)", sp.RunID, nodeID))
		}
		t.Fatalf("staged %d run(s) %v, want 6 (plan, build, returned build x2, restart-plan, restart-build): %s", len(stage.specs), ids, result.Detail)
	}
	if stage.specs[2].Returned == nil || stage.specs[2].Returned.Cause != drain.RefusalConflict {
		t.Fatalf("returned run did not carry RefusalConflict: %+v", stage.specs[2].Returned)
	}
	if stage.specs[2].Node == nil || stage.specs[2].Node.ID != "build" {
		t.Fatalf("first RefusalConflict did not route in-place to build stage: %+v", stage.specs[2].Node)
	}
	restartPlan := stage.specs[4]
	if restartPlan.Node == nil || restartPlan.Node.ID != "plan" || restartPlan.Node.Seat != "plan" {
		t.Fatalf("restarted run did not start at first stage (plan): %+v", restartPlan.Node)
	}
	if restartPlan.Conflict != nil || strings.HasSuffix(restartPlan.RunID, "-cfix") || restartPlan.Returned == nil || !restartPlan.Returned.Restart || restartPlan.Returned.RunID != stage.specs[3].RunID {
		t.Fatalf("restarted run was not staged from the repeated conflict: %+v", restartPlan)
	}
	restartBrief := stage.briefs[4]
	if !strings.Contains(restartBrief, "docs/work.md#work") {
		t.Fatalf("restarted brief missing body_ref:\n%s", restartBrief)
	}
	if !strings.Contains(strings.ToLower(restartBrief), "conflicted twice") {
		t.Fatalf("restarted brief does not state earlier attempt conflicted twice:\n%s", restartBrief)
	}
	if !strings.Contains(restartBrief, "base.txt") {
		t.Fatalf("restarted brief does not name conflicting path base.txt:\n%s", restartBrief)
	}
	for _, forbidden := range []string{
		"This is the one conflict-fix run",
		"This is a conflict-fix run",
		"conflict-markers.txt",
		"<<<<<<<",
		"Re-apply",
	} {
		if strings.Contains(restartBrief, forbidden) {
			t.Fatalf("restarted brief contains forbidden conflict-fix text %q:\n%s", forbidden, restartBrief)
		}
	}
	events := eventsOf(t, f.store)
	var investigation string
	for _, e := range events {
		if e.Kind != "drain.item-fault" || e.ObjectID == nil || *e.ObjectID != "item-041" {
			continue
		}
		fault := eventPayload(t, e)
		if fault["reason"] == drain.ReasonRetryCircuitBreaker && fault["run_id"] == stage.specs[5].RunID && fault["clear_kind"] == "item" {
			investigation, _ = fault["clear_item"].(string)
		}
	}
	if investigation == "" {
		t.Fatal("breaker hold did not admit an investigation for the restarted build")
	}
	refusals := refusalsOf(t, events)
	conflictingStages := []int{1, 2, 3, 5}
	if result.Landed != 0 || len(refusals) != len(conflictingStages) {
		t.Fatalf("landed %d, refusals %+v; want no landing and four build conflicts", result.Landed, refusals)
	}
	for i, idx := range conflictingStages {
		if r := refusals[i]; r.step != drain.RefusalConflict || r.runID != stage.specs[idx].RunID {
			t.Fatalf("refusal %+v does not match build run %s", r, stage.specs[idx].RunID)
		}
	}
	budget.requireCharges(t, []conflictCharge{
		{0, 0, drain.ReasonReady},
		{1, 0, "workflow-next-node"},
		{1, 1, drain.ReasonReturned},
		{2, 2, drain.ReasonReturned},
		{3, 3, drain.ReasonReturned},
		{4, 3, "workflow-next-node"},
	})
	requireLandingConflictHold(t, f, steps.Now(), result, "item-041", stage.specs[5].RunID, 4, "attempts", budget.reset)
}
