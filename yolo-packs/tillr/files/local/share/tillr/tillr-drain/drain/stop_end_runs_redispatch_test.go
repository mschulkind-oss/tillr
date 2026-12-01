package drain_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestStopEndRunsReleasesLaneAndNextLoopDispatchesItemAgain(t *testing.T) {
	s := startRoll(t, 1, "")
	s.inFlight(t, 1)

	db, err := store.OpenRead(context.Background(), s.f.store)
	if err != nil {
		t.Fatal(err)
	}
	var heldLane, heldRun string
	err = db.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased' LIMIT 1`).Scan(&heldLane, &heldRun)
	})
	db.Close()
	if err != nil || heldLane == "" || heldRun == "" {
		t.Fatalf("expected leased lane while worker is in flight, got lane=%q run=%q err=%v", heldLane, heldRun, err)
	}

	if out, err := exec.Command(s.exe, "stop", "--root", s.f.root, "--store", s.f.store, "--end-runs").CombinedOutput(); err != nil {
		t.Fatalf("stop --end-runs: %v\n%s\n%s", err, out, s.output(t))
	}
	_ = s.cmd.Wait()

	db, err = store.OpenRead(context.Background(), s.f.store)
	if err != nil {
		t.Fatal(err)
	}
	var leasedCount int
	var laneState, laneRun string
	var orphaned int
	err = db.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE state = 'leased'`).Scan(&leasedCount); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT state, COALESCE(run_id, '') FROM lanes WHERE lane_id = ?`, heldLane).Scan(&laneState, &laneRun); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.orphaned' AND object_id = ?`, heldRun).Scan(&orphaned)
	})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if leasedCount != 0 || laneState != "idle" || laneRun != "" {
		t.Fatalf("lane %s remained leased after stop --end-runs: leasedCount=%d state=%q run=%q", heldLane, leasedCount, laneState, laneRun)
	}
	if orphaned != 1 {
		t.Fatalf("drain.orphaned events for %s = %d, want 1", heldRun, orphaned)
	}

	policy := filepath.Join(scratch(t, "restart-policy"), "policy.json")
	raw, err := json.Marshal(s.f.policy)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, policy, string(raw))

	nextLoop := exec.Command(
		s.exe, "loop", "--exit-when-drained",
		"--root", s.f.root,
		"--store", s.f.store,
		"--lane-root", s.f.laneRoot,
		"--lanes", "1",
		"--policy", policy,
		"--run-bin", sibling(t, "run"),
		"--item-bin", sibling(t, "item"),
		"--brief-template", filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		"--gate", always(t, "gate", 0),
		"--land", always(t, "land", 0),
		"--verdict", always(t, "verdict", 0),
		"--fallback-poll", "100ms",
	)
	if out, err := nextLoop.CombinedOutput(); err != nil {
		t.Fatalf("next loop: %v\n%s", err, out)
	}

	db, err = store.OpenRead(context.Background(), s.f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var runCount int
	err = db.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM runs WHERE item_id = 'item_041'`).Scan(&runCount)
	})
	if err != nil {
		t.Fatal(err)
	}
	if runCount < 2 {
		t.Fatalf("item_041 was not dispatched again after restart: runs=%d", runCount)
	}
}
