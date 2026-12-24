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

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// designAnswerFixture is designQuotaFixture with item-a's block committed and lane-1 on
// that commit, fenced to the block's document. It answers the design decision and the
// base.
func designAnswerFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
	f, l := designQuotaFixture(t)
	def := defaultDefinition()
	def.DocumentPaths = []string{"docs/**/*.md", "briefs/*.md"}
	defRaw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, defRaw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'briefs/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[]}}'`}
	if err := os.MkdirAll(filepath.Join(f.root, "briefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "briefs/item-a.md"), "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "item definition")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, l.laneTarget("lane-1"), "reset", "--hard", base)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "briefs/item-a.md\n")
	d := mustPlan(t, l)[0].decision
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), d.RunRequest.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{
			Decision: d,
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	return f, l, d, base
}

func landedAnswer(t *testing.T, base, itemID string) Candidate {
	t.Helper()
	c := item.Conflict{ConflictID: "conflict-run-" + itemID + "-a3", ItemID: itemID, RunID: "run-" + itemID + "-a2", Text: "a conflict", Status: "awaiting", WaitingOn: "design", DesignRunID: "run-" + itemID + "-a3", BodyRef: "briefs/item-a.md#build-item-a", BlockedCriteria: []string{}}
	return Candidate{ItemID: itemID, RunID: c.DesignRunID, LaneID: "lane-1", BaseSHA: base, HeadSHA: base, BlockConflict: &c}
}

// A prose-rewrite item is generated, never declared: its block is its original item's
// (item.ProseRewriteOriginal). A landed design answer for one is read on that block, and
// answers its conflict, instead of failing as "does not declare item" (the fault that
// stopped the loop twice on 2026-11-17).
func TestALandedAnswerForARewriteItemIsReadOnItsOriginalsBlock(t *testing.T) {
	f, l, _, base := designAnswerFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, "rewrite-item-a")
	s.Close()
	if err := l.answerBlock(context.Background(), landedAnswer(t, base, "rewrite-item-a")); err != nil {
		t.Fatalf("a rewrite item's landed answer failed: %v", err)
	}
	if c, _ := conflictOf(t, f, "rewrite-item-a"); c.Status != "answered" || c.WaitingOn != "build" {
		t.Fatalf("the rewrite item's conflict is not answered: %+v", c)
	}
}

// A landed answer whose document does not declare its item is that one item's condition:
// the item is held with a fault naming its mover, and the loop is not stopped.
func TestALandedAnswerThatDeclaresNoItemHoldsOnlyThatItem(t *testing.T) {
	f, l, _, base := designAnswerFixture(t)
	if err := l.answerBlock(context.Background(), landedAnswer(t, base, "item-gone")); err != nil {
		t.Fatalf("one item's undeclared answer stopped the loop: %v", err)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if got := faults["item-gone"]; got.Reason != ReasonDefinitionSyncFailed || !strings.Contains(got.Detail, "does not declare item item-gone") {
			t.Fatalf("the item is not held on its own fault: %+v", faults)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A landed answer for an item that is already terminal (landed, retired) is the item's
// terminal settlement, which the pass records once (settleTerminalItem), and never a
// loop error or a fault that recurs every pass.
func TestALandedAnswerForATerminalItemIsItsTerminalSettlement(t *testing.T) {
	f, l, _, base := designAnswerFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, "rewrite-item-a")
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, "rewrite-item-a")
		return err
	})
	err = l.answerBlock(context.Background(), landedAnswer(t, base, "rewrite-item-a"))
	if asItemTerminal(err) == nil {
		t.Fatalf("a terminal item's landed answer is not its terminal settlement: %v", err)
	}
}

func TestIndependentWaitHoldsThroughDesignAnswer(t *testing.T) {
	for _, waiter := range []string{"owner", "item:item-b"} {
		t.Run(waiter, func(t *testing.T) {
			f, l := passFixture(t, "item-b")
			l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
			ctx := context.Background()
			id := fileFixtureRequestWith(t, f, "Repair the index", "build", item.SingleWorkerWorkflow, requestFence, true)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			c := item.Conflict{ConflictID: "conflict-a", ItemID: id, RunID: "blocked-run", Text: "requires design", Status: "raised", WaitingOn: "design"}
			fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, c, l.cfg.Now()) })
			stalePlan := decisionFor(t, l, id)
			if stalePlan.decision.Action != ActionDispatch || stalePlan.decision.BlockConflict == nil {
				t.Fatalf("fixture did not offer a design run: %+v", stalePlan.decision)
			}
			// Use even the same waiter and reason as a conflict-owned owner hold.
			// Writing it explicitly still makes it an independent wait.
			if waiter == "owner" {
				c.Status, c.WaitingOn = "owner", "owner"
			}
			reason, _, _ := strings.Cut(c.Text, "\n")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := item.RecordConflict(tx, c, l.cfg.Now()); err != nil {
					return err
				}
				_, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: waiter, Reason: strings.TrimSpace(reason)})
				return err
			})
			c.Status, c.WaitingOn = "raised", "design"
			c.Text += "\nDesign conflict raised again."
			fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, c, l.cfg.Now()) })
			if applied, _, err := l.applyPlan(ctx, stalePlan, base, l.cfg.Now()); err != nil || applied {
				t.Fatalf("stale design plan: applied=%v err=%v", applied, err)
			}

			assertHeld := func() {
				t.Helper()
				if d := decisionFor(t, l, id).decision; d.Action != ActionHold || d.Reason != ReasonBlocked || d.From != "held" || d.RunRequest != nil {
					t.Fatalf("named wait did not hold dispatch: %+v", d)
				}
				s := openFixture(t, f.storePath)
				defer s.Close()
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					a, err := Why(r, Pass{}, l.cfg.Policy, nil)
					if err != nil {
						return err
					}
					for _, row := range a.Rows {
						if row.ItemID != id {
							continue
						}
						if row.State != StateBlocked || row.Reason != ReasonBlocked || row.Mover != waiter || !strings.Contains(row.Why, strings.TrimSpace(reason)) {
							t.Fatalf("why did not show the named wait: %+v", row)
						}
						return nil
					}
					return fmt.Errorf("why omitted %s", id)
				}); err != nil {
					t.Fatal(err)
				}
			}
			assertHeld()
			if err := l.recordBlockAnswer(ctx, Candidate{ItemID: id, RunID: "run-design-1", BaseSHA: base, HeadSHA: base, BlockConflict: &c}); err != nil {
				t.Fatal(err)
			}
			if answered, _ := conflictOf(t, f, id); answered.Status != "answered" {
				t.Fatalf("conflict was not answered: %+v", answered)
			}
			assertHeld()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.SetState(ctx, tx, id, StateInQueue, l.cfg.Now())
				return err
			})
			if d := decisionFor(t, l, id).decision; d.Action != ActionDispatch || d.Reason != ReasonConflictAnswered {
				t.Fatalf("answer did not dispatch after release: %+v", d)
			}
		})
	}
}

func TestIndependentWaitIsShownInsteadOfRunLive(t *testing.T) {
	const id = "item-a"
	f, l := passFixture(t, id)
	ctx := context.Background()
	p := decisionFor(t, l, id)
	if applied, _, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now()); err != nil || !applied {
		t.Fatalf("build claim: applied=%v err=%v", applied, err)
	}
	if d := decisionFor(t, l, id).decision; d.Reason != ReasonRunLive {
		t.Fatalf("fixture did not leave live work: %+v", d)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "await approval"})
		return err
	})
	// A failed session resume has an immediate replacement path outside normal
	// planning. The same wait must suppress that replacement, too.
	before := eventCount(t, f.storePath)
	res := &LoopResult{}
	outcome := l.replaceFailedDesigner(ctx, p.decision, run.Record{RunID: p.decision.RunRequest.RunID}, "", "", l.cfg.Now(), res, nil, nil, false)
	if outcome.err != nil || res.Dispatched != 0 || eventCount(t, f.storePath) != before {
		t.Fatalf("replacement advanced a held item: %+v, dispatched=%d", outcome, res.Dispatched)
	}
	assertWhyHeld := func(action string) {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			a, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339Nano)}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			if len(a.Rows) != 1 || a.Rows[0].Reason != ReasonBlocked || a.Rows[0].Mover != "owner" || a.Summary.Running != 0 || a.Rows[0].Decision.Action != action {
				t.Fatalf("why did not show the wait while planning %s: %+v", action, a)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertWhyHeld(ActionHold)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := p.decision.RunRequest
		at := l.cfg.Now().Format(time.RFC3339)
		if err := applyTerminal(tx, run.Record{RunID: req.RunID, ItemID: id, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET leased_until=1 WHERE lane_id=?`, req.LaneID)
		return err
	})
	assertWhyHeld(ActionSettle)
}

// commitBriefs replaces briefs/item-a.md on the trunk.
func commitBriefs(t *testing.T, f refusalLoopFixture, content string) string {
	t.Helper()
	writeForkFile(t, filepath.Join(f.root, "briefs/item-a.md"), content)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "amend the block")
	return runGit(t, f.root, "rev-parse", "HEAD")
}

func syncBriefs(t *testing.T, f refusalLoopFixture, content string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{Partial: true, Documents: []item.SyncDocument{{Path: "briefs/item-a.md", Content: []byte(content)}}, At: time.Now().UTC()})
		return err
	})
}

func faultOf(t *testing.T, f refusalLoopFixture, itemID string) (ItemFault, bool) {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var got ItemFault
	var ok bool
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		got, ok = faults[itemID]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got, ok
}

const siblingDoc = "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion\n\n### Build item b\n\n<!-- tillr: item id=\"item-b\" paths=\"tools/item-b/\" -->\n- **c1:** %s\n"

// A landed answer for item-a is not refused because a sibling block in the same document
// is frozen: the frozen definition is item-b's alone (item-heavy-revert-time-to-verdict was
// held on 2026-11-18 for item-gate-stall-watch-without-perf-counter's frozen block).
func TestALandedAnswerIsNotRefusedForASiblingsFrozenBlock(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	syncBriefs(t, f, fmt.Sprintf(siblingDoc, "the b criterion"))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-b'`)
		return err
	})
	head := commitBriefs(t, f, fmt.Sprintf(siblingDoc, "the revised b criterion"))
	if err := l.answerBlock(context.Background(), landedAnswer(t, head, "item-a")); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); held {
		t.Fatalf("item-a was held for its sibling's frozen block: %+v", fault)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.WaitingOn != "build" {
		t.Fatalf("item-a's conflict is not answered: %+v", c)
	}
}

// A held landed design answer is recorded again by the next document sync once the trunk
// and store let it apply (here, its frozen verdicts withdrawn), and its hold is cleared in
// the same transaction: the mover is the correction, never a hand clear-fault.
func TestAHeldLandedAnswerAppliesAtTheNextSyncOnceItsDefinitionIsFree(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	doc := "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** %s\n"
	syncBriefs(t, f, fmt.Sprintf(doc, "the first criterion"))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-a'`)
		return err
	})
	head := commitBriefs(t, f, fmt.Sprintf(doc, "the revised first criterion"))
	answer := landedAnswer(t, head, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, *answer.BlockConflict, l.cfg.Now()); err != nil {
			return err
		}
		if err := recordFixtureLanding(tx, "item-a", answer.RunID, head, 50); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, answer.RunID, struct{}{}, l.cfg.Now().UTC())
	})
	if err := l.answerBlock(context.Background(), answer); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); !held || fault.Reason != ReasonDefinitionSyncFailed {
		t.Fatalf("the frozen answer was not held: %+v", fault)
	}
	// Nothing changed: the next sync leaves the hold standing, with no new event.
	before, _ := faultOf(t, f, "item-a")
	if err := l.settleDefinitionHolds(context.Background(), SyncOutcome{}); err != nil {
		t.Fatal(err)
	}
	if after, held := faultOf(t, f, "item-a"); !held || after.Seq != before.Seq {
		t.Fatalf("an unchanged frozen answer moved its hold: %+v -> %+v", before, after)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.WithdrawVerdicts(context.Background(), tx, "item-a", "landing x reverted", "tillr-drain", l.cfg.Now())
		return err
	})
	if err := l.settleDefinitionHolds(context.Background(), SyncOutcome{}); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); held {
		t.Fatalf("the applied answer's hold stands: %+v", fault)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != head {
		t.Fatalf("the held answer was not recorded: %+v", c)
	}
}

// A hold the whole-document sync wrote ends when a whole sync applies that item's block,
// and stands while the sync still reports it.
func TestAWholeSyncHoldEndsWhenTheBlockApplies(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a"}, ReasonDefinitionSyncFailed, "briefs/item-a.md:3 item-a: definition-frozen: x"); err != nil {
		t.Fatal(err)
	}
	if err := l.settleDefinitionHolds(context.Background(), SyncOutcome{ItemFaults: map[string]string{"item-a": "still frozen"}}); err != nil {
		t.Fatal(err)
	}
	if _, held := faultOf(t, f, "item-a"); !held {
		t.Fatal("a hold the sync still reports was cleared")
	}
	if err := l.settleDefinitionHolds(context.Background(), SyncOutcome{}); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); held {
		t.Fatalf("a hold whose block now applies stands: %+v", fault)
	}
}

// A settle step that fails because a landed answer's document does not declare its item is
// the item's definition-sync-failed condition, never a generic settle-failed hold.
func TestSettleFailureFromUndeclaredAnswerHoldsAsDefinitionSyncFailed(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, "item-gone")
	s.Close()
	cause := &answerDefinitionError{detail: "landed conflict answer c-1 does not declare item item-gone in doc.md"}
	if !l.holdSettleFailure(runCompletion{id: "run-x", itemID: "item-gone", laneID: "lane-1", step: "judge", outcome: laneOutcome{err: fmt.Errorf("wrapped: %w", cause)}}) {
		t.Fatal("the settle failure was not held")
	}
	rs := openFixture(t, f.storePath)
	defer rs.Close()
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if got := faults["item-gone"]; got.Reason != ReasonDefinitionSyncFailed {
			t.Fatalf("held as %q, want %q: %+v", got.Reason, ReasonDefinitionSyncFailed, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A settle-failed hold written for a landed answer that could not sync its definition is
// released by the loop's trunk-proof step, so it clears with no operator action; any other
// settle-failed hold stands.
func TestReleaseAnswerDefinitionSettleFaultsClearsOnlyThatHold(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, "item-gone")
	seedRefusalItem(t, s, "item-other")
	seedRefusalItem(t, s, "item-plan")
	seedRefusalItem(t, s, "item-placed")
	s.Close()
	ctx := context.Background()
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-placed"}, ReasonSettleFailed, `judge: narrowed sync cannot place item "item-placed" after its source "item-src": its neighbors "a" (key "r-1") and "b" (key "r-1") left no key gap, and re-keying unread item "b" needs a sync of every document`); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-gone"}, ReasonSettleFailed, "judge: landed conflict answer c-1 does not declare item item-gone in doc.md"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-other"}, ReasonSettleFailed, "judge: some other settle failure"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-plan"}, ReasonSettleFailed, "settle: no document block exists for item-plan"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseAnswerDefinitionSettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-gone"); held {
		t.Fatalf("the answer-definition settle hold stands: %+v", fault)
	}
	if _, held := faultOf(t, f, "item-other"); !held {
		t.Fatal("an unrelated settle-failed hold was cleared")
	}
	if fault, held := faultOf(t, f, "item-plan"); held {
		t.Fatalf("the no-document-block settle hold stands: %+v", fault)
	}
	if fault, held := faultOf(t, f, "item-placed"); held {
		t.Fatalf("the narrowed-placement settle hold stands: %+v", fault)
	}
}

// A landed conflict answer on a companion *-plan.md file whose tasks are declared as
// ### Task ... headings (without legacy <!-- tillr: item ... --> comment blocks) loads
// its companion design doc and syncs the amended task definition.
func TestALandedAnswerOnACompanionPlanTaskSyncsAndAnswersConflict(t *testing.T) {
	f, l := passFixture(t, "item-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"config":{"stages":{"DESIGN":"open","DECIDED":"ready"}},"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[]},{"path":"docs/design/foo-plan.md","stage":"DECIDED","status":"accepted","questions":[]}]}}'`}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** none\n- **Criteria:**\n  - **c1:** the amended criterion\n")
	runGit(t, f.root, "add", "docs/design/foo.md", "docs/design/foo-plan.md")
	runGit(t, f.root, "commit", "-qm", "land companion plan answer")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	c := item.Conflict{
		ConflictID:      "conflict-run-item-foo-t1-a3",
		ItemID:          "item-foo-t1",
		RunID:           "run-item-foo-t1-a2",
		Text:            "a conflict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     "run-item-foo-t1-a3",
		BodyRef:         "docs/design/foo-plan.md#task-t1-build-it",
		BlockedCriteria: []string{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ? WHERE item_id = ?`, "docs/design/foo-plan.md#task-t1-build-it", "docs/design/foo.md", "item-foo-t1"); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})

	if err := l.answerBlock(ctx, Candidate{
		ItemID:        "item-foo-t1",
		RunID:         c.DesignRunID,
		LaneID:        "lane-1",
		BaseSHA:       head,
		HeadSHA:       head,
		BlockConflict: &c,
	}); err != nil {
		t.Fatalf("companion plan landed answer failed: %v", err)
	}
	if got, _ := conflictOf(t, f, "item-foo-t1"); got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != head {
		t.Fatalf("conflict was not answered: %+v", got)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var text string
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'c1'`, "item-foo-t1").Scan(&text); err != nil {
			return err
		}
		if text != "the amended criterion" {
			t.Fatalf("criterion c1 = %q, want %q", text, "the amended criterion")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A landed conflict answer on a mirrored design item (intake_source = sync-design,
// declared by its design document rather than a <!-- tillr: item --> block) syncs
// without answerDefinitionError and clears any pre-fix settle-failed hold.
func TestALandedAnswerOnAMirroredDesignItemSyncsAndClearsSettleFailed(t *testing.T) {
	const itemID = "item-design-design-heavy-gate-decoupling-and-release-mode"
	const docPath = "docs/design/heavy-gate-decoupling-and-release-mode.md"
	f, l := passFixture(t, itemID)
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, docPath), "---\ntitle: Heavy-gate decoupling and release mode\nstage: DECIDED\nstatus: accepted\n---\n\n# Heavy-gate decoupling\n")
	runGit(t, f.root, "add", docPath)
	runGit(t, f.root, "commit", "-qm", "land mirrored design answer")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	designRunID := "run-item-design-a3-n2"
	conflictID := "conflict-" + designRunID
	c := item.Conflict{
		ConflictID:      conflictID,
		ItemID:          itemID,
		RunID:           "run-item-design-a2-n2",
		Text:            "a conflict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     designRunID,
		BodyRef:         docPath,
		BlockedCriteria: []string{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ?, intake_source = ? WHERE item_id = ?`, docPath, docPath, item.IntakeSourceSyncDesign, itemID); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, c, l.cfg.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('land-design-1', ?, ?, 'v-1', 'landed', ?, ?, ?, ?, 1)`, itemID, designRunID, head, head, head, head); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, designRunID, struct{}{}, l.cfg.Now())
	})

	detail := fmt.Sprintf("judge: landed conflict answer %s does not declare item %s in %s", conflictID, itemID, docPath)
	if err := l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: designRunID, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseAnswerDefinitionSettleFaults(ctx); err != nil {
		t.Fatalf("releaseAnswerDefinitionSettleFaults: %v", err)
	}
	if fault, held := faultOf(t, f, itemID); held {
		t.Fatalf("mirrored design item still held after recovery: %+v", fault)
	}
	if got, _ := conflictOf(t, f, itemID); got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != head {
		t.Fatalf("conflict was not answered: %+v", got)
	}
}

// holdExaminationFailure maps answerDefinitionError during examination (e.g. judge) to
// definition-sync-failed rather than generic settle-failed.
func TestHoldExaminationFailureMapsAnswerDefinitionErrorToDefinitionSyncFailed(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, "item-gone")
	s.Close()
	d := Decision{
		ItemID:     "item-gone",
		LaneID:     "lane-1",
		RunRequest: &run.Request{RunID: "run-x"},
	}
	cause := &answerDefinitionError{detail: "landed conflict answer c-1 does not declare item item-gone in doc.md"}
	if err := l.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionJudge, cause); err != nil {
		t.Fatalf("holdExaminationFailure: %v", err)
	}
	if fault, held := faultOf(t, f, "item-gone"); !held || fault.Reason != ReasonDefinitionSyncFailed {
		t.Fatalf("held = (%v, %+v), want ReasonDefinitionSyncFailed", held, fault)
	}
}

// A judge's defective verdict on one criterion of a two-criterion item routes the item to the
// design seat (routeDefectiveToDesign). The landed answer amends the defective criterion, and
// its sync applies the amended block without definition-frozen, withdrawing the verdicts first.
func TestALandedAnswerToADefectiveVerdictSyncsWithoutDefinitionFrozen(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	ctx := context.Background()
	doc := "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion\n- **c2:** the second criterion\n"
	syncBriefs(t, f, doc)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-a' AND criterion_id = 'c1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'defective' WHERE item_id = 'item-a' AND criterion_id = 'c2'`); err != nil {
			return err
		}
		if _, err := item.Close(ctx, tx, "item-a", "defective: c2: the second criterion is wrong", "judge", l.cfg.Now()); err != nil {
			return err
		}
		return routeDefectiveToDesign(ctx, tx, Candidate{ItemID: "item-a", Judge: &JudgeReceipt{Request: run.Request{RunID: "run-item-a-a3"}}},
			item.JudgeEntry{CriterionID: "c2", Reason: "the second criterion is wrong"}, item.JudgeOptions{Actor: "judge", At: l.cfg.Now()})
	})
	head := commitBriefs(t, f, strings.Replace(doc, "the second criterion", "the revised second criterion", 1))
	answer := landedAnswer(t, head, "item-a")
	answer.BlockConflict.BlockedCriteria = []string{"c2"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, *answer.BlockConflict, l.cfg.Now()); err != nil {
			return err
		}
		if err := recordFixtureLanding(tx, "item-a", answer.RunID, head, 50); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, answer.RunID, struct{}{}, l.cfg.Now().UTC())
	})
	if err := l.answerBlock(ctx, answer); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); held {
		t.Fatalf("the landed answer to a defective verdict was held: %+v", fault)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.AnswerHead != head {
		t.Fatalf("the conflict was not answered: %+v", c)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var text string
		var standing int
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = 'item-a' AND criterion_id = 'c2'`).Scan(&text); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_criteria WHERE item_id = 'item-a' AND state != ''`).Scan(&standing); err != nil {
			return err
		}
		if !strings.Contains(text, "revised second criterion") || standing != 0 {
			t.Errorf("criterion c2 text %q with %d verdicts standing; want the amended text and none standing", text, standing)
		}
		return nil
	})
}

// An item held definition-sync-failed by a landed defective-verdict answer recovers at the next
// document sync: the pre-sync pass withdraws its defective verdicts, the amended block then syncs
// with no frozen definition, and the hold clears with the conflict answered.
func TestAHeldDefectiveVerdictAnswerRecoversAtTheNextDocumentSync(t *testing.T) {
	f, l, _, _ := designAnswerFixture(t)
	ctx := context.Background()
	doc := "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion\n- **c2:** the second criterion\n"
	syncBriefs(t, f, doc)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-a' AND criterion_id = 'c1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'defective' WHERE item_id = 'item-a' AND criterion_id = 'c2'`); err != nil {
			return err
		}
		if _, err := item.Close(ctx, tx, "item-a", "defective: c2: the second criterion is wrong", "judge", l.cfg.Now()); err != nil {
			return err
		}
		return routeDefectiveToDesign(ctx, tx, Candidate{ItemID: "item-a", Judge: &JudgeReceipt{Request: run.Request{RunID: "run-item-a-a3"}}},
			item.JudgeEntry{CriterionID: "c2", Reason: "the second criterion is wrong"}, item.JudgeOptions{Actor: "judge", At: l.cfg.Now()})
	})
	head := commitBriefs(t, f, strings.Replace(doc, "the second criterion", "the revised second criterion", 1))
	answer := landedAnswer(t, head, "item-a")
	answer.BlockConflict.BlockedCriteria = []string{"c2"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, *answer.BlockConflict, l.cfg.Now()); err != nil {
			return err
		}
		if err := recordFixtureLanding(tx, "item-a", answer.RunID, head, 50); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, answer.RunID, struct{}{}, l.cfg.Now().UTC())
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a"}, ReasonDefinitionSyncFailed, "the frozen defective verdict"); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); !held || fault.Reason != ReasonDefinitionSyncFailed {
		t.Fatalf("the answer was not held: %+v", fault)
	}
	if err := l.withdrawAnsweredDefectiveVerdicts(ctx); err != nil {
		t.Fatal(err)
	}
	// Once withdrawn, the pass finds nothing left to withdraw, so repeat passes stay read-only.
	fixtureRead(t, f, func(r *store.Reader) error {
		held, err := landedDefectiveAnswers(r)
		if err != nil || len(held) != 0 {
			t.Errorf("landedDefectiveAnswers after withdrawal = %v, %v; want none", held, err)
		}
		return err
	})
	// The next document sync finds no defective verdict standing, so the amended block applies.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		report, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Partial: true, Documents: []item.SyncDocument{{Path: "briefs/item-a.md", Content: []byte(strings.Replace(doc, "the second criterion", "the revised second criterion", 1))}}, At: l.cfg.Now().UTC()})
		if err != nil {
			return err
		}
		if len(report.Frozen) != 0 || len(report.Findings) != 0 {
			t.Errorf("the amended block was frozen or found: frozen=%v findings=%v", report.Frozen, report.Findings)
		}
		return nil
	})
	if err := l.settleDefinitionHolds(ctx, SyncOutcome{}); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, "item-a"); held {
		t.Fatalf("the held answer's hold stands: %+v", fault)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.AnswerHead != head {
		t.Fatalf("the held answer was not recorded: %+v", c)
	}
}

// A landed conflict answer on a companion *-plan.md task whose criterion carries a defective
// verdict (routeDefectiveToDesign) amends that criterion. The answer withdraws the defective
// verdict before it syncs, so the amended task applies without definition-frozen.
func TestALandedDefectiveVerdictAnswerOnACompanionPlanTaskSyncsWithoutDefinitionFrozen(t *testing.T) {
	f, l := passFixture(t, "item-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"config":{"stages":{"DESIGN":"open","DECIDED":"ready"}},"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[]},{"path":"docs/design/foo-plan.md","stage":"DECIDED","status":"accepted","questions":[]}]}}'`}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** none\n- **Criteria:**\n  - **c1:** the defective criterion\n")
	runGit(t, f.root, "add", "docs/design/foo.md", "docs/design/foo-plan.md")
	runGit(t, f.root, "commit", "-qm", "land companion plan defective answer")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	c := item.Conflict{
		ConflictID:      "conflict-run-item-foo-t1-a3",
		ItemID:          "item-foo-t1",
		RunID:           "run-item-foo-t1-a2",
		Text:            "a defective verdict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     "run-item-foo-t1-a3",
		BodyRef:         "docs/design/foo-plan.md#task-t1-build-it",
		BlockedCriteria: []string{"c1"},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ? WHERE item_id = ?`, "docs/design/foo-plan.md#task-t1-build-it", "docs/design/foo.md", "item-foo-t1"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'defective' WHERE item_id = 'item-foo-t1' AND criterion_id = 'c1'`); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})

	if err := l.answerBlock(ctx, Candidate{
		ItemID:        "item-foo-t1",
		RunID:         c.DesignRunID,
		LaneID:        "lane-1",
		BaseSHA:       head,
		HeadSHA:       head,
		BlockConflict: &c,
	}); err != nil {
		t.Fatalf("companion plan defective-verdict answer failed: %v", err)
	}
	if fault, held := faultOf(t, f, "item-foo-t1"); held {
		t.Fatalf("the landed answer to a defective verdict was held: %+v", fault)
	}
	if got, _ := conflictOf(t, f, "item-foo-t1"); got.Status != "answered" || got.AnswerHead != head {
		t.Fatalf("conflict was not answered: %+v", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var text string
		var standing int
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = 'item-foo-t1' AND criterion_id = 'c1'`).Scan(&text); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_criteria WHERE item_id = 'item-foo-t1' AND state != ''`).Scan(&standing); err != nil {
			return err
		}
		if text != "the defective criterion" || standing != 0 {
			t.Errorf("criterion c1 = %q with %d verdicts standing; want the amended text and none standing", text, standing)
		}
		return nil
	})
}

// A plan-synced item whose normal conflict answer has resolved stays declared by its
// companion plan task. A later clean sync must clear a stale definition check from the
// answer instead of replaying the old landed run against the resolved conflict.
func TestAResolvedPlanSyncedConflictAnswerClearsStaleDefinitionHold(t *testing.T) {
	const itemID = "item-mangle-docs-design-database-engines-de2"
	const designPath = "mangle/docs/design/database-engines.md"
	const planPath = "mangle/docs/design/database-engines-plan.md"
	f, l := passFixture(t, itemID)
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"config":{"stages":{"DESIGN":"open","DECIDED":"ready"}},"documents":[{"path":"` + designPath + `","stage":"DESIGN","status":"in-review","questions":[]},{"path":"` + planPath + `","stage":"DECIDED","status":"accepted","questions":[]}]}}'`}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, planPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, designPath), "---\ntitle: Database engines\nstage: DESIGN\nstatus: in-review\n---\n\n# Database engines\n")
	writeForkFile(t, filepath.Join(f.root, planPath), "---\ntitle: Database engines plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - database-engines.md\n---\n\n## Tasks\n\n### Task de2: Verify engine semantics\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** `"+designPath+"#OQ-DE1`\n- **Criteria:**\n  - **c1:** resolve the engine wait\n")
	runGit(t, f.root, "add", designPath, planPath)
	runGit(t, f.root, "commit", "-qm", "plan task waits for OQ-DE1")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, planPath), "---\ntitle: Database engines plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - database-engines.md\n---\n\n## Tasks\n\n### Task de2: Verify engine semantics\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** none\n- **Criteria:**\n  - **c1:** the waits are resolved\n")
	runGit(t, f.root, "add", planPath)
	runGit(t, f.root, "commit", "-qm", "resolve the plan task's question wait")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	c := item.Conflict{
		ConflictID:      "conflict-run-item-mangle-docs-design-database-engines-de2-a4-n1",
		ItemID:          itemID,
		RunID:           "run-item-mangle-docs-design-database-engines-de2-a3",
		Text:            "a conflict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     "run-item-mangle-docs-design-database-engines-de2-a4",
		BodyRef:         planPath + "#task-de2-verify-engine-semantics",
		BlockedCriteria: []string{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET intake_source = ?, body_ref = ?, design_doc = ? WHERE item_id = ?`, item.IntakeSourceSyncPlan, c.BodyRef, designPath, itemID); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})

	if err := l.answerBlock(ctx, Candidate{ItemID: itemID, RunID: c.DesignRunID, LaneID: "lane-1", BaseSHA: base, HeadSHA: head, BlockConflict: &c}); err != nil {
		t.Fatalf("project-prefixed companion plan landed answer failed: %v", err)
	}
	if got, _ := conflictOf(t, f, itemID); got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != head {
		t.Fatalf("conflict was not answered: %+v", got)
	}
	if fault, held := faultOf(t, f, itemID); held {
		t.Fatalf("landed answer faulted the plan-synced item: %+v", fault)
	}

	// A stale check left by the answer is now obsolete: the whole sync read a plan whose
	// task has no question wait, and the conflict is already resolved.
	if err := l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: c.DesignRunID}, ReasonDefinitionSyncFailed, "landed conflict answer "+c.ConflictID+" does not declare item "+itemID+" in "+planPath); err != nil {
		t.Fatal(err)
	}
	designRaw, err := os.ReadFile(filepath.Join(f.root, designPath))
	if err != nil {
		t.Fatal(err)
	}
	planRaw, err := os.ReadFile(filepath.Join(f.root, planPath))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		report, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{
			Root:         f.root,
			Partial:      true,
			QuestionsCmd: l.cfg.QuestionsCmd,
			Documents: []item.SyncDocument{
				{Path: designPath, Content: designRaw},
				{Path: planPath, Content: planRaw},
			},
			At: l.cfg.Now().UTC(),
		})
		if err != nil {
			return err
		}
		if len(report.Findings) != 0 || len(report.Frozen) != 0 {
			t.Errorf("clean companion plan sync reported findings=%v frozen=%v", report.Findings, report.Frozen)
		}
		return nil
	})
	if err := l.settleDefinitionHolds(ctx, SyncOutcome{}); err != nil {
		t.Fatal(err)
	}
	if fault, held := faultOf(t, f, itemID); held {
		t.Fatalf("resolved plan-synced conflict retained a stale definition check: %+v", fault)
	}
}

// A landed conflict answer on an item whose roadmap is paused under dispatch-scope and
// excluded from [sync] roadmaps, with its ### Task heading in a nested design directory's
// companion plan, settles without a definition-sync-failed fault. The tree is read through
// the real docquestions index (no mocked QuestionsCmd).
func TestALandedAnswerOnAPausedRoadmapNestedCompanionPlanTaskSyncsAndAnswersConflict(t *testing.T) {
	f, l := passFixture(t, "item-nested-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design/nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, ".vantage.toml"), "[planning.stages]\nDESIGN = \"open\"\nDECIDED = \"ready\"\n")
	// The roadmap lists the item, but [sync] roadmaps names only another roadmap, so
	// docs/roadmap.md is excluded from sync.
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[sync]\nroadmaps = [\"docs/other-roadmap.md\"]\n")
	writeForkFile(t, filepath.Join(f.root, "docs/other-roadmap.md"), "---\ntitle: Other\n---\n\n# Other\n\n## Icebox\n")
	writeForkFile(t, filepath.Join(f.root, "docs/roadmap.md"), "---\ntitle: Roadmap\n---\n\n# Roadmap\n\n## Icebox\n\n- [Foo](design/nested/foo.md)\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/nested/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/nested/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n\n### Task t1: Build it\n\n- **Seat:** build\n- **After:** none\n- **Waits on questions:** none\n- **Criteria:**\n  - **c1:** the amended criterion\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "land nested companion plan answer")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	// Pause the roadmap: a restricted dispatch-scope admits request intake only.
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{"request"}, "whale", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET intake_source = ?, body_ref = ?, design_doc = ?, roadmap_file = 'docs/roadmap.md' WHERE item_id = ?`, item.IntakeSourceSyncPlan, "docs/design/nested/foo-plan.md#task-t1-build-it", "docs/design/nested/foo.md", "item-nested-foo-t1")
		return err
	})
	s0 := openFixture(t, f.storePath)
	if err := s0.ReadTx(ctx, func(r *store.Reader) error {
		held, err := internalplanner.HeldByDispatchScope(r, "item-nested-foo-t1")
		if err != nil {
			return err
		}
		if held == "" {
			t.Fatal("item is not held by dispatch-scope; the paused-roadmap fixture does not pause it")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s0.Close()

	c := item.Conflict{
		ConflictID:      "conflict-run-item-nested-foo-t1-a3",
		ItemID:          "item-nested-foo-t1",
		RunID:           "run-item-nested-foo-t1-a2",
		Text:            "a conflict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     "run-item-nested-foo-t1-a3",
		BodyRef:         "docs/design/nested/foo-plan.md#task-t1-build-it",
		BlockedCriteria: []string{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, c, l.cfg.Now()) })

	if err := l.answerBlock(ctx, Candidate{
		ItemID:        "item-nested-foo-t1",
		RunID:         c.DesignRunID,
		LaneID:        "lane-1",
		BaseSHA:       head,
		HeadSHA:       head,
		BlockConflict: &c,
	}); err != nil {
		t.Fatalf("paused-roadmap nested companion plan landed answer failed: %v", err)
	}
	if got, _ := conflictOf(t, f, "item-nested-foo-t1"); got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != head {
		t.Fatalf("conflict was not answered: %+v", got)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if got, ok := faults["item-nested-foo-t1"]; ok {
			t.Fatalf("landed answer faulted the item: %+v", got)
		}
		var text string
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'c1'`, "item-nested-foo-t1").Scan(&text); err != nil {
			return err
		}
		if text != "the amended criterion" {
			t.Fatalf("criterion c1 = %q, want %q", text, "the amended criterion")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// pendingDeletedDocFixture commits a design document and then deletes it on a later commit.
// It returns the commit that still holds the document and the commit that deletes it.
func pendingDeletedDocFixture(t *testing.T, root, docPath string) (docHead, deleteHead string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, docPath), "---\nstage: DECIDED\n---\n\n# Old design\n")
	runGit(t, root, "add", docPath)
	runGit(t, root, "commit", "-qm", "add source design")
	docHead = runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "rm", "-q", docPath)
	runGit(t, root, "commit", "-qm", "delete source design")
	deleteHead = runGit(t, root, "rev-parse", "HEAD")
	return docHead, deleteHead
}

// A graduation deletes its source design document on purpose. Pre-landing settlement of its
// candidate reads the document at the candidate head, where it is absent; that absence is
// not a settle failure for a graduation.
func TestPreLandingSettlementOfAGraduationWithDeletedSourceDocDoesNotSettleFail(t *testing.T) {
	const itemID = "item-graduate-old-design"
	const docPath = "docs/design/old-design.md"
	f, l := passFixture(t, itemID)
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	ctx := context.Background()
	docHead, deleteHead := pendingDeletedDocFixture(t, f.root, docPath)

	c := item.Conflict{ConflictID: "conflict-graduate-a", ItemID: itemID, RunID: "run-graduate-a2", Text: "a conflict", Status: "awaiting", WaitingOn: "design", DesignRunID: "run-graduate-a3", BodyRef: docPath, ObjectorHeadSHA: docHead, BlockedCriteria: []string{}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ?, intake_source = ? WHERE item_id = ?`, docPath, docPath, item.IntakeSourceSyncDesign, itemID); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	cand := Candidate{ItemID: itemID, RunID: "run-graduate-a3", LaneID: "lane-1", BaseSHA: docHead, HeadSHA: deleteHead, BlockConflict: &c}
	if err := l.recordBlockAnswer(ctx, cand); err != nil {
		t.Fatalf("pre-landing answer on a graduation with a deleted source doc settle-failed: %v", err)
	}
	if got, _ := conflictOf(t, f, itemID); got.Status != "answered" || got.WaitingOn != "build" {
		t.Fatalf("conflict was not answered: %+v", got)
	}
}

// A non-graduation item whose design_doc is missing from the candidate commit still fails
// pre-landing settlement: the same read at the candidate head is an error.
func TestPreLandingSettlementOfANonGraduationWithMissingDocStillSettleFails(t *testing.T) {
	const itemID = "item-design-old-design"
	const docPath = "docs/design/old-design.md"
	f, l := passFixture(t, itemID)
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	ctx := context.Background()
	docHead, deleteHead := pendingDeletedDocFixture(t, f.root, docPath)

	c := item.Conflict{ConflictID: "conflict-design-a", ItemID: itemID, RunID: "run-design-a2", Text: "a conflict", Status: "awaiting", WaitingOn: "design", DesignRunID: "run-design-a3", BodyRef: docPath, ObjectorHeadSHA: docHead, BlockedCriteria: []string{}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ? WHERE item_id = ?`, docPath, docPath, itemID); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	cand := Candidate{ItemID: itemID, RunID: "run-design-a3", LaneID: "lane-1", BaseSHA: docHead, HeadSHA: deleteHead, BlockConflict: &c}
	if err := l.recordBlockAnswer(ctx, cand); err == nil {
		t.Fatal("pre-landing answer on a non-graduation with its design_doc missing from the candidate settled; want a settle failure")
	}
	if got, _ := conflictOf(t, f, itemID); got.Status == "answered" {
		t.Fatalf("conflict was answered despite the missing document: %+v", got)
	}
}

// A conflict answer that only adds an open Vantage OQ to the design document, and does not touch
// its companion plan, parks the item on that committed question. The plan does not declare the
// item, so the sync would otherwise fault definition-sync-failed ("does not declare item").
func TestALandedAnswerAddingOnlyAnOpenOQToTheDesignDocParksOnItsQuestion(t *testing.T) {
	f, l := passFixture(t, "item-foo-t1")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "design before the conflict answer")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n\n## Open Questions\n\n1. 💬 **OQ-DE1: Which engine?**\n\n   <!-- vantage: question id=OQ-DE1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n")
	runGit(t, f.root, "add", "docs/design/foo.md")
	runGit(t, f.root, "commit", "-qm", "conflict answer adds OQ-DE1")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	c := item.Conflict{
		ConflictID:      "conflict-run-item-foo-t1-a3",
		ItemID:          "item-foo-t1",
		RunID:           "run-item-foo-t1-a2",
		Text:            "a conflict",
		Status:          "awaiting",
		WaitingOn:       "design",
		DesignRunID:     "run-item-foo-t1-a3",
		BodyRef:         "docs/design/foo-plan.md#task-t1-build-it",
		BlockedCriteria: []string{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ?, design_doc = ? WHERE item_id = ?`, "docs/design/foo-plan.md#task-t1-build-it", "docs/design/foo.md", "item-foo-t1"); err != nil {
			return err
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})

	if err := l.answerBlock(ctx, Candidate{
		ItemID:        "item-foo-t1",
		RunID:         c.DesignRunID,
		LaneID:        "lane-1",
		BaseSHA:       base,
		HeadSHA:       head,
		BlockConflict: &c,
	}); err != nil {
		t.Fatalf("an OQ-only conflict answer stopped the loop: %v", err)
	}
	if got, _ := conflictOf(t, f, "item-foo-t1"); got.Status != "question" || got.WaitingOn != "owner" || got.QuestionRef != "docs/design/foo.md#OQ-DE1" {
		t.Fatalf("conflict did not park on the committed OQ: %+v", got)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if got, ok := faults["item-foo-t1"]; ok {
			t.Fatalf("the OQ-only answer faulted the item: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A design that already carries an open OQ does not make a later answer's own question moot: an
// answer that only edits the wording of that old question must not park on it, and an answer that
// adds a new OQ beside an older open one parks on the new one, not the old one.
func TestALandedAnswerParksOnlyOnTheOQItAdds(t *testing.T) {
	const oldOQ = "1. 💬 **OQ-OLD: Which store?**\n\n   <!-- vantage: question id=OQ-OLD -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
	const newOQ = "\n2. 💬 **OQ-NEW: Which cache?**\n\n   <!-- vantage: question id=OQ-NEW -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
	cases := []struct {
		name, base, head, want string
	}{
		{"pre-existing question alone does not suppress the fault", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + oldOQ + "\nWording edit.\n", ""},
		{"newly added question is selected beside an older open one", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + oldOQ + newOQ, "docs/design/foo.md#OQ-NEW"},
		{"a settled old question is not an OQ-only addition", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + strings.Replace(oldOQ, "_(empty — fill in when decided)_", "Use SQLite.", 1) + newOQ, ""},
		{"a re-worded old question is not an OQ-only addition", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + strings.Replace(oldOQ, "Which store?", "Which database?", 1) + newOQ, ""},
		{"a removed old question is not an OQ-only addition", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + newOQ, ""},
		{"a binding decision added beside a new OQ is not OQ-only", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + oldOQ + newOQ + "\n## Decisions\n\nUse SQLite for all engines.\n", ""},
		{"a binding paragraph added before a new OQ is not OQ-only", "## Open Questions\n\n" + oldOQ, "## Open Questions\n\n" + oldOQ + "\nUse SQLite for all engines.\n" + newOQ, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-foo-t1")
			ctx := context.Background()
			if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n\n"+tc.base)
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "design before the answer")
			base := runGit(t, f.root, "rev-parse", "HEAD")
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n\n"+tc.head)
			runGit(t, f.root, "add", "docs/design/foo.md")
			runGit(t, f.root, "commit", "-qm", "conflict answer")
			head := runGit(t, f.root, "rev-parse", "HEAD")
			got := l.committedDesignQuestion(ctx, Candidate{BaseSHA: base, HeadSHA: head}, "docs/design/foo-plan.md")
			want := tc.want
			if got != want {
				t.Fatalf("committedDesignQuestion = %q, want %q", got, want)
			}
		})
	}
}

// An answer commit that changes any path besides its design document is not an OQ-only change, so
// it never parks on the question it adds: the other change has its own definition to sync.
func TestALandedAnswerThatAlsoChangesAnotherFileIsNotOQOnly(t *testing.T) {
	const oldOQ = "1. 💬 **OQ-OLD: Which store?**\n\n   <!-- vantage: question id=OQ-OLD -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
	const newOQ = "\n2. 💬 **OQ-NEW: Which cache?**\n\n   <!-- vantage: question id=OQ-NEW -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
	for _, tc := range []struct {
		name  string
		extra string
	}{
		{"companion plan", "docs/design/foo-plan.md"},
		{"unrelated file", "tools/unrelated.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-foo-t1")
			ctx := context.Background()
			if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n\n## Open Questions\n\n"+oldOQ)
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo-plan.md"), "---\ntitle: Foo plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n\n## Tasks\n")
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "design before the answer")
			base := runGit(t, f.root, "rev-parse", "HEAD")
			writeForkFile(t, filepath.Join(f.root, "docs/design/foo.md"), "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n\n# Foo\n\n## Open Questions\n\n"+oldOQ+newOQ)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, tc.extra)), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, tc.extra), "changed in the same answer\n")
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "conflict answer with an extra change")
			head := runGit(t, f.root, "rev-parse", "HEAD")
			if got := l.committedDesignQuestion(ctx, Candidate{BaseSHA: base, HeadSHA: head}, "docs/design/foo-plan.md"); got != "" {
				t.Fatalf("a mixed answer was taken as OQ-only: %q", got)
			}
		})
	}
}
