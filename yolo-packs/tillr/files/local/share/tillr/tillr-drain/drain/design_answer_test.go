package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const answerDocBase = "# Doc\n\n### Old title\n\n<!-- tillr: item id=\"item-x\" paths=\"tools/x/\" -->\n- **c1:** the first criterion\n\n### Next\n\nother text\n"

// commitDoc commits docs/x.md with body and answers the commit.
func commitDoc(t *testing.T, root, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "docs/x.md"), body)
	runGit(t, root, "add", "docs/x.md")
	runGit(t, root, "commit", "-qm", "doc")
	return runGit(t, root, "rev-parse", "HEAD")
}

// On 2026-11-17 run-item-drain-spend-ceiling-a6 added a ruling inside its item's block, on
// a base older than the trunk commit that renamed the block's heading. Its body_ref names
// the new heading, which neither the base nor the candidate holds, so both read "body
// anchor missing", the answer read as "did not amend the blocked item block", and the
// committed answer went to the owner without a gate. The block is found by its id when
// the anchor is gone.
func TestADesignAnswerOnABaseOlderThanItsHeadingIsReadAsAmended(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	base := commitDoc(t, f.root, answerDocBase)
	head := commitDoc(t, f.root, "# Doc\n\n### Old title\n\n<!-- tillr: item id=\"item-x\" paths=\"tools/x/\" -->\n- **c1:** the first criterion\n\n**Ruling:** c1 stands.\n\n### Next\n\nother text\n")
	exists, changed, err := l.designBlockAnswer(context.Background(), Candidate{ItemID: "item-x", RunID: "run-item-x-a2", BaseSHA: base, HeadSHA: head, Worktree: f.root}, "docs/x.md#new-title")
	if err != nil || !exists || !changed {
		t.Fatalf("the amended block was read as exists=%v changed=%v (%v)", exists, changed, err)
	}
	same, err := l.definitionChanged(context.Background(), Candidate{ItemID: "item-x", BaseSHA: base, HeadSHA: base, Worktree: f.root}, "docs/x.md#new-title")
	if err != nil || same {
		t.Fatalf("an unchanged block was read as changed: %v (%v)", same, err)
	}
}

// On 2026-11-17 run-rewrite-item-run-refs-dropped-once-landed-a4 answered its rewrite
// conflict by retitling the section, which is what a prose rewrite does, and committed it.
// The settlement looked for a block whose id is the rewrite item's own, which no document
// holds, read the answer as "removed or renamed its item block", and sent it to the owner
// without a gate. A rewrite item's block is its original item's.
func TestARewriteDesignAnswerThatRetitlesItsSectionIsReadAsAmended(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	base := commitDoc(t, f.root, answerDocBase)
	head := commitDoc(t, f.root, "# Doc\n\n### A clearer title\n\n<!-- tillr: item id=\"item-x\" paths=\"tools/x/\" -->\n- **c1:** the first criterion, in plainer words\n\n### Next\n\nother text\n")
	exists, changed, err := l.designBlockAnswer(context.Background(), Candidate{ItemID: "rewrite-item-x", RunID: "run-rewrite-item-x-a4", BaseSHA: base, HeadSHA: head, Worktree: f.root}, "docs/x.md#old-title")
	if err != nil || !exists || !changed {
		t.Fatalf("the retitled rewrite was read as exists=%v changed=%v (%v)", exists, changed, err)
	}
	gone := commitDoc(t, f.root, "# Doc\n\n### Next\n\nother text\n")
	exists, _, err = l.designBlockAnswer(context.Background(), Candidate{ItemID: "rewrite-item-x", RunID: "run-rewrite-item-x-a5", BaseSHA: base, HeadSHA: gone, Worktree: f.root}, "docs/x.md#old-title")
	if err != nil || exists {
		t.Fatalf("a removed block was read as present: %v (%v)", exists, err)
	}
}

// misreadDesignAnswer claims item-a's design run, commits head on its lane as that run's
// candidate, and records the settlement the earlier rule wrote: the conflict with the
// owner, reading the committed answer as no amendment.
func misreadDesignAnswer(t *testing.T, f refusalLoopFixture, l *Loop, amend bool) (string, string) {
	t.Helper()
	p := decisionFor(t, l, "item-a")
	ok, work, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("design claim: %v %v", err, ok)
	}
	d := work.Decision
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	head := base
	if amend {
		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeBlock(t, lane, "item-a", "- **c1:** the criterion, amended by the design run")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer")
		head = runGit(t, lane, "rev-parse", "HEAD")
		runGit(t, f.root, "update-ref", "refs/tillr/runs/"+d.RunRequest.RunID, head)
	}
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	c, _ := conflictOf(t, f, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		cand := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, BaseSHA: base, HeadSHA: head, Worktree: l.lanePath("lane-1")}
		if err := appendEffect(tx, candidateReadyKind, rec.RunID, cand, l.cfg.Now()); err != nil {
			return err
		}
		c.Status, c.WaitingOn = "owner", "owner"
		c.Text += "\nDesign run " + rec.RunID + " did not amend the blocked item block briefs/item-a.md"
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return rec.RunID, head
}

// The two answers dropped on 2026-11-17 sit with the owner, recorded by the earlier
// rule. A recorded "did not amend" or "removed or renamed" whose committed candidate does
// amend the block is re-read once: the conflict is raised again for the design seat,
// naming the commit that holds the earlier answer, and nothing is spent.
func TestADesignAnswerMisreadBeforeTheFixIsRaisedAgainNamingItsCommit(t *testing.T) {
	f, l := designConflictFixture(t)
	design, head := misreadDesignAnswer(t, f, l, true)
	if err := l.settleMisreadDesignAnswers(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, _ := conflictOf(t, f, "item-a")
	if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" || !strings.Contains(c.Text, shortSHA(head)) || !strings.Contains(c.Text, design) {
		t.Fatalf("the misread answer was not raised again naming %s: %+v", shortSHA(head), c)
	}
	if m := lastDesignMark(t, f, c.ConflictID); m.RunID != design || m.Reraised || !m.Misread {
		t.Fatalf("the re-read was not recorded, or spent the allowance: %+v", m)
	}
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch || d.BlockConflict == nil {
		t.Fatalf("the design seat is not dispatched again: %+v", d)
	}
}

// A recorded "did not amend" that is true is no objection naming the owner either: the
// owner ruled on 2026-11-17 that a design run's gated commit is its answer whatever it
// changed, so the hold is raised again for the design seat like a misread one.
func TestADesignRunThatTrulyDidNotAmendIsRaisedAgainToo(t *testing.T) {
	f, l := designConflictFixture(t)
	design, _ := misreadDesignAnswer(t, f, l, false)
	if err := l.settleMisreadDesignAnswers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" || !strings.Contains(c.Text, design) {
		t.Fatalf("a recorded no-amendment stayed with the owner: %+v", c)
	}
	before := eventCount(t, f.storePath)
	if err := l.settleMisreadDesignAnswers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("a second pass wrote %d event(s)", got-before)
	}
}

func companionPlanDesignAnswerFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
	f, l := passFixture(t, "item-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[]}}'`}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = ?`, "docs/design/foo-plan.md#task-t1-build-it", "item-foo-t1"); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      "conflict-foo-t1",
			ItemID:          "item-foo-t1",
			RunID:           "blocked-run",
			BodyRef:         "docs/design/foo-plan.md#task-t1-build-it",
			Text:            "requires design",
			Status:          "raised",
			WaitingOn:       "design",
			BlockedCriteria: []string{"c1"},
		}, l.cfg.Now())
	})
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** the first criterion\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "companion plan")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, l.laneTarget("lane-1"), "reset", "--hard", base)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "docs/design/foo-plan.md\n")
	return f, l, mustPlan(t, l)[0].decision, base
}

func TestACompanionPlanTaskDesignAnswerWithIntactHeadingIsAccepted(t *testing.T) {
	f, l, _, base := companionPlanDesignAnswerFixture(t)
	plan := mustPlan(t, l)[0]
	ok, work, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("design claim: %v %v", err, ok)
	}
	d := work.Decision
	target := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(target, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** the amended criterion\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "amend task t1")
	head := runGit(t, target, "rev-parse", "HEAD")

	exists, changed, err := l.designBlockAnswer(context.Background(), Candidate{
		ItemID:   d.ItemID,
		RunID:    d.RunRequest.RunID,
		BaseSHA:  base,
		HeadSHA:  head,
		Worktree: target,
	}, "docs/design/foo-plan.md#task-t1-build-it")
	if err != nil || !exists || !changed {
		t.Fatalf("companion plan task amendment was read as exists=%v changed=%v (%v)", exists, changed, err)
	}

	if err := os.MkdirAll(RunDir(l.cfg.Root, d.RunRequest.RunID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, "RESULT: done\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
	if outcome.err != nil {
		t.Fatalf("settle: %v", outcome.err)
	}
	c, _ := conflictOf(t, f, d.ItemID)
	if strings.Contains(c.Text, "removed or renamed its item block") {
		t.Fatalf("intact companion plan task was refused as removed/renamed: %+v", c)
	}
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != d.RunRequest.RunID {
		t.Fatalf("expected conflict to await gate after intact task answer, got: %+v", c)
	}
}

func TestACompanionPlanTaskDesignAnswerThatRemovesOrRenamesTaskIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "removed",
			body: "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t2: Other task\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** other\n",
		},
		{
			name: "renamed_id",
			body: "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1-renamed: Build it\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** the first criterion\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, d, base := companionPlanDesignAnswerFixture(t)
			target := l.laneTarget("lane-1")
			writeForkFile(t, filepath.Join(target, "docs/design/foo-plan.md"), tc.body)
			runGit(t, target, "add", ".")
			runGit(t, target, "commit", "-qm", "remove or rename task t1")
			head := runGit(t, target, "rev-parse", "HEAD")

			c := settleDesignReport(t, f, l, d, base, "RESULT: done\n")
			if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" || !strings.Contains(c.Text, "removed or renamed its item block") || !strings.Contains(c.Text, shortSHA(head)) {
				t.Fatalf("removed/renamed companion plan task was not refused as expected: %+v", c)
			}
		})
	}
}

// A candidate whose recorded base predates a trunk edit to its item's document, and whose
// head sits on that edit, differs from the base in the block only because of the trunk
// edit. The worker's own change is measured from where its head left the trunk.
func TestDefinitionChangedIgnoresTrunkEditsBetweenStaleBaseAndHead(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	base := commitDoc(t, f.root, answerDocBase)
	trunkEdit := strings.Replace(answerDocBase, "the first criterion", "the first criterion, restamped", 1)
	trunkTip := commitDoc(t, f.root, trunkEdit)
	runGit(t, f.root, "checkout", "-q", "-b", "lane-side")
	other := commitDoc(t, f.root, trunkEdit+"\nan unrelated trailing note\n")
	cand := Candidate{ItemID: "item-x", BaseSHA: base, HeadSHA: other, Worktree: f.root}
	changed, err := l.definitionChanged(ctx, cand, "docs/x.md#old-title")
	if err != nil || changed {
		t.Fatalf("a trunk edit under a stale base was read as the worker's: changed=%v (%v)", changed, err)
	}
	edited := commitDoc(t, f.root, strings.Replace(trunkEdit, "the first criterion, restamped", "the worker's own words", 1))
	cand.HeadSHA = edited
	if changed, err = l.definitionChanged(ctx, cand, "docs/x.md#old-title"); err != nil || !changed {
		t.Fatalf("a worker edit to the block was missed: changed=%v (%v)", changed, err)
	}
	_ = trunkTip
}

// A design run that removes its item block leaves its conflict raised for the design seat.
// Neither the planner nor the retry face may then disagree about who moves: the loop
// dispatches the design seat again, and the item is never held as boundary-scope-escape.
func TestARemovedBlockLeavesTheItemDispatchableToTheDesignSeatNotHeld(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	target := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(target, "briefs/item-a.md"), "the block is gone\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "remove the block")
	c := settleDesignReport(t, f, l, d, base, "RESULT: done\n")
	if c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("conflict not raised for design: %+v", c)
	}
	// The loop marks the design node refused when it raises the conflict again.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,'refused')`, d.ItemID, 1, "design", d.RunRequest.RunID)
		return err
	})
	var hold string
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		var e error
		hold, e = commandNodeHold(r, d.ItemID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if hold != "" {
		t.Fatalf("commandNodeHold holds a raised design conflict as %q", hold)
	}
	next := decisionFor(t, l, "item-a").decision
	if next.Action == ActionHold || next.Reason == ReasonBoundaryScopeEscape {
		t.Fatalf("a raised design conflict is held as %q (%s): the loop never dispatches it", next.Reason, next.Action)
	}
	if !isDispatch(next) || next.BlockConflict == nil || next.BlockConflict.WaitingOn != "design" {
		t.Fatalf("the design seat is not dispatched again: %+v", next)
	}
}

// An unread reader whose item's conflict is already answered is not held for a retry: the
// retry face accepts none while the loop moves from the conflict's state, so the hold
// named a command that was refused.
func TestUnreadReaderHoldYieldsToAnAnsweredConflict(t *testing.T) {
	f, l, _ := legacyUnreadReader(t)
	hold := func() string {
		var reason string
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			reason, err = unreadAnswerHold(r, "item-a")
			return err
		})
		return reason
	}
	if got := hold(); got != ReasonNodeAnswerUnread+": scout2" {
		t.Fatalf("without a conflict: %q", got)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-run-item-a-a1", ItemID: "item-a", RunID: "run-item-a-a1", BodyRef: "briefs/item-a.md", Text: "# run report\nanswered", Status: "answered", WaitingOn: "build"}, l.cfg.Now())
	})
	if got := hold(); got != "" {
		t.Fatalf("with an answered conflict the item is still held: %q", got)
	}
}

// An owner-addressed question is already a live board wait. Reclassifying its blocked
// writer as an unread answer both names the wrong mover and strands the question.
func TestUnreadReaderHoldYieldsToOwnerQuestion(t *testing.T) {
	f, l, _ := legacyUnreadReader(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-owner-question",
			ItemID:     "item-a",
			RunID:      "run-item-a-a1",
			Text:       "Authorize a retry?\nNEXT-ACTOR: owner\nRESULT: blocked",
			Status:     "owner",
			WaitingOn:  "owner",
		}, l.cfg.Now())
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		hold, err := unreadAnswerHold(r, "item-a")
		if err != nil {
			return err
		}
		if hold != "" {
			t.Fatalf("owner question was held as %q, want no node-answer-unread hold", hold)
		}
		return nil
	})
}

func TestRaisedDesignConflictDispatchableAcrossNodeOutputMissingAndNodeFailed(t *testing.T) {
	cases := []struct {
		name     string
		nodeID   string
		backend  string
		exitCode int
		outcome  string
		refusal  string
	}{
		{
			name:     "node-output-missing refused",
			nodeID:   "design",
			backend:  "fixture",
			exitCode: 0,
			outcome:  "refused",
			refusal:  RefusalNodeOutput,
		},
		{
			name:     "node-output-missing failed",
			nodeID:   "design",
			backend:  "fixture",
			exitCode: 0,
			outcome:  "failed",
			refusal:  RefusalNodeOutput,
		},
		{
			name:     "node-failed check",
			nodeID:   "check",
			backend:  "command",
			exitCode: 1,
			outcome:  "failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := designQuotaFixture(t)
			runID := "run-item-a-a1-n1"
			rec := run.Record{
				RunID:      runID,
				ItemID:     "item-a",
				LaneID:     "lane-1",
				Backend:    tc.backend,
				State:      run.StateExited,
				ExitCode:   countPtr(tc.exitCode),
				StartedAt:  l.cfg.Now().Format(time.RFC3339),
				FinishedAt: l.cfg.Now().Format(time.RFC3339),
				EndCause:   run.EndNormalExit,
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := applyTerminal(tx, rec); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`, "item-a", 1, tc.nodeID, runID, tc.outcome); err != nil {
					return err
				}
				if tc.refusal != "" {
					return appendEffect(tx, RefusalKind, runID, refusalPayload{Step: tc.refusal, ItemID: "item-a", LaneID: "lane-1"}, l.cfg.Now())
				}
				return nil
			})

			var hold string
			if err := l.readStore(context.Background(), func(r *store.Reader) error {
				var e error
				hold, e = commandNodeHold(r, "item-a")
				return e
			}); err != nil {
				t.Fatal(err)
			}
			if hold != "" {
				t.Fatalf("commandNodeHold holds a raised design conflict as %q", hold)
			}

			next := decisionFor(t, l, "item-a").decision
			if next.Action == ActionHold {
				t.Fatalf("raised design conflict held as %q (%s) instead of dispatching design: %+v", next.Reason, next.Action, next)
			}
			if !isDispatch(next) || next.BlockConflict == nil || next.BlockConflict.Status != "raised" || next.BlockConflict.WaitingOn != "design" {
				t.Fatalf("expected conflictDecision dispatch for design, got: %+v", next)
			}
		})
	}
}

func TestNodeOutputMissingAndNodeFailedHoldWithoutRaisedDesignConflict(t *testing.T) {
	cases := []struct {
		name     string
		nodeID   string
		outcome  string
		refusal  string
		wantHold string
	}{
		{
			name:     "node-output-missing refused",
			nodeID:   "build",
			outcome:  "refused",
			refusal:  RefusalNodeOutput,
			wantHold: RefusalNodeOutput,
		},
		{
			name:     "node-output-missing failed",
			nodeID:   "build",
			outcome:  "failed",
			refusal:  RefusalNodeOutput,
			wantHold: RefusalNodeOutput,
		},
		{
			name:     "node-failed check",
			nodeID:   "check",
			outcome:  "failed",
			wantHold: ReasonNodeFailed + ": check",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			runID := "run-item-a-a1-n1"
			rec := run.Record{
				RunID:      runID,
				ItemID:     "item-a",
				LaneID:     "lane-1",
				Backend:    "fixture",
				State:      run.StateExited,
				ExitCode:   countPtr(1),
				StartedAt:  l.cfg.Now().Format(time.RFC3339),
				FinishedAt: l.cfg.Now().Format(time.RFC3339),
				EndCause:   run.EndNormalExit,
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := applyTerminal(tx, rec); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`, "item-a", 1, tc.nodeID, runID, tc.outcome); err != nil {
					return err
				}
				if tc.refusal != "" {
					return appendEffect(tx, RefusalKind, runID, refusalPayload{Step: tc.refusal, ItemID: "item-a", LaneID: "lane-1"}, l.cfg.Now())
				}
				return nil
			})

			var hold string
			if err := l.readStore(context.Background(), func(r *store.Reader) error {
				var e error
				hold, e = commandNodeHold(r, "item-a")
				return e
			}); err != nil {
				t.Fatal(err)
			}
			if hold != tc.wantHold {
				t.Fatalf("commandNodeHold = %q, want %q", hold, tc.wantHold)
			}

			next := decisionFor(t, l, "item-a").decision
			if next.Action != ActionHold || next.Reason != tc.wantHold {
				t.Fatalf("decision = (%s, %q), want (%s, %q)", next.Action, next.Reason, ActionHold, tc.wantHold)
			}
		})
	}
}

func TestDesignBlockAnswerDoesNotReportRemovalWhenBlockAbsentAtBase(t *testing.T) {
	planWithOtherTask := "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t2: Other task\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** other\n"
	planWithTaskT1 := "---\ntitle: Foo plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **Criteria:**\n  - **c1:** the first criterion\n"

	for _, tc := range []struct {
		name       string
		basePlan   string
		headPlan   string
		baseExists bool
		wantExists bool
		wantRead   designReading
	}{
		{
			name:       "plan file absent at base and head",
			baseExists: false,
			wantExists: true,
			wantRead:   designAmended,
		},
		{
			name:       "task block absent in plan at base and head",
			basePlan:   planWithOtherTask,
			headPlan:   planWithOtherTask,
			baseExists: false,
			wantExists: true,
			wantRead:   designAmended,
		},
		{
			name:       "task block present at base and removed at head",
			basePlan:   planWithTaskT1,
			headPlan:   planWithOtherTask,
			baseExists: true,
			wantExists: false,
			wantRead:   designBlockRemoved,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-foo-t1")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "# Foo\n\nInitial design.\n")
			if tc.basePlan != "" {
				writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), tc.basePlan)
			}
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "base")
			base := runGit(t, f.root, "rev-parse", "HEAD")

			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "# Foo\n\nAmended governing design.\n")
			if tc.headPlan != "" {
				writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), tc.headPlan)
			}
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "design edit")
			head := runGit(t, f.root, "rev-parse", "HEAD")

			exists, changed, err := l.designBlockAnswer(context.Background(), Candidate{
				ItemID:   "item-foo-t1",
				RunID:    "run-item-foo-t1-a2",
				BaseSHA:  base,
				HeadSHA:  head,
				Worktree: f.root,
			}, "docs/design/foo-plan.md#task-t1-build-it")
			if err != nil {
				t.Fatalf("designBlockAnswer: %v", err)
			}
			if exists != tc.wantExists {
				t.Fatalf("designBlockAnswer exists = %v, want %v (changed=%v)", exists, tc.wantExists, changed)
			}
			if got := designReadingOf(true, exists, tc.baseExists, ""); got != tc.wantRead {
				t.Fatalf("designReadingOf(true, %v, %v, \"\") = %s, want %s", exists, tc.baseExists, got, tc.wantRead)
			}
		})
	}
}

func TestAbsentBaseBlockDesignAnswerSettlesWithoutBlockRemovedRefusal(t *testing.T) {
	f, l := passFixture(t, "item-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[]}}'`}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = ?`, "docs/design/foo-plan.md#task-t1-build-it", "item-foo-t1"); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      "conflict-foo-t1",
			ItemID:          "item-foo-t1",
			RunID:           "blocked-run",
			BodyRef:         "docs/design/foo-plan.md#task-t1-build-it",
			Text:            "requires design",
			Status:          "raised",
			WaitingOn:       "design",
			BlockedCriteria: []string{"c1"},
		}, l.cfg.Now())
	})
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "# Foo\n\nInitial design.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base without plan block")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, l.laneTarget("lane-1"), "reset", "--hard", base)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "docs/design/foo.md\n")

	plan := mustPlan(t, l)[0]
	ok, work, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("design claim: %v %v", err, ok)
	}
	d := work.Decision
	target := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(target, "docs/design/foo.md"), "# Foo\n\nClarified design decision.\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "clarify governing design")

	if err := os.MkdirAll(RunDir(l.cfg.Root, d.RunRequest.RunID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, "RESULT: done\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
	if outcome.err != nil {
		t.Fatalf("settle: %v", outcome.err)
	}
	c, _ := conflictOf(t, f, d.ItemID)
	if strings.Contains(c.Text, "removed or renamed its item block") {
		t.Fatalf("absent-at-base item block was refused as removed/renamed: %+v", c)
	}
	if strings.Contains(c.Text, "did not amend the blocked item block") {
		t.Fatalf("absent-at-base item block was refused as not amending: %+v", c)
	}
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != d.RunRequest.RunID {
		t.Fatalf("expected conflict to await gate after governing design edit, got: %+v", c)
	}
}

// A raised design conflict is the loop's to move: the design seat is dispatched on the next
// pass, and the retry face refuses a retry while it waits. An unread reader hold beside it
// would deadlock both, so the hold yields. A conflict raised for the whale is a genuine hold
// that stays: the unread-answer hold yields to it, and the planner holds the item for the
// whale with reason conflict-whale. An owner-routed question is already named by its
// waiting_on and must not be relabeled as an unread writer answer.
func TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly(t *testing.T) {
	cases := []struct {
		name      string
		waitingOn string
	}{
		{name: "design seat", waitingOn: "design"},
		{name: "owner", waitingOn: "owner"},
		{name: "whale", waitingOn: "whale"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := legacyUnreadReader(t)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-run-item-a-a1", ItemID: "item-a", RunID: "run-item-a-a1", BodyRef: "briefs/item-a.md", Text: "# run report\nraised", Status: "raised", WaitingOn: tc.waitingOn, BlockedCriteria: []string{}}, l.cfg.Now())
			})
			l.cfg.Policy.Seats["design"] = "fixture"
			var hold string
			fixtureRead(t, f, func(r *store.Reader) error {
				var err error
				hold, err = unreadAnswerHold(r, "item-a")
				return err
			})
			decision := decisionFor(t, l, "item-a").decision
			if tc.waitingOn == "whale" {
				if hold != "" {
					t.Fatalf("a whale conflict is still held as unread answer %q", hold)
				}
				if decision.Action != ActionHold || decision.Reason != ReasonConflictWhale || decision.Seat != "whale" {
					t.Fatalf("a whale conflict did not hold for the whale: %+v", decision)
				}
				return
			}
			if hold != "" {
				t.Fatalf("a %s conflict is still held as %q", tc.waitingOn, hold)
			}
			if tc.waitingOn == "owner" {
				if strings.HasPrefix(decision.Reason, ReasonNodeAnswerUnread) {
					t.Fatalf("owner question was misclassified as node-answer-unread: %+v", decision)
				}
				return
			}
			if decision.Action != ActionDispatch || decision.Seat != "design" {
				t.Fatalf("raised design conflict did not dispatch to the design seat: %+v", decision)
			}
		})
	}
}
