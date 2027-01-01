package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func authorizeFixtureRetry(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate) string {
	t.Helper()
	var id string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		retry, err := AuthorizeRetry(context.Background(), tx, RetryRequest{ItemID: c.ItemID, RunID: c.RunID, By: "operator", Why: "the candidate cannot proceed", At: l.cfg.Now()})
		id = retry.RetryID
		return err
	})
	return id
}

func refSHA(t *testing.T, root, ref string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, root, "for-each-ref", "--format=%(objectname)", ref))
}

// A retained retirement candidate whose gate answered error re-gates in place when its fault
// is cleared, so it answers error again: on 2026-11-18 item-gate-pinned-fork-inputs run a3's
// tree pinned a stale fork commit, and its operator retry stayed unspent. The retry naming
// that run supersedes the candidate: the worker head is pinned under the run ref, the lane's
// retirement commit under the superseded-head ref, the lane is reset to the trunk, the fault
// is cleared, and the item is retried fresh.
func TestARetrySupersedesARetainedRetirementCandidateWhoseGateErred(t *testing.T) {
	ctx := context.Background()
	f, l, c := heldCandidateFixture(t)
	writeForkFile(t, filepath.Join(c.Worktree, "candidate.txt"), "candidate\nretired block\n")
	runGit(t, c.Worktree, "commit", "-qam", "chore: retire landed document block")
	retired := runGit(t, c.Worktree, "rev-parse", "HEAD")
	c.WorkerHeadSHA = c.HeadSHA
	c.RetirementTreeSHA = runGit(t, c.Worktree, "rev-parse", "HEAD^{tree}")
	fixtureWrite(t, f, func(tx *store.Tx) error { return appendEffect(tx, candidateRetirementKind, c.RunID, c, l.cfg.Now()) })
	if err := l.holdItemFault(ctx, c, StopGateHarnessError, `the gate answered "error"`); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseIdleHeldCandidates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := laneStateOf(t, f.storePath, c.ItemID); got.Status != "kept" || got.Reason != retiredHeadKeep {
		t.Fatalf("precondition: %+v", got)
	}
	if d := planFor(t, l, c.ItemID); d.Action != ActionHold || d.Reason != StopGateHarnessError {
		t.Fatalf("precondition: %+v", d)
	}
	retryID := authorizeFixtureRetry(t, f, l, c)
	if d := planFor(t, l, c.ItemID); d.Action != ActionHold || d.Reason != StopGateHarnessError {
		t.Fatalf("the retry alone moved nothing before the supersession, want the fault hold: %+v", d)
	}
	if _, err := l.supersedeRetriedCandidates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := refSHA(t, f.root, "refs/tillr/runs/"+c.RunID); got != c.HeadSHA {
		t.Fatalf("run pin = %q, want the worker head %s", got, c.HeadSHA)
	}
	if got := refSHA(t, f.root, "refs/tillr/runs/"+c.RunID+supersededHeadSuffix); got != retired {
		t.Fatalf("retirement commit pin = %q, want %s", got, retired)
	}
	trunk := runGit(t, f.root, "rev-parse", TrunkRef)
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != trunk {
		t.Fatalf("lane HEAD %s, want the trunk %s", got, trunk)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, held := faults[c.ItemID]; held {
			t.Fatalf("fault still held: %+v", faults[c.ItemID])
		}
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.retry_id')=?`, candidateSupersededKind, c.RunID, retryID).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Fatalf("%d supersession records, want 1", n)
		}
		return nil
	})
	d := planFor(t, l, c.ItemID)
	if d.Action != ActionRetry || d.RetryID != retryID || d.SupersedesRunID != c.RunID || d.LaneID != "lane-1" || d.RunRequest == nil || d.RunRequest.RunID == c.RunID {
		t.Fatalf("superseded candidate's item not retried fresh: %+v", d)
	}
	before := eventCount(t, f.storePath)
	if _, err := l.supersedeRetriedCandidates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("a second supersession pass wrote %d event(s)", got-before)
	}
}

// A candidate record that names a checkout no lane has (item-ig-view-nodes run a3 named the
// fork checkout .forks/lanes/lane-9/pi after lane-9 was reset) re-raises its mismatch the
// moment its fault is cleared. The retry naming the run supersedes the record: the existing
// pin is kept as it is, the lane is reset, and the item is retried fresh.
func TestARetrySupersedesACandidateRecordThatMatchesNoLane(t *testing.T) {
	ctx := context.Background()
	f, l, c := heldCandidateFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "fork")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := c
	stale.Worktree, stale.BaseRef = elsewhere, "refs/heads/patch/pi"
	fixtureWrite(t, f, func(tx *store.Tx) error { return appendEffect(tx, candidateReadyKind, c.RunID, stale, l.cfg.Now()) })
	runGit(t, f.root, "update-ref", "refs/tillr/runs/"+c.RunID, c.HeadSHA)
	if err := l.candidateFault(ctx, stale, "recorded candidate worktree "+elsewhere+" is not lane lane-1's target"); err == nil {
		t.Fatal("candidate fault did not hold")
	}
	retryID := authorizeFixtureRetry(t, f, l, c)
	if _, err := l.supersedeRetriedCandidates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := refSHA(t, f.root, "refs/tillr/runs/"+c.RunID); got != c.HeadSHA {
		t.Fatalf("run pin = %q, want %s kept", got, c.HeadSHA)
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != runGit(t, f.root, "rev-parse", TrunkRef) {
		t.Fatalf("lane not reset to the trunk: %s", got)
	}
	d := planFor(t, l, c.ItemID)
	if d.Action != ActionRetry || d.RetryID != retryID || d.SupersedesRunID != c.RunID {
		t.Fatalf("item not retried fresh: %+v", d)
	}
	// The superseded pin outlives the item: it is never pruned.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, c.ItemID, "test closes the item", "operator", l.cfg.Now())
		return err
	})
	if err := l.pruneRunRefs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := refSHA(t, f.root, "refs/tillr/runs/"+c.RunID); got != c.HeadSHA {
		t.Fatalf("superseded pin pruned: %q", got)
	}
}

// Without a retry naming the held run, or with a fault the retry does not supersede,
// nothing is written: the hold keeps its own release.
func TestNoRetryOrAnotherHoldSupersedesNothing(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, reason string
		retry        bool
	}{
		{"no retry", StopGateHarnessError, false},
		{"boundary conviction", StopHostBoundaryViolation, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, c := heldCandidateFixture(t)
			if err := l.holdItemFault(ctx, c, tc.reason, "held"); err != nil {
				t.Fatal(err)
			}
			if tc.retry {
				authorizeFixtureRetry(t, f, l, c)
			}
			before := eventCount(t, f.storePath)
			head := runGit(t, c.Worktree, "rev-parse", "HEAD")
			if _, err := l.supersedeRetriedCandidates(ctx); err != nil {
				t.Fatal(err)
			}
			if got := eventCount(t, f.storePath); got != before {
				t.Fatalf("wrote %d event(s)", got-before)
			}
			if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != head {
				t.Fatalf("lane moved to %s", got)
			}
		})
	}
}

type waitingCandidateSteps struct {
	dirtyPathSteps
	gatedRuns  []string
	landedRuns []string
}

func (s *waitingCandidateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gatedRuns = append(s.gatedRuns, c.RunID)
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *waitingCandidateSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landedRuns = append(s.landedRuns, c.RunID)
	return LandOutcome{Result: "landed"}, nil
}

type capturingRetryStager struct {
	specs []StageSpec
}

func (s *capturingRetryStager) Stage(_ context.Context, spec StageSpec) error {
	s.specs = append(s.specs, spec)
	return nil
}

// On 2026-11-30 an operator reviewed a waiting candidate and ran `tillr drain retry`
// with findings in --why. Because the candidate had no fault hold, supersedeRetriedCandidates
// left it pending and the loop later prepared and gated the old candidate when a lane came
// free. An operator retry on a waiting candidate must withdraw it so no gate starts and no
// landing happens for the old candidate, and the next run receives the operator's words.
func TestOperatorRetryWithdrawsWaitingCandidateWithoutStartingGateOrLanding(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &waitingCandidateSteps{dirtyPathSteps: dirtyPathSteps{t: t, root: f.root, store: f.storePath}}
	stager := &capturingRetryStager{}
	l.cfg.Steps = steps
	l.cfg.Stage = stager

	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch: %v %v", ok, err)
	}
	lane := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate work\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate")
	c := Candidate{
		ItemID:   "item-a",
		RunID:    p.decision.RunRequest.RunID,
		LaneID:   "lane-1",
		Worktree: lane,
		BaseSHA:  base,
		HeadSHA:  runGit(t, lane, "rev-parse", "HEAD"),
		Request:  p.decision.RunRequest,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt:    l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			FinishedAt:   l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	if err := appendJudgment(ctx, f.storePath, candidateReadyKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	// Release the lane so the candidate waits for a free lane (no fault hold).
	if _, err := l.releaseCandidate(ctx, pendingForTest(t, f, c.ItemID), "no-lane", false); err != nil {
		t.Fatal(err)
	}

	const why = "do not land: needs a different approach"
	var retryID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		retry, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: c.ItemID, RunID: c.RunID, By: "operator", Why: why, At: l.cfg.Now(),
		})
		retryID = retry.RetryID
		return err
	})

	// Before any supersession pass runs, plan must not offer the old candidate for settlement or gating.
	if d := planFor(t, l, c.ItemID); d.Action == ActionJudge || d.Action == ActionSettle {
		t.Fatalf("plan offered old candidate after retry: %+v", d)
	}

	var result LoopResult
	if _, err := l.passMode(ctx, &result); err != nil {
		t.Fatalf("passMode: %v", err)
	}

	for _, runID := range steps.gatedRuns {
		if runID == c.RunID {
			t.Fatalf("gate started for old candidate %s after operator retry", c.RunID)
		}
	}
	for _, runID := range steps.landedRuns {
		if runID == c.RunID {
			t.Fatalf("landing ran for old candidate %s after operator retry", c.RunID)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var prepared int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, candidatePreparedKind, c.RunID).Scan(&prepared); err != nil {
			return err
		}
		if prepared != 0 {
			t.Fatalf("drain.prepared-candidate recorded %d time(s) for withdrawn candidate %s", prepared, c.RunID)
		}
		var superseded int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.retry_id')=?`, candidateSupersededKind, c.RunID, retryID).Scan(&superseded); err != nil {
			return err
		}
		if superseded != 1 {
			t.Fatalf("drain.candidate-superseded count = %d, want 1", superseded)
		}
		return nil
	})
	if len(stager.specs) == 0 {
		t.Fatal("expected a fresh retry run to be staged, got 0 Stage calls")
	}
	lastSpec := stager.specs[len(stager.specs)-1]
	if lastSpec.RunID == c.RunID {
		t.Fatalf("staged run %s is the old candidate run", lastSpec.RunID)
	}
	brief, err := itemGuidanceBrief(ctx, f.storePath, lastSpec.ItemID, lastSpec.WorkingDir)
	if err != nil {
		t.Fatalf("itemGuidanceBrief: %v", err)
	}
	if !strings.Contains(brief, why) {
		t.Fatalf("next run's guidance brief %q does not contain operator's --why %q", brief, why)
	}
}

func TestPassDoesNotReplanWhenRetryCandidateCannotBeSuperseded(t *testing.T) {
	ctx := context.Background()
	f, l, c := heldCandidateFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-b'`, StateBlocked); err != nil {
			return err
		}
		c.HeadSHA = strings.Repeat("a", 40)
		return appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now())
	})
	authorizeFixtureRetry(t, f, l, c)
	if d := planFor(t, l, c.ItemID); d.Action != ActionHold || d.Reason != ReasonRetry {
		t.Fatalf("expected retry candidate hold, got %+v", d)
	}
	var plans int
	hook := func() { plans++ }
	planningPassStarted.Store(&hook)
	defer planningPassStarted.Store(nil)
	if _, err := l.passMode(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if plans != 1 {
		t.Fatalf("planner ran %d times for an unchanged retry candidate, want 1", plans)
	}
}

func TestPassReplansWhenLaneResetOutlivesRetrySupersession(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-b'`, StateBlocked)
		return err
	})
	var retryID string
	trunk := runGit(t, f.root, "rev-parse", TrunkRef)
	var plans int
	hook := func() {
		plans++
		if plans == 1 {
			// Authorize after inline maintenance, so the first plan sees a pending retry.
			retryID = authorizeFixtureRetry(t, f, l, c)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				// Invalidate the retry at the lane claim, between the two supersession
				// checks, without relying on goroutine scheduling.
				_, err := tx.Exec(`CREATE TRIGGER invalidate_retry_at_lane_claim AFTER UPDATE OF leased_until ON lanes
					WHEN NEW.lane_id = 'lane-1' AND NEW.leased_until IS NULL
					BEGIN DELETE FROM retries WHERE item_id='item-a'; END`)
				return err
			})
		}
		if plans == 2 {
			if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != trunk {
				t.Fatalf("second plan saw lane HEAD %s, want reset to %s", got, trunk)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var retries, superseded int
				if err := r.QueryRow(`SELECT (SELECT COUNT(*) FROM retries WHERE retry_id=?),
					(SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?)`, retryID, candidateSupersededKind, c.RunID).Scan(&retries, &superseded); err != nil {
					return err
				}
				if retries != 0 || superseded != 0 {
					t.Fatalf("before the second plan: retries=%d supersession records=%d, want neither", retries, superseded)
				}
				return nil
			})
		}
	}
	planningPassStarted.Store(&hook)
	defer planningPassStarted.Store(nil)
	if _, err := l.passMode(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if plans != 2 {
		t.Fatalf("planner ran %d times after a lane reset without supersession, want 2", plans)
	}
}
