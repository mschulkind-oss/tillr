package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// workThenJudgeWorkflow decodes the shipped work-then-judge@v1 definition, so the test runs
// against the real two-stage workflow rather than a stand-in.
func workThenJudgeWorkflow(t *testing.T) *Workflow {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "config", "tillr", "charters", "git-lean", "workflows", "work-then-judge@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	wf, err := workflow.DecodeWorkflow(raw, "work-then-judge@v1")
	if err != nil {
		t.Fatalf("DecodeWorkflow: %v", err)
	}
	return wf
}

// TestWorkThenJudgeParkedLeftUndoneIsNotNodeOutputMissing is the reproduction for a work node
// that commits and parks land(left_undone=[...]) on a filed request: a valid entry must not
// fault node-output-missing and must route to design before judge, and an invalid entry must
// return the worker with an actionable refusal rather than holding on node-output-missing.
func TestWorkThenJudgeParkedLeftUndoneIsNotNodeOutputMissing(t *testing.T) {
	ctx := context.Background()

	commitWork := func(t *testing.T, l *Loop) string {
		t.Helper()
		wt := l.lanePath("lane-1")
		if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("real work\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "work.txt")
		runGit(t, wt, "commit", "-m", "work")
		return runGit(t, wt, "rev-parse", "HEAD")
	}

	// park writes the offer a parked land(left_undone=[...]) leaves behind, as the work node's
	// ending call does.
	park := func(t *testing.T, f refusalLoopFixture, l *Loop, runID, base, head string, entries []item.LeftUndoneEntryInput) {
		t.Helper()
		laneDir := l.laneDirPath("lane-1")
		if err := os.WriteFile(filepath.Join(laneDir, "session-id"), []byte("70a4f422-ae04-4b91-a1c2-b63c9c9caa13"), 0o644); err != nil {
			t.Fatal(err)
		}
		runDir := RunDir(f.root, runID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "ending-capability"), []byte(run.EndingCallSuspends), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeLandingArtifact(run.DurableDir(laneDir, runID), landingOfferFile, landingOffer{
			CallID:     "call-" + runID,
			Commit:     head,
			Base:       base,
			LeftUndone: entries,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// run settles one parked work node against a filed request and returns its refusals.
	settleParked := func(t *testing.T, runID string, entries []item.LeftUndoneEntryInput) (LoopResult, Decision) {
		t.Helper()
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "builder")
		l.cfg.Policy.Seats["review"] = "builder"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id=?`, itemID)
			return err
		})
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitWork(t, l)

		req := run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder", Command: []string{"claude"}}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: runID, ItemID: itemID, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		dec := Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &req, Workflow: workThenJudgeWorkflow(t), NodeIndex: 0}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES (?, 0, 'work', ?, 'running')`, itemID, runID); err != nil {
				return err
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, BoundaryCheckKind, runID, boundaryCheckPayload{Clean: true, Runs: []runRef{{RunID: runID}}}, l.cfg.Now())
		})
		park(t, f, l, runID, base, head, entries)

		var res LoopResult
		out := l.settle(ctx, dec, rec, "", base, "tick-1", l.cfg.Now(), &res, nil, nil, true)
		if out.err != nil {
			t.Fatalf("settle error = %v", out.err)
		}
		return res, decisionFor(t, l, itemID).decision
	}

	t.Run("valid filer quote routes to design before judge without node-output-missing", func(t *testing.T) {
		res, d := settleParked(t, "run-wtj-valid", []item.LeftUndoneEntryInput{
			{Quote: "Keep this whitespace.", Reason: item.LeftUndoneReasonTreeDoesNotEstablish, Evidence: "tree does not establish it"},
		})
		if res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("valid parked left_undone must not refuse node-output-missing, got %+v", res.RefusedSteps)
		}
		if d.Reason == ReasonNodeOutputMissing {
			t.Fatalf("item must not be held on %s, got %+v", d.Reason, d)
		}
		if d.Reason != ReasonLeftUndoneDesign || d.Seat != "design" {
			t.Fatalf("expected routing to %s on seat design before judge, got %+v", ReasonLeftUndoneDesign, d)
		}
	})

	t.Run("invalid standard criterion c1 returns the worker and does not hold on node-output-missing", func(t *testing.T) {
		res, d := settleParked(t, "run-wtj-invalid", []item.LeftUndoneEntryInput{
			{CriterionID: "c1", Reason: item.LeftUndoneReasonTreeContradicts, Evidence: "contradicts tree"},
		})
		if res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("invalid parked left_undone must not refuse node-output-missing, got %+v", res.RefusedSteps)
		}
		if res.RefusedSteps[RefusalLeftUndoneInvalid] != 1 {
			t.Fatalf("expected 1 %s refusal, got %+v", RefusalLeftUndoneInvalid, res.RefusedSteps)
		}
		if d.Reason == ReasonNodeOutputMissing {
			t.Fatalf("item must not be held on %s, got %+v", d.Reason, d)
		}
		if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalLeftUndoneInvalid {
			t.Fatalf("expected a returned retry carrying %s, got %+v", RefusalLeftUndoneInvalid, d)
		}
		if !strings.Contains(d.Returned.Detail, "Saved request words") && !strings.Contains(d.Returned.Detail, "call land again") {
			t.Fatalf("returned detail is not actionable: %q", d.Returned.Detail)
		}
	})
}

// TestParkedLeftUndoneRefusalIsActionable checks each rejection a parked land(left_undone=[...])
// can carry: every one returns the worker as RefusalLeftUndoneInvalid with the validator's
// rejection and actionable guidance (the saved request words for a quote or criterion), never
// RefusalNodeOutput, and not-a-request keeps its own refusal.
func TestParkedLeftUndoneRefusalIsActionable(t *testing.T) {
	ctx := context.Background()
	f, _, itemID := splitFixture(t)

	recordErr := func(t *testing.T, entries []item.LeftUndoneEntryInput) error {
		t.Helper()
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID: itemID, RunID: "run-actionable", HeadSHA: "0000000000000000000000000000000000000000",
				Entries: entries, At: time.Now().UTC(),
			})
			return err
		})
	}

	cases := []struct {
		name    string
		entries []item.LeftUndoneEntryInput
		rule    string
		words   string
	}{
		{"standard criterion c1", []item.LeftUndoneEntryInput{{CriterionID: "c1", Reason: item.LeftUndoneReasonTreeContradicts, Evidence: "contradicts tree"}}, "criterion-standard", "Keep this whitespace."},
		{"unknown criterion", []item.LeftUndoneEntryInput{{CriterionID: "no-such-criterion", Reason: item.LeftUndoneReasonTreeContradicts, Evidence: "contradicts tree"}}, "criterion-unknown", "Keep this whitespace."},
		{"quote mismatch", []item.LeftUndoneEntryInput{{Quote: "Not in the words anywhere.", Reason: item.LeftUndoneReasonTreeDoesNotEstablish, Evidence: "not established"}}, "quote-mismatch", "Keep this whitespace."},
		{"missing evidence", []item.LeftUndoneEntryInput{{Quote: "Keep this whitespace.", Reason: item.LeftUndoneReasonTreeDoesNotEstablish}}, "evidence-required", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := recordErr(t, tc.entries)
			rej, ok := item.RejectionOf(err)
			if !ok || rej.Rule != tc.rule {
				t.Fatalf("expected rejection %s, got %v", tc.rule, err)
			}
			step, detail, rerr := parkedLeftUndoneRefusal(ctx, f.storePath, itemID, tc.entries, err)
			if rerr != nil {
				t.Fatalf("parkedLeftUndoneRefusal: %v", rerr)
			}
			if step != RefusalLeftUndoneInvalid {
				t.Fatalf("step = %s, want %s (never node-output-missing)", step, RefusalLeftUndoneInvalid)
			}
			if !strings.Contains(detail, err.Error()) {
				t.Fatalf("detail does not carry the rejection: %q", detail)
			}
			if tc.words != "" && !strings.Contains(detail, "Saved request words") {
				t.Fatalf("detail must carry the saved request words: %q", detail)
			}
			if !strings.Contains(detail, "call land again") && !strings.Contains(detail, "Saved request words") {
				t.Fatalf("detail carries no actionable guidance: %q", detail)
			}
		})
	}

	t.Run("not-a-request keeps its own refusal", func(t *testing.T) {
		err := item.Rejectionf("not-a-request", itemID, "not a filed request")
		step, _, rerr := parkedLeftUndoneRefusal(ctx, f.storePath, itemID, nil, err)
		if rerr != nil || step != RefusalLeftUndoneNotRequest {
			t.Fatalf("step = %s (%v), want %s", step, rerr, RefusalLeftUndoneNotRequest)
		}
	})
}
