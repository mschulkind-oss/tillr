package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// stopClock is the injected "now" every test here judges heartbeats against.
var stopClock = time.UnixMilli(1_900_000_000_000).UTC()

func insertSession(t *testing.T, f refusalLoopFixture, id string, owner LoopOwner, nextPassAt time.Time) {
	t.Helper()
	raw, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES (?, ?, ?, ?, ?)`,
			id, nextPassAt.Add(-time.Minute).UnixMilli(), nextPassAt.Add(-time.Second).UnixMilli(), nextPassAt.UnixMilli(), string(raw))
		return err
	})
}

func stopFlag(t *testing.T, f refusalLoopFixture, id string) int64 {
	t.Helper()
	var flag sql.NullInt64
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT stop_requested FROM drain_sessions WHERE session_id = ?`, id).Scan(&flag)
	})
	return flag.Int64
}

func foreignOwner(t *testing.T) LoopOwner {
	t.Helper()
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	other := *here
	other.Domain, other.PID = here.Domain+"-previous-jail", 12345
	return other
}

// localLoop is a live process in this domain standing in for a running loop.
func localLoop(t *testing.T) (LoopOwner, <-chan error) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	start, err := processStart(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	owner := *here
	owner.PID, owner.Start = cmd.Process.Pid, start
	return owner, exited
}

func claimRun(t *testing.T, f refusalLoopFixture, l *Loop) string {
	t.Helper()
	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	return p.decision.RunRequest.RunID
}

func orphanedRuns(t *testing.T, f refusalLoopFixture) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		for _, w := range works {
			if w.Orphaned && w.Decision.RunRequest != nil {
				out[w.Decision.RunRequest.RunID] = true
			}
		}
		return err
	})
	return out
}

// A loop killed uncleanly in an earlier jail (another PID namespace) leaves an open
// session whose heartbeat has stopped. Stop leaves it alone, says so, and still
// stops the live local loop: a jail relaunch must not disable `tillr drain stop`.
func TestStopLeavesAStaleForeignSessionAndStopsTheLocalLoop(t *testing.T) {
	for _, end := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop", true: "end-runs"}[end], func(t *testing.T) {
			f, _ := passFixture(t, "item-a")
			insertSession(t, f, "dead-loop", foreignOwner(t), stopClock.Add(-time.Hour))
			owner, exited := localLoop(t)
			insertSession(t, f, "live-loop", owner, stopClock.Add(time.Second))
			report, err := Stop(context.Background(), StopConfig{Store: f.storePath, EndRuns: end, Now: func() time.Time { return stopClock }})
			if err != nil {
				t.Fatalf("stop refused: %v", err)
			}
			select {
			case <-exited:
			case <-time.After(hangGuard):
				t.Fatal("the live local loop was not signaled")
			}
			if stopFlag(t, f, "live-loop") == 0 {
				t.Fatal("the live local loop was not asked to stop")
			}
			if stopFlag(t, f, "dead-loop") != 0 {
				t.Fatal("a dead foreign session was flagged")
			}
			if !strings.Contains(strings.Join(report.Skipped, "\n"), "dead-loop") {
				t.Fatalf("the stale session was not reported: %q", report.Skipped)
			}
		})
	}
}

// A foreign session whose heartbeat is current is a live loop this domain cannot
// see or signal. The guard stays: it is not flagged and the stop says it failed.
// The local work is still done: --end-runs ends this domain's runs.
func TestStopNeverFlagsALiveForeignLoopButStillEndsLocalRuns(t *testing.T) {
	for _, end := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop", true: "end-runs"}[end], func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			id := claimRun(t, f, l)
			insertSession(t, f, "other-jail", foreignOwner(t), stopClock)
			_, err := Stop(context.Background(), StopConfig{Store: f.storePath, EndRuns: end, Now: func() time.Time { return stopClock }})
			if err == nil || !strings.Contains(err.Error(), "other-jail") {
				t.Fatalf("a live foreign loop was not reported as unstopped: %v", err)
			}
			if stopFlag(t, f, "other-jail") != 0 {
				t.Fatal("a live foreign loop was flagged")
			}
			if got := orphanedRuns(t, f)[id]; got != end {
				t.Fatalf("local run ended=%v, want %v", got, end)
			}
		})
	}
}

// One run owned by another domain does not stop EndRuns from ending the rest; it
// is reported and left exactly as it was.
func TestEndRunsEndsWhatItCanAndReportsAForeignRun(t *testing.T) {
	f, l := passFixture(t, "item-a")
	local := claimRun(t, f, l)
	foreignRun := "run-item-b-a1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		work := *works["item-a"]
		req := *work.Decision.RunRequest
		req.RunID, req.ItemID = foreignRun, "item-b"
		work.Decision.ItemID, work.Decision.LaneID, work.Decision.RunRequest = "item-b", "lane-2", &req
		owner := foreignOwner(t)
		work.Owner = &owner
		return appendEffect(tx, dispatchStartedKind, foreignRun, work, l.cfg.Now())
	})
	skipped, err := EndRuns(context.Background(), f.storePath)
	if err != nil {
		t.Fatalf("one foreign run refused the whole call: %v", err)
	}
	ended := orphanedRuns(t, f)
	if !ended[local] || ended[foreignRun] {
		t.Fatalf("ended %v, want only %s", ended, local)
	}
	if !strings.Contains(strings.Join(skipped, "\n"), foreignRun) {
		t.Fatalf("the foreign run was not reported: %q", skipped)
	}
}

// A running run from a dead prior process domain on a closed (terminal) item must be
// reclaimed by endRuns (recording a lease-reclaimed run end, marking drain.orphaned,
// and releasing its lane lease) instead of being rejected with "its loop process domain
// is not this one" and spinning every pass.
func TestEndRunsReclaimsDeadPriorDomainTerminalRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rebooted bool
	}{
		{name: "same_boot_relaunched_container", rebooted: false},
		{name: "different_boot_rebooted_host", rebooted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			p := mustPlan(t, l)[0]
			runID := p.decision.RunRequest.RunID
			laneID := p.decision.LaneID
			owner := relaunchedJailClaim(t, f, l, p)
			if tc.rebooted {
				owner.Domain = "dead-boot-0000:pid:[1]"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					works, err := readPending(tx.Reader())
					if err != nil {
						return err
					}
					w := *works["item-a"]
					w.Owner = &owner
					return appendEffect(tx, dispatchStartedKind, runID, w, l.cfg.Now())
				})
			} else {
				recordSession(t, f, owner, true)
				runStreams(t, f, runID)
			}

			// Mark the run as running in runs and close the item so endRuns targets it as a
			// terminal-item run.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, 'item-a', ?, 'codex', 'running', ?, 0)`,
					runID, laneID, l.cfg.Now().UnixMilli()); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
				return err
			})

			var skipped []string
			var err error
			if tc.rebooted {
				skipped, err = endRuns(context.Background(), f.storePath, map[string]bool{"item-a": true})
			} else {
				skipped, err = endRunsWithLocator(context.Background(), f.storePath, map[string]bool{"item-a": true}, streamSteps{&recordingSteps{}, f.root}.runOutputFiles)
			}
			if err != nil {
				t.Fatalf("endRuns failed: %v", err)
			}
			if len(skipped) != 0 {
				t.Fatalf("endRuns skipped dead prior-domain terminal run: %q", skipped)
			}
			if !orphanedRuns(t, f)[runID] {
				t.Fatalf("dead prior-domain run %s was not marked orphaned", runID)
			}
			if holder := laneHolder(t, f, laneID); holder != "" {
				t.Fatalf("lane %s still leased to %s after endRuns reclaim", laneID, holder)
			}
			var runState, endCause string
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return tx.QueryRow(`SELECT state, COALESCE(end_cause, '') FROM runs WHERE run_id = ?`, runID).Scan(&runState, &endCause)
			})
			if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
				t.Fatalf("runs row = (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
			}

			// Second call must be a clean no-op (no spin, no skipped warning).
			var skipped2 []string
			if tc.rebooted {
				skipped2, err = endRuns(context.Background(), f.storePath, map[string]bool{"item-a": true})
			} else {
				skipped2, err = endRunsWithLocator(context.Background(), f.storePath, map[string]bool{"item-a": true}, streamSteps{&recordingSteps{}, f.root}.runOutputFiles)
			}
			if err != nil {
				t.Fatalf("second endRuns failed: %v", err)
			}
			if len(skipped2) != 0 {
				t.Fatalf("second endRuns unexpectedly skipped: %q", skipped2)
			}
		})
	}
}

// A dead prior-domain running row whose lane lease was already released must still be
// reaped to timed-out/lease-reclaimed on the next loop pass, freeing capacity for dispatch.
func TestDeadPriorDomainRunningRowWithoutLeaseReapedAndDispatchesNextItem(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	p := mustPlan(t, l)[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	owner := relaunchedJailClaim(t, f, l, p)
	recordSession(t, f, owner, true)
	runStreams(t, f, runID)

	// Simulate a phantom running row left in runs while the lane itself is already idle.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, ?, ?, 'codex', 'running', ?, 0)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state = 'idle', run_id = NULL, leased_until = NULL WHERE lane_id = ?`, laneID)
		return err
	})

	next := f.loop(t, streamSteps{&recordingSteps{}, f.root}, &itemContentStager{})
	plans := mustPlan(t, next)
	var dispatched bool
	for _, pl := range plans {
		if pl.decision.Action == ActionDispatch {
			dispatched = true
			break
		}
	}
	if !dispatched {
		t.Fatalf("expected a queued item to be dispatched after reaping dead prior-domain running row, got plans: %+v", plans)
	}
	var runState, endCause string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT state, COALESCE(end_cause, '') FROM runs WHERE run_id = ?`, runID).Scan(&runState, &endCause)
	})
	if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
		t.Fatalf("dead prior-domain runs row = (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
	}
}

// A same-boot container relaunch after an unclean exit can leave a drain_sessions row
// with ended_at IS NULL, a stale heartbeat past SessionGrace, and no .present file.
// endRuns must still reclaim a closed item's dead-domain run instead of spinning with
// "its loop process domain is not this one".
func TestEndRunsReclaimsStaleForeignSessionWithoutPresenceFile(t *testing.T) {
	f, l := passFixture(t, "item-a")
	p := mustPlan(t, l)[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	owner := relaunchedJailClaim(t, f, l, p)
	// Insert an un-ended foreign session whose heartbeat expired well before now,
	// with no .present file on disk.
	insertSession(t, f, "stale-relaunch-session", owner, time.Now().UTC().Add(-time.Hour))
	runStreams(t, f, runID)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, 'item-a', ?, 'codex', 'running', ?, 0)`,
			runID, laneID, l.cfg.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	})

	locate := streamSteps{&recordingSteps{}, f.root}.runOutputFiles
	skipped, err := endRunsWithLocator(context.Background(), f.storePath, map[string]bool{"item-a": true}, locate)
	if err != nil {
		t.Fatalf("endRunsWithLocator failed: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("endRunsWithLocator skipped stale foreign-session terminal run: %q", skipped)
	}
	if !orphanedRuns(t, f)[runID] {
		t.Fatalf("stale foreign-session run %s was not marked orphaned", runID)
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %s after stale-session reclaim", laneID, holder)
	}

	// Second call must be a clean no-op with no skip lines.
	skipped2, err := endRunsWithLocator(context.Background(), f.storePath, map[string]bool{"item-a": true}, locate)
	if err != nil {
		t.Fatalf("second endRunsWithLocator failed: %v", err)
	}
	if len(skipped2) != 0 {
		t.Fatalf("second endRunsWithLocator unexpectedly skipped: %q", skipped2)
	}
}

// Once a foreign-domain run on a terminal item is already orphaned with no running row
// in runs and no active lane lease, endRuns must treat it as settled and never spin
// reporting "its loop process domain is not this one".
func TestEndRunsSkipsAlreadyOrphanedSettledForeignRunWithoutSpinning(t *testing.T) {
	f, l := passFixture(t, "item-a")
	p := mustPlan(t, l)[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID
	_ = relaunchedJailClaim(t, f, l, p)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, loopOrphanedKind, runID, struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lanes SET state = 'idle', run_id = NULL, leased_until = NULL WHERE lane_id = ?`, laneID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	})

	skipped, err := endRunsWithLocator(context.Background(), f.storePath, map[string]bool{"item-a": true}, nil)
	if err != nil {
		t.Fatalf("endRunsWithLocator failed: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("already-orphaned settled foreign run was reported as skipped: %q", skipped)
	}
}
