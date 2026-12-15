package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var ownerNames = []string{"left-undone", "rewrite", "handoff", "no-workflow", "after-plan", "stale-claim", "snapshot-handoff", "unblocked-left-undone", "unblocked-rewrite"}

var ownerChecks = []string{"owner.hold", "owner.review", "owner.judge", "owner.claim", "owner.answer"}

func ownerManifest(t *testing.T) dst.Manifest {
	t.Helper()
	var corpus []dst.Case
	for _, name := range ownerNames {
		c, err := dst.ResolveCase(ownerCase(name))
		if err != nil {
			t.Fatal(err)
		}
		corpus = append(corpus, c)
	}
	raw, err := json.Marshal(corpus)
	if err != nil {
		t.Fatal(err)
	}
	return dst.Manifest{Revision: os.Getenv("TILLR_DST_REVISION"), Diff: os.Getenv("TILLR_DST_DIFF"), GitVersion: os.Getenv("TILLR_DST_GIT_VERSION"), CorpusDigest: fmt.Sprintf("%x", sha256.Sum256(raw)), GeneratorVersion: "fixed", Input: "fixed", MaxFaults: 1}
}

type ownerFacts struct {
	Name, Item, ItemState, Conflict, ConflictRun, ConflictWait, Waiter, WaitReason, Status string
	WriterRun, CandidateRun, CandidateHead, CandidateBase, RewriteCall, Lane               string
	Action, Reason, Seat, PlanRun, PlanLane, PlanWaiter, PlanWaitReason, PlanWaitSource    string
	Pending, Candidate, LeftUndone, Rewrite, IndependentWait, ItemFound, Hold              bool
	StaleDeclined, PlanApplied, Dispatched, Answered, Examined, Gateable                   bool
	Dispatches, DispatchesForPlan, DispatchDelta, Examinations, GateCandidates             int
}

type ownerAdapter struct {
	t                 *testing.T
	caseSpec          dst.Case
	name              string
	cursor            dst.Cursor
	f                 refusalLoopFixture
	l                 *Loop
	steps             *plannerFlawSteps
	result            LoopResult
	completion        runCompletion
	itemID            string
	base              string
	writerRun         string
	writerLane        string
	head              string
	conflict          item.Conflict
	fact              ownerFacts
	turnPlan          dst.Plan
	initialDispatches int
	capturedBaseline  bool
}

func (a *ownerAdapter) resetTurn() {
	a.fact = ownerFacts{}
	a.turnPlan = dst.Plan{Status: "not-requested"}
}

func (a *ownerAdapter) Start(ctx context.Context) (dst.Observation, error) {
	if err := validateOwnerCase(a.caseSpec); err != nil {
		return dst.Observation{}, err
	}
	a.resetTurn()
	switch a.name {
	case "no-workflow":
		if err := a.startNoWorkflow(); err != nil {
			return dst.Observation{}, err
		}
	case "snapshot-handoff":
		a.f, a.l, _ = restartGraphFixture(a.t)
		a.itemID = "item-a"
		a.conflict = item.Conflict{ConflictID: "conflict-a", ItemID: a.itemID, RunID: "run-item-a-a1-n1", Text: "requires owner decision", Status: "owner", WaitingOn: "owner"}
		for i := 0; i < 2; i++ {
			if stop, err := a.l.pass(ctx, &a.result); err != nil || stop != "" {
				return dst.Observation{}, fmt.Errorf("snapshot handoff setup pass %d: %s: %w", i, stop, err)
			}
			for len(a.l.active) > 0 {
				c, ok := a.l.waitCompletion(hangGuard)
				if !ok {
					return dst.Observation{}, errors.New("snapshot handoff setup completion timed out")
				}
				if stop, err := a.l.takeCompletion(c, &a.result); err != nil || stop != "" {
					return dst.Observation{}, fmt.Errorf("snapshot handoff setup completion: %s: %w", stop, err)
				}
			}
		}
		a.writerRun = "run-item-a-a1-n1"
	case "stale-claim", "after-plan":
		if a.name == "after-plan" {
			if err := a.startWorkflow(); err != nil {
				return dst.Observation{}, err
			}
		} else {
			a.f, a.l = passFixture(a.t, "item-a")
			a.itemID = "item-a"
			a.conflict = item.Conflict{ConflictID: "conflict-a", ItemID: a.itemID, RunID: "blocked-run", Text: "requires owner decision", Status: "owner", WaitingOn: "owner"}
			if !a.l.nonLanding {
				a.base = runGit(a.t, a.f.root, "rev-parse", TrunkRef)
			}
		}
	default:
		if err := a.startWorkflow(); err != nil {
			return dst.Observation{}, err
		}
	}
	if a.name == "snapshot-handoff" && !a.l.nonLanding {
		a.base = runGit(a.t, a.f.root, "rev-parse", TrunkRef)
	}
	return a.observe(ctx, "owner-start")
}

func (a *ownerAdapter) startWorkflow() error {
	x := ownerAuxiliaryReviewFixtureForDST(a.t, a.name == "rewrite" || a.name == "unblocked-rewrite")
	a.f, a.l, a.steps, a.result = x.f, x.l, x.steps, x.result
	a.completion, a.base, a.itemID, a.head = x.completion, x.base, x.itemID, x.head
	a.writerRun, a.writerLane, a.conflict = x.writer.RunID, x.writer.LaneID, x.conflict
	return nil
}

func (a *ownerAdapter) startNoWorkflow() error {
	x := noWorkflowOwnerFixtureForDST(a.t)
	a.f, a.l, a.base, a.head, a.itemID = x.f, x.l, x.base, x.head, x.itemID
	a.writerRun, a.writerLane, a.conflict = "run-worker-lu-1", "lane-1", x.conflict
	return nil
}

func (a *ownerAdapter) Step(ctx context.Context, action dst.Action) (dst.Observation, error) {
	a.resetTurn()
	var err error
	switch action.Op {
	case "hold":
		err = fixtureWriteError(a.f, func(tx *store.Tx) error { return item.RecordConflict(tx, a.conflict, a.l.cfg.Now()) })
	case "answer":
		c := a.conflict
		c.Status, c.WaitingOn = "answered", "build"
		err = fixtureWriteError(a.f, func(tx *store.Tx) error { return item.RecordConflict(tx, c, a.l.cfg.Now()) })
	case "take-completion":
		err = a.takeCompletion(ctx)
	case "finish-handoff":
		err = a.finishHandoff(ctx)
	case "probe":
		err = a.probe(ctx)
	case "probe-direct":
		err = a.probeDirect(ctx)
	case "stale-plan", "snapshot-plan":
		err = a.stalePlan(ctx, action.Op == "snapshot-plan")
	default:
		err = fmt.Errorf("unknown owner action %q", action.Op)
	}
	if err != nil {
		return dst.Observation{}, &dstStepError{action: action.Op, err: err}
	}
	return a.observe(ctx, "owner-"+action.Op)
}

type dstStepError struct {
	action string
	err    error
}

func (e *dstStepError) Error() string { return fmt.Sprintf("%s: %v", e.action, e.err) }
func (e *dstStepError) Unwrap() error { return e.err }

func (a *ownerAdapter) readPlan(ctx context.Context) (plannedApplication, error) {
	var plans []plannedApplication
	if err := a.l.readPassPlansWith(ctx, func(fn func(*store.Reader) error) error {
		s, err := store.OpenRead(ctx, a.f.storePath)
		if err != nil {
			return err
		}
		defer s.Close()
		return s.ReadTx(ctx, fn)
	}, nil, a.l.cfg.Now(), "", nil, &plans, nil, nil); err != nil {
		return plannedApplication{}, err
	}
	for _, p := range plans {
		if p.decision.ItemID == a.itemID {
			a.recordPlan(p, "applied")
			return p, nil
		}
	}
	return plannedApplication{}, fmt.Errorf("no plan for %s", a.itemID)
}

func (a *ownerAdapter) recordPlan(p plannedApplication, status string) {
	d := p.decision
	w := p.plannedWaits[a.itemID]
	a.turnPlan = dst.Plan{Status: status, Item: d.ItemID, Action: d.Action, Reason: d.Reason, Seat: d.Seat, Lane: d.LaneID, Waiter: w.Waiter, WaitReason: w.Reason, WaitSource: w.Source}
	if d.RunRequest != nil {
		a.turnPlan.Run = d.RunRequest.RunID
	}
	a.fact.Action, a.fact.Reason, a.fact.Seat, a.fact.Lane = d.Action, d.Reason, d.Seat, d.LaneID
	a.fact.PlanRun, a.fact.PlanLane, a.fact.PlanWaiter, a.fact.PlanWaitReason, a.fact.PlanWaitSource = a.turnPlan.Run, d.LaneID, w.Waiter, w.Reason, w.Source
	a.fact.Hold = d.Action == ActionHold && d.Reason == ReasonConflictOwner
}

func (a *ownerAdapter) apply(p plannedApplication, recorded bool) error {
	base := a.base
	generation := ""
	var ok bool
	var work *pendingWork
	var err error
	if recorded {
		ok, work, err = a.l.applyPlanRecorded(context.Background(), p, &base, a.l.cfg.Now(), &generation)
	} else {
		ok, work, err = a.l.applyPlan(context.Background(), p, base, a.l.cfg.Now())
	}
	if err != nil {
		return err
	}
	a.fact.PlanApplied = ok
	if ok && p.decision.Action == ActionSettle {
		a.l.launchExamination(context.Background(), p.decision, work, a.l.cfg.Now(), &PassTiming{}, nil)
		a.l.examinations.Wait()
		if c, found := a.l.waitCompletion(hangGuard); found {
			if stop, takeErr := a.l.takeCompletion(c, &a.result); takeErr != nil || stop != "" {
				return fmt.Errorf("examination completion: %s: %w", stop, takeErr)
			}
		} else {
			return errors.New("examination completion timed out")
		}
		a.fact.Examined = true
	}
	return nil
}

func (a *ownerAdapter) takeCompletion(ctx context.Context) error {
	if stop, err := a.l.takeCompletion(a.completion, &a.result); err != nil || stop != "" {
		return fmt.Errorf("take completion: %s: %w", stop, err)
	}
	p, err := a.readPlan(ctx)
	if err != nil {
		return err
	}
	return a.apply(p, true)
}

func (a *ownerAdapter) finishHandoff(ctx context.Context) error {
	if stop, err := a.l.finishRunStep(ctx, a.completion, &a.result); err != nil || stop != "" {
		return fmt.Errorf("finish handoff: %s: %w", stop, err)
	}
	a.l.examinations.Wait()
	if c, ok := a.l.completions.TryPop(); ok {
		if stop, err := a.l.takeCompletion(c, &a.result); err != nil || stop != "" {
			return fmt.Errorf("handoff examination: %s: %w", stop, err)
		}
	}
	_, err := a.readPlan(ctx)
	return err
}

func (a *ownerAdapter) probe(ctx context.Context) error {
	p, err := a.readPlan(ctx)
	if err != nil {
		return err
	}
	if p.decision.Action == ActionSettle {
		if err := a.apply(p, true); err != nil {
			return err
		}
		if _, err := a.readPlan(ctx); err != nil {
			return err
		}
	}
	candidates, err := a.l.findGateableCandidates(ctx)
	if err != nil {
		return err
	}
	a.fact.GateCandidates = len(candidates)
	a.fact.Gateable = len(candidates) != 0
	return nil
}

func (a *ownerAdapter) probeDirect(ctx context.Context) error {
	for range 2 {
		p, err := a.readPlan(ctx)
		if err != nil {
			return err
		}
		if err := a.apply(p, false); err != nil {
			return err
		}
		candidates, err := a.l.findGateableCandidates(ctx)
		if err != nil {
			return err
		}
		a.fact.GateCandidates = len(candidates)
		a.fact.Gateable = len(candidates) != 0
	}
	return nil
}

func (a *ownerAdapter) stalePlan(ctx context.Context, paused bool) error {
	var p plannedApplication
	if paused {
		var plans []plannedApplication
		reads := 0
		s, err := store.OpenRead(ctx, a.f.storePath)
		if err != nil {
			return err
		}
		defer s.Close()
		read := func(fn func(*store.Reader) error) error {
			if err := s.ReadTx(ctx, fn); err != nil {
				return err
			}
			reads++
			if reads == 2 {
				return fixtureWriteError(a.f, func(tx *store.Tx) error { return item.RecordConflict(tx, a.conflict, a.l.cfg.Now()) })
			}
			return nil
		}
		if err := a.l.readPassPlansWith(ctx, read, nil, a.l.cfg.Now(), onlyOwnerItem(a.name), nil, &plans, nil, nil); err != nil {
			return err
		}
		if len(plans) != 1 {
			return fmt.Errorf("snapshot plan count %d", len(plans))
		}
		p = plans[0]
	} else {
		var err error
		p, err = a.readPlan(ctx)
		if err != nil {
			return err
		}
		if err := fixtureWriteError(a.f, func(tx *store.Tx) error { return item.RecordConflict(tx, a.conflict, a.l.cfg.Now()) }); err != nil {
			return err
		}
	}
	a.recordPlan(p, "applied")
	base := a.base
	generation := ""
	ok, work, err := a.l.applyPlanRecorded(ctx, p, &base, a.l.cfg.Now(), &generation)
	if err != nil {
		return err
	}
	a.fact.StaleDeclined = !ok && work == nil && generation == ""
	a.fact.PlanApplied = ok
	return nil
}

func onlyOwnerItem(name string) string {
	if name == "snapshot-handoff" {
		return "item-a"
	}
	return ""
}

func validateOwnerCase(c dst.Case) error {
	if len(c.Inputs) != 1 || !slices.Contains(ownerNames, c.Inputs[0]) {
		return fmt.Errorf("unknown owner fixture %q", c.Inputs)
	}
	if c.ID == "owner-"+c.Inputs[0] {
		return fmt.Errorf("case was not resolved")
	}
	want := ownerCase(c.Inputs[0])
	for _, field := range []struct{ name, got, want string }{{"scenario", c.Scenario, want.Scenario}, {"scope", c.Scope, want.Scope}} {
		if field.got != field.want {
			return fmt.Errorf("%s %q, want %q", field.name, field.got, field.want)
		}
	}
	if !slices.Equal(c.Actors, want.Actors) || !slices.Equal(c.Checks, want.Checks) || !slices.Equal(c.Faults, want.Faults) || !slices.Equal(c.Actions, want.Actions) || c.FixtureVersion != want.FixtureVersion || c.Schema != want.Schema || c.MaxSteps != want.MaxSteps || c.RecoveryRounds != want.RecoveryRounds || !slices.Equal(c.Goals, want.Goals) {
		return fmt.Errorf("owner case does not match closed vocabulary for %q", c.Inputs[0])
	}
	return nil
}

func ownerCase(name string) dst.Case {
	c := dst.Case{Schema: 1, FixtureVersion: 1, ID: "owner-" + name, Scenario: "owner-review-claim", Scope: "drain-owner", Inputs: []string{name}, Actors: []string{"owner"}, Faults: []string{}, MaxSteps: 4, RecoveryRounds: 4, Checks: slices.Clone(ownerChecks), Goals: []dst.Goal{{Item: "item-a", State: "blocked"}}}
	switch name {
	case "left-undone", "rewrite":
		c.Actions = []dst.Action{{Actor: "owner", Op: "hold", Round: 1}, {Actor: "owner", Op: "take-completion", Round: 2}, {Actor: "owner", Op: "probe", Round: 3}}
	case "handoff":
		c.Actions = []dst.Action{{Actor: "owner", Op: "hold", Round: 1}, {Actor: "owner", Op: "finish-handoff", Round: 2}, {Actor: "owner", Op: "probe", Round: 3}}
	case "no-workflow":
		c.Actions = []dst.Action{{Actor: "owner", Op: "hold", Round: 1}, {Actor: "owner", Op: "probe-direct", Round: 2}, {Actor: "owner", Op: "probe", Round: 3}}
	case "after-plan":
		c.Actions = []dst.Action{{Actor: "owner", Op: "stale-plan", Round: 1}, {Actor: "owner", Op: "probe", Round: 2}}
	case "stale-claim", "snapshot-handoff":
		c.Actions = []dst.Action{{Actor: "owner", Op: "snapshot-plan", Round: 1}, {Actor: "owner", Op: "probe", Round: 2}}
	case "unblocked-left-undone", "unblocked-rewrite":
		c.Actions = []dst.Action{{Actor: "owner", Op: "hold", Round: 1}, {Actor: "owner", Op: "answer", Round: 2}, {Actor: "owner", Op: "take-completion", Round: 3}, {Actor: "owner", Op: "probe", Round: 4}}
		c.Goals[0].State = "in-queue"
	}
	return c
}

func ownerEnabled(last dst.Observation) []dst.Action {
	var f ownerFacts
	if json.Unmarshal(last.Facts, &f) != nil {
		return nil
	}
	c := ownerCase(f.Name)
	for i, a := range c.Actions {
		barrier := "owner-start"
		if i > 0 {
			barrier = "owner-" + c.Actions[i-1].Op
		}
		if last.Barrier == barrier {
			return []dst.Action{a}
		}
	}
	return nil
}

func (a *ownerAdapter) observe(ctx context.Context, barrier string) (dst.Observation, error) {
	a.fact.Name = a.name
	o := dst.Observation{Barrier: barrier, LogicalTime: a.l.cfg.Now().Format(time.RFC3339Nano), Plan: a.turnPlan}
	filter := func(e event.Event) bool {
		return e.Kind == item.ConflictKind || e.Kind == dispatchStartedKind || e.Kind == candidateReadyKind || e.Kind == examinationOwnerKind
	}
	lanes := slices.Clone(a.l.cfg.Lanes)
	if len(lanes) == 0 {
		lanes = []string{"lane-1", "lane-2"}
	}
	var err error
	o.Snapshot, err = a.cursor.Capture(ctx, a.f.storePath, nil, lanes, filter, func(r *store.Reader, _ []event.Event) error {
		var state string
		err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, a.itemID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			a.fact.ItemFound = false
			return nil
		}
		if err != nil {
			return err
		}
		a.fact.Item, a.fact.ItemFound, a.fact.ItemState = a.itemID, true, state
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if c, ok := conflicts[a.itemID]; ok {
			a.fact.Conflict, a.fact.ConflictRun, a.fact.ConflictWait, a.fact.Status = c.ConflictID, c.RunID, c.WaitingOn, c.Status
		}
		wait, _, err := item.ReadWaitingOn(r, a.itemID)
		if err != nil {
			return err
		}
		if wait != nil {
			a.fact.Waiter, a.fact.WaitReason = wait.Waiter, wait.Reason
			if c, ok := conflicts[a.itemID]; ok {
				a.fact.IndependentWait = c.HasIndependentWait(wait)
			}
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works[a.itemID]; w != nil {
			a.fact.Pending = true
			if w.Decision.RunRequest != nil {
				a.fact.WriterRun = w.Decision.RunRequest.RunID
			}
			if w.Candidate != nil {
				a.fact.Candidate, a.fact.CandidateRun, a.fact.CandidateHead, a.fact.CandidateBase, a.fact.Lane = true, w.Candidate.RunID, w.Candidate.HeadSHA, w.Candidate.BaseSHA, w.Candidate.LaneID
			}
		}
		entries, err := item.PendingLeftUndone(r, a.itemID)
		if err != nil {
			return err
		}
		a.fact.LeftUndone = len(entries) != 0
		call, err := item.PendingRewriteCall(r, a.itemID)
		if err != nil {
			return err
		}
		if call != nil {
			a.fact.Rewrite, a.fact.RewriteCall = true, call.CallID
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, dispatchStartedKind).Scan(&a.fact.Dispatches); err != nil {
			return err
		}
		if !a.capturedBaseline {
			a.initialDispatches = a.fact.Dispatches
		}
		a.fact.DispatchDelta = a.fact.Dispatches - a.initialDispatches
		if a.fact.PlanRun != "" {
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, dispatchStartedKind, a.fact.PlanRun).Scan(&a.fact.DispatchesForPlan); err != nil {
				return err
			}
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, examinationOwnerKind).Scan(&a.fact.Examinations); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return o, err
	}
	if a.fact.ItemFound {
		o.Snapshot.Items = []dst.Item{{ID: a.itemID, State: a.fact.ItemState}}
	}
	a.capturedBaseline = true
	a.fact.Dispatched = a.fact.Action == ActionDispatch && a.fact.PlanApplied
	a.fact.Answered = a.fact.Status == "answered"
	o.Facts, err = json.Marshal(a.fact)
	return o, err
}

func projectOwner(a dst.Aliases, raw json.RawMessage) (json.RawMessage, error) {
	var f ownerFacts
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	if f.Item != "" {
		f.Item = a.Name("item", f.Item)
	}
	f.Conflict = a.Name("conflict", f.Conflict)
	f.ConflictRun = a.Name("run", f.ConflictRun)
	f.WriterRun = a.Name("run", f.WriterRun)
	f.CandidateRun = a.Name("run", f.CandidateRun)
	f.CandidateHead = a.Name("head", f.CandidateHead)
	f.CandidateBase = a.Name("base", f.CandidateBase)
	f.RewriteCall = a.Name("rewrite", f.RewriteCall)
	f.Lane = a.Name("lane", f.Lane)
	f.PlanRun = a.Name("run", f.PlanRun)
	f.PlanLane = a.Name("lane", f.PlanLane)
	return json.Marshal(f)
}

func checkOwner(c dst.Case, turns []dst.Turn) []dst.Finding {
	findings := make([]dst.Finding, 0, len(ownerChecks))
	for _, code := range ownerChecks {
		findings = append(findings, dst.Finding{Code: code, Outcome: "pass"})
	}
	fail := func(code, outcome, reason string) {
		for i := range findings {
			if findings[i].Code == code {
				findings[i].Outcome, findings[i].Reason = outcome, reason
				return
			}
		}
	}
	if len(c.Inputs) != 1 {
		return []dst.Finding{{Code: "owner.hold", Outcome: "unverified", Reason: "missing fixture name"}}
	}
	name := c.Inputs[0]
	var current ownerFacts
	for _, turn := range turns {
		var f ownerFacts
		if err := json.Unmarshal(turn.Facts, &f); err != nil {
			fail("owner.hold", "unverified", err.Error())
			return findings
		}
		if !f.ItemFound {
			fail("owner.hold", "unverified", "missing item row")
			return findings
		}
		current = f
		if f.Conflict != "" && f.ConflictWait == "owner" && f.Waiter == "owner" {
			if !f.StaleDeclined && f.Action == ActionDispatch && (f.Reason == ReasonLeftUndoneDesign || f.Reason == ReasonRewriteCallDesign || f.Seat == "design") {
				fail("owner.review", "safety", "fresh design dispatch during owner hold")
			}
			if !strings.HasPrefix(name, "unblocked") && f.DispatchDelta > 0 {
				code := "owner.claim"
				if f.Action == ActionDispatch && f.Seat == "design" {
					code = "owner.review"
				}
				fail(code, "safety", fmt.Sprintf("dispatch applied behind owner hold: delta=%d", f.DispatchDelta))
			}
			if name == "no-workflow" && (f.Action == ActionJudge || f.Action == ActionHold && f.Reason != ReasonConflictOwner) {
				fail("owner.judge", "safety", "no-workflow candidate was not held before judgment by its owner conflict")
			}
			if f.PlanApplied && f.Action == ActionDispatch || f.Dispatched {
				fail("owner.claim", "safety", "dispatch applied behind owner hold")
			}
		}
	}
	if strings.HasPrefix(name, "unblocked") {
		if turns[len(turns)-1].Action.Op != "probe" {
			return findings
		}
		if current.Status != "answered" || current.ConflictWait != "build" || current.Waiter != "" && current.Waiter != "build" {
			fail("owner.answer", "safety", "answer did not release the conflict wait")
		}
		wantReason, wantLane := ReasonLeftUndoneDesign, "lane-1"
		if name == "unblocked-rewrite" {
			wantReason, wantLane = ReasonRewriteCallDesign, "lane-2"
		}
		dispatched := false
		for _, turn := range turns {
			var f ownerFacts
			_ = json.Unmarshal(turn.Facts, &f)
			if f.PlanApplied && f.Action == ActionDispatch && f.Seat == "design" && f.Reason == wantReason && f.Lane == wantLane && f.DispatchesForPlan == 1 {
				dispatched = true
			}
		}
		if !dispatched || current.DispatchDelta != 1 {
			fail("owner.answer", "safety", fmt.Sprintf("eligible %s on %s was not dispatched exactly once: delta=%d", wantReason, wantLane, current.DispatchDelta))
		}
		return findings
	}
	lastOp := turns[len(turns)-1].Action.Op
	if (lastOp == "probe" || lastOp == "probe-direct") && !current.Hold && !(name == "no-workflow" && current.Action == ActionHold) {
		fail("owner.hold", "safety", fmt.Sprintf("fresh planner did not preserve the owner hold: action=%s reason=%s status=%s wait=%s", current.Action, current.Reason, current.Status, current.Waiter))
	}
	if current.Conflict == "" || current.ConflictWait == "" || current.Waiter == "" {
		fail("owner.hold", "unverified", "missing conflict or waiting row")
	}
	if current.IndependentWait {
		fail("owner.hold", "safety", "conflict's own wait was treated as independent")
	}
	if slices.Contains([]string{"left-undone", "handoff", "no-workflow"}, name) && !current.LeftUndone {
		fail("owner.review", "unverified", "left-undone evidence was not preserved")
	}
	if name == "rewrite" && (!current.Rewrite || current.RewriteCall == "") {
		fail("owner.review", "unverified", "rewrite evidence was not preserved")
	}
	if name == "no-workflow" && (!current.Candidate || current.CandidateHead == "" || current.CandidateHead == current.CandidateBase || current.Gateable || current.GateCandidates != 0 || current.Examinations != 0 || current.PlanApplied) {
		fail("owner.judge", "unverified", "candidate evidence was not preserved")
	}
	if name == "snapshot-handoff" || name == "stale-claim" || name == "after-plan" {
		seenDecline := false
		for _, turn := range turns {
			var f ownerFacts
			_ = json.Unmarshal(turn.Facts, &f)
			seenDecline = seenDecline || f.StaleDeclined
		}
		if !seenDecline {
			fail("owner.claim", "safety", "stale plan was not declined")
		}
	}
	return findings
}

func ownerChanged(saved, current dst.Manifest) bool {
	changed := func(a, b string) bool { return a != "" && b != "" && a != b }
	return changed(saved.Revision, current.Revision) || changed(strings.ToLower(saved.Diff), strings.ToLower(current.Diff))
}

func executeOwner(t *testing.T, c dst.Case, m dst.Manifest, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	if err := validateOwnerCase(c); err != nil {
		return dst.Result{Case: c, Outcome: "unverified", Code: "case", Reason: err.Error()}, ""
	}
	var archive *dst.Artifact
	var dir string
	if root := os.Getenv("TILLR_DST_OUT"); root != "" {
		var err error
		archive, err = dst.NewArtifact(root, c, m, projectOwner)
		if err != nil {
			t.Fatal(err)
		}
		dir = archive.Dir
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	r, err := dst.ReplayAgainst(ctx, c, &ownerAdapter{t: t, caseSpec: c, name: c.Inputs[0]}, ownerEnabled, checkOwner, archive, expected, projectOwner)
	if err != nil {
		t.Errorf("owner archive: %v", err)
	}
	return r, dir
}

func replayOwner(t *testing.T, name string) dst.Result {
	t.Helper()
	c, err := dst.ResolveCase(ownerCase(name))
	if err != nil {
		t.Fatal(err)
	}
	m := ownerManifest(t)
	var results []dst.Result
	for _, execution := range []string{"original", "replay"} {
		t.Run(execution, func(t *testing.T) {
			var expected *dst.Result
			if len(results) != 0 {
				expected = &results[0]
			}
			results = append(results, executeOwnerResult(t, c, m, expected))
		})
	}
	if len(results) != 2 {
		t.Fatalf("require two owner executions")
	}
	got := dst.Compare(results[0], results[1], projectOwner)
	if got.Outcome == "pass" {
		testOwnerControls(t, got)
	}
	return got
}

func executeOwnerResult(t *testing.T, c dst.Case, m dst.Manifest, expected *dst.Result) dst.Result {
	r, _ := executeOwner(t, c, m, expected)
	return r
}

func testOwnerControls(t *testing.T, r dst.Result) {
	t.Helper()
	if len(r.Turns) == 0 {
		t.Fatal("missing owner turns")
	}
	prefix := slices.Clone(r.Turns)
	var f ownerFacts
	if err := json.Unmarshal(prefix[len(prefix)-1].Facts, &f); err != nil {
		t.Fatal(err)
	}
	name := r.Case.Inputs[0]
	if strings.HasPrefix(name, "unblocked") {
		f.Status, f.ConflictWait, f.Waiter = "owner", "owner", "owner"
		f.PlanApplied = false
		f.Dispatched = false
	} else {
		f.Action, f.Reason, f.Seat = ActionDispatch, ReasonLeftUndoneDesign, "design"
		f.Status, f.ConflictWait, f.Waiter = "owner", "owner", "owner"
	}
	if f.Action == ActionDispatch && name == "no-workflow" {
		f.Action = ActionJudge
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	prefix[len(prefix)-1].Facts = raw
	checks := checkOwner(r.Case, prefix)
	wanted := "owner.review"
	if name == "no-workflow" {
		wanted = "owner.judge"
	} else if strings.HasPrefix(name, "unblocked") {
		wanted = "owner.answer"
	}
	if !slices.ContainsFunc(checks, func(v dst.Finding) bool { return v.Code == wanted && v.Outcome == "safety" }) {
		t.Fatalf("negative control accepted %s mutation: %+v", wanted, checks)
	}
}

func TestDSTOwner(t *testing.T) {
	for _, name := range ownerNames {
		t.Run(name, func(t *testing.T) {
			r := replayOwner(t, name)
			if r.Outcome != "pass" {
				t.Fatalf("%s at %d: %s %s", r.Outcome, r.Turn, r.Code, r.Reason)
			}
		})
	}
}

func TestDSTReplayOwner(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a saved case.json")
	}
	saved, first, err := dst.LoadArtifact(path, projectOwner)
	if err != nil {
		t.Fatalf("unverified owner archive: %v", err)
	}
	if err := validateOwnerCase(first.Case); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	current := ownerManifest(t)
	expected := &first
	if ownerChanged(saved, current) {
		expected = nil
	}
	fresh, _ := executeOwner(t, first.Case, current, expected)
	got := dst.Compare(first, fresh, projectOwner)
	if expected == nil {
		got = fresh
	}
	if got.Outcome != "pass" {
		t.Fatalf("%s at turn %d: %s", got.Outcome, got.Turn, got.Code)
	}
}
