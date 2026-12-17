package drain

import (
	"context"
	"encoding/json"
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

// TestWorkThenJudgeLeftUndoneOtherSeatDesignHandoff verifies that in work-then-judge@v1:
//  1. a design run that emits amendment-statement.json claiming docs/ edits without committing
//     docs/ or deferring is refused with LastRejectionReason and RefusalNodeOutput (never
//     recorded as an amendment and never advancing to judge);
//  2. a design run that exits 0 without writing any answer records RefusalNodeOutput (never
//     holding on run-link-missing);
//  3. a design run that commits docs/design/ edits and sets requires_candidate_change=true
//     routes back to work (build) on the updated lane head;
//  4. a design run that writes split-statement.json splits ownership cleanly.
func TestWorkThenJudgeLeftUndoneOtherSeatDesignHandoff(t *testing.T) {
	ctx := context.Background()

	commitFile := func(t *testing.T, l *Loop, relPath, content string) string {
		t.Helper()
		wt := l.lanePath("lane-1")
		full := filepath.Join(wt, relPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", relPath)
		runGit(t, wt, "commit", "-m", "update "+relPath)
		return runGit(t, wt, "rev-parse", "HEAD")
	}

	setupOtherSeat := func(t *testing.T, runID string) (refusalLoopFixture, *Loop, string, Decision, string) {
		t.Helper()
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "designer")
		l.cfg.Policy.Seats["build"] = "builder"
		l.cfg.Policy.Seats["review"] = "builder"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id=?`, itemID)
			return err
		})
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitFile(t, l, "work.txt", "partial work\n")
		req := run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder"}
		cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: runID, Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head, Request: &req, Seat: "build"}
		dec := Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &req, Workflow: workThenJudgeWorkflow(t), NodeIndex: 1, NodeBaseSHA: base}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID: itemID, RunID: runID, HeadSHA: head,
				Entries: []item.LeftUndoneEntryInput{
					{CriterionID: "c5", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "requires editing docs/design/spec.md"},
				},
				At: l.cfg.Now(),
			}); err != nil {
				return err
			}
			return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec, Ready: true, Candidate: &cand}, l.cfg.Now())
		})
		d := decisionFor(t, l, itemID).decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonLeftUndoneDesign {
			t.Fatalf("expected ActionDispatch on design for %s, got %+v", ReasonLeftUndoneDesign, d)
		}
		return f, l, itemID, d, head
	}

	t.Run("unlanded docs amendment claim is refused without advancing to judge", func(t *testing.T) {
		f, l, itemID, d, _ := setupOtherSeat(t, "run-wtj-unlanded")
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stmt, _ := json.Marshal(map[string]any{
			"reasons":         []map[string]any{{"flaw": "F1", "evidence": "docs/design/spec.md"}},
			"design_sections": []string{"docs/design/spec.md#s1"},
			"scope":           []string{"update docs/design/spec.md"},
			"criteria":        map[string]any{"c5": map[string]any{"action": "keep"}, "c6": map[string]any{"action": "keep"}},
		})
		if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), stmt, 0o644); err != nil {
			t.Fatal(err)
		}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "designer", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res)
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 1 {
			t.Fatalf("RefusedSteps = %+v, want 1 %s", res.RefusedSteps, RefusalNodeOutput)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			ams, err := item.Amendments(r, itemID)
			if err != nil {
				return err
			}
			if len(ams) != 0 {
				t.Fatalf("expected 0 recorded amendments, got %+v", ams)
			}
			rej, err := readRewriteLastRejection(r, itemID)
			if err != nil {
				return err
			}
			if !strings.Contains(rej, "design_sections") {
				t.Fatalf("LastRejectionReason = %q, want mention of design_sections", rej)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// Must still route to design (never judge, never run-link-missing).
		dNext := decisionFor(t, l, itemID).decision
		if dNext.Action != ActionDispatch || dNext.Reason != ReasonLeftUndoneDesign {
			t.Fatalf("next decision = %+v, want %s dispatch", dNext, ReasonLeftUndoneDesign)
		}
	})

	t.Run("design exit 0 without output records node-output-missing instead of run-link-missing", func(t *testing.T) {
		f, l, itemID, d, _ := setupOtherSeat(t, "run-wtj-empty")
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "designer", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res)
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 1 {
			t.Fatalf("RefusedSteps = %+v, want 1 %s", res.RefusedSteps, RefusalNodeOutput)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var step string
			if err := r.QueryRow(`SELECT json_extract(payload,'$.step') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, d.RunRequest.RunID).Scan(&step); err != nil {
				return err
			}
			if step != RefusalNodeOutput {
				t.Fatalf("refusal step = %q, want %s", step, RefusalNodeOutput)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		dNext := decisionFor(t, l, itemID).decision
		if dNext.Action == ActionHold && strings.Contains(dNext.Reason, "run-link-missing") {
			t.Fatalf("expected non-run-link-missing decision, got %+v", dNext)
		}
	})

	t.Run("committed docs edit with requires_candidate_change returns to work on new head", func(t *testing.T) {
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "designer")
		l.cfg.Policy.Seats["build"] = "builder"
		l.cfg.Policy.Seats["review"] = "builder"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id=?`, itemID)
			return err
		})
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitFile(t, l, "work.txt", "partial work\n")
		workRunID := attemptRunID(itemID, 1) + "-n1"
		req := run.Request{ItemID: itemID, RunID: workRunID, LaneID: "lane-1", Backend: "builder"}
		cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: workRunID, Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head, Request: &req, Seat: "build"}
		dec := Decision{ItemID: itemID, LaneID: "lane-1", Attempt: 1, Action: ActionDispatch, Seat: "build", RunRequest: &req, Workflow: workThenJudgeWorkflow(t), NodeIndex: 1, NodeBaseSHA: base}
		stamp := l.cfg.Now().Format(time.RFC3339)
		workRec := run.Record{RunID: workRunID, ItemID: itemID, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, workRec); err != nil {
				return err
			}
			if _, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID: itemID, RunID: workRunID, HeadSHA: head,
				Entries: []item.LeftUndoneEntryInput{
					{CriterionID: "c5", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "requires editing docs/design/spec.md"},
				},
				At: l.cfg.Now(),
			}); err != nil {
				return err
			}
			return appendEffect(tx, dispatchStartedKind, workRunID, pendingWork{Decision: dec, Ready: true, Candidate: &cand}, l.cfg.Now())
		})
		d := decisionFor(t, l, itemID).decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonLeftUndoneDesign {
			t.Fatalf("expected ActionDispatch on design for %s, got %+v", ReasonLeftUndoneDesign, d)
		}

		newHead := commitFile(t, l, filepath.Join("docs", "design", "spec.md"), "# Spec\n")
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stmt, _ := json.Marshal(map[string]any{
			"reasons":                   []map[string]any{{"flaw": "F1", "evidence": "docs/design/spec.md"}},
			"design_sections":           []string{"docs/design/spec.md#spec"},
			"scope":                     []string{"update docs/design/spec.md"},
			"criteria":                  map[string]any{"c5": map[string]any{"action": "keep"}, "c6": map[string]any{"action": "keep"}},
			"requires_candidate_change": true,
		})
		if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), stmt, 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "designer", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res)
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}
		dNext := decisionFor(t, l, itemID).decision
		if dNext.Action != ActionDispatch || dNext.Seat != "build" || dNext.NodeIndex != 0 || dNext.NodeBaseSHA != newHead {
			t.Fatalf("next decision = %+v, want build work stage (NodeIndex=0) at %s", dNext, newHead)
		}
		if dNext.Attempt != 2 || dNext.RunRequest == nil || dNext.RunRequest.RunID == workRunID || dNext.RunRequest.RunID != attemptRunID(itemID, 2)+"-n1" {
			t.Fatalf("next run = (attempt=%d, req=%+v), want attempt=2 and non-colliding runID %s", dNext.Attempt, dNext.RunRequest, attemptRunID(itemID, 2)+"-n1")
		}
		pinned := runGit(t, f.root, "rev-parse", "--verify", itemPinRef(itemID)+"^{commit}")
		if pinned != newHead {
			t.Fatalf("pinned ref %s = %s, want %s", itemPinRef(itemID), pinned, newHead)
		}

		staged, err := l.stageDispatches(ctx, []Decision{dNext}, base, &res)
		if err != nil {
			t.Fatalf("stageDispatches error = %v", err)
		}
		if len(staged) != 1 {
			t.Fatalf("staged len = %d, want 1", len(staged))
		}
		if gotHead := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); gotHead != newHead {
			t.Fatalf("lane worktree HEAD = %s, want %s (must not reset to main)", gotHead, newHead)
		}
		if _, err := os.Stat(filepath.Join(l.lanePath("lane-1"), "docs", "design", "spec.md")); err != nil {
			t.Fatalf("expected docs/design/spec.md to remain in staged worktree: %v", err)
		}
		if _, err := os.Stat(filepath.Join(l.lanePath("lane-1"), "work.txt")); err != nil {
			t.Fatalf("expected work.txt to remain in staged worktree: %v", err)
		}
		rawItemBase, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, staged[0].RunRequest.RunID), ItemBaseSHAFile))
		if err != nil {
			t.Fatalf("read staged item_base_sha: %v", err)
		}
		if strings.TrimSpace(string(rawItemBase)) != base {
			t.Fatalf("staged item_base_sha = %q, want %q", strings.TrimSpace(string(rawItemBase)), base)
		}
	})

	t.Run("split-statement.json splits ownership cleanly", func(t *testing.T) {
		f, l, itemID, d, _ := setupOtherSeat(t, "run-wtj-split")
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(durableDir, rewriteSplitFile), []byte(splitExample), 0o644); err != nil {
			t.Fatal(err)
		}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "designer", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res)
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			entries, err := item.PendingLeftUndone(r, itemID)
			if err != nil {
				return err
			}
			if len(entries) != 0 {
				t.Fatalf("expected 0 pending left-undone entries after split, got %+v", entries)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
