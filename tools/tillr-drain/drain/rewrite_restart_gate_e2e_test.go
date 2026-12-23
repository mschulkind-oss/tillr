package drain

import (
	"context"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// rewriteGateSteps records every gate call so a test can see the base/head each gate received.
type rewriteGateSteps struct {
	rewrite20261125Steps
	gates []Candidate
}

func (s *rewriteGateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gates = append(s.gates, c)
	s.mu.Unlock()
	return GateOutcome{Outcome: GatePassed}, nil
}

// rewriteWaitingCandidate is one waiting candidate seeded on lane-1 before a history rewrite.
type rewriteWaitingCandidate struct {
	itemID, runID, laneID, worktree string
	base, head                      string
}

// seedRewriteWaitingCandidate records a gated candidate for item-wait on top of tOld and then
// the planner events a waiting candidate may carry before a rewrite: retirement, a red-cap hold
// and a node advance that embeds the candidate.
func seedRewriteWaitingCandidate(t *testing.T, f refusalLoopFixture, tOld string) rewriteWaitingCandidate {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	c := rewriteWaitingCandidate{itemID: "item-wait", runID: "run-item-wait-a1", laneID: "lane-1"}
	c.worktree = filepath.Join(f.laneRoot, c.laneID, "worktree")
	c.base = tOld
	runGit(t, c.worktree, "checkout", "--force", "-B", LaneBranch(f.laneRoot, c.laneID), tOld)
	if err := os.WriteFile(filepath.Join(c.worktree, "wait.txt"), []byte("waiting candidate\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, c.worktree, "add", "wait.txt")
	runGit(t, c.worktree, "commit", "-m", "candidate item-wait")
	c.head = runGit(t, c.worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", drainmodel.PinRef(c.runID), c.head)

	const sess = "00000000-0000-4000-8000-000000000101"
	runDir := RunDir(f.root, c.runID)
	if err := os.MkdirAll(runDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		SessionIDFile:       sess + "\n",
		ItemBaseSHAFile:     tOld + "\n",
		"gate.verdict.json": `{"base_sha":"` + tOld + `"}`,
	} {
		if err := os.WriteFile(filepath.Join(runDir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cand := Candidate{
		ItemID: c.itemID, RunID: c.runID, LaneID: c.laneID, Worktree: c.worktree,
		BaseSHA: c.base, HeadSHA: c.head, ObservedTrunk: tOld,
		WorkerSession: &WorkerSession{SessionID: sess, HeadSHA: c.head},
	}
	req := &run.Request{RunID: c.runID, ItemID: c.itemID, LaneID: c.laneID, Backend: "fixture", WorkingDir: c.worktree}
	work := pendingWork{
		Decision: Decision{Action: ActionDispatch, ItemID: c.itemID, LaneID: c.laneID, RunRequest: req},
		BaseSHA:  tOld,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '') ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip, lost_tip=''`, tOld); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, c.runID, work, now); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateGatedKind, c.runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateRetirementKind, c.runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, heavyproof.RedCapHeldKind, c.runID, internalplanner.RedCapHold{Root: f.root, Candidate: cand}, now); err != nil {
			return err
		}
		advanced := work
		advanced.Candidate = &cand
		if err := appendEffect(tx, nodeAdvancedKind, c.runID, advanced, now); err != nil {
			return err
		}
		if _, err := run.ClaimLease(ctx, tx, *req, c.laneID, now); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID: c.runID, ItemID: c.itemID, LaneID: c.laneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: now.Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	return c
}

// rewriteTrunkHistory replaces tOld with a rewritten commit on the same tree and carries the
// candidate across it, returning the rewritten trunk tip and the replayed candidate head.
func rewriteTrunkHistory(t *testing.T, f refusalLoopFixture, tOld string, at time.Time) (string, string) {
	t.Helper()
	tNew := runGit(t, f.root, "commit-tree", tOld+"^{tree}", "-m", "rewritten trunk")
	runGit(t, f.root, "update-ref", "refs/heads/main", tNew)
	runGit(t, f.root, "checkout", "--force", "main")
	mapPath := filepath.Join(t.TempDir(), "map")
	if err := os.WriteFile(mapPath, []byte(tOld+" "+tNew+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := rewritehistory.RewriteHistory(context.Background(), rewritehistory.Request{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, CommitMapPath: mapPath, Now: at,
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if len(res.CarriedCandidates) != 1 || len(res.ConflictedCandidates) != 0 {
		t.Fatalf("rewrite carried=%d conflicted=%d, want 1 and 0", len(res.CarriedCandidates), len(res.ConflictedCandidates))
	}
	return tNew, res.CarriedCandidates[0].HeadNew
}

// TestRewriteHistoryRestartGatesRewrittenPairAndLands carries a waiting candidate, with
// retirement, hold and node-advance events, across a history rewrite, restarts the loop and
// proves the gate receives only the rewritten pair and the candidate lands.
func TestRewriteHistoryRestartGatesRewrittenPairAndLands(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-wait")
	if err := os.WriteFile(filepath.Join(f.root, "trunk-base.txt"), []byte("trunk base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "trunk-base.txt")
	runGit(t, f.root, "commit", "-m", "trunk base")
	tOld := runGit(t, f.root, "rev-parse", "HEAD")

	c := seedRewriteWaitingCandidate(t, f, tOld)
	tNew, newHead := rewriteTrunkHistory(t, f, tOld, time.Now().UTC().Add(time.Second))

	// Restart: a fresh loop reads the rewritten store.
	steps := &rewriteGateSteps{rewrite20261125Steps: rewrite20261125Steps{root: f.root}}
	trunk, err := land.OpenTrunk(f.root)
	if err != nil {
		t.Fatal(err)
	}
	steps.trunkSquash = trunk
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)

	for i := 0; i < 5; i++ {
		var result LoopResult
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
		l.examinations.Wait()
		steps.mu.Lock()
		done := len(steps.landed) >= 1
		steps.mu.Unlock()
		if done {
			break
		}
	}

	steps.mu.Lock()
	defer steps.mu.Unlock()
	if _, ok := steps.landed[c.itemID]; !ok {
		t.Fatalf("%s did not land after restart; gates=%d", c.itemID, len(steps.gates))
	}
	if steps.workerHits[c.itemID] != 0 {
		t.Errorf("%s had %d worker runs, want 0", c.itemID, steps.workerHits[c.itemID])
	}
	if len(steps.gates) != 1 {
		t.Fatalf("gate calls = %d, want exactly 1 for the rewritten pair", len(steps.gates))
	}
	g := steps.gates[0]
	if g.BaseSHA != tNew {
		t.Errorf("gate base = %s, want rewritten base %s (obsolete %s)", g.BaseSHA, tNew, tOld)
	}
	if g.HeadSHA != newHead {
		t.Errorf("gate head = %s, want the replayed head %s (obsolete %s)", g.HeadSHA, newHead, c.head)
	}
	if flt, ok := faultOf(t, f, c.itemID); ok {
		t.Errorf("unexpected fault after restart: %+v", flt)
	}
}

// TestRewriteHistoryRestartMismatchedCheckoutFaultsOnFirstPass proves that a carried candidate
// whose lane checkout no longer holds the rewritten head records an actionable candidate
// mismatch on pass 1, never re-gates, and keeps the authored commit in custody.
func TestRewriteHistoryRestartMismatchedCheckoutFaultsOnFirstPass(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-wait")
	if err := os.WriteFile(filepath.Join(f.root, "trunk-base.txt"), []byte("trunk base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "trunk-base.txt")
	runGit(t, f.root, "commit", "-m", "trunk base")
	tOld := runGit(t, f.root, "rev-parse", "HEAD")

	c := seedRewriteWaitingCandidate(t, f, tOld)
	tNew, newHead := rewriteTrunkHistory(t, f, tOld, time.Now().UTC().Add(time.Second))
	// The lane checkout drifts to the obsolete trunk, so it no longer holds the carried head.
	runGit(t, c.worktree, "checkout", "--force", "--detach", tOld)

	steps := &rewriteGateSteps{rewrite20261125Steps: rewrite20261125Steps{root: f.root}}
	trunk, err := land.OpenTrunk(f.root)
	if err != nil {
		t.Fatal(err)
	}
	steps.trunkSquash = trunk
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)

	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	l.examinations.Wait()

	flt, ok := faultOf(t, f, c.itemID)
	if !ok || flt.Reason != ReasonCandidateMismatch {
		t.Fatalf("pass 1 fault = %+v (%v), want %s", flt, ok, ReasonCandidateMismatch)
	}
	if !strings.Contains(flt.Detail, newHead) {
		t.Errorf("fault detail %q does not name the replayed candidate head %s", flt.Detail, newHead)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	var noVerdict int
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id=? AND reason=?`, c.itemID, ReasonGateNoVerdict).Scan(&noVerdict)
	})
	if noVerdict != 0 {
		t.Errorf("%s recorded %d %s holds, want 0", c.itemID, noVerdict, ReasonGateNoVerdict)
	}

	steps.mu.Lock()
	gates := len(steps.gates)
	steps.mu.Unlock()
	if gates != 0 {
		t.Errorf("mismatched candidate was gated %d times, want 0", gates)
	}
	// Custody: the authored head stays pinned and retrievable, and the rewritten base is untouched.
	if _, err := runGitOutput(f.root, "cat-file", "-e", c.head); err != nil {
		t.Errorf("authored head %s lost: %v", c.head, err)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/heads/main"); got != tNew {
		t.Errorf("trunk = %s, want rewritten %s", got, tNew)
	}
	if _, err := runGitOutput(f.root, "rev-parse", "--verify", drainmodel.PinRef(c.runID)); err != nil {
		t.Errorf("pin ref for %s missing: %v", c.runID, err)
	}
}
