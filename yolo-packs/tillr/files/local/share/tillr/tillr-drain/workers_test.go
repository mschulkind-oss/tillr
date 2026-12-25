package main_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkersFaceListsFixtureRunWhoseProcessHasGoneAndLiveWorker(t *testing.T) {
	dir := scratch(t, "workers-cli")
	storePath := filepath.Join(dir, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seed := func(tx *store.Tx, laneID, itemID, runID string) error {
		raw, err := json.Marshal(map[string]any{
			"decision": map[string]any{
				"item_id": itemID,
				"lane_id": laneID,
				"run_request": map[string]any{
					"run_id":  runID,
					"item_id": itemID,
					"lane_id": laneID,
					"backend": "fixture",
				},
			},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       "drain.started",
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    raw,
			At:         now,
		}); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO lanes(lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES(?, 'leased', 'leased', 0, ?, NULL)`, laneID, runID)
		return err
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := seed(tx, "lane-1", "item-gone", "run-gone"); err != nil {
			return err
		}
		if err := seed(tx, "lane-2", "item-live", "run-live"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-judge', 'leased', 'run-parent-judge', NULL)`); err != nil {
			return err
		}
		// run-gone records a positive PID that is no longer live, so it is dead; run-live
		// has no recorded PID and is alive through /proc.
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
			('run-gone', 'item-gone', 'lane-1', 'fixture', 'running', 1, 0, 999999999, NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	identity, err := presence.StoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "60")
	child.Env = append(os.Environ(), "TILLR_RUN_ID=run-live", "TILLR_LOOP_STORE="+identity)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.Process != nil {
			_ = child.Process.Kill()
		}
		_ = child.Wait()
	})

	// A just-started child is not necessarily discoverable on the first /proc read.
	procDir := filepath.Join("/proc", strconv.Itoa(child.Process.Pid))
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := presence.RunProcessEnvironment(procDir, uint32(os.Geteuid()))
		markers := strings.Split(string(raw), "\x00")
		if err == nil && slices.Contains(markers, "TILLR_RUN_ID=run-live") && slices.Contains(markers, "TILLR_LOOP_STORE="+identity) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture child %d did not expose its run and store markers: %v", child.Process.Pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// JSON output via --root (default store resolution) while no loop is running.
	code, out := invoke(t, "workers", "--root", dir, "--json")
	if code != 0 {
		t.Fatalf("workers --json exited %d: %s", code, out)
	}
	var got []drain.Worker
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decoding workers JSON: %v\n%s", err, out)
	}
	if len(got) != 2 {
		t.Fatalf("workers = %+v, want 2 rows", got)
	}
	if got[0] != (drain.Worker{Lane: "lane-1", Item: "item-gone", Run: "run-gone", PID: 0, Alive: false}) {
		t.Errorf("got[0] = %+v, want lane-1 dead", got[0])
	}
	if got[1] != (drain.Worker{Lane: "lane-2", Item: "item-live", Run: "run-live", PID: child.Process.Pid, Alive: true}) {
		t.Errorf("got[1] = %+v, want lane-2 live pid %d", got[1], child.Process.Pid)
	}

	// Plain text output via --store.
	code, out = invoke(t, "workers", "--store", storePath)
	if code != 0 {
		t.Fatalf("workers exited %d: %s", code, out)
	}
	wantText := "lane-1\titem-gone\trun-gone\t-\tdead\n" +
		"lane-2\titem-live\trun-live\t" + strconv.Itoa(child.Process.Pid) + "\talive\n"
	if string(out) != wantText {
		t.Fatalf("workers text =\n%q\nwant:\n%q", string(out), wantText)
	}

	// Reclaim refuses a live worker, then safely retires the dead leased run.
	code, out = invoke(t, "workers", "reclaim", "--store", storePath, "run-live")
	if code == 0 || !strings.Contains(string(out), "still live") {
		t.Fatalf("live reclaim = code %d output %q, want refusal", code, out)
	}
	code, out = invoke(t, "workers", "reclaim", "--store", storePath, "run-gone")
	if code != 0 || !strings.Contains(string(out), "reclaimed run-gone") {
		t.Fatalf("dead reclaim = code %d output %q", code, out)
	}
	s, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	var state, laneState string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM runs WHERE run_id='run-gone'`).Scan(&state); err != nil {
			return err
		}
		return r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if state != "timed-out" || laneState != "idle" {
		t.Fatalf("reclaimed state = run %q lane %q, want timed-out/idle", state, laneState)
	}

	// Help surface.
	code, out = invoke(t, "workers", "--help")
	if code != 0 {
		t.Fatalf("workers --help exited %d: %s", code, out)
	}
	if !strings.Contains(string(out), "Usage of tillr-drain workers") {
		t.Errorf("workers --help missing usage: %s", out)
	}
}
