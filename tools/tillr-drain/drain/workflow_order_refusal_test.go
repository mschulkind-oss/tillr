package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// seedRefusedRun records the refused node and refusal step of the design fixture's run, as
// settlement does, so commandNodeHold and Why read the refusal the run recorded.
func seedRefusedRun(t *testing.T, f refusalLoopFixture, d Decision, step string) {
	t.Helper()
	seedRefusedRunDetail(t, f, d, step, "")
}

// seedRefusedRunDetail records a refused run whose refusal carries a detail, as a pre-gate
// fence refusal does; an empty detail records only the step.
func seedRefusedRunDetail(t *testing.T, f refusalLoopFixture, d Decision, step, detail string) {
	t.Helper()
	runID := d.RunRequest.RunID
	payload := map[string]string{"step": step}
	if detail != "" {
		payload["detail"] = detail
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES(?,?,'lane-1','fixture','exited',0,0)`, runID, d.ItemID); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-a", ItemID: d.ItemID, RunID: "blocked-run", BodyRef: "briefs/item-a.md", Text: "requires design", Status: "closed", WaitingOn: "design"}, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,'refused')`, d.ItemID, 1, "build", runID); err != nil {
			return err
		}
		_, err := tx.Append(event.Event{Kind: RefusalKind, ObjectType: "run", ObjectID: &runID, Payload: raw, At: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)})
		return err
	})
}

func commandHoldFor(t *testing.T, f refusalLoopFixture, l *Loop, id string) string {
	t.Helper()
	var hold string
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		var err error
		hold, err = commandNodeHold(r, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return hold
}

func TestCommandNodeHoldReportMissingReturnsToBuilder(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalReportMissing)
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != "" {
		t.Fatalf("first report-missing refusal held as %q, want it returned to its builder", hold)
	}
}

func TestCommandNodeHoldGateRefusalHoldsAsGateFailed(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalGate)
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != ReasonGateFailed {
		t.Fatalf("gate refusal held as %q, want %q", hold, ReasonGateFailed)
	}
}

func TestCommandNodeHoldFenceRefusalHoldsAsBoundaryScopeEscape(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalFence)
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != ReasonBoundaryScopeEscape {
		t.Fatalf("fence refusal held as %q, want %q", hold, ReasonBoundaryScopeEscape)
	}
}

// A genuine fence refusal is not returned to its builder after the run has been examined.
func TestWhyDoesNotReturnAFenceRefusalToItsBuilder(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalFence)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, examinationDoneKind, d.RunRequest.RunID, struct{}{}, l.cfg.Now())
	})
	if row := whyRowForItemInFixture(t, f, l, d.ItemID); row.Reason != ReasonBoundaryScopeEscape {
		t.Fatalf("why reason = %q for a fence refusal, want %q", row.Reason, ReasonBoundaryScopeEscape)
	}
}

// The first report-missing refusal returns to its builder as returned-with-evidence, not a hold.
func TestWhyReturnsAFirstReportMissingRefusalToItsBuilder(t *testing.T) {
	f, l, base := workflowLoopFixture(t, "")
	l.cfg.Steps = &logOnlySteps{workflowSteps: base}
	result := &LoopResult{}
	for i := 0; i < 3; i++ {
		graphPass(t, l, result)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
	if row := whyRowForItemInFixture(t, f, l, "item-a"); row.Reason != ReasonReturned {
		t.Fatalf("why reason = %q, want %q", row.Reason, ReasonReturned)
	}
}

func TestRepeatConflictOpenIsFalseWithoutAConflict(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalFence)
	var open bool
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		open, err = repeatConflictOpen(r, d.ItemID, d.RunRequest.RunID)
		return err
	})
	if open {
		t.Fatal("repeatConflictOpen = true with no conflict raised")
	}
	_ = l
}

func TestRepeatConflictOpenSuppressesNodeOutputHold(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalNodeOutput)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-repeat",
			ItemID:     d.ItemID,
			RunID:      d.RunRequest.RunID,
			BodyRef:    "briefs/item-a.md",
			Text:       IdenticalRepeatPrefix + " run " + d.RunRequest.RunID + " ended with the same evidence",
			Status:     "raised",
			WaitingOn:  "owner",
		}, l.cfg.Now())
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		open, err := repeatConflictOpen(r, d.ItemID, d.RunRequest.RunID)
		if err != nil {
			return err
		}
		if !open {
			t.Fatal("repeatConflictOpen = false for the run's open identical-repeat conflict")
		}
		hold, err := commandNodeHold(r, d.ItemID)
		if err != nil {
			return err
		}
		if hold != "" {
			t.Fatalf("commandNodeHold = %q, want the open repeat conflict to own the hold", hold)
		}
		return nil
	})
}

func TestCommandNodeHoldVerifyNotDoneWithAndWithoutAmendedSplitCall(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRun(t, f, d, RefusalVerifyNotDone)
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != RefusalVerifyNotDone {
		t.Fatalf("commandNodeHold without amended split call = %q, want %q", hold, RefusalVerifyNotDone)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.RecordSplitCall(context.Background(), tx, item.SplitCall{
			Caller:    item.SplitCallerVerifier,
			Timestamp: l.cfg.Now(),
			ItemID:    d.ItemID,
			RunID:     d.RunRequest.RunID,
			Signals:   []item.SplitSignal{{Signal: item.SplitSignalS1, Files: 1, AddedLines: 1}},
		}); err != nil {
			return err
		}
		_, err := item.MarkSplitCallAmended(context.Background(), tx, d.ItemID, "run-design", "amendment-a", l.cfg.Now())
		return err
	})
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != "" {
		t.Fatalf("commandNodeHold with amended split call = %q, want none", hold)
	}
}

// A held report-missing names the detail the refusal recorded and the retry that clears it.
func TestReportMissingHoldIsNamedWithRetryAndCause(t *testing.T) {
	if stage, ok := holdcause.Stage(ReasonReportMissing); !ok || stage != "report" {
		t.Fatalf("holdcause.Stage(report-missing) = %q, %v; want report, true", stage, ok)
	}
	if rule := holdrules.For(ReasonReportMissing); !strings.Contains(rule.Mover, "tillr drain retry --item <item>") {
		t.Fatalf("report-missing mover = %q, want the retry command", rule.Mover)
	}
	detail := "report missing at /workspace/.tillr/lanes/item-a/worktree/report.md for run-item-a-a1-n1"
	cause := causePlanner("run-item-a-a1-n1", refusalPayload{
		Step: RefusalReportMissing, Detail: detail,
	}, nil).HoldCause("item-a", ReasonReportMissing)
	if cause == nil || cause.Stage != "report" {
		t.Fatalf("report-missing cause = %+v, want report stage", cause)
	}
	if cause.Error != "report missing at <lane> for <run>" {
		t.Fatalf("report-missing cause error = %q, want normalized refusal detail", cause.Error)
	}
}

// A plan-task-invalid fence refusal after SPLIT-ANSWER: no-split is a plan validation
// refusal. It holds nothing (it returns to the plan step, as plan-wrong does), and
// recording it raises no boundary-no-split conflict.
func TestCommandNodeHoldPlanTaskInvalidFenceAfterNoSplitIsNotBoundaryScopeEscape(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.RecordSplitCall(context.Background(), tx, item.SplitCall{Caller: item.SplitCallerVerifier, Timestamp: l.cfg.Now(), ItemID: d.ItemID, RunID: "seed-run", DonorRef: "refs/tillr/runs/seed-run", DonorSHA: "seed", BaseSHA: "seed",
			Signals: []item.SplitSignal{{Signal: item.SplitSignalS1, Files: 1000, AddedLines: 100000}}, Status: item.SplitCallStatusPending}); err != nil {
			return err
		}
		_, err := item.AnswerSplitNoSplit(context.Background(), tx, d.ItemID, "seed-design", "one shared invariant", l.cfg.Now())
		return err
	})
	detail := "plan-task-invalid: docs/design/foo-plan.md:12 (Task s1): task s1 names no criteria"
	runID := d.RunRequest.RunID
	// The refusal is recorded by the real path first: a seeded identical refusal would make
	// it a repeat, which returns before any escalation.
	if err := l.recordRefusal(context.Background(), Candidate{ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID, RefusalDetail: detail}, RefusalFence); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		// ReadConflicts is keyed by item: a boundary-no-split conflict would be the item's conflict.
		if c, ok := conflicts[d.ItemID]; ok && c.ConflictID == "boundary-no-split-"+runID {
			t.Fatalf("plan-task-invalid fence after no-split raised boundary conflict %+v, want none", c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The run and its refused node, as settlement records them; the refusal event is already recorded.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES(?,?,'lane-1','fixture','exited',0,0)`, runID, d.ItemID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,'refused')`, d.ItemID, 1, "build", runID)
		return err
	})
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != "" {
		t.Fatalf("plan-task-invalid fence after no-split held as %q, want no hold (returned to the plan step)", hold)
	}
}

// A real boundary fence refusal after no-split keeps its boundary classification.
func TestCommandNodeHoldBoundaryFenceAfterNoSplitStaysBoundaryScopeEscape(t *testing.T) {
	f, l, d, _ := designAnswerFixture(t)
	seedRefusedRunDetail(t, f, d, RefusalFence, "boundary-scope-escape: node build: outside/file.txt")
	if hold := commandHoldFor(t, f, l, d.ItemID); hold != ReasonBoundaryScopeEscape {
		t.Fatalf("boundary fence refusal held as %q, want %q", hold, ReasonBoundaryScopeEscape)
	}
}
