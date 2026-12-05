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

func TestOfferedLeftUndoneNeverRefusesAsFence(t *testing.T) {
	ctx := context.Background()

	commitLane := func(t *testing.T, l *Loop, laneID, rel, body string) string {
		t.Helper()
		wt := l.lanePath(laneID)
		p := filepath.Join(wt, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", rel)
		runGit(t, wt, "commit", "-m", "work")
		return runGit(t, wt, "rev-parse", "HEAD")
	}

	stageOfferedLeftUndone := func(t *testing.T, l *Loop, root, laneID, runID, base, head string, entries []item.LeftUndoneEntryInput) {
		t.Helper()
		laneDir := l.laneDirPath(laneID)
		if err := os.WriteFile(filepath.Join(laneDir, "session-id"), []byte("70a4f422-ae04-4b91-a1c2-b63c9c9caa13"), 0o644); err != nil {
			t.Fatal(err)
		}
		runDir := RunDir(root, runID)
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

	recordCleanBoundary := func(t *testing.T, f refusalLoopFixture, l *Loop, runID string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, BoundaryCheckKind, runID, boundaryCheckPayload{
				Clean: true,
				Runs:  []runRef{{RunID: runID}},
			}, l.cfg.Now())
		})
	}

	t.Run("single-run rejected left_undone on non-filed-request item refuses as RefusalLeftUndoneNotRequest, not RefusalNodeOutput or RefusalFence", func(t *testing.T) {
		f, l := passFixture(t, "item-doc")
		l.cfg.Policy = splitTestDesignPolicy(t, "builder")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "work.txt", "real work\n")
		runID := "run-doc-lu-1"

		req := run.Request{ItemID: "item-doc", RunID: runID, LaneID: "lane-1", Backend: "builder", Command: []string{"claude"}}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: runID, ItemID: "item-doc", LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		dec := Decision{ItemID: "item-doc", LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &req}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})
		recordCleanBoundary(t, f, l, runID)
		stageOfferedLeftUndone(t, l, f.root, "lane-1", runID, base, head, []item.LeftUndoneEntryInput{
			{CriterionID: "c1", Reason: item.LeftUndoneReasonTreeContradicts, Evidence: "contradicts tree"},
		})

		var res LoopResult
		out := l.settle(ctx, dec, rec, "", base, "tick-1", l.cfg.Now(), &res, nil, nil, true)
		if out.err != nil {
			t.Fatalf("settle error = %v", out.err)
		}
		if res.RefusedSteps[RefusalFence] != 0 || res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("expected 0 RefusalFence and RefusalNodeOutput refusals, got %+v", res.RefusedSteps)
		}
		if res.RefusedSteps[RefusalLeftUndoneNotRequest] != 1 {
			t.Fatalf("expected 1 RefusalLeftUndoneNotRequest refusal, got %+v", res.RefusedSteps)
		}
		d := decisionFor(t, l, "item-doc").decision
		if d.Reason == ReasonBoundaryScopeEscape || d.Reason == ReasonNodeOutputMissing {
			t.Fatalf("item must not be held on %s, got %+v", d.Reason, d)
		}
		if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalLeftUndoneNotRequest {
			t.Fatalf("expected a retry carrying the %s refusal, got %+v", RefusalLeftUndoneNotRequest, d)
		}
	})

	t.Run("single-run valid left_undone on filed request routes to ReasonLeftUndoneDesign", func(t *testing.T) {
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "builder")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "work.txt", "real work\n")
		runID := "run-req-lu-1"

		req := run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder", Command: []string{"claude"}}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: runID, ItemID: itemID, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		dec := Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &req}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})
		recordCleanBoundary(t, f, l, runID)
		stageOfferedLeftUndone(t, l, f.root, "lane-1", runID, base, head, []item.LeftUndoneEntryInput{
			{CriterionID: "c5", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "design owns this"},
		})

		var res LoopResult
		out := l.settle(ctx, dec, rec, "", base, "tick-1", l.cfg.Now(), &res, nil, nil, true)
		if out.err != nil {
			t.Fatalf("settle error = %v", out.err)
		}
		if res.RefusedSteps[RefusalFence] != 0 || res.Rejected != 0 {
			t.Fatalf("expected no refusals, got %+v", res)
		}
		d := decisionFor(t, l, itemID).decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonLeftUndoneDesign {
			t.Fatalf("expected ActionDispatch on design for %s, got %+v", ReasonLeftUndoneDesign, d)
		}
	})

	t.Run("workflow rejected left_undone refuses as RefusalLeftUndoneNotRequest and commandNodeHold returns empty", func(t *testing.T) {
		f, l := passFixture(t, "item-wf-doc")
		l.cfg.Policy = splitTestDesignPolicy(t, "builder")
		wfPath := filepath.Join(f.root, "config/tillr/workflows/build@v1.json")
		if err := os.MkdirAll(filepath.Dir(wfPath), 0o755); err != nil {
			t.Fatal(err)
		}
		wfJSON := `{"name":"build","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}]}`
		if err := os.WriteFile(wfPath, []byte(wfJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		wf := &Workflow{
			Name:    "build",
			Version: 1,
			Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
		}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "work.txt", "real work\n")
		runID := "run-wf-lu-1"

		req := run.Request{ItemID: "item-wf-doc", RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: runID, ItemID: "item-wf-doc", LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		dec := Decision{
			ItemID: "item-wf-doc", LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
			Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`, "item-wf-doc", 1, "work", runID, "running"); err != nil {
				return err
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})
		recordCleanBoundary(t, f, l, runID)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			call := landingCall{
				landingOffer: landingOffer{
					CallID: "call-" + runID,
					Commit: head,
					Base:   base,
					LeftUndone: []item.LeftUndoneEntryInput{
						{CriterionID: "c1", Reason: item.LeftUndoneReasonRulingForbids, Evidence: "forbidden"},
					},
				},
				ItemID:     "item-wf-doc",
				RunID:      runID,
				Worktree:   l.lanePath("lane-1"),
				Capability: run.EndingCallSuspends,
				Tool:       "land",
			}
			return appendLandingCallEvent(tx, callOffered, call.CallID, call, l.cfg.Now())
		})

		var res LoopResult
		handled, err := l.settleNode(ctx, dec, rec, "", base, &res, true)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalFence] != 0 || res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("expected 0 RefusalFence and RefusalNodeOutput refusals, got %+v", res.RefusedSteps)
		}
		if res.RefusedSteps[RefusalLeftUndoneNotRequest] != 1 {
			t.Fatalf("expected 1 RefusalLeftUndoneNotRequest refusal, got %+v", res.RefusedSteps)
		}
		var hold string
		if err := l.readStore(ctx, func(r *store.Reader) error {
			hold, err = commandNodeHold(r, "item-wf-doc")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if hold != "" {
			t.Fatalf("commandNodeHold = %q, want empty (no node-output-missing or boundary-scope-escape hold)", hold)
		}

		// Even if a node_runs row has outcome='refused' with step=RefusalLeftUndoneNotRequest, commandNodeHold must not return node-output-missing or boundary-scope-escape.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE node_runs SET outcome='refused' WHERE item_id=? AND run_id=?`, "item-wf-doc", runID)
			return err
		})
		if err := l.readStore(ctx, func(r *store.Reader) error {
			hold, err = commandNodeHold(r, "item-wf-doc")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if hold != "" {
			t.Fatalf("commandNodeHold with refused outcome = %q, want empty", hold)
		}
	})

	t.Run("sync-plan item with partial commit and call.offered left_undone refuses with RefusalLeftUndoneNotRequest and retries without node-output-missing hold", func(t *testing.T) {
		f, l := passFixture(t, "item-sync-plan-t15", "item-sync-plan-t16")
		l.cfg.Policy = splitTestDesignPolicy(t, "builder")
		wfPath := filepath.Join(f.root, "config/tillr/workflows/build@v1.json")
		if err := os.MkdirAll(filepath.Dir(wfPath), 0o755); err != nil {
			t.Fatal(err)
		}
		wfJSON := `{"name":"build","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}]}`
		if err := os.WriteFile(wfPath, []byte(wfJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		wf := &Workflow{
			Name:    "build",
			Version: 1,
			Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET intake_source=? WHERE item_id IN (?,?)`, item.IntakeSourceSyncPlan, "item-sync-plan-t15", "item-sync-plan-t16"); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES(?,?,?)`, "item-sync-plan-t16", "item-sync-plan-t15", "blocked_by"); err != nil {
				return err
			}
			return nil
		})

		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "partial.txt", "c1 done\n")
		runID := "run-sync-plan-t15-a1-n2"

		req := run.Request{ItemID: "item-sync-plan-t15", RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
		stamp := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: runID, ItemID: "item-sync-plan-t15", LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
		dec := Decision{
			ItemID: "item-sync-plan-t15", LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
			Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`, "item-sync-plan-t15", 1, "work", runID, "running"); err != nil {
				return err
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: dec}, l.cfg.Now()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})
		recordCleanBoundary(t, f, l, runID)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			call := landingCall{
				landingOffer: landingOffer{
					CallID: "call-" + runID,
					Commit: head,
					Base:   base,
					LeftUndone: []item.LeftUndoneEntryInput{
						{CriterionID: "c2", Reason: item.LeftUndoneReasonTreeDoesNotEstablish, Evidence: "c2 not established"},
						{CriterionID: "c3", Reason: item.LeftUndoneReasonTreeDoesNotEstablish, Evidence: "c3 not established"},
					},
				},
				ItemID:     "item-sync-plan-t15",
				RunID:      runID,
				Worktree:   l.lanePath("lane-1"),
				Capability: run.EndingCallSuspends,
				Tool:       "land",
			}
			return appendLandingCallEvent(tx, callOffered, call.CallID, call, l.cfg.Now())
		})

		var res LoopResult
		handled, err := l.settleNode(ctx, dec, rec, "", base, &res, true)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("expected 0 RefusalNodeOutput refusals, got %+v", res.RefusedSteps)
		}
		if res.RefusedSteps[RefusalLeftUndoneNotRequest] != 1 {
			t.Fatalf("expected 1 RefusalLeftUndoneNotRequest refusal, got %+v", res.RefusedSteps)
		}
		d := decisionFor(t, l, "item-sync-plan-t15").decision
		if d.Reason == ReasonNodeOutputMissing {
			t.Fatalf("sync-plan item must not be held on %s, got %+v", ReasonNodeOutputMissing, d)
		}
		if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalLeftUndoneNotRequest {
			t.Fatalf("expected ActionDispatch with ReasonReturned(%s), got %+v", RefusalLeftUndoneNotRequest, d)
		}
		if !strings.Contains(d.Returned.Detail, "obstacle") || !strings.Contains(returnedBrief(*d.Returned), "sync-plan") {
			t.Fatalf("expected actionable refusal detail and brief, got detail=%q", d.Returned.Detail)
		}
	})
}
