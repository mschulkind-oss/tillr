package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var collectionNames = []string{"claim-first", "remove-first", "pending-manual", "pending-periodic"}

func collectionCase(name string) dst.Case {
	c := dst.Case{Schema: 1, FixtureVersion: 1, ID: "collection-" + name, Scenario: "collection", Scope: "protected-item-worktree",
		Inputs: []string{name, "item-a", "item-b"}, Actors: []string{"loop", "collector"}, Faults: []string{name},
		Checks: []string{"collection.order", "collection.protection", "collection.pending", "collection.progress"},
		Goals:  []dst.Goal{{Item: "item-a", State: StateInQueue}}, RecoveryRounds: 1}
	switch name {
	case "claim-first":
		c.Actions = collectionActions("collect")
	case "remove-first":
		c.Actions = collectionActions("collect", "replan", "stage")
	default:
		c.Actions = collectionActions("settle", "gate", "consume-gate", "collect", "land", "consume-land", "collect-final")
		c.Goals = []dst.Goal{{Item: "item-a", State: StateLanded}}
		c.RecoveryRounds = 8
	}
	c.MaxSteps = len(c.Actions)
	return c
}

func collectionActions(ops ...string) []dst.Action {
	out := make([]dst.Action, 0, len(ops))
	for _, op := range ops {
		actor := "loop"
		if op == "collect" || op == "collect-final" {
			actor = "collector"
		}
		out = append(out, dst.Action{Actor: actor, Op: op, Round: 1})
	}
	return out
}

func validateCollectionCase(c dst.Case) error {
	if len(c.Inputs) == 0 || !slices.Contains(collectionNames, c.Inputs[0]) {
		return fmt.Errorf("unknown collection fixture %q", c.Inputs)
	}
	want := collectionCase(c.Inputs[0])
	if err := validateCaseVocabulary(c, want); err != nil {
		return fmt.Errorf("collection case %s: %w", c.ID, err)
	}
	return nil
}

func collectionManifest(t *testing.T) dst.Manifest {
	t.Helper()
	var corpus []dst.Case
	for _, name := range collectionNames {
		c, err := dst.ResolveCase(collectionCase(name))
		if err != nil {
			t.Fatal(err)
		}
		corpus = append(corpus, c)
	}
	raw, err := json.Marshal(corpus)
	if err != nil {
		t.Fatal(err)
	}
	return dst.Manifest{Revision: os.Getenv("TILLR_DST_REVISION"), Diff: os.Getenv("TILLR_DST_DIFF"),
		GitVersion: os.Getenv("TILLR_DST_GIT_VERSION"), CorpusDigest: fmt.Sprintf("%x", sha256.Sum256(raw)),
		MaxFaults: 1, GeneratorVersion: "fixed", Input: "fixed"}
}

type collectionFacts struct {
	Name                                            string
	AExists, BExists, Staged, ClaimRefused, Removed bool
	Branch, Head, Base, Run, Owner, LaneState, Mode string
	LeaseEpoch, GateCount, StageCount, LandCount    int64
	Gated, LaneReleased, NeedsStage, Errors         bool
	Periodic, Settled, ConsumedGate, ConsumedLand   bool
	TargetExistsAfterDirGC                          bool
	Offered, Served                                 []string
	CanAct                                          map[string][]string
}

type collectionAdapter struct {
	t        *testing.T
	caseSpec dst.Case
	cursor   dst.Cursor
	f        refusalLoopFixture
	l        *Loop
	fact     collectionFacts
	plan     plannedApplication
	work     *pendingWork
	result   LoopResult
	base     string
	probes   int
}

func (a *collectionAdapter) Start(ctx context.Context) (dst.Observation, error) {
	if err := validateCollectionCase(a.caseSpec); err != nil {
		return dst.Observation{}, err
	}
	a.fact = collectionFacts{Name: a.caseSpec.Inputs[0], Periodic: a.caseSpec.Inputs[0] == "pending-periodic",
		Offered: []string{"loop", "collector"}, Served: []string{"loop", "collector"}, CanAct: map[string][]string{"item-a": {"loop", "collector"}}}
	switch a.fact.Name {
	case "claim-first", "remove-first":
		return a.startRace(ctx)
	default:
		return a.startPending(ctx)
	}
}

func (a *collectionAdapter) startRace(ctx context.Context) (dst.Observation, error) {
	ids := []string{"item-a"}
	if a.fact.Name == "claim-first" {
		ids = append(ids, "item-b")
	}
	a.f, a.l = passFixture(a.t, ids...)
	a.l.cfg.ItemWorktrees = true
	a.l.cfg.Stage = &LaneStager{Root: a.f.root, LaneRoot: a.f.laneRoot, Store: a.f.storePath, Template: "../../tillr-run/backends/brief-template.md", Now: a.l.cfg.Now}
	a.base = runGit(a.t, a.f.root, "rev-parse", TrunkRef)
	a.plan = mustPlan(a.t, a.l)[0]
	for _, id := range ids {
		args := []string{"worktree", "add"}
		if a.fact.Name == "remove-first" {
			args = append(args, "--detach")
		} else {
			args = append(args, "-b", LaneBranch(a.f.laneRoot, id))
		}
		args = append(args, a.l.lanePath(id), a.base)
		runGit(a.t, a.f.root, args...)
	}
	return a.observe(ctx, a.fact.Name)
}

func (a *collectionAdapter) startPending(ctx context.Context) (dst.Observation, error) {
	a.f, a.l = passFixture(a.t, "item-a")
	a.l.cfg.ItemWorktrees = true
	tools := buildRecoveryLandingTools(a.t)
	a.l.cfg.Steps = &recoveryLandingSteps{t: a.t, ProcessSteps: &ProcessSteps{
		Root: a.f.root, Store: a.f.storePath, LaneRoot: a.f.laneRoot, Now: a.l.cfg.Now,
		ItemBin:        filepath.Join(tools, "tillr-item"),
		LandProgram:    "tillr-loop land --store " + a.f.storePath + " --tillr-land " + filepath.Join(tools, "tillr-land"),
		VerdictProgram: "tillr-loop verdict",
	}}
	a.base = runGit(a.t, a.f.root, "rev-parse", TrunkRef)
	a.plan = mustPlan(a.t, a.l)[0]
	ok, work, err := a.l.applyPlan(ctx, a.plan, a.base, a.l.cfg.Now())
	if err != nil || !ok || work == nil {
		return dst.Observation{}, fmt.Errorf("applyPlan: ok=%v work=%+v err=%w", ok, work, err)
	}
	a.work = work
	req := a.plan.decision.RunRequest
	wt := a.l.laneTarget(req.LaneID)
	runGit(a.t, a.f.root, "worktree", "add", "-b", LaneBranch(a.l.cfg.LaneRoot, req.LaneID), wt, a.base)
	seedRunRecordFiles(a.t, a.f.root, a.l.laneDirPath(req.LaneID), req.RunID, "", a.base)
	workerSteps := &paritySteps{t: a.t, f: a.f, now: a.l.cfg.Now}
	if _, _, err := workerSteps.Run(ctx, *req); err != nil {
		return dst.Observation{}, err
	}
	a.fact.Run = req.RunID
	a.l.gateLand.Gate.Active = true
	return a.observe(ctx, "worker-finished")
}

func (a *collectionAdapter) Step(ctx context.Context, act dst.Action) (dst.Observation, error) {
	a.fact.Offered, a.fact.Served = []string{"loop", "collector"}, []string{"loop", "collector"}
	a.fact.CanAct = map[string][]string{"item-a": {"loop", "collector"}}
	var barrier string
	var err error
	switch a.fact.Name {
	case "claim-first":
		err, barrier = a.collectClaimFirst(ctx)
	case "remove-first":
		switch act.Op {
		case "collect":
			err, barrier = a.collectRemoveFirst(ctx)
		case "replan":
			a.plan = mustPlan(a.t, a.l)[0]
			barrier = "replanned"
		case "stage":
			ok, work, stageErr := a.l.applyPlan(ctx, a.plan, a.base, a.l.cfg.Now())
			if stageErr != nil || !ok || work == nil {
				err = fmt.Errorf("retry applyPlan: ok=%v work=%+v err=%w", ok, work, stageErr)
				break
			}
			ready, cancelled, stageErr := a.l.stageAssignedRun(ctx, work.Decision, work.BaseSHA, a.l.cfg.Now(), &LoopResult{})
			if stageErr != nil || cancelled || ready == nil {
				err = fmt.Errorf("retry stage: ready=%v cancelled=%v err=%w", ready != nil, cancelled, stageErr)
			} else {
				a.fact.Staged = true
				barrier = "staged"
			}
		}
	default:
		err, barrier = a.stepPending(ctx, act)
	}
	if err != nil {
		return dst.Observation{}, err
	}
	return a.observe(ctx, barrier)
}

func (a *collectionAdapter) collectClaimFirst(ctx context.Context) (error, string) {
	var callbackErr error
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: a.f.root, Store: a.f.storePath, LaneRoot: a.f.laneRoot, HasLiveProcess: func(path string) bool {
		if path == a.l.laneDirPath("item-b") && !a.fact.Staged {
			ok, work, stageErr := a.l.applyPlan(ctx, a.plan, a.base, a.l.cfg.Now())
			if stageErr != nil || !ok || work == nil {
				callbackErr = fmt.Errorf("callback applyPlan: ok=%v work=%+v err=%v", ok, work, stageErr)
				return true
			}
			ready, cancelled, stageErr := a.l.stageAssignedRun(ctx, work.Decision, work.BaseSHA, a.l.cfg.Now(), &LoopResult{})
			if stageErr != nil || cancelled || ready == nil {
				callbackErr = fmt.Errorf("callback stage: ready=%v cancelled=%v err=%v", ready != nil, cancelled, stageErr)
				return true
			}
			a.fact.Staged = true
		}
		return false
	}})
	if callbackErr != nil {
		return callbackErr, "claim-first-collected"
	}
	if err == nil && !a.fact.Staged {
		err = fmt.Errorf("collector did not reach the claim pause point")
	}
	a.fact.Errors = len(rep.Errors) != 0
	return err, "claim-first-collected"
}

func (a *collectionAdapter) collectRemoveFirst(ctx context.Context) (error, string) {
	var callbackErr error
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: a.f.root, Store: a.f.storePath, LaneRoot: a.f.laneRoot, HasLiveProcess: func(path string) bool {
		if path == a.l.laneDirPath("item-a") {
			a.probes++
			if a.probes == 2 {
				ok, work, claimErr := a.l.applyPlan(ctx, a.plan, a.base, a.l.cfg.Now())
				if claimErr != nil {
					callbackErr = fmt.Errorf("callback applyPlan: %w", claimErr)
				}
				a.fact.ClaimRefused = claimErr == nil && !ok && work == nil
			}
		}
		return false
	}})
	if callbackErr != nil {
		return callbackErr, "removed-before-claim"
	}
	if err == nil && a.probes < 2 {
		err = fmt.Errorf("collector did not reach locked recheck: %d", a.probes)
	}
	a.fact.Errors = len(rep.Errors) != 0
	return err, "removed-before-claim"
}

func (a *collectionAdapter) stepPending(ctx context.Context, act dst.Action) (error, string) {
	switch act.Op {
	case "settle":
		if stop, err := a.l.pass(ctx, &a.result); stop != "" || err != nil {
			return fmt.Errorf("settle: %s: %w", stop, err), ""
		}
		drainOwned(a.t, a.l, &a.result)
		a.fact.Settled = true
		return nil, "settled"
	case "gate":
		a.l.scanAndGate(ctx, &a.result)
		a.l.examinations.Wait()
		return nil, "gate-queued"
	case "consume-gate":
		if stop, err := a.l.drainCompletions(ctx, &a.result); stop != "" || err != nil {
			return fmt.Errorf("gate completion: %s: %w", stop, err), ""
		}
		a.fact.ConsumedGate = true
		stageFixtureIdleItemDir(a.t, a.f, "item-b", "run-b")
		a.l.cfg.WorktreeDiskBudgetOverride = 1 // Put both collectors under disk pressure.
		return nil, "gate-consumed"
	case "collect":
		return a.collectPending(ctx, false)
	case "land":
		a.l.scanAndLand(ctx, &a.result)
		return nil, "land-queued"
	case "consume-land":
		if stop, err := a.l.drainCompletions(ctx, &a.result); stop != "" || err != nil || a.result.Landed != 1 {
			return fmt.Errorf("land completion: stop=%q landed=%d err=%w", stop, a.result.Landed, err), ""
		}
		runGit(a.t, a.f.root, "update-ref", GreenRef, "HEAD")
		a.fact.ConsumedLand = true
		return nil, "land-consumed"
	case "collect-final":
		return a.collectPending(ctx, true)
	default:
		return fmt.Errorf("unknown pending action %q", act.Op), ""
	}
}

func (a *collectionAdapter) collectPending(ctx context.Context, final bool) (error, string) {
	if final || a.fact.Periodic {
		next := a.l.cfg.Now().Add(dirgc.DefaultPeriodicInterval)
		a.l.cfg.Now = func() time.Time { return next }
	}
	if a.fact.Periodic {
		a.l.runPeriodicDirGC(ctx)
	} else {
		rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{
			Root: a.f.root, Store: a.f.storePath, LaneRoot: a.f.laneRoot, Now: a.l.cfg.Now(),
			HasLiveProcess: a.l.liveChildProcessChecker(), WorktreeDiskBudgetBytes: a.l.cfg.WorktreeDiskBudgetOverride,
		})
		if err != nil || len(rep.Errors) != 0 {
			return fmt.Errorf("manual GC: %v errors=%v", err, rep.Errors), ""
		}
	}
	id := "item-b"
	if final {
		id = "item-a"
	}
	_, err := os.Stat(a.l.lanePath(id))
	if err != nil && !os.IsNotExist(err) {
		return err, ""
	}
	a.fact.TargetExistsAfterDirGC = err == nil

	// Periodic dirgc sets SkipKnownItemWorktrees. The drain's collectors
	// own idle B before landing and landed A after proof.
	if final {
		if a.fact.Periodic {
			if err := a.l.reclaimEndedItemLanes(ctx); err != nil {
				return fmt.Errorf("ended-item collection: %w", err), ""
			}
		}
		return nil, "settled-collected"
	}
	if a.fact.Periodic {
		if _, err := a.l.collectIdleWorktrees(ctx); err != nil {
			return fmt.Errorf("idle worktree collection: %w", err), ""
		}
	}
	return nil, "pending-collected"
}

func collectionEnabled(o dst.Observation) []dst.Action {
	var op string
	var actor = "loop"
	switch o.Barrier {
	case "claim-first", "remove-first":
		op, actor = "collect", "collector"
	case "claim-first-collected", "staged", "removed-before-claim":
		if o.Barrier == "removed-before-claim" {
			op = "replan"
		} else {
			return []dst.Action{}
		}
	case "replanned":
		op = "stage"
	case "worker-finished":
		op = "settle"
	case "settled":
		op = "gate"
	case "gate-queued":
		op = "consume-gate"
	case "gate-consumed":
		op, actor = "collect", "collector"
	case "pending-collected":
		op = "land"
	case "land-queued":
		op = "consume-land"
	case "land-consumed":
		op, actor = "collect-final", "collector"
	case "settled-collected":
		return []dst.Action{}
	default:
		return nil
	}
	return []dst.Action{{Actor: actor, Op: op, Round: 1}}
}

func (a *collectionAdapter) observe(ctx context.Context, barrier string) (dst.Observation, error) {
	a.fact.Head, a.fact.Branch = "", ""
	a.fact.Owner, a.fact.LaneState = "", ""
	a.fact.LeaseEpoch = 0
	a.fact.Gated, a.fact.LaneReleased, a.fact.NeedsStage = false, false, false
	a.fact.Base = a.base
	a.populatePaths()
	a.fact.LandCount = int64(a.result.Landed)
	o := dst.Observation{Barrier: barrier, LogicalTime: a.l.cfg.Now().Format(time.RFC3339Nano), Delivery: "exclusive-collection"}
	snap, err := a.cursor.Capture(ctx, a.f.storePath, []string{"item-a"}, []string{"item-a", "item-b"}, func(e event.Event) bool {
		return e.Kind == candidateReadyKind || e.Kind == candidateGatedKind || e.Kind == candidateStagedKind || e.Kind == "land.landing"
	}, func(r *store.Reader, _ []event.Event) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works["item-a"]; w != nil {
			a.fact.Gated, a.fact.LaneReleased, a.fact.NeedsStage = w.Gated, w.LaneReleased, w.NeedsStage
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, candidateGatedKind).Scan(&a.fact.GateCount); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, candidateStagedKind).Scan(&a.fact.StageCount)
	})
	if err != nil {
		return o, err
	}
	o.Snapshot = snap
	for _, lane := range snap.Lanes {
		if lane.ID == "item-a" {
			a.fact.LaneState, a.fact.LeaseEpoch = lane.State, lane.Epoch
			if lane.Owner != nil {
				a.fact.Owner = *lane.Owner
			}
		}
	}
	o.Facts, err = json.Marshal(a.fact)
	return o, err
}

func (a *collectionAdapter) populatePaths() {
	wt := a.l.lanePath("item-a")
	_, errA := os.Stat(wt)
	a.fact.AExists = errA == nil
	_, errB := os.Stat(a.l.lanePath("item-b"))
	a.fact.BExists = errB == nil
	if a.fact.AExists {
		a.fact.Head = runGit(a.t, wt, "rev-parse", "HEAD")
		if a.fact.Name != "remove-first" || a.fact.Staged {
			a.fact.Branch = runGit(a.t, wt, "symbolic-ref", "--short", "-q", "HEAD")
		}
	}
	if !a.fact.BExists {
		a.fact.Removed = true
	}
}

func projectCollection(a dst.Aliases, raw json.RawMessage) (json.RawMessage, error) {
	var f collectionFacts
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	f.Run, f.Owner = a.Name("run", f.Run), a.Name("run", f.Owner)
	f.Head, f.Base, f.Branch = a.Name("sha", f.Head), a.Name("sha", f.Base), a.Name("branch", f.Branch)
	return json.Marshal(f)
}

func checkCollection(c dst.Case, turns []dst.Turn) []dst.Finding {
	findings := []dst.Finding{{Code: "collection.order", Outcome: "pass"}, {Code: "collection.protection", Outcome: "pass"},
		{Code: "collection.pending", Outcome: "pass"}, {Code: "collection.progress", Outcome: "pass"}}
	if len(turns) == 0 {
		return findings
	}
	last := turns[len(turns)-1]
	var f collectionFacts
	if err := json.Unmarshal(last.Facts, &f); err != nil {
		return []dst.Finding{{Code: "collection.order", Outcome: "unverified", Reason: err.Error()}}
	}
	fail := func(code, reason string) {
		for i := range findings {
			if findings[i].Code == code {
				findings[i].Outcome, findings[i].Reason = "safety", reason
			}
		}
	}
	if f.Errors {
		fail("collection.order", "collector reported an error")
	}
	switch last.Action.Op {
	case "collect":
		if f.Name == "claim-first" && (!f.Staged || !f.AExists || f.BExists || f.Head == "" || f.Branch == "" || f.Owner == "" || f.LeaseEpoch < 1) {
			fail("collection.protection", "locked recheck lost staged checkout identity or owner")
		}
		if f.Name == "remove-first" && (!f.ClaimRefused || f.AExists) {
			fail("collection.order", "claim escaped removal or checkout survived")
		}
		if f.Name == "pending-manual" || f.Name == "pending-periodic" {
			if !f.AExists || !f.Gated || f.LaneReleased || f.NeedsStage || f.GateCount != 1 || f.LaneState != run.LaneStateIdle || f.Owner != "" {
				fail("collection.pending", "collection lost the gated candidate checkout")
			} else if f.TargetExistsAfterDirGC != f.Periodic || f.BExists {
				fail("collection.pending", "idle checkout B was not removed by the responsible collector")
			}
		}
	case "stage":
		if f.AExists == false || f.Head == "" || f.Head != f.Base && f.Base != "" || !f.Staged {
			fail("collection.order", "deferred claim did not stage the base on the next pass")
		}
	case "settle":
		if !f.Settled || !f.AExists {
			fail("collection.pending", "worker did not settle with a checkout")
		}
	case "consume-gate":
		if !f.ConsumedGate || !f.Gated || f.GateCount != 1 || f.NeedsStage {
			fail("collection.pending", "gate did not leave a checkout-dependent candidate")
		} else if !f.BExists {
			fail("collection.pending", "idle checkout B was not staged before collection")
		}
	case "consume-land":
		if !f.ConsumedLand || f.LandCount != 1 || f.GateCount != 1 || f.StageCount != 0 {
			fail("collection.pending", "landing consumed without one gate and no restage")
		}
	case "collect-final":
		if f.TargetExistsAfterDirGC != f.Periodic || f.AExists {
			fail("collection.protection", "settled checkout A was not removed by the responsible collector")
		}
	}
	progress := dst.CheckProgress(dst.Progress{Round: 1, Bound: c.RecoveryRounds, Goals: c.Goals,
		Offered: f.Offered, Served: f.Served, CanAct: f.CanAct,
		Observed: func() map[string]dst.ProgressItem {
			out := map[string]dst.ProgressItem{}
			for _, item := range last.Items {
				out[item.ID] = dst.ProgressItem{State: item.State, Next: collectionEnabled(last.Observation)}
			}
			return out
		}(), Safety: findings})
	if progress != "pass" && progress != "continue" {
		findings[3].Outcome, findings[3].Reason = progress, progress
	}
	return findings
}

func executeCollection(t *testing.T, c dst.Case, m dst.Manifest, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	var archive *dst.Artifact
	var dir string
	if root := os.Getenv("TILLR_DST_OUT"); root != "" {
		var err error
		archive, err = dst.NewArtifact(root, c, m, projectCollection)
		if err != nil {
			t.Fatal(err)
		}
		dir = archive.Dir
		t.Logf("archive=%s", dir)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	a := &collectionAdapter{t: t, caseSpec: c}
	r, err := dst.ReplayAgainst(ctx, c, a, collectionEnabled, checkCollection, archive, expected, projectCollection)
	if err != nil {
		t.Errorf("driver: archive: %v; %s/%s at turn %d: %s", err, r.Outcome, r.Code, r.Turn, r.Reason)
	}
	return r, dir
}

func replayCollection(t *testing.T, name string) dst.Result {
	t.Helper()
	c, err := dst.ResolveCase(collectionCase(name))
	if err != nil {
		t.Fatal(err)
	}
	m := collectionManifest(t)
	var results []dst.Result
	var dir string
	for _, execution := range []string{"original", "replay"} {
		t.Run(execution, func(t *testing.T) {
			var expected *dst.Result
			if len(results) == 1 {
				expected = &results[0]
			}
			r, path := executeCollection(t, c, m, expected)
			results = append(results, r)
			dir = path
		})
	}
	if len(results) != 2 {
		t.Fatalf("%s: require original and replay, got %d", c.ID, len(results))
	}
	got := dst.Compare(results[0], results[1], projectCollection)
	if dir != "" {
		raw, err := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "comparison.json"), raw, 0600)
		}
		if err != nil {
			t.Errorf("collection comparison: %v", err)
		}
	}
	if got.Outcome == "pass" {
		testCollectionControls(t, got)
	}
	return got
}

func testCollectionControls(t *testing.T, r dst.Result) {
	t.Helper()
	controls := 0
	assertSafety := func(i int, f collectionFacts, code string) {
		prefix := slices.Clone(r.Turns[:i+1])
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		prefix[i].Facts = raw
		if !slices.ContainsFunc(checkCollection(r.Case, prefix), func(g dst.Finding) bool { return g.Code == code && g.Outcome == "safety" }) {
			t.Fatalf("negative control at turn %d wanted %s safety", i+1, code)
		}
		controls++
	}
	for i, turn := range r.Turns {
		var f collectionFacts
		if err := json.Unmarshal(turn.Facts, &f); err != nil {
			t.Fatal(err)
		}
		var code string
		mutated := false
		switch turn.Action.Op {
		case "collect":
			if f.Name == "claim-first" {
				f.AExists, code, mutated = false, "collection.protection", true
			} else if f.Name == "remove-first" {
				f.ClaimRefused, code, mutated = false, "collection.order", true
			} else {
				wrongCollector := f
				wrongCollector.TargetExistsAfterDirGC = !f.TargetExistsAfterDirGC
				assertSafety(i, wrongCollector, "collection.pending")
				uncollected := f
				uncollected.BExists = true
				assertSafety(i, uncollected, "collection.pending")
				f.Gated, code, mutated = false, "collection.pending", true
			}
		case "stage":
			f.Staged, code, mutated = false, "collection.order", true
		case "consume-gate":
			f.NeedsStage, code, mutated = true, "collection.pending", true
		case "consume-land":
			f.StageCount, code, mutated = 1, "collection.pending", true
		case "collect-final":
			f.AExists, code, mutated = true, "collection.protection", true
		}
		if mutated {
			assertSafety(i, f, code)
		}
	}
	if controls == 0 {
		t.Fatal("collection control corpus did not select any turn")
	}
}

func TestDSTCollection(t *testing.T) {
	for _, name := range collectionNames {
		t.Run(name, func(t *testing.T) {
			r := replayCollection(t, name)
			if r.Outcome != "pass" {
				raw, _ := json.Marshal(r.Turns)
				t.Fatalf("%s at %d: %s (%s) trace=%s", r.Outcome, r.Turn, r.Code, r.Reason, raw)
			}
		})
	}
}

func changedCollectionSource(saved, current dst.Manifest) bool {
	changed := func(before, after string) bool { return before != "" && after != "" && before != after }
	return changed(saved.Revision, current.Revision) || changed(saved.Diff, current.Diff)
}

func TestDSTReplayCollection(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a saved case.json")
	}
	saved, first, err := dst.LoadArtifact(path, projectCollection)
	if err != nil {
		t.Fatalf("unverified collection archive: %v", err)
	}
	if err := validateCollectionCase(first.Case); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if saved.GeneratorVersion != "fixed" || saved.Input != "fixed" || saved.MaxFaults != 1 {
		t.Fatal("unverified: unsupported collection manifest")
	}
	current := collectionManifest(t)
	var expected *dst.Result = &first
	if changedCollectionSource(saved, current) {
		expected = nil
	}
	fresh, dir := executeCollection(t, first.Case, current, expected)
	got := dst.Compare(first, fresh, projectCollection)
	if dir != "" {
		raw, marshalErr := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if marshalErr == nil {
			marshalErr = os.WriteFile(filepath.Join(dir, "comparison.json"), raw, 0600)
		}
		if marshalErr != nil {
			t.Errorf("collection comparison: %v", marshalErr)
		}
	}
	if expected == nil {
		t.Logf("source changed; accepting fresh result %s/%s at turn %d", fresh.Outcome, fresh.Code, fresh.Turn)
		got = fresh
	}
	if got.Outcome != "pass" {
		t.Fatalf("%s at turn %d: %s: %s", got.Outcome, got.Turn, got.Code, got.Reason)
	}
}
