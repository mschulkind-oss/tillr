package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRetryFromNodeValidatesUpstreamAndDispatchesAtTargetStage(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	wf := `{"name":"eval-outputs","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","outputs":{"manifest":"json"}},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"],"inputs":{"manifest":"json"},"outputs":{"audio_verdict":"json"}},{"id":"gate","kind":"agent","seat":"review","access":"read_only","inputs":{"audio_verdict":"json"}}],"edges":[{"from_node":"work","from_output":"manifest","to_node":"evaluate","to_input":"manifest"},{"from_node":"evaluate","from_output":"audio_verdict","to_node":"gate","to_input":"audio_verdict"}],"exit":{"requires_nodes":["work","evaluate","gate"],"evaluator_slot":"evaluate"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-outputs@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval outputs workflow")

	now := time.Date(2026, 12, 30, 19, 5, 0, 0, time.UTC)
	headSHA := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='eval-outputs@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'work','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'evaluate','run-item-a-a1-n2','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'gate','run-item-a-a1-n3','failed')`); err != nil {
			return err
		}
		rec := run.Record{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "reviewer",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO candidates(candidate_id,item_id,base_ref,base_sha,head_sha,tree_sha,state,enqueued_at,event_seq) VALUES('cand-1','item-a','main',?,?,?,'queued',?,1)`, headSHA, headSHA, headSHA, now.UnixMilli())
		return err
	})

	// Refuses when upstream node_artifacts are missing.
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath, Root: f.root, ItemID: "item-a", RunID: "run-item-a-a1-n3",
			By: "operator", Why: "resume at gate", At: now, FromNode: "gate",
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "missing output") {
		t.Fatalf("expected missing output refusal, got %v", err)
	}

	// Seed upstream artifacts and retry --from-node gate.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'work','run-item-a-a1-n1','manifest','json','sha-m','/tmp/m.json')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'evaluate','run-item-a-a1-n2','audio_verdict','json','sha-v','/tmp/v.json')`)
		return err
	})

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath, Root: f.root, ItemID: "item-a", RunID: "run-item-a-a1-n3",
			By: "operator", Why: "resume at gate", At: now.Add(time.Second), FromNode: "gate",
		})
		return err
	}); err != nil {
		t.Fatalf("AuthorizeRetry --from-node failed: %v", err)
	}

	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionRetry || d.RunRequest == nil {
		t.Fatalf("expected ActionRetry dispatch, got %+v", d)
	}
	if d.RunRequest.NodeID != "gate" {
		t.Fatalf("dispatched node = %q, want gate", d.RunRequest.NodeID)
	}
	if d.ReusedAttempt != 1 || len(d.ReusedNodes) != 2 || d.ReusedNodes[0] != "work" || d.ReusedNodes[1] != "evaluate" {
		t.Fatalf("unexpected ReusedAttempt=%d ReusedNodes=%v", d.ReusedAttempt, d.ReusedNodes)
	}
	if d.NodeBaseSHA != headSHA {
		t.Fatalf("NodeBaseSHA = %q, want %q", d.NodeBaseSHA, headSHA)
	}
}

type captureGateStageSteps struct {
	*judgeRouteSteps
	onGateRun func(req run.Request)
}

func (s captureGateStageSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.NodeID == "gate" && s.onGateRun != nil {
		s.onGateRun(req)
	}
	return s.judgeRouteSteps.Run(ctx, req)
}

func TestRetryFromNodePreservesUpstreamCommitOnStage(t *testing.T) {
	f, l, steps := judgeRouteFixture(t, "pass")
	wf := `{"name":"eval-outputs","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","outputs":{"manifest":"json"}},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"],"inputs":{"manifest":"json"},"outputs":{"audio_verdict":"json"}},{"id":"gate","kind":"agent","seat":"review","access":"read_only","inputs":{"audio_verdict":"json"}}],"edges":[{"from_node":"work","from_output":"manifest","to_node":"evaluate","to_input":"manifest"},{"from_node":"evaluate","from_output":"audio_verdict","to_node":"gate","to_input":"audio_verdict"}],"exit":{"requires_nodes":["work","evaluate","gate"],"evaluator_slot":"evaluate"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-outputs@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval outputs workflow")

	itemBaseSHA := runGit(t, f.root, "rev-parse", "HEAD")

	// Create an upstream write commit on the lane branch ahead of itemBaseSHA and pin it
	// at refs/tillr/runs/run-item-a-a1-n1, with NO candidates row (e.g. downstream stage
	// failed staging before the workflow reached exit).
	laneWT := filepath.Join(l.cfg.LaneRoot, "lane-1", WorktreeDir)
	laneBranch := LaneBranch(l.cfg.LaneRoot, "lane-1")
	runGit(t, laneWT, "checkout", "--force", "-B", laneBranch, itemBaseSHA)
	writeForkFile(t, filepath.Join(laneWT, "deliverable.txt"), "upstream work\n")
	runGit(t, laneWT, "add", "deliverable.txt")
	runGit(t, laneWT, "commit", "-qm", "upstream write deliverable")
	upstreamCommit := runGit(t, laneWT, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-item-a-a1-n1", upstreamCommit)

	now := time.Date(2026, 12, 30, 19, 10, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='eval-outputs@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'work','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'evaluate','run-item-a-a1-n2','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'gate','run-item-a-a1-n3','failed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'work','run-item-a-a1-n1','manifest','json','sha-m','/tmp/m.json')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'evaluate','run-item-a-a1-n2','audio_verdict','json','sha-v','/tmp/v.json')`); err != nil {
			return err
		}
		rec := run.Record{
			RunID:      "run-item-a-a1-n3",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "reviewer",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}
		return applyTerminal(tx, rec)
	})

	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath, Root: f.root, ItemID: "item-a", RunID: "run-item-a-a1-n3",
			By: "operator", Why: "resume at gate", At: now.Add(time.Second), FromNode: "gate",
		})
		return err
	}); err != nil {
		t.Fatalf("AuthorizeRetry --from-node failed: %v", err)
	}

	d := decisionFor(t, l, "item-a").decision
	if d.NodeBaseSHA != upstreamCommit {
		t.Fatalf("NodeBaseSHA = %q, want %q", d.NodeBaseSHA, upstreamCommit)
	}

	var stagedHead, stagedBranchHead, recordedBase, recordedItemBase string
	var hasDeliverable bool
	l.cfg.Steps = captureGateStageSteps{
		judgeRouteSteps: steps,
		onGateRun: func(req run.Request) {
			wt := filepath.Join(l.cfg.LaneRoot, req.LaneID, req.WorkingDir)
			stagedHead = runGit(t, wt, "rev-parse", "HEAD")
			stagedBranchHead = runGit(t, f.root, "rev-parse", "refs/heads/"+LaneBranch(l.cfg.LaneRoot, req.LaneID))
			_, statErr := os.Stat(filepath.Join(wt, "deliverable.txt"))
			hasDeliverable = statErr == nil
			if raw, err := os.ReadFile(filepath.Join(RunDir(f.root, req.RunID), BaseSHAFile)); err == nil {
				recordedBase = strings.TrimSpace(string(raw))
			}
			if raw, err := os.ReadFile(filepath.Join(RunDir(f.root, req.RunID), ItemBaseSHAFile)); err == nil {
				recordedItemBase = strings.TrimSpace(string(raw))
			}
		},
	}

	graphPass(t, l, &LoopResult{})

	if stagedHead != upstreamCommit {
		t.Fatalf("staged worktree HEAD = %q, want upstream commit %q (itemBaseSHA=%q)", stagedHead, upstreamCommit, itemBaseSHA)
	}
	if stagedBranchHead != upstreamCommit {
		t.Fatalf("staged lane branch HEAD = %q, want upstream commit %q", stagedBranchHead, upstreamCommit)
	}
	if !hasDeliverable {
		t.Fatalf("expected deliverable.txt from upstream commit to be present in staged worktree")
	}
	if recordedBase != upstreamCommit {
		t.Fatalf("recorded BaseSHAFile = %q, want %q", recordedBase, upstreamCommit)
	}
	if recordedItemBase != itemBaseSHA {
		t.Fatalf("recorded ItemBaseSHAFile = %q, want %q", recordedItemBase, itemBaseSHA)
	}
}

func TestNodeInputPathsResolvesMultiHopNodeReusedChain(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	wf := &Workflow{
		Name:    "audible-deliver",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "1_implement_and_render", Kind: "agent", Seat: "build", Access: "write", Outputs: map[string]string{"render_manifest": "json"}},
			{ID: "4_mechanical_gate", Kind: "agent", Seat: "review", Access: "read_only", Inputs: map[string]string{"render_manifest": "json"}},
		},
		Edges: []WorkflowEdge{
			{From: "1_implement_and_render", FromOutput: "render_manifest", To: "4_mechanical_gate", ToInput: "render_manifest"},
		},
	}

	manifestPath := "/tmp/render-manifest.json"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'1_implement_and_render','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'1_implement_and_render','run-item-a-a1-n1','render_manifest','json','sha-rm',?)`, manifestPath); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES('item-a',2,'1_implement_and_render',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES('item-a',5,'1_implement_and_render',2)`)
		return err
	})

	paths, err := l.nodeInputPaths(context.Background(), Decision{
		ItemID:    "item-a",
		Attempt:   5,
		Workflow:  wf,
		NodeIndex: 1,
	})
	if err != nil {
		t.Fatalf("nodeInputPaths across multi-hop node_reused failed: %v", err)
	}
	got := paths["render_manifest"]
	if len(got) != 1 || got[0].Producer != "1_implement_and_render" || got[0].Path != manifestPath {
		t.Fatalf("got paths = %+v, want single input from 1_implement_and_render at %q", got, manifestPath)
	}
}

func TestRetryFromNodeRoutesCommandStageAndUsesMergeBaseItemBase(t *testing.T) {
	f, l, steps := judgeRouteFixture(t, "pass")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), `{"check":{"argv":["true"]}}`)
	wf := `{"name":"eval-cmd","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","outputs":{"manifest":"json"}},{"id":"gate","kind":"command","command_ref":"check","access":"read_only","inputs":{"manifest":"json"}}],"edges":[{"from_node":"work","from_output":"manifest","to_node":"gate","to_input":"manifest"}],"exit":{"requires_nodes":["work","gate"]}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-cmd@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval cmd workflow")

	itemBaseSHA := runGit(t, f.root, "rev-parse", "HEAD")

	// Create an upstream write commit on the lane branch ahead of itemBaseSHA.
	laneWT := filepath.Join(l.cfg.LaneRoot, "lane-1", WorktreeDir)
	laneBranch := LaneBranch(l.cfg.LaneRoot, "lane-1")
	runGit(t, laneWT, "checkout", "--force", "-B", laneBranch, itemBaseSHA)
	writeForkFile(t, filepath.Join(laneWT, "deliverable.txt"), "upstream work\n")
	runGit(t, laneWT, "add", "deliverable.txt")
	runGit(t, laneWT, "commit", "-qm", "upstream write deliverable")
	upstreamCommit := runGit(t, laneWT, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-item-a-a1-n1", upstreamCommit)

	// Advance trunk past itemBaseSHA so trunk is not an ancestor of upstreamCommit.
	writeForkFile(t, filepath.Join(f.root, "trunk-advance.txt"), "newer trunk\n")
	runGit(t, f.root, "add", "trunk-advance.txt")
	runGit(t, f.root, "commit", "-qm", "advance trunk")

	now := time.Date(2026, 12, 30, 19, 10, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='eval-cmd@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'work','run-item-a-a1-n1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'gate','run-item-a-a1-n2','failed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'work','run-item-a-a1-n1','manifest','json','sha-m','/tmp/m.json')`); err != nil {
			return err
		}
		rec := run.Record{
			RunID:      "run-item-a-a1-n2",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "command",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
		}
		return applyTerminal(tx, rec)
	})

	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath, Root: f.root, ItemID: "item-a", RunID: "run-item-a-a1-n2",
			By: "operator", Why: "resume at command gate", At: now.Add(time.Second), FromNode: "gate",
		})
		return err
	}); err != nil {
		t.Fatalf("AuthorizeRetry --from-node failed: %v", err)
	}

	d := decisionFor(t, l, "item-a").decision
	if d.RunRequest == nil || d.RunRequest.Backend != "command" {
		t.Fatalf("RunRequest.Backend = %v, want \"command\"", d.RunRequest)
	}
	if d.NodeIndex != 1 {
		t.Fatalf("NodeIndex = %d, want 1", d.NodeIndex)
	}

	var recordedBase, recordedItemBase string
	l.cfg.Steps = captureGateStageSteps{
		judgeRouteSteps: steps,
		onGateRun: func(req run.Request) {
			if raw, err := os.ReadFile(filepath.Join(RunDir(f.root, req.RunID), BaseSHAFile)); err == nil {
				recordedBase = strings.TrimSpace(string(raw))
			}
			if raw, err := os.ReadFile(filepath.Join(RunDir(f.root, req.RunID), ItemBaseSHAFile)); err == nil {
				recordedItemBase = strings.TrimSpace(string(raw))
			}
		},
	}

	graphPass(t, l, &LoopResult{})

	if recordedBase != upstreamCommit {
		t.Fatalf("recorded BaseSHAFile = %q, want %q", recordedBase, upstreamCommit)
	}
	if recordedItemBase != itemBaseSHA {
		t.Fatalf("recorded ItemBaseSHAFile = %q, want merge-base %q (not advanced trunk)", recordedItemBase, itemBaseSHA)
	}
}
