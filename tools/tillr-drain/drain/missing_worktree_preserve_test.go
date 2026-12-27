package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func assertMissingWorktreeRetry(t *testing.T, f refusalLoopFixture, l *Loop, rec run.Record) {
	t.Helper()
	next := planEntryFor(t, l, rec.ItemID).decision
	if next.Action != ActionRetry || next.ItemID != rec.ItemID || next.SupersedesRunID != rec.RunID || next.RunRequest == nil || next.RunRequest.RunID == rec.RunID {
		t.Fatalf("next plan = %+v, want a new retry of %s for %s", next, rec.RunID, rec.ItemID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		retries, err := readRetriesForItems(r, []string{rec.ItemID})
		if err != nil {
			return err
		}
		if retry := retries[rec.ItemID]; retry.RetryID != next.RetryID || retry.RequestedBy != selfheal.RetryBy {
			t.Fatalf("retry authorization = %+v, want drain self-heal authorization for %s", retry, next.RetryID)
		}
		return nil
	})
}

func readMissingWorktreeSettled(t *testing.T, f refusalLoopFixture, runID string) (MissingWorktreeSettled, bool) {
	t.Helper()
	var rec MissingWorktreeSettled
	var found bool
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		err := r.QueryRow(
			`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			missingWorktreeSettledKind, runID,
		).Scan(&raw)
		if err != nil {
			return nil
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		found = true
		return nil
	})
	return rec, found
}

// TestEndedRunWithMissingWorktreeSettlesWithoutPreserveFailedAndOffersItemAgain
// verifies that an ended run whose lane worktree no longer exists settles without a
// preserve-failed fault, auto-clears any stale preserve-failed hold on a missing
// worktree, records whether work was kept (via a preserved ref or recorded candidate,
// or not kept and why), and offers the item again on the next pass.
func TestEndedRunWithMissingWorktreeSettlesWithoutPreserveFailedAndOffersItemAgain(t *testing.T) {
	ctx := context.Background()

	t.Run("no-preserved-ref-or-candidate", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		lane := d.LaneID
		wt := l.laneTarget(lane)

		// Remove the lane worktree while leaving the lane directory (brief/logs) intact,
		// and record a pre-existing preserve-failed hold as on the two stuck items.
		runGit(t, f.root, "worktree", "remove", "--force", wt)
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still exists after remove: %v", err)
		}
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: lane}, ReasonPreserveFailed, "lane worktree "+wt+" has no .git"); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}

		// Automatic recovery clears the stale preserve-failed hold with no operator command.
		if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
			t.Fatalf("releaseMissingWorktreePreserveFaults: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if f, held := faults[d.ItemID]; held {
				t.Fatalf("preserve-failed hold was not cleared automatically: %+v", f)
			}
			return nil
		})

		// Settle the ended run: must succeed with no preserve-failed fault.
		p := planEntryFor(t, l, d.ItemID)
		if p.decision.Action != ActionSettle {
			t.Fatalf("plan after auto-clear = %+v, want ActionSettle", p.decision)
		}
		ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("claim examination: %v / %v", ok, err)
		}
		l.launchExamination(ctx, p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
		done := receiveHandoffCompletion(t, l)
		l.examinations.Wait()
		if done.outcome.err != nil || done.outcome.stop != "" {
			t.Fatalf("settlement failed on missing worktree: stop=%q err=%v", done.outcome.stop, done.outcome.err)
		}

		// No preserve-failed fault is recorded; missing-worktree record says work was not kept.
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, held := faults[d.ItemID]; held {
				t.Fatalf("unexpected item fault after settlement: %+v", fault)
			}
			works, err := readPending(r)
			if err != nil {
				return err
			}
			if w := works[d.ItemID]; w == nil || !w.Done {
				t.Fatalf("pending work = %+v, want Done=true", w)
			}
			return nil
		})
		settled, ok := readMissingWorktreeSettled(t, f, rec.RunID)
		if !ok {
			t.Fatalf("missing %s event for %s", missingWorktreeSettledKind, rec.RunID)
		}
		if settled.WorkKept || !strings.Contains(settled.Reason, "no preserved ref or recorded candidate") {
			t.Fatalf("missing-worktree record = %+v, want WorkKept=false with reason", settled)
		}

		// The item is offered again on the next pass.
		assertMissingWorktreeRetry(t, f, l, rec)
	})

	t.Run("preserved-ref-kept", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		lane := d.LaneID
		wt := l.laneTarget(lane)

		// Preserve the work first, then remove the worktree so only the preserved ref remains.
		if err := l.preserveWork(ctx, lane, rec.RunID, "saved before worktree gone"); err != nil {
			t.Fatalf("preserveWork: %v", err)
		}
		runGit(t, f.root, "worktree", "remove", "--force", wt)

		p := planEntryFor(t, l, d.ItemID)
		if p.decision.Action != ActionSettle {
			t.Fatalf("plan = %+v, want ActionSettle", p.decision)
		}
		ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("claim examination: %v / %v", ok, err)
		}
		l.launchExamination(ctx, p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
		done := receiveHandoffCompletion(t, l)
		l.examinations.Wait()
		if done.outcome.err != nil || done.outcome.stop != "" {
			t.Fatalf("settlement failed: stop=%q err=%v", done.outcome.stop, done.outcome.err)
		}

		settled, ok := readMissingWorktreeSettled(t, f, rec.RunID)
		if !ok {
			t.Fatalf("missing %s event for %s", missingWorktreeSettledKind, rec.RunID)
		}
		if !settled.WorkKept || settled.KeptRef != preservedPrefix+rec.RunID {
			t.Fatalf("missing-worktree record = %+v, want WorkKept=true with preserved ref", settled)
		}
		assertMissingWorktreeRetry(t, f, l, rec)
	})

	t.Run("recorded-candidate-kept", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		lane := d.LaneID
		wt := l.laneTarget(lane)
		head := runGit(t, wt, "rev-parse", "HEAD")

		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, candidateReadyKind, rec.RunID, Candidate{
				ItemID: d.ItemID, LaneID: lane, RunID: rec.RunID,
				Worktree: wt, BaseSHA: head, HeadSHA: head,
			}, l.cfg.Now())
		})
		runGit(t, f.root, "worktree", "remove", "--force", wt)

		if err := l.preserveWork(ctx, lane, rec.RunID, "settled with recorded candidate"); err != nil {
			t.Fatalf("preserveWork on missing worktree with candidate: %v", err)
		}
		settled, ok := readMissingWorktreeSettled(t, f, rec.RunID)
		if !ok {
			t.Fatalf("missing %s event for %s", missingWorktreeSettledKind, rec.RunID)
		}
		if !settled.WorkKept || settled.CandidateHeadSHA != head {
			t.Fatalf("missing-worktree record = %+v, want WorkKept=true with CandidateHeadSHA=%s", settled, head)
		}
	})
}

// TestLaneIsNotReapedWhileRunAwaitsPreservation verifies that a lane holding an ended
// run that still awaits preservation (whether after a dead examiner or while held on
// preserve-failed) is not reaped to idle and its worktree is not collected before its
// work is kept.
func TestLaneIsNotReapedWhileRunAwaitsPreservation(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.WorktreeCountOverride = 1

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if p.decision.ItemID != "item-a" {
		t.Fatalf("first plan = %+v, want item-a", p.decision)
	}
	deadOwnerClaim(t, f, l, p)
	id := p.decision.RunRequest.RunID
	lane := p.decision.LaneID
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); os.IsNotExist(err) {
		runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	}
	writeForkFile(t, filepath.Join(wt, "unpreserved.txt"), "important work\n")

	dead, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	dead.PID = 2147483647

	// Record normal-exit and a dead examiner holding the lane with no candidate and
	// no preservation event yet.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		if err := applyTerminal(tx, run.Record{
			RunID: id, ItemID: "item-a", LaneID: lane, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at, FinishedAt: at,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationOwnerKind, id, dead, l.cfg.Now()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'leased', run_id = ?, leased_until = NULL WHERE lane_id = ?`, run.LaneStateLeased, id, lane)
		return err
	})

	next := f.loop(t, &recordingSteps{}, &itemContentStager{})
	next.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	next.cfg.ItemWorktrees = true
	next.cfg.WorktreeCountOverride = 1

	// Reaping dead loop runs must clear the dead examiner without reaping the lane
	// or emitting drain.lane-released(cause=reap).
	var gen string
	if _, err := next.reapDeadAndExpired(ctx, next.cfg.Now().UTC(), &gen); err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if state, runID, _ := laneRow(t, f, lane); state != run.LaneStateLeased || runID != id {
		t.Fatalf("lane after reap = %s/%s, want leased to %s while awaiting preservation", state, runID, id)
	}
	if got := laneReleases(t, f, id); len(got) != 0 {
		t.Fatalf("laneReleases after reap = %v, want none while awaiting preservation", got)
	}

	// Idle worktree collection under a tight bound must also leave the worktree intact.
	if _, err := next.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(wt, "unpreserved.txt")); err != nil || string(raw) != "important work\n" {
		t.Fatalf("worktree work was removed or altered before preservation: %q / %v", raw, err)
	}

	// The replacement loop can still claim and settle the run on its retained lane.
	plans := mustPlan(t, next)
	if len(plans) == 0 || plans[0].decision.ItemID != "item-a" || plans[0].decision.Action != ActionSettle {
		t.Fatalf("replacement plan = %+v, want ActionSettle for item-a", plans)
	}
	ok, _, err := next.applyPlan(ctx, plans[0], base, next.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("replacement applyPlan on retained preservation lease: ok=%v err=%v", ok, err)
	}
}

// TestEndedRunHeldOnFaultDoesNotCountTowardRunningAgentLimit verifies that an ended
// run held on an item fault (such as preserve-failed) does not consume a slot of the
// running-agent limit, whether its lane lease is still held or already idle.
func TestEndedRunHeldOnFaultDoesNotCountTowardRunningAgentLimit(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.ItemWorktrees = true
	l.cfg.Lanes = []string{"lane-1"} // running-agent limit = 1

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if p.decision.ItemID != "item-a" {
		t.Fatalf("first plan = %+v, want item-a", p.decision)
	}
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch item-a: ok=%v err=%v", ok, err)
	}
	runID := p.decision.RunRequest.RunID
	lane := p.decision.LaneID

	// End item-a's run with normal-exit, keep its examination lease unbounded, and hold
	// item-a on preserve-failed.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		if err := applyTerminal(tx, run.Record{
			RunID: runID, ItemID: "item-a", LaneID: lane, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at, FinishedAt: at,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'leased', run_id = ?, leased_until = NULL WHERE lane_id = ?`, run.LaneStateLeased, runID, lane)
		return err
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: lane}, ReasonPreserveFailed, "lane worktree missing"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}

	checkNotCounted := func(label string) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			works, byRun, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			active, err := collectActiveOrdinaryAgents(r, l.cfg.Now(), works, byRun, nil)
			if err != nil {
				return err
			}
			if len(active) != 0 {
				t.Fatalf("%s: collectActiveOrdinaryAgents = %v, want empty (ended fault-held run must not count)", label, active)
			}
			return nil
		})
		planB := planFor(t, l, "item-b")
		if planB.Action != ActionDispatch {
			t.Fatalf("%s: item-b planned %+v, want ActionDispatch (not deferred on agent-limit)", label, planB)
		}
	}

	// Case 1: examination lease still held with leased_until = NULL.
	checkNotCounted("leased-unbounded")

	// Case 2: lane lease is idle while !work.Done and preserve-failed fault is active.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'free', run_id = NULL, leased_until = NULL WHERE lane_id = ?`, run.LaneStateIdle, lane)
		return err
	})
	checkNotCounted("lane-idle-pending")
}

func TestReleasePreserveStageFaultsClearsWhenBoundsClearedOrWorktreeRemoved(t *testing.T) {
	ctx := context.Background()

	assertFaultActive := func(t *testing.T, f refusalLoopFixture, itemID string, want bool) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			_, held := faults[itemID]
			if held != want {
				t.Fatalf("fault held for %s = %v, want %v (%+v)", itemID, held, want, faults[itemID])
			}
			return nil
		})
	}

	t.Run("root-gitignore-clears-stage-failed", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		l.cfg.PostLanding.Preservation.MaxUntrackedFileBytes = 15
		wt := l.laneTarget(d.LaneID)
		big := filepath.Join(wt, "tools", "drain.test")
		if err := os.MkdirAll(filepath.Dir(big), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(big, []byte("0123456789abcdefghij"), 0o644); err != nil {
			t.Fatal(err)
		}
		const detail = "preserve workflow lane: untracked files left unsaved and on disk (a 20-byte file exceeds 15 bytes): 1 files, 20 bytes, top directories tools"
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonStageFailed, detail); err != nil {
			t.Fatal(err)
		}

		// Still over bound: must stay held.
		if err := l.releasePreserveStageFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertFaultActive(t, f, d.ItemID, true)

		// Updating root .gitignore ignores *.test even on older lane worktrees.
		if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte("*.test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if over, overErr := l.lanepoolHost().UntrackedOverBound(ctx, d.LaneID); overErr != nil || over != "" {
			t.Fatalf("UntrackedOverBound after .gitignore = (%q, %v)", over, overErr)
		}
		if err := l.releasePreserveStageFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertFaultActive(t, f, d.ItemID, false)
	})

	t.Run("removed-file-clears-and-unrelated-stage-failed-stays", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		l.cfg.PostLanding.Preservation.MaxUntrackedFileBytes = 15
		wt := l.laneTarget(d.LaneID)
		big := filepath.Join(wt, "tools", "artifact.bin")
		if err := os.MkdirAll(filepath.Dir(big), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(big, []byte("0123456789abcdefghij"), 0o644); err != nil {
			t.Fatal(err)
		}
		const detail = "preserve workflow lane: untracked files left unsaved and on disk (a 20-byte file exceeds 15 bytes): 1 files, 20 bytes, top directories tools"
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonStageFailed, detail); err != nil {
			t.Fatal(err)
		}
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-b", LaneID: d.LaneID}, ReasonStageFailed, "stage: unrelated error"); err != nil {
			t.Fatal(err)
		}

		if err := os.Remove(big); err != nil {
			t.Fatal(err)
		}
		if err := l.releasePreserveStageFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertFaultActive(t, f, d.ItemID, false)
		assertFaultActive(t, f, "item-b", true)
	})

	t.Run("missing-worktree-clears-stage-failed", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		wt := l.laneTarget(d.LaneID)
		runGit(t, f.root, "worktree", "remove", "--force", wt)
		const detail = "preserve workflow lane: untracked files left unsaved and on disk (a 16-byte file exceeds 8 bytes): 1 files, 16 bytes, top directories tools"
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonStageFailed, detail); err != nil {
			t.Fatal(err)
		}
		if err := l.releasePreserveStageFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertFaultActive(t, f, d.ItemID, false)
	})

	t.Run("empty-cherry-pick-clears-stage-failed", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		const detail = "apply preserved work: applying preserved commit (1f215ef9c4ab9220d9053f2294368a58931540fb..cedd191c956d7e1c8751f6eea31efba4286bdaff): git cherry-pick 1f215ef9c4ab9220d9053f2294368a58931540fb..cedd191c956d7e1c8751f6eea31efba4286bdaff in /tmp/wt: exit status 1: The previous cherry-pick is now empty, possibly due to conflict resolution."
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonStageFailed, detail); err != nil {
			t.Fatal(err)
		}
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-b", LaneID: d.LaneID}, ReasonStageFailed, "stage: unrelated error"); err != nil {
			t.Fatal(err)
		}

		if err := l.releasePreserveStageFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertFaultActive(t, f, d.ItemID, false)
		assertFaultActive(t, f, "item-b", true)
	})
}

// TestPreStageSingleWorkerTimedOutRunSettlesWithoutSettleFailed verifies that a
// single-worker@v1 item whose run ended before a lane worktree .git was ever created
// (timed-out / failed-to-start / interrupted, including with ResumeAfterRestart or an
// empty worktree dir, and with a pre-existing stale settle-failed "has no .git" hold)
// settles cleanly as missing-worktree-settled instead of looping on settle-failed.
func TestPreStageSingleWorkerTimedOutRunSettlesWithoutSettleFailed(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name               string
		state              string
		createEmptyWTDir   bool
		resumeAfterRestart bool
		seedSettleFailed   bool
	}{
		{
			name:             "timed-out-no-worktree-dir",
			state:            run.StateTimedOut,
			seedSettleFailed: true,
		},
		{
			name:             "failed-to-start-empty-worktree-dir",
			state:            run.StateFailedToStart,
			createEmptyWTDir: true,
		},
		{
			name:               "interrupted-resume-after-restart-missing-worktree",
			state:              run.StateInterrupted,
			resumeAfterRestart: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, d, rec := savedFixture(t)
			// Drain machinery faults are admitted to the universal mechanic seat.
			if l.cfg.Policy.Seats == nil {
				l.cfg.Policy.Seats = map[string]string{}
			}
			l.cfg.Policy.Seats[item.SeatMechanic] = "fixture"
			lane := d.LaneID
			wt := l.laneTarget(lane)

			// Mark item explicitly on single-worker@v1 and update the terminal run state
			// to simulate a pre-stage timeout/failure before worktree creation.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET workflow = 'single-worker@v1' WHERE item_id = ?`, d.ItemID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE runs SET state = ? WHERE run_id = ?`, tc.state, rec.RunID); err != nil {
					return err
				}
				return nil
			})

			// Remove the lane worktree so no .git exists on disk (as when WarmPool.claimSlot
			// deadlocked before checkout).
			runGit(t, f.root, "worktree", "remove", "--force", wt)
			if tc.createEmptyWTDir {
				if err := os.MkdirAll(wt, 0o755); err != nil {
					t.Fatalf("MkdirAll empty worktree dir: %v", err)
				}
			}

			if tc.seedSettleFailed {
				// Seed the stale derived hold without admitting a live investigation: the
				// missing-worktree reconciliation below is what proves this hold stale.
				fault := ItemFault{ItemID: d.ItemID, RunID: rec.RunID, LaneID: lane, Reason: ReasonSettleFailed, Detail: "settle: lane worktree " + wt + " has no .git (stat " + filepath.Join(wt, ".git") + ": no such file or directory)"}
				fault.DeclareClearingFact()
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := l.writeItemFaultRowsTx(tx, fault)
					return err
				})
				if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
					t.Fatalf("releaseMissingWorktreePreserveFaults: %v", err)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					faults, err := ReadItemFaults(r)
					if err != nil {
						return err
					}
					if fault, held := faults[d.ItemID]; held {
						t.Fatalf("stale settle-failed hold was not cleared automatically: %+v", fault)
					}
					return nil
				})
			}

			p := mustPlan(t, l)[0]
			if p.decision.Action != ActionSettle {
				t.Fatalf("plan = %+v, want ActionSettle", p.decision)
			}
			ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("claim examination: ok=%v err=%v", ok, err)
			}
			if tc.resumeAfterRestart {
				work.ResumeAfterRestart = true
			}
			l.launchExamination(ctx, p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
			done := receiveHandoffCompletion(t, l)
			l.examinations.Wait()
			if done.outcome.err != nil || done.outcome.stop != "" {
				t.Fatalf("pre-stage settlement failed: stop=%q err=%v", done.outcome.stop, done.outcome.err)
			}

			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if fault, held := faults[d.ItemID]; held {
					t.Fatalf("unexpected fault after pre-stage settlement: %+v", fault)
				}
				works, err := readPending(r)
				if err != nil {
					return err
				}
				if w := works[d.ItemID]; w == nil || !w.Done {
					t.Fatalf("pending work = %+v, want Done=true", w)
				}
				return nil
			})

			settled, ok := readMissingWorktreeSettled(t, f, rec.RunID)
			if !ok {
				t.Fatalf("missing %s event for %s", missingWorktreeSettledKind, rec.RunID)
			}
			if settled.WorkKept {
				t.Fatalf("missing-worktree record = %+v, want WorkKept=false", settled)
			}

			// The interrupted resume is reoffered as ordinary work; terminal
			// unjudged runs receive an automatic retry authorization.
			if tc.resumeAfterRestart {
				next := mustPlan(t, l)[0].decision
				if next.Action != ActionDispatch || next.ItemID != d.ItemID {
					t.Fatalf("next plan = %+v, want ActionDispatch for %s", next, d.ItemID)
				}
			} else {
				assertMissingWorktreeRetry(t, f, l, rec)
			}
		})
	}
}

// recreatingStager stages like production: after the fixture stage it rebuilds a lane
// worktree that settlement removed, as LaneStager.ensureWorktree does before dispatch.
// It records each staged item so a test can see which items reached dispatch.
type recreatingStager struct {
	l        *Loop
	root     string
	laneRoot string
	staged   *[]string
	// onStaged, when set, runs after each staging so a test can end its run.
	onStaged func(itemID string)
}

func (s recreatingStager) Stage(ctx context.Context, spec StageSpec) error {
	if s.staged != nil {
		*s.staged = append(*s.staged, spec.ItemID)
	}
	if err := s.stage(ctx, spec); err != nil {
		return err
	}
	if s.onStaged != nil {
		s.onStaged(spec.ItemID)
	}
	return nil
}

func (s recreatingStager) stage(ctx context.Context, spec StageSpec) error {
	inner := &itemContentStager{root: s.root, laneRoot: s.laneRoot}
	if err := inner.Stage(ctx, spec); err != nil {
		return err
	}
	wt := s.l.laneTarget(spec.LaneID)
	if _, err := os.Stat(filepath.Join(wt, ".git")); err == nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", s.root, "worktree", "add", "--force",
		"-B", LaneBranch(s.laneRoot, spec.LaneID), wt, spec.BaseSHA)
	cmd.Env = clearGitRepoEnv(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("recreate lane worktree %s: %w: %s", wt, err, out)
	}
	return nil
}

// settledMissingWorktreeCount counts drain.missing-worktree-settled events for runID.
func settledMissingWorktreeCount(t *testing.T, f refusalLoopFixture, runID string) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT COUNT(*) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`,
			missingWorktreeSettledKind, runID,
		).Scan(&n)
	})
	return n
}

// TestMissingWorktreeSettlementContinuesOtherItems drives the loop: settling a run whose
// candidate worktree is missing is lane-local, so the other pending item still dispatches
// in the same pass, and the settled run is examined once and never again.
func TestMissingWorktreeSettlementContinuesOtherItems(t *testing.T) {
	ctx := context.Background()
	f, l, d, rec := savedFixtureWith(t, "item-a", "item-b")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	candidate := Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID, Worktree: l.laneTarget(d.LaneID), BaseSHA: base, HeadSHA: l.headOf(ctx, d.LaneID)}
	runGit(t, f.root, "worktree", "remove", "--force", l.laneTarget(d.LaneID))
	var staged []string
	runCtx, cancel := context.WithTimeout(ctx, hangGuard)
	defer cancel()
	// item-b's dispatch is the observed effect; end the run there.
	stager := recreatingStager{l: l, root: f.root, laneRoot: f.laneRoot, staged: &staged}
	stager.onStaged = func(itemID string) {
		if itemID == "item-b" {
			cancel()
		}
	}
	l.cfg.Stage = stager

	// Settle the examination of the candidate whose worktree is gone.
	work := &pendingWork{Decision: d, Candidate: &candidate, BaseSHA: base, Examining: true}
	outcome := l.runCandidateExamination(ctx, work, &LoopResult{}, &PassTiming{})
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settlement is not lane-local: stop=%q err=%v", outcome.stop, outcome.err)
	}
	if _, ok := readMissingWorktreeSettled(t, f, rec.RunID); !ok {
		t.Fatalf("missing %s event for %s", missingWorktreeSettledKind, rec.RunID)
	}

	if _, err := l.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("loop after lane-local settlement: %v", err)
	}
	if !slices.Contains(staged, "item-b") {
		t.Fatalf("item-b was not dispatched after settlement; staged=%v", staged)
	}
	if n := settledMissingWorktreeCount(t, f, rec.RunID); n != 1 {
		t.Fatalf("settled run recorded %d times, want 1", n)
	}
}

func TestHeadlessCandidateFaultClearsAndDoesNotRederive(t *testing.T) {
	for _, reason := range []string{ReasonSettleFailed, ReasonCandidateMismatch} {
		t.Run(reason, func(t *testing.T) {
			ctx := context.Background()
			f, l, d, rec := savedFixture(t)
			assertNoFault := func() {
				t.Helper()
				fixtureRead(t, f, func(r *store.Reader) error {
					faults, err := ReadItemFaults(r)
					if err != nil {
						return err
					}
					if fault, held := faults[d.ItemID]; held {
						t.Fatalf("unexpected active fault: %+v", fault)
					}
					return nil
				})
			}
			wt := l.laneTarget(d.LaneID)
			runGit(t, wt, "add", "base.txt")
			runGit(t, wt, "commit", "-qm", "candidate before HEAD loss")
			head := runGit(t, wt, "rev-parse", "HEAD")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			candidate := Candidate{
				ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID,
				Worktree: wt, BaseSHA: base, HeadSHA: head,
			}
			runGit(t, f.root, "update-ref", pinRef(rec.RunID), head)
			if err := appendJudgment(ctx, f.storePath, candidateReadyKind, "run", rec.RunID, candidate, l.cfg.Now()); err != nil {
				t.Fatal(err)
			}
			if err := l.holdItemFault(ctx, candidate, reason, "git rev-parse HEAD: unknown revision or path not in the working tree"); err != nil {
				t.Fatal(err)
			}

			headPath := runGit(t, wt, "rev-parse", "--git-path", "HEAD")
			if !filepath.IsAbs(headPath) {
				headPath = filepath.Join(wt, headPath)
			}
			if err := os.Remove(headPath); err != nil {
				t.Fatal(err)
			}
			if !l.laneWorktreeMissing(d.LaneID) {
				t.Fatal("worktree with no HEAD was not classified as missing")
			}
			if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
				t.Fatalf("releaseMissingWorktreePreserveFaults: %v", err)
			}
			assertNoFault()

			// Settlement is lane-local, so the same run dispatches the item again. The
			// fixture's steps make no commit there; end the run at that dispatch.
			runCtx, cancel := context.WithTimeout(ctx, hangGuard)
			defer cancel()
			stager := recreatingStager{l: l, root: f.root, laneRoot: f.laneRoot}
			stager.onStaged = func(string) { cancel() }
			l.cfg.Stage = stager
			if _, err := l.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("settling headless candidate after automatic clear: %v", err)
			}
			assertNoFault()
			settled, ok := readMissingWorktreeSettled(t, f, rec.RunID)
			if !ok {
				t.Fatalf("missing %s event after headless candidate settlement", missingWorktreeSettledKind)
			}
			if !settled.WorkKept || settled.CandidateHeadSHA != head {
				t.Fatalf("missing-worktree record = %+v, want candidate %s kept", settled, head)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				works, err := readPending(r)
				if err != nil {
					return err
				}
				// The settled candidate must not stay attached to pending work; a fresh
				// dispatch of the item is the lane-local continuation and is allowed.
				if work := works[d.ItemID]; work != nil && work.Candidate != nil && work.Candidate.RunID == rec.RunID {
					t.Fatalf("headless candidate remains pending after settlement: %+v", work)
				}
				return nil
			})
		})
	}
}

// TestDeskRoadmapMissingWorktreeSettlesWithoutSettleFailedLoop verifies that a
// desk-roadmap item whose run ended (e.g. timed out + restart, or failed designer
// resume) with no recorded candidate and a worktree without .git settles cleanly
// instead of looping on settle-failed in recordDesigner or replaceFailedDesigner.
func TestDeskRoadmapMissingWorktreeSettlesWithoutSettleFailedLoop(t *testing.T) {
	ctx := context.Background()

	t.Run("timed-out-restart", func(t *testing.T) {
		f, l := passFixture(t, "item-roadmap")
		l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
		setDesignFence(t, f, "item-roadmap", "docs/tillr/roadmap.md")

		plan := mustPlan(t, l)[0]
		if !strings.HasPrefix(plan.decision.LaneID, "desk-roadmap") || plan.decision.DeskDocument != "docs/tillr/roadmap.md" {
			t.Fatalf("plan = %+v, want desk-roadmap* for docs/tillr/roadmap.md", plan.decision)
		}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
			t.Fatalf("apply: %v / %v", ok, err)
		}
		d := plan.decision
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
		rec := run.Record{
			RunID:        d.RunRequest.RunID,
			ItemID:       d.ItemID,
			LaneID:       d.LaneID,
			Backend:      "fixture",
			State:        run.StateTimedOut,
			EndCause:     run.EndTimeLimit,
			StartedAt:    l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			FinishedAt:   l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			ArtifactRefs: []run.ArtifactRef{},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		wt := l.laneTarget(d.LaneID)
		_ = os.RemoveAll(wt)

		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonSettleFailed, "settle: lane worktree "+wt+" has no .git (stat "+filepath.Join(wt, ".git")+": no such file or directory)"); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
		if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
			t.Fatalf("releaseMissingWorktreePreserveFaults: %v", err)
		}

		p := planEntryFor(t, l, d.ItemID)
		if p.decision.Action != ActionSettle {
			t.Fatalf("plan after auto-clear = %+v, want ActionSettle", p.decision)
		}
		ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("claim examination: ok=%v err=%v", ok, err)
		}
		work.ResumeAfterRestart = true
		l.launchExamination(ctx, p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
		done := receiveHandoffCompletion(t, l)
		l.examinations.Wait()
		if done.outcome.err != nil || done.outcome.stop != "" {
			t.Fatalf("desk-roadmap settlement failed on missing worktree: stop=%q err=%v", done.outcome.stop, done.outcome.err)
		}

		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, held := faults[d.ItemID]; held {
				t.Fatalf("unexpected fault after desk-roadmap settlement: %+v", fault)
			}
			works, err := readPending(r)
			if err != nil {
				return err
			}
			if w := works[d.ItemID]; w == nil || !w.Done {
				t.Fatalf("pending work = %+v, want Done=true", w)
			}
			return nil
		})

		assertMissingWorktreeRetry(t, f, l, rec)
	})

	t.Run("failed-designer-resume", func(t *testing.T) {
		f, l := passFixture(t, "item-roadmap")
		l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
		setDesignFence(t, f, "item-roadmap", "docs/tillr/roadmap.md")

		plan := mustPlan(t, l)[0]
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
			t.Fatalf("apply: %v / %v", ok, err)
		}
		d := plan.decision
		d.DesignerReason = "resumed-desk"
		d.DesignerSessionID = "sess-1"
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
		logPath := filepath.Join(t.TempDir(), "run.jsonl")
		if err := os.WriteFile(logPath, []byte(`{"type":"session","id":"sess-1"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{
			RunID:      d.RunRequest.RunID,
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			Backend:    "fixture",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			EndCause:   run.EndNormalExit,
			StartedAt:  l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			ArtifactRefs: []run.ArtifactRef{
				{Kind: "log", Ref: logPath},
			},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = os.RemoveAll(l.laneTarget(d.LaneID))

		out := l.settle(ctx, d, rec, "", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if out.err != nil || out.stop != "" {
			t.Fatalf("settle failed on failed-designer-resume with missing worktree: stop=%q err=%v", out.stop, out.err)
		}
	})
}

// TestMissingWorktreeBoundaryBeforeSettleFaultClears verifies that a settle-failed hold
// written because a run's opening boundary snapshot found its lane worktree missing
// clears on its own while the worktree is still absent.
func TestMissingWorktreeBoundaryBeforeSettleFaultClears(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("apply: %v / %v", ok, err)
	}
	d := plan.decision
	wt := l.laneTarget(d.LaneID)
	_ = os.RemoveAll(wt)
	detail := "run: run boundary before: resolving " + wt + ": lstat " + wt + ": no such file or directory: a boundary snapshot cannot be taken"
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}, ReasonSettleFailed, detail); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if fault, held := faults[d.ItemID]; held {
			t.Fatalf("boundary-before fault still active: %+v", fault)
		}
		return err
	})
}

// TestMissingWorktreeBoundaryBeforeSettleFaultClearsWithRecordedCandidate covers a
// restarted run whose item still carries a recorded candidate from an earlier run: the
// boundary-before hold must clear automatically once the lane worktree is gone.
func TestMissingWorktreeBoundaryBeforeSettleFaultClearsWithRecordedCandidate(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	headSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, plan, headSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("apply: %v / %v", ok, err)
	}
	d := plan.decision
	wt := l.laneTarget(d.LaneID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateReadyKind, d.RunRequest.RunID, Candidate{
			ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID,
			Worktree: wt, BaseSHA: headSHA, HeadSHA: headSHA,
		}, l.cfg.Now())
	})
	_ = os.RemoveAll(wt)
	detail := "run: run boundary before: resolving " + wt + ": lstat " + wt + ": no such file or directory: a boundary snapshot cannot be taken"
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}, ReasonSettleFailed, detail); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if fault, held := faults[d.ItemID]; held {
			t.Fatalf("boundary-before fault with recorded candidate still active: %+v", fault)
		}
		return err
	})
}

// TestMissingWorktreeBoundaryFaultAutoClearsOncePerRun covers D-OD14: a boundary-before
// hold on a missing lane worktree clears automatically once for a run, carrying the
// marker fields, and a fault that returns for the same run stays active.
func TestMissingWorktreeBoundaryFaultAutoClearsOncePerRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("apply: %v / %v", ok, err)
	}
	d := plan.decision
	wt := l.laneTarget(d.LaneID)
	_ = os.RemoveAll(wt)
	detail := "run: run boundary before: resolving " + wt + ": lstat " + wt + ": no such file or directory: a boundary snapshot cannot be taken"
	hold := func() {
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}, ReasonSettleFailed, detail); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
	}
	hold()
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("first release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)[d.ItemID]; held {
			t.Fatalf("first boundary-before fault still active")
		}
		return nil
	})
	hold()
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("second release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)[d.ItemID]; !held {
			t.Fatalf("returning fault for the same run was cleared again")
		}
		return nil
	})
}

func readFaultsForTest(t *testing.T, r *store.Reader) map[string]ItemFault {
	t.Helper()
	faults, err := ReadItemFaults(r)
	if err != nil {
		t.Fatalf("ReadItemFaults: %v", err)
	}
	return faults
}

// TestMissingWorktreeSettleFaultClearsOncePerRun drives the planner across the D-OD14 bound:
// the first automatic clear of a missing-worktree settle fault lets the ended run be
// examined again, and the returning fault for that same run stays held so the planner
// does not offer the item again.
func TestMissingWorktreeSettleFaultClearsOncePerRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("apply: %v / %v", ok, err)
	}
	d := plan.decision
	wt := l.laneTarget(d.LaneID)
	_ = os.RemoveAll(wt)
	detail := "run: run boundary before: resolving " + wt + ": lstat " + wt + ": no such file or directory: a boundary snapshot cannot be taken"
	hold := func() {
		if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}, ReasonSettleFailed, detail); err != nil {
			t.Fatalf("holdItemFault: %v", err)
		}
	}
	// The run has ended, so its examination is what the planner must re-offer.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{
			RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at, FinishedAt: at,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		})
	})

	hold()
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("first release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)[d.ItemID]; held {
			t.Fatalf("first boundary-before fault still active")
		}
		return nil
	})
	offered := false
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == d.ItemID {
			offered = p.decision.Action == ActionSettle
		}
	}
	if !offered {
		t.Fatalf("plan after first clear does not re-examine %s", d.ItemID)
	}

	hold()
	if err := l.releaseMissingWorktreePreserveFaults(ctx); err != nil {
		t.Fatalf("second release: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, held := readFaultsForTest(t, r)[d.ItemID]; !held {
			t.Fatalf("returning fault for the same run was cleared again")
		}
		return nil
	})
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == d.ItemID && p.decision.Action != ActionHold {
			t.Fatalf("plan after retained fault = action %s reason %s, want the item held", p.decision.Action, p.decision.Reason)
		}
	}
}

// TestAutoClearRecordedIgnoresEmptyActor checks the run-less lane fallback of the D-OD14 bound:
// a clear with an empty actor does not reset the bound, while a named non-drain actor does.
func TestAutoClearRecordedIgnoresEmptyActor(t *testing.T) {
	f, l := passFixture(t, "item-a")
	at := l.cfg.Now()
	fault := ItemFault{ItemID: "item-a", LaneID: "lane-x", Reason: ReasonSettleFailed}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return clearItemFaultWith(tx, fault, at, "drain", map[string]any{
			autoClearField:      missingWorktreeAutoClearKind,
			"effective_run_id":  "",
			"effective_lane_id": "lane-x",
		})
	})
	check := func(label string, want bool) {
		fixtureRead(t, f, func(r *store.Reader) error {
			got, err := autoClearRecorded(r, missingWorktreeAutoClearKind, "item-a", "", "lane-x")
			if err != nil {
				return err
			}
			if got != want {
				t.Fatalf("%s: autoClearRecorded = %v, want %v", label, got, want)
			}
			return nil
		})
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return clearItemFaultWith(tx, fault, at, "", nil) })
	check("after empty-actor clear", true)
	fixtureWrite(t, f, func(tx *store.Tx) error { return clearItemFaultWith(tx, fault, at, "operator", nil) })
	check("after operator clear", false)
}
