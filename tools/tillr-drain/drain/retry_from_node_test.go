package drain

import (
	"context"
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
