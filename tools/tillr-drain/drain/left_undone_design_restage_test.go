package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// shippedWorkflow decodes a workflow from config/tillr/workflows so the regression runs against
// the shipped definition.
func shippedWorkflow(t *testing.T, name string) *Workflow {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "config", "tillr", "workflows", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	wf, err := workflow.DecodeWorkflow(raw, name)
	if err != nil {
		t.Fatalf("DecodeWorkflow: %v", err)
	}
	return wf
}

// TestPilotEffectiveHandoff reproduces a build run that files left_undone
// (other-seat) on a filed request, then a design run that commits its amended receipt. The next
// workflow stage must retain that commit even when dispatch did not record a pending candidate and
// the amendment does not request a candidate change.
func TestPilotEffectiveHandoff(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                    string
		workflow                string
		workNode                int // build stage that filed left_undone
		judgeNode               int // evaluator stage that follows the build stage
		keptCandidate           bool
		requiresCandidateChange bool
	}{
		{name: "planned-build", workflow: "planned-build@v1", workNode: 1, judgeNode: 2, keptCandidate: true, requiresCandidateChange: true},
		{name: "receipt-without-kept-candidate", workflow: "planned-build@v1", workNode: 1, judgeNode: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			f, l, itemID := splitFixture(t)
			l.cfg.Policy = splitTestDesignPolicy(t, "designer")
			l.cfg.Policy.Seats["build"] = "builder"
			l.cfg.Policy.Seats["review"] = "builder"
			wf := shippedWorkflow(t, tc.workflow)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET workflow=? WHERE item_id=?`, tc.workflow, itemID)
				return err
			})
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			head := commitFile(t, l, "work.txt", "partial work\n")
			workRunID := attemptRunID(itemID, 1) + "-n1"
			if err := writeRunPin(ctx, l.git, f.root, workRunID, head, true); err != nil {
				t.Fatalf("pin original build head: %v", err)
			}
			req := run.Request{ItemID: itemID, RunID: workRunID, LaneID: "lane-1", Backend: "builder"}
			cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: workRunID, Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head, Request: &req, Seat: "build"}
			dec := Decision{ItemID: itemID, LaneID: "lane-1", Attempt: 1, Action: ActionDispatch, Seat: "build", RunRequest: &req, Workflow: wf, NodeIndex: tc.judgeNode, NodeBaseSHA: base}
			stamp := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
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
				work := pendingWork{Decision: dec, Ready: true}
				if tc.keptCandidate {
					work.Candidate = &cand
				}
				return appendEffect(tx, dispatchStartedKind, workRunID, work, l.cfg.Now())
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
				"requires_candidate_change": tc.requiresCandidateChange,
			})
			if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), stmt, 0o644); err != nil {
				t.Fatal(err)
			}
			stamp2 := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
			rec := run.Record{RunID: d.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "designer", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp2, FinishedAt: stamp2, EndCause: run.EndNormalExit}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

			var res LoopResult
			if out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res); out.err != nil {
				t.Fatalf("settleLeftUndoneRun error = %v", out.err)
			}
			// Crash after the committed handoff but before the next actor consumes it.
			// Reopen the drain/store twice and replay the old examination both times.
			for range 2 {
				next, err := NewLoop(l.cfg)
				if err != nil {
					t.Fatal(err)
				}
				l = next
				if out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &res); out.err != nil || out.stop != "" {
					t.Fatalf("replayed settlement: %+v", out)
				}
			}
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var wakes int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type='run' AND object_id=? AND kind=?`, d.RunRequest.RunID, nodeAdvancedKind).Scan(&wakes); err != nil {
					return err
				}
				if wakes != 1 {
					t.Fatalf("got %d wake events, want one", wakes)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(filepath.Join(durableDir, amendmentStatementFile)); err != nil || string(raw) != string(stmt) {
				t.Fatalf("committed answer bytes not retained: %s (%v)", raw, err)
			}

			if got := runGit(t, f.root, "rev-parse", pinRef(workRunID)); got != head {
				t.Fatalf("original build run pin moved from %s to %s", head, got)
			}
			if got := runGit(t, f.root, "rev-parse", pinRef(d.RunRequest.RunID)); got != newHead {
				t.Fatalf("design run pin = %s, want its receipt commit %s", got, newHead)
			}
			dNext := decisionFor(t, l, itemID).decision
			if dNext.Action != ActionDispatch || dNext.NodeBaseSHA != newHead {
				t.Fatalf("next decision = action %s seat %s node %d base %s, want dispatch at design commit %s", dNext.Action, dNext.Seat, dNext.NodeIndex, dNext.NodeBaseSHA, newHead)
			}
			staged, err := l.stageDispatches(ctx, []Decision{dNext}, base, &res)
			if err != nil {
				t.Fatalf("stageDispatches error = %v", err)
			}
			if len(staged) != 1 {
				t.Fatalf("staged len = %d, want 1", len(staged))
			}
			if gotHead := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); gotHead != newHead {
				t.Fatalf("lane worktree HEAD = %s, want %s (restage must keep the design commit)", gotHead, newHead)
			}
			if _, err := os.Stat(filepath.Join(l.lanePath("lane-1"), "docs", "design", "spec.md")); err != nil {
				t.Fatalf("design commit dropped from restaged worktree: %v", err)
			}
			if !tc.requiresCandidateChange {
				return
			}

			// The restaged plan node is read-only and commits nothing; advancing past it
			// must hand the write-capable build seat the lane at the design commit.
			// The planner passed: record its node ending and terminal run, as the drain does
			// before it advances the workflow to the build node.
			planStamp := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
			planRec := run.Record{RunID: dNext.RunRequest.RunID, ItemID: itemID, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: planStamp, FinishedAt: planStamp, EndCause: run.EndNormalExit}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, planRec) })
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,'passed')`, itemID, dNext.Attempt, "plan", planRec.RunID)
				return err
			})
			if err := l.advanceNode(ctx, dNext, base, ""); err != nil {
				t.Fatalf("advanceNode (plan -> build) error = %v", err)
			}
			adv := advancedWork(t, f)
			dBuild := adv.Decision
			if dBuild.Action != ActionDispatch || dBuild.Seat != "build" || dBuild.NodeIndex != 1 {
				t.Fatalf("next decision after planner = action %s seat %s node %d, want dispatch to build at node 1 (ping-pong back to design would be a regression)", dBuild.Action, dBuild.Seat, dBuild.NodeIndex)
			}
			if dBuild.NodeBaseSHA != newHead {
				t.Fatalf("build node base = %s, want design commit %s", dBuild.NodeBaseSHA, newHead)
			}
			stagedBuild, err := l.stageDispatches(ctx, []Decision{dBuild}, base, &res)
			if err != nil {
				t.Fatalf("stageDispatches(build) error = %v", err)
			}
			if len(stagedBuild) != 1 {
				t.Fatalf("staged build len = %d, want 1", len(stagedBuild))
			}
			if gotHead := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); gotHead != newHead {
				t.Fatalf("build checkout HEAD = %s, want design commit %s", gotHead, newHead)
			}
			if _, err := os.Stat(filepath.Join(l.lanePath("lane-1"), "docs", "design", "spec.md")); err != nil {
				t.Fatalf("design commit dropped from build checkout: %v", err)
			}
		})
	}
}
