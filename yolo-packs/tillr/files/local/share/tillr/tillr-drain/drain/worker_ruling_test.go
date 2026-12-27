package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// The owner ruled on 2026-11-17 that an edit to an item's block or fence is no fact for its
// work: an in-flight workflow is never settled, released or invalidated because a hash of
// the block or of the fence changed (audit finding F-07).
func TestAnInFlightWorkflowIsNotInvalidatedByABlockOrFenceEdit(t *testing.T) {
	for _, edit := range []string{
		`UPDATE item_criteria SET text = 'revised criterion' WHERE item_id = 'item-a'`,
		`UPDATE items SET title = 'a reworded title' WHERE item_id = 'item-a'`,
		`UPDATE items SET allowed_paths = '["tools/changed/"]' WHERE item_id = 'item-a'`,
	} {
		t.Run(edit, func(t *testing.T) {
			f, l, _ := restartGraphFixture(t)
			l.pollOnly = true // Keep the finished worker pending while the inputs change.
			result := &LoopResult{}
			for i := 0; i < 5; i++ {
				graphPass(t, l, result)
			}
			if w := pendingForTest(t, f, "item-a"); w == nil || w.Done {
				t.Fatal("fixture has no in-flight workflow")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(edit)
				return err
			})
			if d := mustPlan(t, l)[0].decision; d.WorkflowRelease || d.Action == ActionSettle && d.To == "held" {
				t.Fatalf("an edit to the block or fence settled the in-flight workflow: %+v", d)
			}
		})
	}
}

// finishRefused completes a planned dispatch whose run ended refused at step: for a gate
// refusal its fast verdict names checkID failing with output; for any other step detail is
// the refusal's words. The examination is recorded through markExamined, which is where an
// identical repeat is routed.
func finishRefused(t *testing.T, f refusalLoopFixture, l *Loop, p plannedApplication, step, detail, checkID, output string) {
	t.Helper()
	refuseBeforeExamination(t, f, l, p, step, detail, checkID, output)
	if err := l.markExamined(context.Background(), p.decision); err != nil {
		t.Fatal(err)
	}
}

func refuseBeforeExamination(t *testing.T, f refusalLoopFixture, l *Loop, p plannedApplication, step, detail, checkID, output string) {
	t.Helper()
	ok, _, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("apply: %v %v", ok, err)
	}
	d := p.decision
	id := d.RunRequest.RunID
	dir := RunDir(l.cfg.Root, id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if raw, readErr := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), SessionIDFile)); readErr == nil && strings.TrimSpace(string(raw)) != "" {
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), id, strings.TrimSpace(string(raw)), runGit(t, f.root, "rev-parse", TrunkRef))
	} else {
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), id, "", runGit(t, f.root, "rev-parse", TrunkRef))
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	})
	if step == RefusalGate {
		logPath := filepath.Join(dir, checkID+".log")
		if err := os.WriteFile(logPath, []byte(output), 0600); err != nil {
			t.Fatal(err)
		}
		verdict := mustJSON(map[string]any{"payload": map[string]any{"result": "fail", "checks": []map[string]any{{"check_id": checkID, "result": "fail", "log_ref": logPath}, {"check_id": "passing", "result": "pass"}}}})
		if err := os.WriteFile(filepath.Join(dir, GateFastVerdictFile), []byte(verdict), 0600); err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, GateVerdictKind, id, map[string]any{"result": GateFailed}, l.cfg.Now())
		})
	}
	if err := l.refuse(context.Background(), Candidate{ItemID: d.ItemID, RunID: id, LaneID: d.LaneID, HeadSHA: l.headOf(context.Background(), d.LaneID), RefusalDetail: detail}, &LoopResult{}, step); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerDoesNotDispatchAcrossRepeatedEndingExamination(t *testing.T) {
	f, l := passFixture(t, "item-a")
	finishRefused(t, f, l, mustPlan(t, l)[0], RefusalNoOp, "", "", "")
	second := mustPlan(t, l)[0]
	refuseBeforeExamination(t, f, l, second, RefusalNoOp, "", "", "")

	// Finish the examination immediately after the planner reads the queued item.
	// The same write marks the run done and blocks the item on its owner.
	s := openFixture(t, f.storePath)
	defer s.Close()
	ctx := context.Background()
	examined := false
	read := func(fn func(*store.Reader) error) error {
		if err := s.ReadTx(ctx, fn); err != nil {
			return err
		}
		if !examined {
			examined = true
			return l.markExamined(ctx, second.decision)
		}
		return nil
	}
	tick := Pass{Now: l.cfg.Now().Format(time.RFC3339Nano), AvailableLanes: &l.cfg.Lanes}
	envs, err := planDefinitionWith(context.Background(), read, nil, tick, l.cfg.Policy, nil, defaultDefinition())
	if err != nil {
		t.Fatal(err)
	}
	if len(envs) != 1 {
		t.Fatalf("got %d decisions, want one", len(envs))
	}
	var d Decision
	if err := json.Unmarshal(envs[0].Payload, &d); err != nil {
		t.Fatal(err)
	}
	if next := mustPlan(t, l)[0].decision; next.Reason != ReasonConflictWhale {
		t.Fatalf("after examination: %+v", next)
	}
	if isDispatch(d) {
		t.Fatalf("dispatched %s across owner hold: %s", d.RunRequest.RunID, d.Reason)
	}
}

func itemConflict(t *testing.T, f refusalLoopFixture) item.Conflict {
	t.Helper()
	var c item.Conflict
	fixtureWrite(t, f, func(tx *store.Tx) error { cs, err := item.ReadConflicts(tx.Reader()); c = cs["item-a"]; return err })
	return c
}

func designSeatFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/work.md#work' WHERE item_id = 'item-a'`)
		return err
	})
	return f, l
}

// A gate refusal, a run that committed nothing, a fence escape and a refused landing go
// back to the item's worker with the evidence, the first time and every time: the next pass
// dispatches the item with the ending in its decision, uncounted, and never holds it for
// the owner (audit findings F-02 and F-03).
func TestAFailureReturnsToItsWorkerWithTheEvidence(t *testing.T) {
	for _, step := range []string{RefusalGate, RefusalNoOp, RefusalFence, RefusalLand} {
		t.Run(step, func(t *testing.T) {
			f, l := designSeatFixture(t)
			first := mustPlan(t, l)[0]
			finishRefused(t, f, l, first, step, "refused: tools/outside/x", "documents", "doc.md:12: dead anchor")
			d := mustPlan(t, l)[0].decision
			if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
				t.Fatalf("the failure did not return to its worker: %+v", d)
			}
			r := *d.Returned
			if r.RunID != first.decision.RunRequest.RunID || r.Cause != step || !strings.Contains(r.Detail, "refused: tools/outside/x") {
				t.Fatalf("the returned ending lost its evidence: %+v", r)
			}
			if step == RefusalGate && (len(r.Checks) != 1 || r.Checks[0].CheckID != "documents" || r.Checks[0].LogRef == "") {
				t.Fatalf("the failing gate checks were not carried: %+v", r.Checks)
			}
			brief := returnedBrief(r)
			for _, want := range []string{r.RunID, "refused: tools/outside/x", "refs/tillr/runs/" + r.RunID} {
				if !strings.Contains(brief, want) {
					t.Fatalf("the brief does not carry %q:\n%s", want, brief)
				}
			}
			if c := itemConflict(t, f); c.ConflictID != "" {
				t.Fatalf("a first failure raised a conflict: %+v", c)
			}
		})
	}
}

// Distinct failures are each returned up to the retry circuit breaker ceiling (4 failed
// attempts) without raising a conflict; the fourth failed attempt holds with the circuit breaker.
func TestFiveDifferentFailuresAreEachReturned(t *testing.T) {
	f, l := designSeatFixture(t)
	p := mustPlan(t, l)[0]
	for i := 0; i < 4; i++ {
		finishRefused(t, f, l, p, RefusalGate, "", "check", fmt.Sprintf("failure number %c", 'a'+i))
		if c := itemConflict(t, f); c.ConflictID != "" {
			t.Fatalf("failure %d raised a conflict: %+v", i+1, c)
		}
		p = mustPlan(t, l)[0]
		if i < 3 {
			if p.decision.Action != ActionDispatch || p.decision.Reason != ReasonReturned {
				t.Fatalf("failure %d was not returned: %+v", i+1, p.decision)
			}
		} else {
			if p.decision.Action != ActionHold || !strings.HasPrefix(p.decision.Reason, ReasonRetryCircuitBreaker) {
				t.Fatalf("failure %d did not trip retry circuit breaker: %+v", i+1, p.decision)
			}
		}
	}
}

// An identical repeat — the same producer, cause and evidence as an earlier ending — is not
// sent to the worker again: the conflict goes to the design seat with both records.
func TestAnIdenticalRepeatGoesToTheDesignSeat(t *testing.T) {
	for _, step := range []string{RefusalGate, RefusalFence} {
		t.Run(step, func(t *testing.T) {
			f, l := designSeatFixture(t)
			first := mustPlan(t, l)[0]
			// The same failure, differing only by the run's own id and a duration.
			finishRefused(t, f, l, first, step, "escaped "+first.decision.RunRequest.RunID+"/x", "documents", first.decision.RunRequest.RunID+": dead anchor after 12 ms")
			second := mustPlan(t, l)[0]
			finishRefused(t, f, l, second, step, "escaped "+second.decision.RunRequest.RunID+"/x", "documents", second.decision.RunRequest.RunID+": dead anchor after 30 ms")
			c := itemConflict(t, f)
			if c.Status != "raised" || c.WaitingOn != "design" || !strings.HasPrefix(c.Text, IdenticalRepeatPrefix) {
				t.Fatalf("the identical repeat did not go to the design seat: %+v", c)
			}
			for _, want := range []string{first.decision.RunRequest.RunID, second.decision.RunRequest.RunID} {
				if !strings.Contains(c.Text, want) {
					t.Fatalf("the conflict lacks %s: %s", want, c.Text)
				}
			}
			d := mustPlan(t, l)[0].decision
			if d.Seat != "design" || d.BlockConflict == nil {
				t.Fatalf("the repeat was not dispatched to the design seat: %+v", d)
			}
			// Replaying the examination after a restart raises nothing twice.
			if err := l.markExamined(context.Background(), second.decision); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var n int
				err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'item.conflict'`).Scan(&n)
				if n != 1 {
					t.Errorf("%d conflict events, want 1", n)
				}
				return err
			})
		})
	}
}

// The live store holds items the removed rules parked: a no-op whose input-change
// re-admission also ended no-op (`readmission-exhausted`), and refusals recorded before
// evidence keys existed. At the next pass under the new rules each is returned to its
// worker without hand repair, and an unkeyed ending is never read as a repeat.
func TestItemsTheRemovedRulesParkedAreReturnedAtTheNextPass(t *testing.T) {
	f, l := designSeatFixture(t)
	legacy := func(p plannedApplication) {
		ok, _, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("apply: %v %v", ok, err)
		}
		id := p.decision.RunRequest.RunID
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: p.decision.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
				return err
			}
			// A refusal as the store recorded it before evidence keys existed.
			return appendEffect(tx, RefusalKind, id, map[string]any{"step": RefusalNoOp, "item_id": "item-a"}, l.cfg.Now())
		})
	}
	first := mustPlan(t, l)[0]
	legacy(first)
	if err := l.markExamined(context.Background(), first.decision); err != nil {
		t.Fatal(err)
	}
	// The removed rule's re-admitted second dispatch, as the store recorded it.
	second := mustPlan(t, l)[0]
	second.decision.Readmitted, second.decision.Reason, second.decision.Returned = true, "inputs-changed: tillr-build", nil
	legacy(second)
	if err := l.markExamined(context.Background(), second.decision); err != nil {
		t.Fatal(err)
	}
	if c := itemConflict(t, f); c.ConflictID != "" {
		t.Fatalf("an unkeyed legacy ending was read as a repeat: %+v", c)
	}
	d := mustPlan(t, l)[0].decision
	if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalNoOp {
		t.Fatalf("the parked item was not returned: %+v", d)
	}
}

// An item the removed one-fix-run rule parked as conflict-exhausted — its latest run, a
// conflict-fix run, ended in a second squash conflict — is returned at the next pass with
// the conflict as its evidence, with no migration step: holds are derived on every pass.
func TestAnItemParkedAsConflictExhaustedIsReturnedAtTheNextPass(t *testing.T) {
	f, l := designSeatFixture(t)
	p := mustPlan(t, l)[0]
	ok, _, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("apply: %v %v", ok, err)
	}
	id := p.decision.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: p.decision.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
			return err
		}
		// The second conflict as the removed rule recorded it: no fix run, no evidence key.
		return appendEffect(tx, RefusalKind, id, map[string]any{"step": RefusalConflict, "item_id": "item-a", "conflict_paths": []string{"CONFLICT (content): Merge conflict in base.txt"}}, l.cfg.Now())
	})
	if err := l.markExamined(context.Background(), p.decision); err != nil {
		t.Fatal(err)
	}
	d := mustPlan(t, l)[0].decision
	if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalConflict {
		t.Fatalf("the parked conflict was not returned: %+v", d)
	}
}

// The planner has read the queued item, but readPassPlansWith has not yet
// attached the version that the writer will check.
func TestDispatchCannotClaimAnOwnerHoldRecordedBeforeVersioning(t *testing.T) {
	f, l := passFixture(t, "item-a")
	p := planAcrossOwnerHold(t, f, l, "", func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-a", ItemID: "item-a", RunID: "blocked-run",
			Text: "requires whale decision", Status: "whale", WaitingOn: "whale",
		}, l.cfg.Now())
	})
	assertNoStaleClaim(t, f, l, p)
	if d := mustPlan(t, l)[0].decision; d.Action != ActionHold || d.Reason != ReasonConflictWhale {
		t.Fatalf("whale hold lost: %+v", d)
	}
}

func assertNoStaleClaim(t *testing.T, f refusalLoopFixture, l *Loop, p plannedApplication) {
	t.Helper()
	if n := dispatchCount(t, f.storePath); n != 0 {
		t.Fatalf("stale claim recorded %d dispatches", n)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		leases, err := activeLeases(r, l.cfg.Now(), []string{p.decision.LaneID})
		if len(leases) != 0 {
			t.Fatalf("stale claim leased lane: %+v", leases)
		}
		return err
	})
}

func TestHookDispatchCannotClaimAnOwnerHoldRecordedBeforeVersioning(t *testing.T) {
	for _, tc := range []struct{ name, blocked, kind string }{
		{"literal", StateBlocked, ""},
		{"top-level", "waiting", ""},
		{"per-kind", "waiting", "finding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := refusalLoopFixture{root: t.TempDir(), laneRoot: t.TempDir(), storePath: filepath.Join(t.TempDir(), "board.sqlite3")}
			s, err := store.Open(ctx, f.storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			d := definition.Definition{
				Name: "findings", Version: 1, Completes: "hook", Retention: "keep",
				Hooks:         &definition.Hooks{Argv: []string{"finding-hook"}, Names: []string{"complete-item"}},
				BriefTemplate: "template.md", Ready: StateInQueue, Closed: "closed", Finished: []string{"closed"},
				Blocked: tc.blocked,
			}
			if tc.kind != "" {
				d.Blocked = StateBlocked
				d.DefaultKind = tc.kind
				d.Kinds = map[string]definition.Lifecycle{tc.kind: {
					States: []string{d.Ready, tc.blocked, d.Closed}, Ready: d.Ready, Blocked: tc.blocked, Closed: d.Closed, Finished: d.Finished,
					Transitions: []definition.Transition{{From: d.Ready, To: tc.blocked}, {From: d.Ready, To: d.Closed}},
				}}
			}
			d.States = []string{d.Ready, d.Blocked, d.Closed}
			d.Transitions = []definition.Transition{{From: d.Ready, To: d.Blocked}, {From: d.Ready, To: d.Closed}}
			writeForkFile(t, filepath.Join(f.root, d.BriefTemplate), "Finding {{ITEM_ID}}\n{{TASK}}\n")
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := definition.Set(ctx, s, raw); err != nil {
				t.Fatal(err)
			}
			seedRefusalItem(t, s, "item-a")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			l.cfg.TmpUsagePath = t.TempDir()
			if err := l.startDefinition(ctx); err != nil {
				t.Fatal(err)
			}
			owner := item.WaitingOn{Waiter: "owner", Reason: "approval required"}
			p := planAcrossOwnerHold(t, f, l, "", func(tx *store.Tx) error {
				if _, err := item.SetState(ctx, tx, "item-a", tc.blocked, l.cfg.Now(), owner); err != nil {
					return err
				}
				rows, err := readItems(tx.Reader())
				if err != nil {
					return err
				}
				if len(rows) != 1 || rows[0].State != tc.blocked || rows[0].Kind != tc.kind {
					t.Fatalf("unexpected held item: %+v", rows)
				}
				wait, _, err := item.ReadWaitingOn(tx.Reader(), "item-a")
				if err != nil {
					return err
				}
				if wait == nil || wait.Waiter != owner.Waiter || wait.Reason != owner.Reason {
					t.Fatalf("unexpected wait: %+v", wait)
				}
				return nil
			})
			assertNoStaleClaim(t, f, l, p)
			if plans := mustPlan(t, l); len(plans) != 1 || plans[0].decision.Action != ActionHold || plans[0].plannedWaits["item-a"].Waiter != owner.Waiter {
				t.Fatalf("owner hold lost: %+v", plans)
			}
		})
	}
}

func TestCompletionHandoffCannotClaimAnOwnerHoldRecordedBeforeVersioning(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	result := &LoopResult{}
	graphPass(t, l, result) // Run the first node.
	graphPass(t, l, result) // Advance to the second node on the same lane.
	p := planAcrossOwnerHold(t, f, l, "item-a", func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-a", ItemID: "item-a", RunID: "run-item-a-a1-n1",
			Text: "requires owner decision", Status: "owner", WaitingOn: "owner",
		}, l.cfg.Now())
	})
	if p.decision.RunRequest.RunID != "run-item-a-a1-n2" {
		t.Fatalf("expected the next node, got %+v", p.decision)
	}
}

func TestDesignDispatchCannotClaimAnOwnerWaitThatReplacedItsBlock(t *testing.T) {
	f, l := designSeatFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-a", ItemID: "item-a", RunID: "blocked-run",
			Text: "requires design decision", Status: "raised", WaitingOn: "design",
		}, l.cfg.Now())
	})
	p := planAcrossOwnerHold(t, f, l, "", func(tx *store.Tx) error {
		_, err := item.SetState(context.Background(), tx, "item-a", StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "requires owner decision"})
		return err
	})
	if p.decision.Seat != "design" || p.plannedWaits["item-a"].Waiter != "design" {
		t.Fatalf("expected the original design wait, got %+v", p)
	}
}

func planAcrossOwnerHold(t *testing.T, f refusalLoopFixture, l *Loop, onlyItem string, hold func(*store.Tx) error) plannedApplication {
	t.Helper()
	ctx := context.Background()
	s := openFixture(t, f.storePath)
	defer s.Close()
	reads := 0
	read := func(fn func(*store.Reader) error) error {
		if err := s.ReadTx(ctx, fn); err != nil {
			return err
		}
		reads++
		// readPassPlansWith reads the loop inputs, then the planner reads the queue.
		if reads == 2 {
			if onlyItem == "" && l.idleWait.planRows == nil {
				t.Fatal("the full pass has not recorded the queue snapshot")
			}
			fixtureWrite(t, f, hold)
		}
		return nil
	}
	var plans []plannedApplication
	if err := l.readPassPlansWith(ctx, read, nil, l.cfg.Now(), onlyItem, nil, &plans, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if reads < 3 || len(plans) != 1 || plans[0].decision.Action != ActionDispatch || plans[0].decision.RunRequest == nil {
		t.Fatalf("reads=%d plans=%+v", reads, plans)
	}
	p := plans[0]
	before := eventCount(t, f.storePath)
	base := ""
	if !l.nonLanding {
		base = runGit(t, f.root, "rev-parse", TrunkRef)
	}
	generation := ""
	ok, work, err := l.applyPlanRecorded(ctx, p, &base, l.cfg.Now(), &generation)
	if err != nil || ok || work != nil || generation != "" {
		t.Fatalf("stale dispatch: applied=%v work=%t generation=%q err=%v", ok, work != nil, generation, err)
	}
	assertOnlyDispatchDecline(t, f.storePath, before, p.decision, "item or lane state changed since planning")
	return p
}

type ownerAuxiliaryReviewFixture struct {
	f                  refusalLoopFixture
	l                  *Loop
	steps              *plannerFlawSteps
	result             LoopResult
	completion         runCompletion
	base, itemID, head string
	writer             ownerAuxiliaryRun
	conflict           item.Conflict
}

type ownerAuxiliaryRun struct{ RunID, LaneID string }

// ownerAuxiliaryReviewFixtureForDST builds the production two-lane build-verify
// fixture through writer settlement while retaining its handoff for the caller.
func ownerAuxiliaryReviewFixtureForDST(t *testing.T, rewrite bool) ownerAuxiliaryReviewFixture {
	t.Helper()
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 2)
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	expansionFile(t, f.root, "build-verify", `"stages":[
                {"id":"work","kind":"agent","seat":"build","access":"write"},
                {"id":"verify","kind":"agent","seat":"verify","access":"read_only","judge_classes":["verification-only"]}],
                "edges":[{"from_node":"work","to_node":"verify"}],
                "exit":{"requires_nodes":["work","verify"],"requires_candidate":"commit_required","evaluator_slot":"verify"}`)
	runGit(t, f.root, "commit", "-qm", "add build and verify workflow")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	steps := &plannerFlawSteps{workflowSteps: &workflowSteps{t: t, f: f}, onRun: func(req run.Request, laneDir, _, _ string) string {
		if req.NodeID != "work" {
			return "RESULT: done\n"
		}
		wt := filepath.Join(laneDir, WorktreeDir)
		writeForkFile(t, filepath.Join(wt, "result.txt"), "built\n")
		runGit(t, wt, "add", "result.txt")
		runGit(t, wt, "commit", "-qm", "build result")
		if rewrite {
			return "RESULT: done\n"
		}
		return "LEFT-UNDONE: [{\"quote\":\"Update the design.\",\"reason\":\"other-seat\",\"evidence\":\"design owns the document\"}]\nRESULT: done\n"
	}}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	l.cfg.Policy.Seats["verify"] = "reviewer"
	l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: "fixture"}
	runGit(t, l.lanePath("lane-1"), "reset", "--hard", base)
	var itemID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{Title: "Build result", Words: []byte("Build the result. Update the design."), Workflow: "build-verify@v1", Destination: item.Destination{To: "last"}, Ordinary: true, At: l.cfg.Now()})
		itemID = env.ID
		return err
	})
	result := &LoopResult{}
	graphPass(t, l, result)
	if len(steps.runs) != 1 {
		t.Fatalf("writer not dispatched: %+v %+v", result, decisionFor(t, l, itemID).decision)
	}
	if stop, err := l.pass(ctx, result); stop != "" || err != nil {
		t.Fatalf("settle: %s %v", stop, err)
	}
	completion := receiveHandoffCompletion(t, l)
	writer := steps.runs[0]
	head := runGit(t, l.lanePath(writer.LaneID), "rev-parse", "HEAD")
	if rewrite {
		recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "missing criterion")
	}
	return ownerAuxiliaryReviewFixture{f: f, l: l, steps: steps, result: *result, completion: completion, base: base, itemID: itemID, head: head, writer: ownerAuxiliaryRun{RunID: writer.RunID, LaneID: writer.LaneID}, conflict: item.Conflict{ConflictID: "conflict-a", ItemID: itemID, RunID: writer.RunID, Text: "requires whale decision", Status: "whale", WaitingOn: "whale"}}
}

func TestOwnerConflictBeforeAuxiliaryReview(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		handoff, rewrite, unblocked bool
	}{
		{name: "left-undone"},
		{name: "left-undone-handoff", handoff: true},
		{name: "rewrite", rewrite: true},
		{name: "unblocked-left-undone", unblocked: true},
		{name: "unblocked-rewrite", rewrite: true, unblocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			x := ownerAuxiliaryReviewFixtureForDST(t, tc.rewrite)
			f, l, result := x.f, x.l, &x.result
			completion, base, id, head := x.completion, x.base, x.itemID, x.head
			writer := x.writer
			w := pendingForTest(t, f, id)
			if !w.Ready || w.LaneReleased || w.Candidate != nil || w.Decision.RunRequest == nil || w.Decision.RunRequest.NodeID != "verify" {
				t.Fatalf("not ready for verify: %+v %+v", w, result)
			}
			conflict := x.conflict
			checkPending := func() {
				t.Helper()
				if err := l.readStore(ctx, func(r *store.Reader) error {
					if tc.rewrite {
						call, err := item.PendingRewriteCall(r, id)
						if err == nil && call == nil {
							t.Error("missing rewrite call")
						}
						return err
					}
					entries, err := item.PendingLeftUndone(r, id)
					if err != nil {
						return err
					}
					if head == base || len(entries) != 1 || entries[0].HeadSHA != head || entries[0].RunID != writer.RunID {
						t.Errorf("pending review at %s: %+v", head, entries)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			checkPending()
			if !tc.unblocked {
				fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, conflict, l.cfg.Now()) })
			}
			before := countStoreEvents(t, f.storePath, dispatchStartedKind, "")
			if tc.handoff {
				if stop, err := l.finishRunStep(ctx, completion, result); stop != "" || err != nil {
					t.Fatalf("handoff: %s %v", stop, err)
				}
			} else {
				if stop, err := l.takeCompletion(completion, result); stop != "" || err != nil {
					t.Fatalf("completion: %s %v", stop, err)
				}
				p := decisionFor(t, l, id)
				d := p.decision
				ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
				if err != nil || !ok {
					t.Fatalf("apply %s %s: %v %v", d.Action, d.Reason, ok, err)
				}
				if tc.unblocked {
					reason, lane := ReasonLeftUndoneDesign, writer.LaneID
					if tc.rewrite {
						reason, lane = ReasonRewriteCallDesign, "lane-2"
					}
					if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != reason || d.LaneID != lane || d.RunRequest == nil || countStoreEvents(t, f.storePath, dispatchStartedKind, d.RunRequest.RunID) != 1 {
						t.Fatalf("expected recorded %s on %s: %+v", reason, lane, d)
					}
					return
				}
				if d.Action == ActionSettle {
					l.launchExamination(ctx, d, work, l.cfg.Now(), &PassTiming{}, nil)
				}
			}
			drainOwned(t, l, result)
			checkHeld := func() {
				t.Helper()
				if after := countStoreEvents(t, f.storePath, dispatchStartedKind, ""); after != before {
					t.Fatalf("dispatches %d -> %d while waiting for owner", before, after)
				}
				p := decisionFor(t, l, id)
				wait := p.plannedWaits[id]
				if wait.Waiter != "whale" || conflict.HasIndependentWait(&wait) || p.decision.Action != ActionHold || p.decision.Reason != ReasonConflictWhale {
					t.Fatalf("whale wait: %+v, decision: %+v", wait, p.decision)
				}
				checkPending()
			}
			checkHeld()
			graphPass(t, l, result)
			checkHeld()
		})
	}
}
