package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestOrphanReapTransitionsNoPIDOrphanedRunningRowOutOfRunning verifies TILLR-115 c4:
// an orphaned run still marked state='running' with no runner_pid (and no live process
// or active loop worker) is transitioned cleanly out of running on reap, releasing its
// lane lease and interrupting its node_runs so the item is not wedged in run-live.
func TestOrphanReapTransitionsNoPIDOrphanedRunningRowOutOfRunning(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}

	// Seed a state='running' row with NULL runner_pid/runner_start (missed by
	// procguard's DeadPIDRun query) plus drain.orphaned and a running node_runs row.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome)
			 VALUES(?, 1, 'build', ?, 'running')
			 ON CONFLICT(run_id) DO UPDATE SET outcome = 'running'`,
			p.decision.ItemID, runID,
		); err != nil {
			return err
		}
		return appendEffect(tx, loopOrphanedKind, runID, struct{}{}, l.cfg.Now())
	})

	reaped, err := l.reapDeadAndExpired(ctx, l.cfg.Now().Add(time.Second), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatalf("expected reapDeadAndExpired to reap no-PID orphaned run %s", runID)
	}

	var runState, endCause, machineState, nodeOutcome string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(
			`SELECT state, COALESCE(end_cause,''), COALESCE(machine_state,'') FROM runs WHERE run_id = ?`,
			runID,
		).Scan(&runState, &endCause, &machineState); err != nil {
			return err
		}
		return r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id = ?`, runID).Scan(&nodeOutcome)
	})
	if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
		t.Fatalf("runs row = (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
	}
	if machineState != "interrupted" {
		t.Fatalf("runs.machine_state = %q, want %q", machineState, "interrupted")
	}
	if nodeOutcome != "interrupted" {
		t.Fatalf("node_runs.outcome = %q, want %q", nodeOutcome, "interrupted")
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %q after orphan reap", laneID, holder)
	}
}

// TestOrphanReapLeavesLivePIDAndActiveWorkerUntouched ensures orphan reaping never
// transitions a genuinely live worker PID or an in-memory active loop worker.
func TestOrphanReapLeavesLivePIDAndActiveWorkerUntouched(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-live", "item-active")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	selfPID := os.Getpid()
	selfStart, err := run.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}
	l.mu.Lock()
	if l.active == nil {
		l.active = map[string]bool{}
	}
	l.active["run-active-mem"] = true
	l.mu.Unlock()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
			 VALUES('run-live-pid', 'item-live', 'lane-1', 'codex', 'running', ?, 0, ?, ?)`,
			l.cfg.Now().UnixMilli(), selfPID, selfStart,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
			 VALUES('run-active-mem', 'item-active', 'lane-2', 'codex', 'running', ?, 0)`,
			l.cfg.Now().UnixMilli(),
		)
		return err
	})

	reaped, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if reaped {
		t.Fatal("reapDeadAndExpired unexpectedly reaped live/active runs")
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		for _, id := range []string{"run-live-pid", "run-active-mem"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, id).Scan(&state); err != nil {
				return err
			}
			if state != run.StateRunning {
				t.Fatalf("run %s state = %q, want %q", id, state, run.StateRunning)
			}
		}
		return nil
	})
}

// TestSettleRebasedBaseIgnoresAndRemovesStaleNonAncestorFile verifies item-request-83b3f41b75:
// a stale rebased-base.json whose effective_base_sha is not an ancestor of the candidate/current
// run's worktree HEAD is ignored and removed instead of re-faulting with settle-failed.
func TestSettleRebasedBaseIgnoresAndRemovesStaleNonAncestorFile(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")

	// Create an unrelated commit on a side branch that is NOT an ancestor of worktree HEAD.
	runGit(t, f.root, "checkout", "-q", "-b", "side-stale", base)
	writeForkFile(t, filepath.Join(f.root, "side.txt"), "side\n")
	runGit(t, f.root, "add", "side.txt")
	runGit(t, f.root, "commit", "-qm", "unrelated side commit")
	staleSHA := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")

	runID := "run-item-a-a1"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: staleSHA,
		RebasedFromHead:  base,
		RebasedToHead:    staleSHA,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	rebasedFrom, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, base, l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("settleRebasedBase returned error on stale non-ancestor file: %v", err)
	}
	if rebasedFrom != "" {
		t.Fatalf("rebasedFrom = %q, want empty", rebasedFrom)
	}
	if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale %s to be removed, stat err = %v", rbPath, statErr)
	}
	if gotBase := l.laneFile("lane-1", BaseSHAFile); gotBase != base {
		t.Fatalf("base_sha = %q, want unchanged %q", gotBase, base)
	}

	// Pre-existing settle-failed hold from a stale non-ancestor effective_base_sha is also cleared.
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed,
		"settle: rebased-base.json effective_base_sha "+staleSHA+" is not an ancestor of HEAD"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, held := faults["item-a"]; held {
			t.Fatalf("stale rebased-base settle-failed hold still active: %+v", f)
		}
		return nil
	})
}

// TestReleaseRebasedBaseClearsPreExistingOffTrunkSettleFault verifies that a settle-failed hold
// left by the trunk-ancestry race (effective_base_sha not an ancestor of refs/heads/main after
// rebase_trunk and landing) is cleared by the release pass, so the item re-settles instead of
// staying faulted.
func TestReleaseRebasedBaseClearsPreExistingOffTrunkSettleFault(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-q", "-b", "side-trunk-race", base)
	writeForkFile(t, filepath.Join(f.root, "race.txt"), "race\n")
	runGit(t, f.root, "add", "race.txt")
	runGit(t, f.root, "commit", "-qm", "commit the trunk later passed")
	offTrunkSHA := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")

	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"}, ReasonSettleFailed,
		"settle: rebased-base.json effective_base_sha "+offTrunkSHA+" is not an ancestor of refs/heads/main"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, held := faults["item-a"]; held {
			t.Fatalf("off-trunk rebased-base settle-failed hold still active: %+v", f)
		}
		return nil
	})
}

// TestRebasedBaseOffTrunkDetailMatchesTrunkTipOnly pins which settle-failed details the
// release pass treats as the trunk-ancestry race: refs/heads/main or a bare trunk sha only.
func TestRebasedBaseOffTrunkDetailMatchesTrunkTipOnly(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	cases := map[string]bool{
		"settle: rebased-base.json effective_base_sha " + sha + " is not an ancestor of refs/heads/main":      true,
		"settle: rebased-base.json effective_base_sha " + sha + " is not an ancestor of " + sha:               true,
		"settle: rebased-base.json effective_base_sha " + sha + " is not an ancestor of refs/heads/dev":       false,
		"settle: rebased-base.json effective_base_sha " + sha + " is not an ancestor of HEAD":                 true,
		"settle: rebased-base.json effective_node_base_sha " + sha + " is not an ancestor of refs/heads/main": false,
	}
	for detail, want := range cases {
		if got := rebasedBaseStagedAncestorDetail(detail); got != want {
			t.Errorf("rebasedBaseStagedAncestorDetail(%q) = %v, want %v", detail, got, want)
		}
	}
}

func TestSettleRebasedBaseRemovesReceiptWithNonAncestorStagedBase(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	runGit(t, f.root, "checkout", "-q", "-b", "side-staged", base)
	writeForkFile(t, filepath.Join(f.root, "staged-only.txt"), "staged only\n")
	runGit(t, f.root, "add", "staged-only.txt")
	runGit(t, f.root, "commit", "-qm", "unrelated staged base")
	stagedSHA := runGit(t, f.root, "rev-parse", "HEAD")

	runGit(t, f.root, "checkout", "-q", "main")
	effectiveSHA := ownerCommit(t, f.root, "effective.txt")
	worktree := l.laneTarget("lane-1")
	runGit(t, worktree, "reset", "--hard", effectiveSHA)

	runID := "run-item-a-a1"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	raw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    stagedSHA,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: effectiveSHA,
		RebasedFromHead:  stagedSHA,
		RebasedToHead:    effectiveSHA,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		laneBase string
		itemBase string
	}{
		{"shared ancestor only", base, base},
		{"only item base matches result", base, effectiveSHA},
		{"only lane base matches result", effectiveSHA, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), tc.laneBase+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), tc.itemBase+"\n")
			if err := os.WriteFile(rbPath, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			for attempt := 1; attempt <= 2; attempt++ {
				from, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, effectiveSHA, l.cfg.Now().UTC())
				if err != nil {
					t.Fatalf("settlement %d of unrelated receipt: %v", attempt, err)
				}
				if from != "" {
					t.Errorf("settlement %d returned rebased_from_head %s for unrelated receipt", attempt, from)
				}
				if got := l.laneFile("lane-1", BaseSHAFile); got != tc.laneBase {
					t.Errorf("after settlement %d, %s = %s, want unchanged %s", attempt, BaseSHAFile, got, tc.laneBase)
				}
				if got := l.laneFile("lane-1", ItemBaseSHAFile); got != tc.itemBase {
					t.Errorf("after settlement %d, %s = %s, want unchanged %s", attempt, ItemBaseSHAFile, got, tc.itemBase)
				}
				if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
					t.Errorf("after settlement %d, invalid receipt was not removed, stat err = %v", attempt, statErr)
				}
			}
		})
	}
}

// TestSettleRebasedBaseClearsReceiptOffTrunkInsteadOfFaulting verifies that a receipt whose
// effective_base_sha is an ancestor of the lane HEAD but not of the trunk tip is returned as a
// retryable stale-base refusal instead of being settled as settle-failed.
func TestSettleRebasedBaseClearsReceiptOffTrunkInsteadOfFaulting(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")

	// A lane-only commit that the worktree HEAD contains but trunk does not.
	worktree := l.laneTarget("lane-1")
	runGit(t, worktree, "commit", "--allow-empty", "-qm", "lane-only commit")
	offTrunk := runGit(t, worktree, "rev-parse", "HEAD")

	runID := "run-item-a-a1"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: offTrunk,
		RebasedFromHead:  base,
		RebasedToHead:    offTrunk,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = l.settleRebasedBase(ctx, "lane-1", "item-a", runID, base, l.cfg.Now().UTC())
	refusal := asLaneRefusal(err)
	if refusal == nil || refusal.Reason != ReasonStaleBase {
		t.Fatalf("settleRebasedBase error = %v, want retryable %s refusal", err, ReasonStaleBase)
	}
	if _, statErr := os.Stat(rbPath); statErr != nil {
		t.Fatalf("off-trunk %s should remain scoped to this failed attempt, stat err = %v", rbPath, statErr)
	}
	if gotBase := l.laneFile("lane-1", BaseSHAFile); gotBase != base {
		t.Fatalf("base_sha = %q, want unchanged %q", gotBase, base)
	}
}

// TestSettleRebasedBaseScopedToCurrentRun verifies settleRebasedBase only consults
// the current run's durable directory and ignores stale receipts in other runs' dirs.
func TestSettleRebasedBaseScopedToCurrentRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")

	oldDurable := run.DurableDir(laneDir, "run-item-a-old")
	if err := os.MkdirAll(oldDurable, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(oldDurable, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(oldPath, []byte(`{"staged_base_sha":"deadbeef","effective_base_sha":"deadbeef"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := l.settleRebasedBase(ctx, "lane-1", "item-a", "run-item-a-current", base, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBase for current run failed due to old run's file: %v", err)
	}
	if _, statErr := os.Stat(oldPath); statErr != nil {
		t.Fatalf("old run's rebased-base.json was unexpectedly touched: %v", statErr)
	}
}

// TestSelfHealInterruptedRunUnjudgedAndRespectsCircuitBreaker verifies that interrupted
// and wall-cut run-unjudged runs are automatically retried under the attempt circuit
// breaker, and repeated self-heals stop at the circuit breaker ceiling.
func TestSelfHealInterruptedRunUnjudgedAndRespectsCircuitBreaker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-interrupted", "item-walled")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	now := l.cfg.Now().UTC()
	seedRun := func(itemID, runID, endCause string, at time.Time) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return applyTerminal(tx, run.Record{
				RunID:        runID,
				ItemID:       itemID,
				LaneID:       "lane-1",
				Backend:      "fixture",
				State:        run.StateTimedOut,
				EndCause:     endCause,
				StartedAt:    at.Format(time.RFC3339),
				FinishedAt:   at.Add(time.Second).Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
			})
		})
	}

	seedRun("item-interrupted", "run-int-1", run.EndLeaseReclaimed, now)
	seedRun("item-walled", "run-wall-1", run.EndTimeLimit, now)

	// Run a housekeeping planning pass: both interrupted and wall-cut run-unjudged
	// records self-heal into ActionRetry so the drain can produce a judgeable result.
	plans, _, err := l.passPlansModeWithHousekeeping(ctx, now.Add(2*time.Second), nil, true, nil, false)
	if err != nil {
		t.Fatalf("passPlansModeWithHousekeeping: %v", err)
	}
	byItem := map[string]Decision{}
	for _, p := range plans {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem["item-interrupted"]; d.Action != ActionRetry {
		t.Fatalf("item-interrupted decision = %+v, want ActionRetry", d)
	}
	if d := byItem["item-walled"]; d.Action != ActionRetry {
		t.Fatalf("item-walled decision = %+v, want ActionRetry", d)
	}

	// Exhaust the remaining self-heal budget up to DefaultCircuitBreakerMaxFailedAttempts.
	for i := 2; i <= runhistory.DefaultCircuitBreakerMaxFailedAttempts; i++ {
		ts := now.Add(time.Duration(i*10) * time.Second)
		seedRun("item-interrupted", "run-int-"+string(rune('0'+i)), run.EndLeaseReclaimed, ts)
		plans, _, err = l.passPlansModeWithHousekeeping(ctx, ts.Add(2*time.Second), nil, true, nil, false)
		if err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		var got Decision
		for _, p := range plans {
			if p.decision.ItemID == "item-interrupted" {
				got = p.decision
			}
		}
		if got.Action != ActionRetry {
			t.Fatalf("attempt %d decision = %+v, want ActionRetry within circuit breaker", i, got)
		}
	}

	// Next interrupted run exceeds the circuit breaker ceiling and must NOT auto-retry.
	overTS := now.Add(100 * time.Second)
	seedRun("item-interrupted", "run-int-over", run.EndLeaseReclaimed, overTS)
	plans, _, err = l.passPlansModeWithHousekeeping(ctx, overTS.Add(2*time.Second), nil, true, nil, false)
	if err != nil {
		t.Fatalf("over-ceiling pass: %v", err)
	}
	var overDec Decision
	for _, p := range plans {
		if p.decision.ItemID == "item-interrupted" {
			overDec = p.decision
		}
	}
	if overDec.Action != ActionHold {
		t.Fatalf("over-ceiling decision = %+v, want ActionHold (circuit breaker enforced)", overDec)
	}
}

// TestSelfHealInterruptedRunLinkMissingAndRespectsCircuitBreaker verifies that an
// interrupted run-link-missing run (failed-to-start or orphaned exited run with no
// refusal/landing/verdict) is automatically retried, while a normal unlinked exit
// stays held.
func TestSelfHealInterruptedRunLinkMissingAndRespectsCircuitBreaker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-fts", "item-normal")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	now := l.cfg.Now().UTC()
	zero := 0
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:        "run-fts-1",
			ItemID:       "item-fts",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateFailedToStart,
			EndCause:     run.EndFailedToStart,
			StartedAt:    now.Format(time.RFC3339),
			FinishedAt:   now.Add(time.Second).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID:        "run-normal-1",
			ItemID:       "item-normal",
			LaneID:       "lane-2",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     &zero,
			EndCause:     run.EndNormalExit,
			StartedAt:    now.Format(time.RFC3339),
			FinishedAt:   now.Add(time.Second).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})

	plans, _, err := l.passPlansModeWithHousekeeping(ctx, now.Add(2*time.Second), nil, true, nil, false)
	if err != nil {
		t.Fatalf("passPlansModeWithHousekeeping: %v", err)
	}
	byItem := map[string]Decision{}
	for _, p := range plans {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem["item-fts"]; d.Action != ActionRetry {
		t.Fatalf("item-fts decision = %+v, want ActionRetry", d)
	}
	if d := byItem["item-normal"]; d.Action != ActionHold || d.Reason == "" {
		t.Fatalf("item-normal decision = %+v, want ActionHold (run-link-missing)", d)
	}
}

// TestSelfHealClearsPreUpgradeInfraSettleFailedOnBuildHashChange verifies that infra
// settle-failed faults stay held under the same binary build hash, are cleared
// automatically when the tillr-drain binary build hash changes, and non-infra
// boundary-violation settle-failed faults are preserved across upgrades.
func TestSelfHealClearsPreUpgradeInfraSettleFailedOnBuildHashChange(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-infra", "item-boundary")
	l.build = BuildStamp{Revision: "rev-old", Digest: "digest-old"}

	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-infra", RunID: "run-1", LaneID: "lane-1"}, ReasonSettleFailed, "settle: transient infra failure"); err != nil {
		t.Fatalf("holdItemFault infra: %v", err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-boundary", RunID: "run-2", LaneID: "lane-2"}, ReasonSettleFailed, "node verify violated its read_only worktree boundary twice"); err != nil {
		t.Fatalf("holdItemFault boundary: %v", err)
	}

	// Same build hash: neither fault is cleared.
	if err := l.releasePreUpgradeSettleFaults(ctx); err != nil {
		t.Fatalf("releasePreUpgradeSettleFaults same build: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-infra"]; !ok {
			t.Fatal("item-infra settle-failed fault was unexpectedly cleared on the same build hash")
		}
		if _, ok := faults["item-boundary"]; !ok {
			t.Fatal("item-boundary settle-failed fault was unexpectedly cleared on the same build hash")
		}
		return nil
	})

	// Upgraded binary build hash: infra settle-failed is cleared, non-infra stays held.
	l.build = BuildStamp{Revision: "rev-new", Digest: "digest-new"}
	if err := l.releasePreUpgradeSettleFaults(ctx); err != nil {
		t.Fatalf("releasePreUpgradeSettleFaults upgraded build: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-infra"]; ok {
			t.Fatalf("item-infra pre-upgrade settle-failed fault was not cleared: %+v", f)
		}
		if _, ok := faults["item-boundary"]; !ok {
			t.Fatal("item-boundary non-infra settle-failed fault was unexpectedly cleared on upgrade")
		}
		return nil
	})
}

// TestSettleRebasedBaseRecoveryPreservesCandidateAcrossStaleResultHead verifies that a
// receipt whose rebased_to_head is no longer on HEAD, while its effective base is still
// valid, is settled and removed on automatic recovery instead of hard-faulting. The strict
// landing-offer path keeps refusing the same receipt.
func TestSettleRebasedBaseRecoveryPreservesCandidateAcrossStaleResultHead(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")

	runGit(t, f.root, "checkout", "-q", "-b", "side-result", base)
	writeForkFile(t, filepath.Join(f.root, "result.txt"), "result\n")
	runGit(t, f.root, "add", "result.txt")
	runGit(t, f.root, "commit", "-qm", "obsolete rebase result")
	staleResultSHA := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")

	runID := "run-item-a-a6"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: base,
		RebasedFromHead:  base,
		RebasedToHead:    staleResultSHA,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, base, l.cfg.Now().UTC()); err == nil ||
		!strings.Contains(err.Error(), "rebased_to_head "+staleResultSHA+" is not an ancestor of HEAD") {
		t.Fatalf("strict settle err = %v, want off-HEAD refusal for landing offers", err)
	}

	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", base, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBaseForRecovery returned error on stale result head with valid effective base: %v", err)
	}
	if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale %s removed after recovery, stat err = %v", rbPath, statErr)
	}
	if gotBase := l.laneFile("lane-1", BaseSHAFile); gotBase != base {
		t.Fatalf("base_sha = %q, want %q", gotBase, base)
	}
}

// TestCleanStaleItemBaseRefusesLandingAndRecoversWithoutCandidate covers D-OD15 rules 2-3: a
// clean no-candidate lane whose item_base_sha is off HEAD is refused without mutation by the
// landing-offer check, and settlement recovery moves it onto trunk while leaving an earlier
// candidate ref untouched. It runs with and without a stale rebased-base.json.
func TestCleanStaleItemBaseRefusesLandingAndRecoversWithoutCandidate(t *testing.T) {
	for _, withReceipt := range []bool{false, true} {
		t.Run(fmt.Sprintf("receipt=%t", withReceipt), func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}

			oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
			laneDir := l.laneDirPath("lane-1")
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), oldBase+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), oldBase+"\n")

			// Trunk advances past the lane HEAD; the recorded item base is now the new trunk tip,
			// which is not an ancestor of the lane HEAD.
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk advances")
			trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), trunkTip+"\n")
			worktree := l.laneTarget("lane-1")
			if head := runGit(t, worktree, "rev-parse", "HEAD"); head != oldBase {
				t.Fatalf("lane HEAD = %s, want %s", head, oldBase)
			}

			// An earlier unlanded candidate ref must survive recovery unchanged.
			runGit(t, f.root, "update-ref", "refs/tillr/items/item-a", oldBase)

			runID := "run-item-a-a1"
			durableDir := run.DurableDir(laneDir, runID)
			if err := os.MkdirAll(durableDir, 0o755); err != nil {
				t.Fatal(err)
			}
			rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
			if withReceipt {
				rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
					StagedBaseSHA: oldBase, PreviousBaseSHA: oldBase, EffectiveBaseSHA: oldBase,
					RebasedFromHead: oldBase, RebasedToHead: oldBase, TrunkGreenSeq: 1,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Landing-offer check: retryable stale-base refusal, nothing mutated.
			_, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, trunkTip, l.cfg.Now().UTC())
			if refusal := asLaneRefusal(err); refusal == nil || refusal.Reason != ReasonStaleBase {
				t.Fatalf("settleRebasedBase error = %v, want retryable %s refusal", err, ReasonStaleBase)
			}
			if !strings.Contains(err.Error(), staleBaseNoCandidateClassKey) {
				t.Fatalf("clean landing-offer refusal lacks class %s: %v", staleBaseNoCandidateClassKey, err)
			}
			if head := runGit(t, worktree, "rev-parse", "HEAD"); head != oldBase {
				t.Fatalf("landing check moved HEAD to %s, want %s", head, oldBase)
			}
			if got := l.laneFile("lane-1", BaseSHAFile); got != oldBase {
				t.Fatalf("landing check changed %s to %s", BaseSHAFile, got)
			}
			if _, statErr := os.Stat(rbPath); (statErr == nil) != withReceipt {
				t.Fatalf("landing check receipt present = %t, want %t (stat err %v)", statErr == nil, withReceipt, statErr)
			}

			// Settlement recovery: lane reset onto trunk, receipt removed, no refs changed.
			_, err = l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
			if !errors.Is(err, errStaleItemBaseRecovered) {
				t.Fatalf("settleRebasedBaseForRecovery error = %v, want errStaleItemBaseRecovered", err)
			}
			if head := runGit(t, worktree, "rev-parse", "HEAD"); head != trunkTip {
				t.Fatalf("recovery HEAD = %s, want trunk %s", head, trunkTip)
			}
			for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
				if got := l.laneFile("lane-1", name); got != trunkTip {
					t.Fatalf("recovery %s = %s, want %s", name, got, trunkTip)
				}
			}
			if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
				t.Fatalf("recovery left %s behind, stat err = %v", rbPath, statErr)
			}
			if ref := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); ref != oldBase {
				t.Fatalf("recovery moved earlier candidate ref to %s, want %s", ref, oldBase)
			}
		})
	}
}

// D-OD15 rule 4: a non-clean stale-base lane (dirty, in-progress, or unlanded) is never
// reset or cleaned. Its work is preserved, the run ref is pinned without touching the item
// ref, and exactly one ReasonStaleBase fault is recorded.
func TestStaleItemBaseNonCleanLaneIsPreservedAndHeldOnce(t *testing.T) {
	cases := map[string]func(t *testing.T, worktree string){
		"dirty": func(t *testing.T, worktree string) {
			writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
		},
		"unlanded": func(t *testing.T, worktree string) {
			runGit(t, worktree, "commit", "--allow-empty", "-qm", "unlanded candidate")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}

			oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
			laneDir := l.laneDirPath("lane-1")
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), oldBase+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), oldBase+"\n")
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk advances")
			trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), trunkTip+"\n")
			worktree := l.laneTarget("lane-1")
			mutate(t, worktree)
			head := runGit(t, worktree, "rev-parse", "HEAD")
			runGit(t, f.root, "update-ref", "refs/tillr/items/item-a", oldBase)
			writeForkFile(t, filepath.Join(laneDir, FenceFile), "")

			runID := "run-item-a-a1"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-stale-base','item-a','lane-1','run-item-a-a1','dispatch','ready',1)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-item-a-a1','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
				return err
			})
			_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
			if !errors.Is(err, errItemFaultHeld) {
				t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
			}
			if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
				t.Fatalf("lane HEAD moved to %s, want %s", got, head)
			}
			if _, statErr := os.Stat(filepath.Join(worktree, "scratch.txt")); name == "dirty" && statErr != nil {
				t.Fatalf("dirty work was removed: %v", statErr)
			}
			if got := l.laneFile("lane-1", ItemBaseSHAFile); got != trunkTip {
				t.Fatalf("item_base_sha = %s, want unchanged %s", got, trunkTip)
			}
			if got := runGit(t, f.root, "rev-parse", pinRef(runID)); got != head {
				t.Fatalf("run pin = %s, want HEAD %s", got, head)
			}
			if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != oldBase {
				t.Fatalf("item ref moved to %s, want %s", got, oldBase)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, ok := faults["item-a"]
				if !ok || fault.Reason != ReasonStaleBase {
					t.Fatalf("item-a fault = %+v, want one %s fault", fault, ReasonStaleBase)
				}
				if !strings.Contains(fault.Detail, "item_base_sha") || !strings.Contains(fault.Detail, "clear-fault") {
					t.Fatalf("fault detail lacks recovery facts: %s", fault.Detail)
				}
				return nil
			})
		})
	}
}

// staleItemBaseLane sets up lane-1 whose recorded item_base_sha is a trunk commit the lane
// HEAD (the earlier trunk tip) does not contain, with an earlier candidate pinned at
// refs/tillr/items/item-a. mutate, when set, dirties the lane worktree.
func staleItemBaseLane(t *testing.T, mutate func(worktree string)) (refusalLoopFixture, *Loop, string, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), oldBase+"\n")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk advances")
	trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), trunkTip+"\n")
	if mutate != nil {
		mutate(l.laneTarget("lane-1"))
	}
	runGit(t, f.root, "update-ref", "refs/tillr/items/item-a", oldBase)
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "")
	seedStaleItemBaseRows(t, f)
	return f, l, oldBase, trunkTip
}

// staleItemBaseSettleDetail is the pre-fix settle-failed detail for a stale item_base_sha.
func staleItemBaseSettleDetail(trunkTip string) string {
	return fmt.Sprintf("settle: item_base_sha %s is not an ancestor of HEAD", trunkTip)
}

// countStaleItemBaseClears counts marked stale-item-base clears recorded for the item.
func countStaleItemBaseClears(t *testing.T, f refusalLoopFixture, itemID string) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.auto_clear') = ?`,
			itemFaultClearedKind, itemID, staleItemBaseAutoClearKind).Scan(&n)
	})
	return n
}

// TestStaleItemBaseSettleFaultRecoversCleanLaneKeepingEarlierCandidate: a pre-fix
// item_base_sha settle-failed hold on a clean no-candidate lane is released once, the lane
// settles onto trunk, and the earlier candidate keeps its ref. A second hold for the same
// run is not released again, so no settle-failed loop repeats.
func TestStaleItemBaseSettleFaultRecoversCleanLaneKeepingEarlierCandidate(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	var report strings.Builder
	l.cfg.Report = &report
	runID := "run-item-a-a1"
	detail := staleItemBaseSettleDetail(trunkTip)
	hold := func() {
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
	}

	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("pre-fix stale item_base_sha hold still active: %+v", fault)
		}
		return nil
	})
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears = %d, want 1", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var class string
		if err := r.QueryRow(`SELECT json_extract(payload, '$.class_key') FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.auto_clear') = ?`,
			itemFaultClearedKind, "item-a", staleItemBaseAutoClearKind).Scan(&class); err != nil {
			return err
		}
		if class != staleBaseNoCandidateClassKey {
			t.Fatalf("auto-clear class_key = %q, want %q", class, staleBaseNoCandidateClassKey)
		}
		return nil
	})

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errStaleItemBaseRecovered) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errStaleItemBaseRecovered", err)
	}
	if !strings.Contains(report.String(), staleBaseNoCandidateClassKey) {
		t.Fatalf("clean recovery log lacks class %s: %q", staleBaseNoCandidateClassKey, report.String())
	}
	if head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); head != trunkTip {
		t.Fatalf("recovered HEAD = %s, want trunk %s", head, trunkTip)
	}
	if ref := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); ref != oldBase {
		t.Fatalf("earlier candidate ref = %s, want %s", ref, oldBase)
	}

	// The same run's fault returning is refused: no second automatic clear.
	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("second releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonSettleFailed {
			t.Fatalf("returning fault for the same run = (%v, %+v), want held %s", held, fault, ReasonSettleFailed)
		}
		return nil
	})
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears after return = %d, want 1", got)
	}
}

// TestStaleItemBaseSettleFaultDirtyLaneTransitionsOnceToStaleBase: on a dirty lane the
// pre-fix hold is released once, then the lane's work is preserved and it becomes one
// actionable ReasonStaleBase hold. Later releases leave that hold alone, and the lane is
// not reset.
func TestStaleItemBaseSettleFaultDirtyLaneTransitionsOnceToStaleBase(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, func(worktree string) {
		writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
	})
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	runID := "run-item-a-a1"
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, staleItemBaseSettleDetail(trunkTip)); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears = %d, want 1", got)
	}

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("dirty lane HEAD moved to %s, want %s", got, head)
	}
	if _, statErr := os.Stat(filepath.Join(worktree, "scratch.txt")); statErr != nil {
		t.Fatalf("dirty work was removed: %v", statErr)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != oldBase {
		t.Fatalf("earlier candidate ref moved to %s, want %s", got, oldBase)
	}
	for range 2 {
		if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
			t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("item-a fault = (%v, %+v), want one actionable %s hold", held, fault, ReasonStaleBase)
		}
		if !strings.Contains(fault.Detail, staleBaseNoCandidateClassKey) {
			t.Fatalf("dirty ReasonStaleBase detail lacks class %s: %s", staleBaseNoCandidateClassKey, fault.Detail)
		}
		return nil
	})
}

// TestStaleItemBaseSettleFaultRefusesSecondClearForSameRun: when the run's effective ID is
// empty, a second marked clear for the same lane is refused too (D-OD15 rule 5).
func TestStaleItemBaseSettleFaultRefusesSecondClearForSameRun(t *testing.T) {
	ctx := context.Background()
	f, l, _, trunkTip := staleItemBaseLane(t, nil)
	hold := func() {
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", LaneID: "lane-1"}, ReasonSettleFailed, staleItemBaseSettleDetail(trunkTip)); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
	}
	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("first release: %v", err)
	}
	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("second release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)["item-a"]; !held {
			t.Fatalf("returning run-less fault on the same lane was cleared again")
		}
		return nil
	})
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears = %d, want 1", got)
	}
}

// staleItemBaseEarlierCandidate commits an unlanded earlier candidate on top of oldBase
// (not reachable from trunkTip) and pins refs/tillr/items/item-a to it. The earlier run
// run-item-a-a0 is recorded in the store, so recovery must keep its candidate.
func staleItemBaseEarlierCandidate(t *testing.T, f refusalLoopFixture, oldBase string) string {
	t.Helper()
	tree := runGit(t, f.root, "rev-parse", oldBase+"^{tree}")
	cand := runGit(t, f.root, "commit-tree", tree, "-p", oldBase, "-m", "earlier candidate")
	runGit(t, f.root, "update-ref", "refs/tillr/items/item-a", cand)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-item-a-a0','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	return cand
}

// TestStaleItemBaseCleanRecoveryRestoresEarlierCandidatePin: a clean no-candidate lane
// recovers onto trunk, and the earlier unlanded candidate's missing run pin is restored
// from its surviving item pin before the lane is reset.
func TestStaleItemBaseCleanRecoveryRestoresEarlierCandidatePin(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	if out, err := exec.Command("git", "-C", f.root, "rev-parse", "--verify", "--quiet", pinRef("run-item-a-a0")).CombinedOutput(); err == nil {
		t.Fatalf("earlier run pin unexpectedly present: %s", out)
	}

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errStaleItemBaseRecovered) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errStaleItemBaseRecovered", err)
	}
	if head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); head != trunkTip {
		t.Fatalf("recovered HEAD = %s, want trunk %s", head, trunkTip)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef("run-item-a-a0")); got != cand {
		t.Fatalf("restored earlier run pin = %s, want candidate %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("item pin moved to %s, want candidate %s", got, cand)
	}
}

// TestStaleItemBaseInProgressOperationHoldsOnceNamingItemCandidate: a clean-looking lane with
// an in-progress merge (MERGE_HEAD) is not reset. It becomes one ReasonStaleBase hold whose
// detail names the retained refs/tillr/items/<itemID> candidate distinct from HEAD.
func TestStaleItemBaseInProgressOperationHoldsOnceNamingItemCandidate(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	mergeHead := runGit(t, worktree, "rev-parse", "--git-path", "MERGE_HEAD")
	if !filepath.IsAbs(mergeHead) {
		mergeHead = filepath.Join(worktree, mergeHead)
	}
	writeForkFile(t, mergeHead, head+"\n")

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("in-progress lane HEAD moved to %s, want %s", got, head)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("item candidate ref = %s, want retained %s", got, cand)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("item-a fault = (%v, %+v), want one %s hold", held, fault, ReasonStaleBase)
		}
		if !strings.Contains(fault.Detail, staleBaseNoCandidateClassKey) {
			t.Fatalf("in-progress ReasonStaleBase detail lacks class %s: %s", staleBaseNoCandidateClassKey, fault.Detail)
		}
		if !strings.Contains(fault.Detail, "MERGE_HEAD") || !strings.Contains(fault.Detail, "refs/tillr/items/item-a") {
			t.Fatalf("fault detail lacks the in-progress op or retained item ref: %s", fault.Detail)
		}
		return nil
	})
}

// TestStaleItemBaseUnlandedLaneHoldsOnceNamingClass: a stale item_base_sha lane whose HEAD
// carries an unlanded commit is not reset. It becomes one ReasonStaleBase hold whose detail
// names the stale-base no-candidate class, and the unlanded commit stays on HEAD.
func TestStaleItemBaseUnlandedLaneHoldsOnceNamingClass(t *testing.T) {
	ctx := context.Background()
	f, l, _, trunkTip := staleItemBaseLane(t, func(worktree string) {
		runGit(t, worktree, "commit", "--allow-empty", "-qm", "lane work")
	})
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("unlanded lane HEAD moved to %s, want %s", got, head)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("item-a fault = (%v, %+v), want one %s hold", held, fault, ReasonStaleBase)
		}
		if !strings.Contains(fault.Detail, staleBaseNoCandidateClassKey) {
			t.Fatalf("unlanded ReasonStaleBase detail lacks class %s: %s", staleBaseNoCandidateClassKey, fault.Detail)
		}
		return nil
	})
}

// staleResultReceiptFixture writes a receipt whose rebased_to_head is an obsolete commit off HEAD
// and whose effective base is still valid, and returns the receipt path and the stale head.
func staleResultReceiptFixture(t *testing.T, f refusalLoopFixture, l *Loop, runID string) (string, string) {
	t.Helper()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")
	runGit(t, f.root, "checkout", "-q", "-b", "side-stale-hold", base)
	writeForkFile(t, filepath.Join(f.root, "stale-hold.txt"), "stale\n")
	runGit(t, f.root, "add", "stale-hold.txt")
	runGit(t, f.root, "commit", "-qm", "obsolete rebase result for hold")
	staleHead := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: base,
		RebasedFromHead:  base,
		RebasedToHead:    staleHead,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	return rbPath, staleHead
}

// TestReleaseStaleRebasedResultHoldClearsAfterRecovery reproduces the live stall: a settle-failed hold
// from the strict check on an obsolete rebased_to_head was never released, because no release rule
// matched it and automatic recovery only runs at run admission. The release now settles the receipt
// through recovery and clears the hold once the receipt is gone.
func TestReleaseStaleRebasedResultHoldClearsAfterRecovery(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	runID := "run-item-a-stale-hold"
	rbPath, staleHead := staleResultReceiptFixture(t, f, l, runID)

	detail := "settle: " + trunkgreen.RebasedBaseFile + " rebased_to_head " + staleHead + " is not an ancestor of HEAD"
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
		t.Fatalf("stale receipt %s not removed by release, stat err = %v", rbPath, statErr)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatal("stale rebased_to_head settle-failed hold was not released after recovery")
		}
		return nil
	})
}

// TestReleaseStaleRebasedResultHoldKeptWithoutReceipt verifies the release clears nothing it cannot
// settle: with no receipt on disk, the same settle-failed hold stays held.
func TestReleaseStaleRebasedResultHoldKeptWithoutReceipt(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	runID := "run-item-a-no-receipt"
	rbPath, staleHead := staleResultReceiptFixture(t, f, l, runID)
	if err := os.Remove(rbPath); err != nil {
		t.Fatal(err)
	}
	detail := "settle: " + trunkgreen.RebasedBaseFile + " rebased_to_head " + staleHead + " is not an ancestor of HEAD"
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)["item-a"]; !held {
			t.Fatal("hold without a receipt to settle was cleared")
		}
		return nil
	})
}

// divergedItemBaseLane builds a trunk merge whose item base and effective base are siblings:
// neither contains the other, and both are on trunk. The lane sits at the merge (trunk tip).
func divergedItemBaseLane(t *testing.T, mutate func(worktree string)) (refusalLoopFixture, *Loop, string, string, string, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	itemBase := ownerCommit(t, f.root, "item-base.txt")
	runGit(t, f.root, "checkout", "-q", "-b", "side-eff", base)
	effectiveSHA := ownerCommit(t, f.root, "effective-side.txt")
	runGit(t, f.root, "checkout", "-q", "main")
	runGit(t, f.root, "merge", "--no-ff", "-q", "-m", "trunk merge", "side-eff")
	trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)

	laneDir := l.laneDirPath("lane-1")
	worktree := l.laneTarget("lane-1")
	runGit(t, worktree, "checkout", "-q", "--detach", TrunkRef)
	if mutate != nil {
		mutate(worktree)
	}
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), itemBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "")
	seedStaleItemBaseRows(t, f)
	return f, l, base, itemBase, effectiveSHA, trunkTip
}

// seedStaleItemBaseRows records the lane, dispatch, and finished run that a stale-base
// settlement fixture needs in the store.
func seedStaleItemBaseRows(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-stale-base','item-a','lane-1','run-item-a-a1','dispatch','ready',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('run-item-a-a1','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
}

// staleItemBaseLineageDetail is the pre-fix settle-failed detail for an item_base_sha that the
// staged/effective lineage check refused (D-OD19 rule 4).
func staleItemBaseLineageDetail(itemBase string) string {
	return fmt.Sprintf("settle: item_base_sha %s is not on the staged/effective base lineage", itemBase)
}

// writeOwnRebasedBase writes the receipt of runID with the given staged and effective bases.
func writeOwnRebasedBase(t *testing.T, laneDir, runID string, rb trunkgreen.RebasedBase) string {
	t.Helper()
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rb)
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return rbPath
}

// TestSettleRebasedBaseAheadOfEffectiveOnTrunkRemovesReceiptWithoutFault: an item base on HEAD
// and on trunk that is ahead of the receipt's effective base removes the obsolete receipt and
// leaves both base files unchanged, with no settle-failed fault (D-OD19 rule 2).
func TestSettleRebasedBaseAheadOfEffectiveOnTrunkRemovesReceiptWithoutFault(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, func(worktree string) {
		runGit(t, worktree, "checkout", "-q", "--detach", TrunkRef)
	})
	runID := "run-item-a-a1"
	laneDir := l.laneDirPath("lane-1")
	rbPath := writeOwnRebasedBase(t, laneDir, runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    oldBase,
		PreviousBaseSHA:  oldBase,
		EffectiveBaseSHA: oldBase,
		RebasedFromHead:  oldBase,
		RebasedToHead:    oldBase,
		TrunkGreenSeq:    1,
	})

	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settle with item base ahead of effective base on trunk: %v", err)
	}
	if _, err := os.Stat(rbPath); !os.IsNotExist(err) {
		t.Fatalf("obsolete receipt still present (stat err %v)", err)
	}
	if got := readLaneFileForTest(t, filepath.Join(laneDir, BaseSHAFile)); got != oldBase {
		t.Fatalf("base_sha = %s, want unchanged %s", got, oldBase)
	}
	if got := readLaneFileForTest(t, filepath.Join(laneDir, ItemBaseSHAFile)); got != trunkTip {
		t.Fatalf("item_base_sha = %s, want unchanged %s", got, trunkTip)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("ahead item base recorded a fault: %+v", fault)
		}
		return nil
	})
}

// TestSettleRebasedBaseAheadOnNodeCheckoutRemovesReceipt: the ahead row of D-OD19 applies
// to a per-node checkout. The D-OD15 scope guard covers only the diverged row (D-OD19 rule 2),
// so the obsolete receipt is removed and the run is not refused on the lineage check.
func TestSettleRebasedBaseAheadOnNodeCheckoutRemovesReceipt(t *testing.T) {
	ctx := context.Background()
	_, l, oldBase, trunkTip := staleItemBaseLane(t, func(worktree string) {
		runGit(t, worktree, "checkout", "-q", "--detach", TrunkRef)
	})
	runID := "run-item-a-a1"
	rbPath := writeOwnRebasedBase(t, l.laneDirPath("lane-1"), runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    oldBase,
		PreviousBaseSHA:  oldBase,
		EffectiveBaseSHA: oldBase,
		RebasedFromHead:  oldBase,
		RebasedToHead:    oldBase,
		TrunkGreenSeq:    1,
	})

	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "nodes/x", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settle ahead item base from a node checkout: %v", err)
	}
	if _, err := os.Stat(rbPath); !os.IsNotExist(err) {
		t.Fatalf("obsolete receipt still present (stat err %v)", err)
	}
}

// TestSettleRebasedBaseDivergedAcrossTrunkMergeUsesStaleBaseRecovery: an item base and an
// effective base that diverge across a trunk merge (D-OD19 rule 2). A clean lane is refused
// by the landing-offer check without change, then recovers onto trunk through the settlement
// recovery (D-OD15 rule 3). The lane's base files and the receipt are not left on the old base.
func TestSettleRebasedBaseDivergedAcrossTrunkMergeUsesStaleBaseRecovery(t *testing.T) {
	ctx := context.Background()
	_, l, base, itemBase, effectiveSHA, trunkTip := divergedItemBaseLane(t, nil)
	runID := "run-item-a-a1"
	laneDir := l.laneDirPath("lane-1")
	rbPath := writeOwnRebasedBase(t, laneDir, runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: effectiveSHA,
		RebasedFromHead:  base,
		RebasedToHead:    effectiveSHA,
		TrunkGreenSeq:    1,
	})

	_, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, trunkTip, l.cfg.Now().UTC())
	if refusal := asLaneRefusal(err); refusal == nil || refusal.Reason != ReasonStaleBase {
		t.Fatalf("landing-offer settle of a clean diverged lane = %v, want ReasonStaleBase refusal", err)
	}
	if got := readLaneFileForTest(t, filepath.Join(laneDir, ItemBaseSHAFile)); got != itemBase {
		t.Fatalf("landing-offer check moved item_base_sha to %s", got)
	}
	if _, statErr := os.Stat(rbPath); statErr != nil {
		t.Fatalf("landing-offer check removed the receipt: %v", statErr)
	}

	_, err = l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errStaleItemBaseRecovered) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errStaleItemBaseRecovered", err)
	}
	if head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); head != trunkTip {
		t.Fatalf("recovered HEAD = %s, want trunk %s", head, trunkTip)
	}
	if got := readLaneFileForTest(t, filepath.Join(laneDir, ItemBaseSHAFile)); got != trunkTip {
		t.Fatalf("item_base_sha = %s, want trunk %s", got, trunkTip)
	}
	if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
		t.Fatalf("stale receipt still present (stat err %v)", statErr)
	}
}

// TestSettleRebasedBaseDivergedDirtyLaneHoldsOnceAsStaleBase: a dirty diverged lane keeps its
// work, is not reset, and is held once as ReasonStaleBase. The hold says the bases diverged,
// not that the item base is off HEAD (D-OD19 rule 2, D-OD15 rule 4).
func TestSettleRebasedBaseDivergedDirtyLaneHoldsOnceAsStaleBase(t *testing.T) {
	ctx := context.Background()
	f, l, base, itemBase, effectiveSHA, trunkTip := divergedItemBaseLane(t, func(worktree string) {
		writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
	})
	runID := "run-item-a-a1"
	laneDir := l.laneDirPath("lane-1")
	writeOwnRebasedBase(t, laneDir, runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: effectiveSHA,
		RebasedFromHead:  base,
		RebasedToHead:    effectiveSHA,
		TrunkGreenSeq:    1,
	})
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("dirty diverged lane was reset: HEAD %s, want %s", got, head)
	}
	if _, statErr := os.Stat(filepath.Join(worktree, "scratch.txt")); statErr != nil {
		t.Fatalf("dirty work was removed: %v", statErr)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("fault = (%v, %+v), want held %s", held, fault, ReasonStaleBase)
		}
		if strings.Contains(fault.Detail, "is not an ancestor of HEAD") {
			t.Fatalf("diverged hold says the item base is off HEAD: %q", fault.Detail)
		}
		if !strings.Contains(fault.Detail, "diverged") || !strings.Contains(fault.Detail, itemBase[:12]) {
			t.Fatalf("diverged hold does not name the divergence or item base: %q", fault.Detail)
		}
		return nil
	})
}

// TestSettleRebasedBaseDivergedWithUnlandedCommitHoldsOnceAsStaleBase: a diverged lane whose
// HEAD holds an unlanded commit is not clean. It keeps the commit, is not reset, and is held
// once as ReasonStaleBase, with a detail that says the bases diverged (D-OD19 rule 2, D-OD15
// rule 4).
func TestSettleRebasedBaseDivergedWithUnlandedCommitHoldsOnceAsStaleBase(t *testing.T) {
	ctx := context.Background()
	f, l, base, itemBase, effectiveSHA, trunkTip := divergedItemBaseLane(t, func(worktree string) {
		ownerCommit(t, worktree, "unlanded.txt")
	})
	runID := "run-item-a-a1"
	laneDir := l.laneDirPath("lane-1")
	writeOwnRebasedBase(t, laneDir, runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: effectiveSHA,
		RebasedFromHead:  base,
		RebasedToHead:    effectiveSHA,
		TrunkGreenSeq:    1,
	})
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("unlanded diverged lane was reset: HEAD %s, want %s", got, head)
	}
	if _, statErr := os.Stat(filepath.Join(worktree, "unlanded.txt")); statErr != nil {
		t.Fatalf("unlanded work was removed: %v", statErr)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("fault = (%v, %+v), want held %s", held, fault, ReasonStaleBase)
		}
		if !strings.Contains(fault.Detail, "diverged") || !strings.Contains(fault.Detail, itemBase[:12]) {
			t.Fatalf("diverged hold does not name the divergence or item base: %q", fault.Detail)
		}
		return nil
	})
}

// TestSettleRebasedBaseItemBaseOffTrunkKeepsLineageRefusal: an item base on HEAD that is not on
// trunk, and not behind the effective base, keeps today's lineage refusal (D-OD19 rule 1, off
// trunk row).
func TestSettleRebasedBaseItemBaseOffTrunkKeepsLineageRefusal(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	worktree := l.laneTarget("lane-1")
	runGit(t, f.root, "checkout", "-q", "-b", "off-trunk", base)
	offTrunk := ownerCommit(t, f.root, "off-trunk.txt")
	runGit(t, f.root, "checkout", "-q", "main")
	runGit(t, worktree, "checkout", "-q", "--detach", offTrunk)
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), offTrunk+"\n")
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "")
	seedStaleItemBaseRows(t, f)
	runID := "run-item-a-a1"
	writeOwnRebasedBase(t, laneDir, runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    base,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: base,
		RebasedFromHead:  base,
		RebasedToHead:    base,
		TrunkGreenSeq:    1,
	})

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", base, l.cfg.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "is not on the staged/effective base lineage") {
		t.Fatalf("settle with off-trunk item base = %v, want the lineage refusal", err)
	}
}

// TestSettleRebasedBaseOrphanedEffectiveBaseIsNotDivergedHold: a receipt whose effective base
// is an orphan commit, off HEAD and off trunk, is not a trunk merge. Even with an unlanded
// commit on the lane, it falls through to the stale-receipt check: the receipt is removed,
// HEAD is not reset, and no ReasonStaleBase hold is recorded (D-OD19 rule 1 precondition).
func TestSettleRebasedBaseOrphanedEffectiveBaseIsNotDivergedHold(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, func(worktree string) {
		runGit(t, worktree, "checkout", "-q", "--detach", TrunkRef)
		ownerCommit(t, worktree, "unlanded.txt")
	})
	runGit(t, f.root, "checkout", "-q", "--orphan", "orphan-eff")
	orphan := ownerCommit(t, f.root, "orphan.txt")
	runGit(t, f.root, "checkout", "-q", "main")

	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	runID := "run-item-a-a1"
	rbPath := writeOwnRebasedBase(t, l.laneDirPath("lane-1"), runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    oldBase,
		PreviousBaseSHA:  oldBase,
		EffectiveBaseSHA: orphan,
		RebasedFromHead:  oldBase,
		RebasedToHead:    oldBase,
		TrunkGreenSeq:    1,
	})

	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settle with orphaned effective base: %v", err)
	}
	if _, err := os.Stat(rbPath); !os.IsNotExist(err) {
		t.Fatalf("stale receipt still present (stat err %v)", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("lane was reset: HEAD %s, want %s", got, head)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("orphaned effective base recorded a diverged hold: %+v", fault)
		}
		return nil
	})
}

// TestStaleItemBaseLineageSettleFaultReleasesOncePerRun: a recorded lineage settle-failed hold
// clears once for its run, and the same run's fault returning stays held (D-OD19 rule 4).
func TestStaleItemBaseLineageSettleFaultReleasesOncePerRun(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, func(worktree string) {
		runGit(t, worktree, "checkout", "-q", "--detach", TrunkRef)
	})
	runID := "run-item-a-a1"
	detail := staleItemBaseLineageDetail(trunkTip)
	hold := func() {
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
	}

	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("recorded lineage hold still active: %+v", fault)
		}
		return nil
	})
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears = %d, want 1", got)
	}

	// The cleared lane settles with no new settle-failed fault. Its receipt is obsolete,
	// because the item base is ahead of the effective base on trunk, so settlement removes it.
	rbPath := writeOwnRebasedBase(t, l.laneDirPath("lane-1"), runID, trunkgreen.RebasedBase{
		StagedBaseSHA:    oldBase,
		PreviousBaseSHA:  oldBase,
		EffectiveBaseSHA: oldBase,
		RebasedFromHead:  oldBase,
		RebasedToHead:    oldBase,
		TrunkGreenSeq:    1,
	})
	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settle after the lineage clear: %v", err)
	}
	if _, err := os.Stat(rbPath); !os.IsNotExist(err) {
		t.Fatalf("obsolete receipt still present after settle (stat err %v)", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("settling after the clear recorded a fault: %+v", fault)
		}
		return nil
	})

	hold()
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("second releaseRebasedBaseSettleFaults: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonSettleFailed {
			t.Fatalf("returning lineage fault for the same run = (%v, %+v), want held %s", held, fault, ReasonSettleFailed)
		}
		return nil
	})
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears after return = %d, want 1", got)
	}
}

// staleItemBaseIntermediateRun records a run of item-a between the earlier candidate run and the
// current run. It has no commit of its own and no refs/tillr/runs pin.
func staleItemBaseIntermediateRun(t *testing.T, f refusalLoopFixture, runID string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,'item-a','lane-1','fixture','finished',1,2,'[]',1)`, runID)
		return err
	})
}

// TestStaleItemBaseEarlierPinIsolationSkipsIntermediateNoCommitRun: an intermediate run with no
// commit of its own, newer than the earlier candidate run, gets no spurious refs/tillr/runs pin.
// The earlier run keeps the candidate through its own run pin, and the item pin is left alone.
func TestStaleItemBaseEarlierPinIsolationSkipsIntermediateNoCommitRun(t *testing.T) {
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	runGit(t, f.root, "update-ref", pinRef("run-item-a-a0"), cand)
	staleItemBaseIntermediateRun(t, f, "run-item-a-a05")
	heldRef := "refs/tillr/held/item-a/alert-isolation"
	runGit(t, f.root, "update-ref", heldRef, oldBase)

	if err := l.verifyEarlierCandidatePins(context.Background(), "lane-1", "item-a", "run-item-a-a2", trunkTip); err != nil {
		t.Fatalf("verifyEarlierCandidatePins: %v", err)
	}
	if out, err := exec.Command("git", "-C", f.root, "rev-parse", "--verify", "--quiet", pinRef("run-item-a-a05")).CombinedOutput(); err == nil {
		t.Fatalf("intermediate run got a spurious run pin: %s", out)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef("run-item-a-a0")); got != cand {
		t.Fatalf("earlier run pin = %s, want candidate %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("item pin = %s, want candidate %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", heldRef); got != oldBase {
		t.Fatalf("held ref moved to %s, want %s", got, oldBase)
	}
}

// TestStaleItemBaseEarlierRunPinRestoresMissingItemPin: when the earlier candidate's item pin is
// missing but its own run pin survives, recovery restores the item pin from that run pin. Held
// refs are untouched, and no pin is written for the intermediate run.
func TestStaleItemBaseEarlierRunPinRestoresMissingItemPin(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	runGit(t, f.root, "update-ref", pinRef("run-item-a-a0"), cand)
	runGit(t, f.root, "update-ref", "-d", "refs/tillr/items/item-a")
	staleItemBaseIntermediateRun(t, f, "run-item-a-a05")
	heldRef := "refs/tillr/held/item-a/alert-restore"
	runGit(t, f.root, "update-ref", heldRef, oldBase)

	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a2", "", trunkTip, l.cfg.Now().UTC())
	if !errors.Is(err, errStaleItemBaseRecovered) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want errStaleItemBaseRecovered", err)
	}
	if head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); head != trunkTip {
		t.Fatalf("recovered HEAD = %s, want trunk %s", head, trunkTip)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("restored item pin = %s, want candidate %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef("run-item-a-a0")); got != cand {
		t.Fatalf("earlier run pin = %s, want candidate %s", got, cand)
	}
	if out, err := exec.Command("git", "-C", f.root, "rev-parse", "--verify", "--quiet", pinRef("run-item-a-a05")).CombinedOutput(); err == nil {
		t.Fatalf("intermediate run got a spurious run pin: %s", out)
	}
	if got := runGit(t, f.root, "rev-parse", heldRef); got != oldBase {
		t.Fatalf("held ref moved to %s, want %s", got, oldBase)
	}
}

// TestStaleItemBaseEarlierPinWriteFailureRetainsLane: when restoring the earlier candidate's item
// pin fails, verifyEarlierCandidatePins returns an error that routes through retainUnpreserved. The
// lane is retained and never reset to trunk, its item_base_sha is unchanged, and the candidate's
// run pin survives.
func TestStaleItemBaseEarlierPinWriteFailureRetainsLane(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	runGit(t, f.root, "update-ref", pinRef("run-item-a-a0"), cand)
	runGit(t, f.root, "update-ref", "-d", "refs/tillr/items/item-a")
	// A stale lock file makes the item pin write fail for the lane's repository.
	lockPath := runGit(t, f.root, "rev-parse", "--git-path", "refs/tillr/items/item-a.lock")
	if !filepath.IsAbs(lockPath) {
		lockPath = filepath.Join(f.root, lockPath)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, lockPath, "")

	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if err == nil || errors.Is(err, errStaleItemBaseRecovered) {
		t.Fatalf("settleRebasedBaseForRecovery error = %v, want a retained pin-write failure", err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("lane HEAD moved to %s, want unchanged %s after pin failure", got, head)
	}
	if got := l.laneFile("lane-1", ItemBaseSHAFile); got != trunkTip {
		t.Fatalf("item_base_sha = %s, want unchanged %s", got, trunkTip)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef("run-item-a-a0")); got != cand {
		t.Fatalf("earlier run pin = %s, want candidate %s", got, cand)
	}
}

// staleItemBaseSettleRecord marks the run terminal, the state a finished worker leaves for settlement.
func staleItemBaseSettleRecord(t *testing.T, f refusalLoopFixture, l *Loop, runID string) run.Record {
	t.Helper()
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec
}

// TestCleanStaleItemBaseWorkflowSettleRecoversAfterFaultRelease: a workflow build node on a clean
// stale item base, after its pre-fix settle-failed hold is released once, recovers through
// settleNodeFormat. The node is unjudged, the lane is back on trunk, the earlier candidate pins
// are untouched, no preserved snapshot is written, and the class is recorded.
func TestCleanStaleItemBaseWorkflowSettleRecoversAfterFaultRelease(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	var report strings.Builder
	l.cfg.Report = &report
	runID := "run-item-a-a1"
	heldRef := "refs/tillr/held/item-a/alert-workflow"
	runGit(t, f.root, "update-ref", heldRef, oldBase)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'build', ?, 'blocked')`, runID)
		return err
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, staleItemBaseSettleDetail(trunkTip)); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
		t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
	}
	if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
		t.Fatalf("marked stale-item-base clears = %d, want 1", got)
	}

	rec := staleItemBaseSettleRecord(t, f, l, runID)
	req := run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow:  &Workflow{Name: "build-stale", Version: 1, Stages: []WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}},
		NodeIndex: 0, NodeBaseSHA: oldBase, Attempt: 1, RunRequest: &req,
	}
	var res LoopResult
	var prompt string
	handled, err := l.settleNodeFormat(ctx, d, rec, "RESULT: done\n", oldBase, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want (true, nil)", handled, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id = 'item-a' AND run_id = ?`, runID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "unjudged" {
			t.Fatalf("node outcome = %q, want unjudged", outcome)
		}
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("clean recovery left a fault: %+v", fault)
		}
		return nil
	})
	if head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); head != trunkTip {
		t.Fatalf("recovered HEAD = %s, want trunk %s", head, trunkTip)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("item pin = %s, want earlier candidate %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", heldRef); got != oldBase {
		t.Fatalf("held ref moved to %s, want %s", got, oldBase)
	}
	if out := runGit(t, f.root, "for-each-ref", "--format=%(refname)", preservedPrefix+runID); out != "" {
		t.Fatalf("clean recovery wrote a spurious preserved snapshot: %s", out)
	}
	if !strings.Contains(report.String(), staleBaseNoCandidateClassKey) {
		t.Fatalf("recovery log lacks class %s: %q", staleBaseNoCandidateClassKey, report.String())
	}
}

// TestStaleItemBaseSingleWorkerSettleCleanAndNonCleanOutcomes: with no workflow (decision.Workflow
// is nil), Loop.settle recovers a clean stale-base lane onto trunk without a fault, and holds a
// dirty one once as ReasonStaleBase. The item pin and the held ref stay intact in both cases.
func TestStaleItemBaseSingleWorkerSettleCleanAndNonCleanOutcomes(t *testing.T) {
	cases := map[string]func(worktree string){
		"clean": nil,
		"dirty": func(worktree string) {
			writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, l, oldBase, trunkTip := staleItemBaseLane(t, mutate)
			cand := staleItemBaseEarlierCandidate(t, f, oldBase)
			var report strings.Builder
			l.cfg.Report = &report
			runID := "run-item-a-a1"
			heldRef := "refs/tillr/held/item-a/alert-single"
			runGit(t, f.root, "update-ref", heldRef, oldBase)
			worktree := l.laneTarget("lane-1")
			head := runGit(t, worktree, "rev-parse", "HEAD")
			rec := staleItemBaseSettleRecord(t, f, l, runID)
			d := Decision{
				ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
				RunRequest:  &run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1", Backend: "fixture", NodeID: "build"},
				NodeBaseSHA: oldBase, Attempt: 1,
			}
			outcome := l.settle(ctx, d, rec, "RESULT: done\n", oldBase, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
			if name == "clean" && outcome.err != nil {
				t.Fatalf("clean settle error = %v", outcome.err)
			}
			if name == "dirty" && !errors.Is(outcome.err, errItemFaultHeld) {
				t.Fatalf("dirty settle error = %v, want errItemFaultHeld", outcome.err)
			}
			if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
				t.Fatalf("item pin = %s, want earlier candidate %s", got, cand)
			}
			if got := runGit(t, f.root, "rev-parse", heldRef); got != oldBase {
				t.Fatalf("held ref moved to %s, want %s", got, oldBase)
			}
			if name == "clean" {
				if got := runGit(t, worktree, "rev-parse", "HEAD"); got != trunkTip {
					t.Fatalf("clean single-worker HEAD = %s, want trunk %s", got, trunkTip)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					if fault, held := readFaultsForTest(t, r)["item-a"]; held {
						t.Fatalf("clean single-worker settle recorded a fault: %+v", fault)
					}
					return nil
				})
				if !strings.Contains(report.String(), staleBaseNoCandidateClassKey) {
					t.Fatalf("clean recovery log lacks class %s: %q", staleBaseNoCandidateClassKey, report.String())
				}
				return
			}
			if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
				t.Fatalf("dirty lane HEAD moved to %s, want %s", got, head)
			}
			if _, statErr := os.Stat(filepath.Join(worktree, "scratch.txt")); statErr != nil {
				t.Fatalf("dirty work was removed: %v", statErr)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				fault, held := readFaultsForTest(t, r)["item-a"]
				if !held || fault.Reason != ReasonStaleBase {
					t.Fatalf("item-a fault = (%v, %+v), want one %s hold", held, fault, ReasonStaleBase)
				}
				if !strings.Contains(fault.Detail, staleBaseNoCandidateClassKey) {
					t.Fatalf("ReasonStaleBase detail lacks class %s: %s", staleBaseNoCandidateClassKey, fault.Detail)
				}
				return nil
			})
		})
	}
}

// TestStaleItemBaseWorkflowDirtyNodeHoldsWithoutSettling: a workflow build node on a dirty stale
// item_base_sha lane (an untracked file and no rebased-base receipt) is held by settleNodeFormat
// instead of being settled. The lane keeps its HEAD and file, the item candidate and the run pin
// keep their refs, the run's work is snapshotted, the node is neither judged nor examined, and one
// ReasonStaleBase hold names the no-candidate class.
func TestStaleItemBaseWorkflowDirtyNodeHoldsWithoutSettling(t *testing.T) {
	ctx := context.Background()
	f, l, oldBase, _ := staleItemBaseLane(t, func(worktree string) {
		writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
	})
	cand := staleItemBaseEarlierCandidate(t, f, oldBase)
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	runID := "run-item-a-a1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'build', ?, 'running')`, runID)
		return err
	})
	rec := staleItemBaseSettleRecord(t, f, l, runID)
	req := run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow:  &Workflow{Name: "build-stale", Version: 1, Stages: []WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}},
		NodeIndex: 0, NodeBaseSHA: oldBase, Attempt: 1, RunRequest: &req,
	}
	var res LoopResult
	var prompt string
	handled, err := l.settleNodeFormat(ctx, d, rec, "RESULT: done\n", oldBase, &res, false, &prompt)
	if !handled || !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settleNodeFormat = (%v, %v), want (true, errItemFaultHeld)", handled, err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("dirty lane HEAD moved to %s, want %s", got, head)
	}
	if _, statErr := os.Stat(filepath.Join(worktree, "scratch.txt")); statErr != nil {
		t.Fatalf("untracked work was removed: %v", statErr)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/items/item-a"); got != cand {
		t.Fatalf("item candidate ref = %s, want retained %s", got, cand)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(runID)); got != head {
		t.Fatalf("run pin = %s, want lane HEAD %s", got, head)
	}
	if out := runGit(t, f.root, "for-each-ref", "--format=%(refname)", preservedPrefix+runID); out == "" {
		t.Fatalf("dirty hold wrote no preserved snapshot for %s", runID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id = 'item-a' AND run_id = ?`, runID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "running" {
			t.Fatalf("node outcome = %q, want unchanged running", outcome)
		}
		var examined int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, examinationDoneKind, runID).Scan(&examined); err != nil {
			return err
		}
		if examined != 0 {
			t.Fatalf("dirty hold marked the run examined (%d events)", examined)
		}
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held || fault.Reason != ReasonStaleBase {
			t.Fatalf("item-a fault = (%v, %+v), want one %s hold", held, fault, ReasonStaleBase)
		}
		if !strings.Contains(fault.Detail, staleBaseNoCandidateClassKey) {
			t.Fatalf("dirty node hold detail lacks class %s: %s", staleBaseNoCandidateClassKey, fault.Detail)
		}
		return nil
	})
}

// TestStaleItemBaseAutomaticClearReleasesInactiveExamination: the one automatic clear of a
// pre-fix stale item_base_sha hold releases the examination of its run when the run is inactive
// (D-OD15 rule 5): the dead owner and the claim are released, and one examinationReleasedKind
// event records it. When the run is still active, the fault clears once but the owner and the
// claim stay, and no release event is written.
func TestStaleItemBaseAutomaticClearReleasesInactiveExamination(t *testing.T) {
	cases := []struct {
		name   string
		active bool
	}{{"inactive run", false}, {"active run", true}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, oldBase, trunkTip := staleItemBaseLane(t, nil)
			runID := "run-item-a-a1"
			req := run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
			owner, err := l.currentLoopOwner()
			if err != nil {
				t.Fatalf("currentLoopOwner: %v", err)
			}
			owner.PID = 2147483647
			fixtureWrite(t, f, func(tx *store.Tx) error {
				at := l.cfg.Now()
				work := pendingWork{Decision: Decision{ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &req}, BaseSHA: oldBase}
				if err := appendEffect(tx, dispatchStartedKind, runID, work, at); err != nil {
					return err
				}
				if err := appendEffect(tx, examinationClaimedKind, runID, owner, at); err != nil {
					return err
				}
				return appendEffect(tx, examinationOwnerKind, runID, owner, at)
			})
			if tc.active {
				l.mu.Lock()
				l.active[runID] = true
				l.mu.Unlock()
			}
			if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, staleItemBaseSettleDetail(trunkTip)); err != nil {
				t.Fatalf("holdItemFault: %v", err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				works, err := readPending(r)
				if err != nil {
					return err
				}
				w := works["item-a"]
				if w == nil || !w.Examining || w.Examiner == nil {
					t.Fatalf("seeded examination = %+v, want Examining with an Examiner", w)
				}
				return nil
			})

			if err := l.releaseRebasedBaseSettleFaults(ctx); err != nil {
				t.Fatalf("releaseRebasedBaseSettleFaults: %v", err)
			}
			if got := countStaleItemBaseClears(t, f, "item-a"); got != 1 {
				t.Fatalf("marked stale-item-base clears = %d, want 1", got)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				if fault, held := readFaultsForTest(t, r)["item-a"]; held {
					t.Fatalf("pre-fix stale item_base_sha hold still active: %+v", fault)
				}
				var released int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, examinationReleasedKind, runID).Scan(&released); err != nil {
					return err
				}
				works, err := readPending(r)
				if err != nil {
					return err
				}
				w := works["item-a"]
				if w == nil {
					t.Fatalf("pending work for item-a is gone after the clear")
				}
				if tc.active {
					if released != 0 {
						t.Fatalf("active run got %d examinationReleasedKind events, want 0", released)
					}
					if !w.Examining || w.Examiner == nil {
						t.Fatalf("active run lost its examination: Examining=%v Examiner=%v", w.Examining, w.Examiner)
					}
					return nil
				}
				if released != 1 {
					t.Fatalf("inactive run got %d examinationReleasedKind events, want 1", released)
				}
				if w.Examining || w.Examiner != nil {
					t.Fatalf("inactive run kept its examination: Examining=%v Examiner=%v", w.Examining, w.Examiner)
				}
				return nil
			})
		})
	}
}

func TestSettleRebasedBasePrunesClearedFault(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")

	// Create a staged_base_sha that is not an ancestor of rebased_from_head (base),
	// while effective_base_sha is base (an ancestor of HEAD and trunk).
	runGit(t, f.root, "checkout", "-q", "-b", "side-mismatch", base)
	writeForkFile(t, filepath.Join(f.root, "mismatch.txt"), "mismatch\n")
	runGit(t, f.root, "add", "mismatch.txt")
	runGit(t, f.root, "commit", "-qm", "unrelated staged base")
	badStagedSHA := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")

	runID := "run-item-a-a1"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    badStagedSHA,
		PreviousBaseSHA:  base,
		EffectiveBaseSHA: base,
		RebasedFromHead:  base,
		RebasedToHead:    base,
		TrunkGreenSeq:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rbPath := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(rbPath, rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Before clear-fault, settleRebasedBase refuses with ReasonStaleBase and keeps the file.
	if _, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, base, l.cfg.Now().UTC()); err == nil {
		t.Fatal("expected settleRebasedBase to fail before fault clear")
	}
	if _, statErr := os.Stat(rbPath); statErr != nil {
		t.Fatalf("expected %s to remain before fault clear: %v", rbPath, statErr)
	}

	// Record and clear a settle-failed fault mentioning rebased-base.json for this run.
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed,
		"rebased-base.json for run "+runID+" has a stale base"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	var faults map[string]ItemFault
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		faults, err = ReadItemFaults(r)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := ClearItemFaultHoldBy(tx, "item-a", faults["item-a"].Seq, l.cfg.Now().UTC(), "operator")
		return err
	})

	// After clear-fault, settleRebasedBase prunes the stale rebased-base.json and succeeds.
	if _, err := l.settleRebasedBase(ctx, "lane-1", "item-a", runID, base, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBase after clear-fault = %v, want nil", err)
	}
	if _, statErr := os.Stat(rbPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected cleared %s to be pruned, stat err = %v", rbPath, statErr)
	}
}
