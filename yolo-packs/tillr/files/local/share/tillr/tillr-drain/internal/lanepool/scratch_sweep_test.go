package lanepool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCollectLaneRootsIncludesLanesItemsAndExtra(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	extra := filepath.Join(root, "custom-lanes")

	got := CollectLaneRoots(root, extra)
	want := []string{
		filepath.Join(root, ".tillr", "lanes"),
		filepath.Join(root, ".tillr", "items"),
		extra,
	}
	if len(got) != len(want) {
		t.Fatalf("CollectLaneRoots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("CollectLaneRoots[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	// Passing .tillr/items as extra deduplicates cleanly.
	dedup := CollectLaneRoots(root, filepath.Join(root, ".tillr", "items"))
	if len(dedup) != 2 {
		t.Fatalf("deduplicated CollectLaneRoots = %v, want 2 roots", dedup)
	}
}

func TestSweepLaneScratchForStoreAcrossLanesAndItems(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`,
			`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-a', 'item-a', 'in-queue', 1), ('item-b', 'item-b', 'in-queue', 1)`,
			`UPDATE items SET state = 'landed' WHERE item_id = 'item-b'`,
			`INSERT INTO lanes (lane_id, state, retention_state, run_id) VALUES ('item-a', 'leased', 'leased', 'run-leased')`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-running', 'item-a', 'item-a', 'test', '` + run.StateRunning + `', 1, 0)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-done-1', 'item-a', 'item-a', 'test', '` + run.StateExited + `', 1, 100)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-done-2', 'item-a', 'item-a', 'test', '` + run.StateExited + `', 1, 200)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-done-3', 'item-a', 'item-a', 'test', '` + run.StateExited + `', 1, 300)`,
			`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES ('run-ro-active', 'g1', 'item-a', 'item-a', 0)`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	makeDir := func(rel string, payloadLen int, mt time.Time, extraFile, extraBody string) string {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		if payloadLen > 0 {
			if err := os.WriteFile(filepath.Join(full, "data.bin"), make([]byte, payloadLen), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if extraFile != "" {
			if err := os.WriteFile(filepath.Join(full, extraFile), []byte(extraBody), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(full, mt, mt); err != nil {
			t.Fatal(err)
		}
		return full
	}

	// Protected scratch dirs across .tillr/lanes/ and .tillr/items/.
	leasedScratch := makeDir(".tillr/lanes/item-a/scratch/run-leased", 1024, now.Add(-10*time.Hour), "", "")
	runningScratch := makeDir(".tillr/items/item-a/scratch/run-running", 1024, now.Add(-10*time.Hour), "", "")
	roScratch := makeDir(".tillr/items/item-a/scratch/run-ro-active", 1024, now.Add(-10*time.Hour), "", "")
	memActiveScratch := makeDir(".tillr/lanes/lane-0/scratch/run-mem-active", 1024, now.Add(-10*time.Hour), "", "")
	liveProcScratch := makeDir(".tillr/items/item-b/scratch/run-live-proc", 1024, now.Add(-10*time.Hour), "", "")

	// Completed scratch dirs under .tillr/lanes/lane-0 (3 runs, cap=1 -> oldest 2 swept).
	poolOld1 := makeDir(".tillr/lanes/lane-0/scratch/run-pool-1", 512, now.Add(-5*time.Hour), "eval.output", "PASS\n")
	poolOld2 := makeDir(".tillr/lanes/lane-0/durable/run-pool-2", 512, now.Add(-4*time.Hour), "", "")
	poolNewest := makeDir(".tillr/lanes/lane-0/scratch/run-pool-3", 512, now.Add(-1*time.Hour), "", "")

	// Completed scratch dirs under .tillr/items/item-a (3 runs including a node scratch, cap=1 -> oldest 2 swept).
	itemOld1 := makeDir(".tillr/items/item-a/scratch/run-done-1", 512, now.Add(-6*time.Hour), "landing-offer.json", `{"ok":true}`)
	itemOld2 := makeDir(".tillr/items/item-a/nodes/build/scratch/run-done-2", 512, now.Add(-3*time.Hour), "", "")
	itemNewest := makeDir(".tillr/items/item-a/scratch/run-done-3", 512, now.Add(-30*time.Minute), "", "")
	proofScratch := makeDir(".tillr/items/item-a/scratch/run-proof", 512, now.Add(-12*time.Hour), "proof.json", `{"passed":true}`)
	proofPath := filepath.Join(proofScratch, "proof.json")
	s, err = store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs)
			VALUES('run-proof','item-a','item-a','test','finished',1,2,?)`,
			`[{"kind":"proof","ref":`+strconv.Quote(proofPath)+`}]`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Simulate a transient removal failure on poolOld2 via RemoveEndedDirHook.
	prevHook := RemoveEndedDirHook
	RemoveEndedDirHook = func(path string) error {
		if path == poolOld2 {
			return errors.New("busy directory")
		}
		return os.RemoveAll(path)
	}
	t.Cleanup(func() { RemoveEndedDirHook = prevHook })

	rep, err := SweepLaneScratchForStore(ctx, storePath, ScratchSweepOptions{
		Root:              root,
		ActiveRuns:        map[string]bool{"run-mem-active": true},
		MaxRunsPerLane:    1,
		MaxRunsPerLaneSet: true,
		MaxTotalBytes:     4096,
		MaxTotalBytesSet:  true,
		Now:               now,
		HasLiveProcess: func(path string) bool {
			return path == liveProcScratch
		},
	})
	if err != nil {
		t.Fatalf("SweepLaneScratchForStore: %v", err)
	}

	if len(rep.Pruned) != 1 {
		t.Fatalf("Pruned = %+v, want only poolOld1; live item-a scratch must stay untouched", rep.Pruned)
	}
	if len(rep.Errors) != 1 {
		t.Fatalf("Errors = %v, want 1 error for poolOld2", rep.Errors)
	}

	for _, gone := range []string{poolOld1} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be swept, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{
		leasedScratch, runningScratch, roScratch, memActiveScratch, liveProcScratch,
		poolNewest, itemOld1, itemOld2, itemNewest, poolOld2, proofScratch,
	} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to remain: %v", kept, err)
		}
	}

	// Verify drain-reader files were preserved before deletion.
	if _, err := os.Stat(filepath.Join(root, ".tillr", "loop", "run-pool-1", "eval.output")); err != nil {
		t.Errorf("expected eval.output preserved for run-pool-1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(itemOld1, "landing-offer.json")); err != nil {
		t.Errorf("live item-a landing-offer.json changed: %v", err)
	}
}
