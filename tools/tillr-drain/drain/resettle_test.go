package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReSettleNodeIndexesMissingArtifactsAndClearsFault(t *testing.T) {
	f, l, _ := judgeRouteFixture(t, "pass")
	wf := `{"name":"eval-outputs","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"],"outputs":{"audio_verdict":"json"}},{"id":"gate","kind":"agent","seat":"review","access":"read_only","inputs":{"audio_verdict":"json"}}],"edges":[{"from_node":"work","to_node":"evaluate"},{"from_node":"evaluate","from_output":"audio_verdict","to_node":"gate","to_input":"audio_verdict"}],"exit":{"requires_nodes":["work","evaluate","gate"],"evaluator_slot":"evaluate"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-outputs@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval outputs workflow")

	runID := "run-item-a-a1-n2"
	now := time.Date(2026, 12, 30, 19, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='eval-outputs@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'evaluate',?,'passed')`, runID); err != nil {
			return err
		}
		return l.recordItemFaultTx(tx, ItemFault{
			ItemID: "item-a",
			Reason: ReasonStageFailed,
			RunID:  "run-item-a-a1-n3",
			Detail: "stage node inputs: node-input-missing: gate.audio_verdict from evaluate.audio_verdict: sql: no rows in result set",
		})
	})

	// Refuses cleanly when output file is missing on disk.
	_, err := ReSettleNode(context.Background(), ReSettleRequest{
		StorePath: f.storePath, Root: f.root, RunID: runID, By: "operator", Why: "recover", At: now,
	})
	if err == nil || !strings.Contains(err.Error(), "node-output-missing") {
		t.Fatalf("expected node-output-missing refusal, got %v", err)
	}

	// Write the accepted output file to $TILLR_OUTPUTS_DIR.
	outDir := nodeOutputsDir(f.root, runID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "audio_verdict"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ReSettleNode(context.Background(), ReSettleRequest{
		StorePath: f.storePath, Root: f.root, RunID: runID, By: "operator", Why: "recover missing evaluator artifact", At: now,
	})
	if err != nil {
		t.Fatalf("ReSettleNode failed: %v", err)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].Name != "audio_verdict" || !res.ClearedFault || res.AlreadySynced {
		t.Fatalf("unexpected ReSettleResult: %+v", res)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_artifacts WHERE item_id='item-a' AND attempt=1 AND node_id='evaluate' AND name='audio_verdict'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("node_artifacts count = %d, want 1", count)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("expected stage-failed fault cleared, still present: %+v", faults["item-a"])
		}
		return nil
	})

	// Second call is idempotent.
	res2, err := ReSettleNode(context.Background(), ReSettleRequest{
		StorePath: f.storePath, Root: f.root, RunID: runID, By: "operator", Why: "repeat", At: now,
	})
	if err != nil {
		t.Fatalf("idempotent ReSettleNode failed: %v", err)
	}
	if !res2.AlreadySynced || res2.ClearedFault {
		t.Fatalf("expected AlreadySynced=true on repeat, got %+v", res2)
	}
}

func TestReSettleReplacesSupersededArtifactOnResumedRun(t *testing.T) {
	f, _, _ := judgeRouteFixture(t, "pass")
	wf := `{"name":"eval-outputs","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","outputs":{"render_manifest":"json"}},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"]}],"edges":[{"from_node":"work","to_node":"evaluate"}],"exit":{"requires_nodes":["work","evaluate"],"evaluator_slot":"evaluate"}}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/eval-outputs@v1.json"), wf)
	runGit(t, f.root, "add", "config/tillr")
	runGit(t, f.root, "commit", "-qm", "eval outputs workflow")

	oldRunID := "run-item-a-a1-n1"
	resumedRunID := "run-item-a-a1-r1-n1"
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='eval-outputs@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'work',?,'passed')`, resumedRunID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',1,'work',?,'render_manifest','json','oldsha','old/render_manifest')`, oldRunID)
		return err
	})

	outDir := nodeOutputsDir(f.root, resumedRunID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "render_manifest"), []byte(`{"version":2}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ReSettleNode(context.Background(), ReSettleRequest{
		StorePath: f.storePath, Root: f.root, RunID: resumedRunID, By: "operator", Why: "recover resumed artifact", At: now,
	})
	if err != nil {
		t.Fatalf("ReSettleNode failed on resumed run: %v", err)
	}
	if len(res.Artifacts) != 1 || res.AlreadySynced {
		t.Fatalf("unexpected ReSettleResult: %+v", res)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var runID, loc string
		if err := r.QueryRow(`SELECT run_id, location FROM node_artifacts WHERE item_id='item-a' AND attempt=1 AND node_id='work' AND name='render_manifest'`).Scan(&runID, &loc); err != nil {
			return err
		}
		if runID != resumedRunID || loc != filepath.Join(outDir, "render_manifest") {
			t.Fatalf("got (%q, %q), want (%q, %q)", runID, loc, resumedRunID, filepath.Join(outDir, "render_manifest"))
		}
		var evCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a' AND json_extract(payload,'$.run_id')=?`, nodeOutputAcceptedKind, resumedRunID).Scan(&evCount); err != nil {
			return err
		}
		if evCount != 1 {
			t.Fatalf("nodeOutputAccepted event count = %d, want 1", evCount)
		}
		return nil
	})
}
