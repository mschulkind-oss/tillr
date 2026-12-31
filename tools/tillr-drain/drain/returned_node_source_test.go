package drain

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A resumed build that offers a commit must be followed by the workflow's next node on
// that commit, even when the returned worker session names no attempt (or names one whose
// earlier nodes were themselves recorded as reused from an attempt that never ran them)
// and the item's worktree is collected between the offer and the next node.
//
// Recorded 2026-11-27: the returned session carried attempt 0, so the plan node was
// recorded as reused from attempt 0, where it never ran. After the resumed build offered
// its commit, the plan node ran again as the "next" node, its node-0 staging reset the lane
// to the base, and the verifier read the base with an empty diff. Each later attempt copied
// the same attempt-0 source forward.
func TestResumedBuildNextNodeReadsOfferedCommitAfterCollection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sessionFrom int // the returned worker session's recorded attempt
		seed        string
	}{
		{name: "session-without-attempt", sessionFrom: 0},
		{name: "stale-reused-source", sessionFrom: 10, seed: `INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES(?,10,'plan',0)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t)
			l, _ := newWorktreeCollectTestLoop(t, f)

			itemID := "item-resumed-" + tc.name
			const attempt = 11
			buildRun := "run-" + itemID + "-a11-n2"
			// The builder's worktree holds the commit it offered with land.
			_, wt, _, _, offered := stageFixtureItemDir(t, f, itemID, buildRun)
			base := runGit(t, f.root, "rev-parse", "HEAD")

			w := &Workflow{Name: "planned-build", Version: 1,
				Stages: []WorkflowStage{
					{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
					{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
					{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
				},
				Edges: []WorkflowEdge{{From: "plan", To: "work"}, {From: "work", To: "verify"}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES
 (?,8,'plan',?,'passed'),(?,8,'work',?,'passed'),(?,8,'verify',?,'evaluated-fail')`,
					itemID, "run-"+itemID+"-a8-n1", itemID, "run-"+itemID+"-a8-n2", itemID, "run-"+itemID+"-a8-n3"); err != nil {
					return err
				}
				if tc.seed != "" {
					if _, err := tx.Exec(tc.seed, itemID); err != nil {
						return err
					}
				}
				d := Decision{
					ItemID:     itemID,
					Attempt:    attempt,
					NodeIndex:  1,
					Workflow:   w,
					RunRequest: &run.Request{RunID: buildRun, SessionTurn: true},
					Returned: &ReturnedEnding{Cause: "verify-not-done", WorkerSession: &WorkerSession{
						RunID: "run-" + itemID + "-a10-n2", NodeIndex: 1, Attempt: tc.sessionFrom, Workflow: w,
					}},
				}
				if err := carryReturnedNodeInputs(tx, d); err != nil {
					return err
				}
				// The resumed build passed: it offered its commit with land.
				// (stageFixtureItemDir recorded its run as a placeholder node; make it this one.)
				_, err := tx.Exec(`UPDATE node_runs SET attempt=?, node_id='work', outcome='passed' WHERE run_id=?`, attempt, buildRun)
				return err
			})

			// Simulate a missing checkout (including those collected by older drains).
			// The recorded item and run pins still name the offer.
			runGit(t, f.root, "worktree", "remove", "--force", wt)

			next, err := l.nextWorkflowNode(ctx, Decision{ItemID: itemID, Attempt: attempt, Workflow: w})
			if err != nil {
				t.Fatal(err)
			}
			if next != 2 {
				t.Fatalf("next node after the resumed build = %d, want verify (2): the plan node was not carried into attempt %d", next, attempt)
			}

			tpl := filepath.Join(f.root, "brief-template.md")
			writeCollectFile(t, tpl, "# {{ITEM_ID}}\n{{TASK}}\n")
			stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: tpl}
			node := w.Stages[next]
			if err := stager.Stage(ctx, StageSpec{
				ItemID: itemID, RunID: "run-" + itemID + "-a11-n3", LaneID: itemID, WorkingDir: WorktreeDir,
				BaseSHA: base, ItemBaseSHA: base, Continue: true, Node: &node,
			}); err != nil {
				t.Fatalf("staging the next node: %v", err)
			}
			if got := runGit(t, wt, "rev-parse", "HEAD"); got != offered {
				t.Fatalf("next node staged on %s, want the offered commit %s", got, offered)
			}
		})
	}
}

func TestReturnedNodeSourceSkippedPredecessorOptionalInput(t *testing.T) {
	w := &Workflow{
		Name:    "plan-work-verify",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
			{ID: "capture", Kind: "command", Skippable: true, Outputs: map[string]string{"captures": "dir"}},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only", OptionalInputs: map[string]bool{"captures": true}},
		},
		Edges: []WorkflowEdge{
			{From: "plan", To: "work"},
			{From: "work", To: "capture"},
			{From: "capture", To: "verify", FromOutput: "captures", ToInput: "captures"},
			{From: "work", To: "verify"},
		},
	}

	for _, tc := range []struct {
		name           string
		captureAttempt int
		sessionFrom    int
		wantReused     bool
	}{
		{name: "earlier-attempt-skipped", captureAttempt: 1, sessionFrom: 0, wantReused: true},
		{name: "never-ran-skippable-predecessor", captureAttempt: 0, sessionFrom: 1, wantReused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t)
			l, _ := newWorktreeCollectTestLoop(t, f)

			itemID := "item-skipped-" + tc.name
			const attempt = 2
			verifyRun := "run-" + itemID + "-a2-n4"

			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES
 (?,1,'plan',?,'passed'),(?,1,'work',?,'passed'),(?,1,'verify',?,'evaluated-fail')`,
					itemID, "run-"+itemID+"-a1-n1", itemID, "run-"+itemID+"-a1-n2", itemID, "run-"+itemID+"-a1-n4"); err != nil {
					return err
				}
				if tc.captureAttempt > 0 {
					if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,'capture',?,'skipped')`,
						itemID, tc.captureAttempt, "run-"+itemID+"-a1-n3"); err != nil {
						return err
					}
				}
				d := Decision{
					ItemID:     itemID,
					Attempt:    attempt,
					NodeIndex:  3,
					Workflow:   w,
					RunRequest: &run.Request{RunID: verifyRun, SessionTurn: true},
					Returned: &ReturnedEnding{Cause: "verify-not-done", WorkerSession: &WorkerSession{
						RunID: "run-" + itemID + "-a1-n4", NodeIndex: 3, Attempt: tc.sessionFrom, Workflow: w,
					}},
				}
				return carryReturnedNodeInputs(tx, d)
			})

			s, err := store.OpenRead(ctx, f.storePath)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if tc.wantReused {
				var sourceAttempt int
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					return r.QueryRow(`SELECT source_attempt FROM node_reused WHERE item_id=? AND attempt=? AND node_id='capture'`, itemID, attempt).Scan(&sourceAttempt)
				}); err != nil {
					t.Fatalf("expected node_reused row for capture: %v", err)
				}
				if sourceAttempt != 1 {
					t.Fatalf("node_reused source_attempt = %d, want 1", sourceAttempt)
				}
			} else {
				var outcome string
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					return r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id=? AND attempt=? AND node_id='capture'`, itemID, attempt).Scan(&outcome)
				}); err != nil {
					t.Fatalf("expected node_runs row for capture: %v", err)
				}
				if outcome != "skipped" {
					t.Fatalf("capture outcome = %q, want skipped", outcome)
				}
			}

			paths, err := l.nodeInputPaths(ctx, Decision{ItemID: itemID, Attempt: attempt, NodeIndex: 3, Workflow: w})
			if err != nil {
				t.Fatalf("nodeInputPaths: %v", err)
			}
			got := paths["captures"]
			if len(got) != 1 || got[0] != (NodeInput{Producer: "capture", Skipped: true}) {
				t.Fatalf("paths[captures] = %+v, want [{Producer:capture Skipped:true}]", got)
			}
		})
	}
}

func TestCarryReturnedNodeInputsHandlesNonSessionReturnAtLaterNode(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	itemID := "item-non-session-return"
	w := &Workflow{
		Name:    "audible-deliver",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "1_implement_and_render", Kind: "agent", Seat: "build", Access: "write", Outputs: map[string]string{"render_manifest": "json"}},
			{ID: "2_objective_preflight", Kind: "command"},
			{ID: "3_audio_judge", Kind: "agent", Seat: "review", Access: "read_only"},
			{ID: "4_mechanical_gate", Kind: "command", Inputs: map[string]string{"render_manifest": "json"}},
		},
		Edges: []WorkflowEdge{
			{From: "1_implement_and_render", FromOutput: "render_manifest", To: "4_mechanical_gate", ToInput: "render_manifest"},
		},
	}

	manifestPath := "/tmp/render-manifest-a6.json"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES
 (?,6,'1_implement_and_render',?,'passed'),
 (?,6,'2_objective_preflight',?,'passed'),
 (?,6,'3_audio_judge',?,'passed'),
 (?,6,'4_mechanical_gate',?,'refused')`,
			itemID, "run-"+itemID+"-a6-n1",
			itemID, "run-"+itemID+"-a6-n2",
			itemID, "run-"+itemID+"-a6-n3",
			itemID, "run-"+itemID+"-a6-n4",
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,6,'1_implement_and_render',?,'render_manifest','json','sha-rm',?)`,
			itemID, "run-"+itemID+"-a6-n1", manifestPath); err != nil {
			return err
		}
		d := Decision{
			Action:     ActionDispatch,
			ItemID:     itemID,
			Attempt:    7,
			NodeIndex:  3,
			Workflow:   w,
			RunRequest: &run.Request{RunID: "run-" + itemID + "-a7-n4", Backend: "command", SessionTurn: false},
			Returned:   &ReturnedEnding{Cause: RefusalNoOp, RunID: "run-" + itemID + "-a6-n4"},
		}
		return carryReturnedNodeInputs(tx, d)
	})

	paths, err := l.nodeInputPaths(ctx, Decision{ItemID: itemID, Attempt: 7, NodeIndex: 3, Workflow: w})
	if err != nil {
		t.Fatalf("nodeInputPaths on attempt 7 failed: %v", err)
	}
	got := paths["render_manifest"]
	if len(got) != 1 || got[0].Producer != "1_implement_and_render" || got[0].Path != manifestPath {
		t.Fatalf("paths[render_manifest] = %+v, want [{Producer:1_implement_and_render Path:%s}]", got, manifestPath)
	}
}

func TestReadOnlyNodeNoOpRestartsFromNodeZero(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), `{"gate":{"argv":["true"]}}`)
	wf := `{"name":"audible-deliver","version":1,"stages":[{"id":"1_implement_and_render","kind":"agent","seat":"build","access":"write"},{"id":"4_mechanical_gate","kind":"command","command_ref":"gate","access":"read_only"}],"edges":[{"from_node":"1_implement_and_render","to_node":"4_mechanical_gate"}],"exit":{"requires_nodes":["1_implement_and_render","4_mechanical_gate"]}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/audible-deliver@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "audible-deliver workflow")

	now := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='audible-deliver@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'1_implement_and_render','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'4_mechanical_gate','run-item-a-a1-n2','refused')`); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID:      "run-item-a-a1-n2",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		return appendEffectOn(tx, RefusalKind, "run", "run-item-a-a1-n2", map[string]any{
			"item_id": "item-a",
			"step":    RefusalNoOp,
			"detail":  "no commit",
		}, now)
	})

	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionDispatch || d.NodeIndex != 0 {
		t.Fatalf("decision = (%s, node=%d, reason=%q), want dispatch at node 0 (1_implement_and_render), not looping on read_only 4_mechanical_gate", d.Action, d.NodeIndex, d.Reason)
	}
}
