package drain

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// nonEffectfulPassPhases lists every startPassPhase / timePassPhase / timeHandoffPhase
// name in drain/*.go that is read-only, observation/timing, operator-stop, or
// loop-level coordination rather than a per-item effectful pass step.
var nonEffectfulPassPhases = map[string]bool{
	"advance_split_closing_checks": true,
	"check_comment_dispatch":       true,
	"check_released_holds":         true,
	"check_stop_requested":         true,
	"check_surviving_processes":    true,
	"drain_completions":            true,
	"finish_run_step":              true,
	"gate_restart":                 true,
	"hold_examination_failure":     true,
	"maybe_rolling":                true,
	"observe_pass":                 true,
	"observe_run_committed":        true,
	"observe_running_without_run":  true,
	"observe_slot_idle":            true,
	"observe_trunk":                true,
	"origin_sync":                  true,
	"plan":                         true,
	"read_terminal_record":         true,
	"reconcile_landed_items":       true,
	"refresh_documents":            true,
	"refresh_lane_count":           true,
	"refresh_lanes_trunk_green":    true,
	// This writes a read-model projection, not a per-item transition.
	"refresh_queue_disposition": true,
	"refresh_policy":            true,
	"report_alarms":             true,
	"snapshot_idle_siblings":    true,
	"take_completion":           true,
	"unrelated_failure_stop":    true,
	"wait_for_trigger":          true,
	"watch_claimed_siblings":    true,
	"whale_bound_promote":       true,
}

type effectfulStepFaultRow struct {
	Name       string
	HoldReason string
	Run        func(t *testing.T)
}

var effectfulStepFaultRows = []effectfulStepFaultRow{
	{
		Name:       "retry_item_fault_admissions",
		HoldReason: ReasonInfrastructureRepeat,
		Run:        runRetryItemFaultAdmissionsFaultInjectionTest,
	},
	{
		Name:       "stage",
		HoldReason: ReasonStageFailed,
		Run:        runStageFaultInjectionTest,
	},
	{
		Name:       "pin",
		HoldReason: ReasonSettleFailed,
		Run:        runPinFaultInjectionTest,
	},
	{
		Name:       "preserve",
		HoldReason: ReasonSettleFailed,
		Run:        runPreserveFaultInjectionTest,
	},
	{
		Name:       "record",
		HoldReason: ReasonStageFailed,
		Run:        runRecordFaultInjectionTest,
	},
	{
		Name:       "start_gate",
		HoldReason: StopGateHarnessError,
		Run:        runStartGateFaultInjectionTest,
	},
	{
		Name:       "land",
		HoldReason: ReasonLandHarnessError,
		Run:        runLandFaultInjectionTest,
	},
	{
		Name:       "clean_up",
		HoldReason: ReasonSettleFailed,
		Run:        runCleanUpFaultInjectionTest,
	},
}

func TestEffectfulPassStepsEnumerated(t *testing.T) {
	t.Parallel()
	requiredCategories := []string{"stage", "pin", "preserve", "record", "start_gate", "land", "clean_up"}
	byName := make(map[string]effectfulPassStep, len(effectfulPassSteps))
	byCategory := make(map[string]bool, len(requiredCategories))
	phaseToStep := make(map[string]string)

	for _, step := range effectfulPassSteps {
		if step.Name == "" || step.Category == "" || step.HoldReason == "" {
			t.Fatalf("incomplete effectfulPassSteps entry: %+v", step)
		}
		if _, dup := byName[step.Name]; dup {
			t.Fatalf("duplicate effectfulPassSteps entry %q", step.Name)
		}
		byName[step.Name] = step
		byCategory[step.Category] = true
		for _, ph := range step.Phases {
			if nonEffectfulPassPhases[ph] {
				t.Fatalf("phase %q listed in both effectfulPassSteps (%s) and nonEffectfulPassPhases", ph, step.Name)
			}
			if prev, dup := phaseToStep[ph]; dup {
				t.Fatalf("phase %q listed in both %q and %q", ph, prev, step.Name)
			}
			phaseToStep[ph] = step.Name
		}
	}
	for _, cat := range requiredCategories {
		if !byCategory[cat] {
			t.Errorf("required effectful step category %q missing from effectfulPassSteps", cat)
		}
	}

	rowByName := make(map[string]effectfulStepFaultRow, len(effectfulStepFaultRows))
	for _, row := range effectfulStepFaultRows {
		if _, dup := rowByName[row.Name]; dup {
			t.Fatalf("duplicate effectfulStepFaultRows entry %q", row.Name)
		}
		rowByName[row.Name] = row
		step, ok := byName[row.Name]
		if !ok {
			t.Errorf("fault-injection row %q has no entry in effectfulPassSteps", row.Name)
		} else if row.HoldReason != step.HoldReason && !slices.Contains(step.AltHoldReasons, row.HoldReason) {
			t.Errorf("fault-injection row %q expects hold reason %q but effectfulPassSteps declares %q (alternates %v)",
				row.Name, row.HoldReason, step.HoldReason, step.AltHoldReasons)
		}
	}
	for name := range byName {
		if _, ok := rowByName[name]; !ok {
			t.Errorf("effectfulPassSteps entry %q has no corresponding fault-injection row in effectfulStepFaultRows", name)
		}
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading drain directory: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", entry.Name(), err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			phaseLit, ok := passPhaseArg(call)
			if !ok {
				return true
			}
			if _, inEffectful := phaseToStep[phaseLit]; !inEffectful && !nonEffectfulPassPhases[phaseLit] {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d: pass phase %q is neither in effectfulPassSteps (with a fault-injection row) nor in nonEffectfulPassPhases",
					entry.Name(), pos.Line, phaseLit)
			}
			return true
		})
	}
}

func passPhaseArg(call *ast.CallExpr) (string, bool) {
	var arg ast.Expr
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if fn.Name == "timeHandoffPhase" && len(call.Args) >= 2 {
			arg = call.Args[1]
		}
	case *ast.SelectorExpr:
		switch fn.Sel.Name {
		case "startPassPhase", "timePassPhase":
			if len(call.Args) >= 1 {
				arg = call.Args[0]
			}
		}
	}
	lit, ok := arg.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	unquoted, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return unquoted, true
}

func runRetryItemFaultAdmissionsFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"item-a", "item-b"} {
			runID := "run-" + id
			failure := infrastructureFailure{RunID: runID, Backend: "fixture", Detail: "temporary backend outage"}
			if err := appendEffectOn(tx, infrastructureFailureKind, "item", id, failure, at); err != nil {
				return err
			}
			if err := l.recordItemFaultTx(tx, ItemFault{
				ItemID: id, Reason: ReasonInfrastructureRepeat, RunID: runID, Detail: failure.Detail,
			}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`CREATE TRIGGER reject_item_a_admission BEFORE INSERT ON events
			WHEN NEW.kind = 'drain.item-fault' AND NEW.object_id = 'item-a' AND instr(NEW.payload, 'item-request-') > 0
			BEGIN SELECT RAISE(ABORT, 'injected admission failure'); END`)
		return err
	})

	if err := l.retryItemFaultAdmissions(context.Background()); err != nil {
		t.Fatalf("retryItemFaultAdmissions: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		failed, ok := faults["item-a"]
		if !ok || failed.ClearKind == "item" || failed.AdmissionError == "" {
			t.Errorf("item-a admission = %+v, want an open fault with an admission error", failed)
		}
		admitted, ok := faults["item-b"]
		if !ok || admitted.ClearKind != "item" || admitted.ClearItem == "" {
			t.Errorf("item-b admission = %+v, want an admitted investigation", admitted)
		}
		return nil
	})
}

func TestEffectfulStepFaultInjection(t *testing.T) {
	for _, row := range effectfulStepFaultRows {
		t.Run(row.Name, func(t *testing.T) {
			row.Run(t)
		})
	}
}

func assertIsolatedItemFaultAndSecondItemStarted(t *testing.T, f refusalLoopFixture, l *Loop, steps *recordingSteps, stop string, err error, result LoopResult, wantReason string) {
	t.Helper()
	if err != nil {
		t.Fatalf("pass stopped with error (loop did not stay running): %v", err)
	}
	if stop != "" {
		t.Fatalf("pass stopped with %q, want loop to keep running", stop)
	}
	if result.Stop == StopFault {
		t.Fatalf("loop recorded StopFault: %+v", result)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fa, ok := faults["item-a"]
		if !ok {
			t.Fatalf("item-a was not held with an item fault; faults=%+v", faults)
		}
		if fa.Reason != wantReason {
			t.Fatalf("item-a fault reason = %q, want %q (detail=%q)", fa.Reason, wantReason, fa.Detail)
		}
		if fb, ok := faults["item-b"]; ok {
			t.Fatalf("item-b was also held: %+v", fb)
		}
		return nil
	})
	l.mu.Lock()
	hasFaults := l.stageLaunch.HasFaults()
	backoff := l.stageLaunch.Backoff
	streak := l.infraStreak
	retracting := l.retractingStageFaultsLocked()
	l.mu.Unlock()
	if hasFaults || backoff || streak != 0 || len(retracting) != 0 {
		t.Fatalf("failure set loop-level flag read by another item's start: hasFaults=%v backoff=%v streak=%d retracting=%v",
			hasFaults, backoff, streak, retracting)
	}
	if l.retractedStageFaultBackoffReady(retracting, nil) {
		t.Fatalf("retractedStageFaultBackoffReady = true, want false")
	}
	if result.Dispatched < 1 {
		t.Fatalf("second ready item item-b did not start in the same pass: result=%+v", result)
	}
	drainOwned(t, l, &result)
	if !slices.Contains(steps.items(), "item-b") {
		t.Fatalf("second ready item item-b was not started in the same pass; ran=%v", steps.items())
	}
}

type perItemStageFaultStager struct {
	failItem string
}

func (s perItemStageFaultStager) Stage(_ context.Context, spec StageSpec) error {
	if spec.ItemID == s.failItem {
		return Externalf("stage %s failed: injected fault", spec.ItemID)
	}
	return nil
}

func runStageFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	l.cfg.Steps = steps
	l.cfg.Stage = perItemStageFaultStager{failItem: "item-a"}

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.workers.Wait()
	if completionStop, completionErr := l.drainCompletions(context.Background(), &result); err == nil && stop == "" {
		stop, err = completionStop, completionErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, steps, stop, err, result, ReasonStageFailed)
}

func runPinFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	l.cfg.Steps = steps
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	// The exited run left no drain.candidate, so the planner counts lane-1 free
	// while the examination still settles item-a there; leave lane-1 out of the
	// rotation so item-b plans onto lane-2 instead of racing the examination.
	l.cfg.Lanes = []string{"lane-2"}

	// Create a conflicting ref under refs/tillr/pins/<runID>/conflict so pinLane
	// fails during settlement of item-a while item-b still starts in the same pass.
	head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", pinRef(d.RunRequest.RunID)+"/conflict", head)
	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.examinations.Wait()
	drainStop, drainErr := l.drainCompletions(context.Background(), &result)
	if stop == "" {
		stop = drainStop
	}
	if err == nil {
		err = drainErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, steps, stop, err, result, ReasonSettleFailed)
}

func runPreserveFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	l.cfg.Steps = steps

	// Stage item-a on lane-1, then record an orphaned workflow release with a
	// nonexistent BaseSHA so preserveWorkFromBase fails during examination.
	plans := mustPlan(t, l)
	var itemAPlan plannedApplication
	for _, p := range plans {
		if p.decision.ItemID == "item-a" {
			itemAPlan = p
			break
		}
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), itemAPlan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch item-a: %v / %v", ok, err)
	}
	runID := itemAPlan.decision.RunRequest.RunID
	missingBase := strings.Repeat("deadbeef", 5)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), BaseSHAFile), missingBase+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), missingBase+"\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := itemAPlan.decision
		d.NodeIndex = 1
		d.NodeBaseSHA = missingBase
		d.WorkflowRelease = true
		d.Reason = "orphaned workflow released"
		return appendEffect(tx, dispatchStagedKind, runID, dispatchStaged{
			RunID:    runID,
			ItemID:   "item-a",
			LaneID:   "lane-1",
			BaseSHA:  missingBase,
			Decision: d,
		}, l.cfg.Now())
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		rec := run.Record{
			RunID:        runID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format(time.RFC3339Nano),
			FinishedAt:   l.cfg.Now().Format(time.RFC3339Nano),
			ArtifactRefs: []run.ArtifactRef{},
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		return appendEffectOn(tx, "drain.candidate", "run", runID, map[string]any{}, l.cfg.Now())
	})

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.examinations.Wait()
	drainStop, drainErr := l.drainCompletions(context.Background(), &result)
	if stop == "" {
		stop = drainStop
	}
	if err == nil {
		err = drainErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, steps, stop, err, result, ReasonSettleFailed)
}

func runRecordFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	l.cfg.Steps = steps

	// Inject a recording failure in applyPlanTrunk for item-a by making item-a's
	// plan collide or fail during applyPlanRecorded (e.g., item-a already has a
	// conflicting dispatch record or invalid state).
	// Specifically, seed an active run row for item-a's planned RunID after planning
	// or set a store trigger that rejects item-a's dispatch insert.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail_item_a_dispatch BEFORE INSERT ON dispatches WHEN NEW.item_id = 'item-a' BEGIN SELECT RAISE(ABORT, 'injected record failure'); END;`)
		return err
	})

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.workers.Wait()
	if completionStop, completionErr := l.drainCompletions(context.Background(), &result); err == nil && stop == "" {
		stop, err = completionStop, completionErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, steps, stop, err, result, ReasonStageFailed)
}

func runStartGateFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &faultSteps{fault: "gate"}
	l.cfg.Steps = steps
	recordCandidateForExitedRun(t, f, l, stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1"))

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.examinations.Wait()
	drainStop, drainErr := l.drainCompletions(context.Background(), &result)
	if stop == "" {
		stop = drainStop
	}
	if err == nil {
		err = drainErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, &steps.recordingSteps, stop, err, result, StopGateHarnessError)
}

type landFaultSteps struct {
	recordingSteps
	failItem string
}

func (s *landFaultSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if c.ItemID == s.failItem {
		return LandOutcome{}, Externalf("land %s failed: injected fault", c.ItemID)
	}
	return s.recordingSteps.Land(ctx, c)
}

func runLandFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &landFaultSteps{failItem: "item-a"}
	l.cfg.Steps = steps
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		c := Candidate{
			ItemID:   "item-a",
			LaneID:   "lane-1",
			RunID:    d.RunRequest.RunID,
			Worktree: l.laneTarget("lane-1"),
			BaseSHA:  base,
			HeadSHA:  head,
		}
		if err := appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffect(tx, candidateGatedKind, c.RunID, c, l.cfg.Now())
	})

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.examinations.Wait()
	drainStop, drainErr := l.drainCompletions(context.Background(), &result)
	if stop == "" {
		stop = drainStop
	}
	if err == nil {
		err = drainErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, &steps.recordingSteps, stop, err, result, ReasonLandHarnessError)
}

func runCleanUpFaultInjectionTest(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	l.cfg.Steps = steps

	// Stage item-a on lane-1 as an orphaned workflow release with a valid BaseSHA
	// so preserveWorkFromBase succeeds, and place an index.lock in lane-1's git
	// dir so resetLane fails during clean-up while item-b still starts in the same pass.
	plans := mustPlan(t, l)
	var itemAPlan plannedApplication
	for _, p := range plans {
		if p.decision.ItemID == "item-a" {
			itemAPlan = p
			break
		}
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), itemAPlan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch item-a: %v / %v", ok, err)
	}
	runID := itemAPlan.decision.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := itemAPlan.decision
		d.NodeIndex = 1
		d.NodeBaseSHA = base
		d.WorkflowRelease = true
		d.Reason = "orphaned workflow released"
		return appendEffect(tx, dispatchStagedKind, runID, dispatchStaged{
			RunID:    runID,
			ItemID:   "item-a",
			LaneID:   "lane-1",
			BaseSHA:  base,
			Decision: d,
		}, l.cfg.Now())
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		rec := run.Record{
			RunID:        runID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format(time.RFC3339Nano),
			FinishedAt:   l.cfg.Now().Format(time.RFC3339Nano),
			ArtifactRefs: []run.ArtifactRef{},
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		return appendEffectOn(tx, "drain.candidate", "run", runID, map[string]any{}, l.cfg.Now())
	})
	gitDir := strings.TrimSpace(runGit(t, l.laneTarget("lane-1"), "rev-parse", "--git-dir"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(l.laneTarget("lane-1"), gitDir)
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "index.lock", "keep"), 0o755); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	stop, err := l.pass(context.Background(), &result)
	l.examinations.Wait()
	drainStop, drainErr := l.drainCompletions(context.Background(), &result)
	if stop == "" {
		stop = drainStop
	}
	if err == nil {
		err = drainErr
	}
	assertIsolatedItemFaultAndSecondItemStarted(t, f, l, steps, stop, err, result, ReasonSettleFailed)
}
