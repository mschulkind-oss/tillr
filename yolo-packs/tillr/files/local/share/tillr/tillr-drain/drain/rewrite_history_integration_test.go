package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type rewrite20261125Steps struct {
	mu          sync.Mutex
	root        string
	workerHits  map[string]int
	workerBase  map[string]string
	gated       map[string]Candidate
	landed      map[string]string
	trunkSquash *land.Trunk
	// landMu serializes Land the way the real lander does: each landing reads the
	// trunk tip, squashes onto it and advances main, so concurrent examinations
	// would otherwise race on a stale tip and one candidate would be refused.
	landMu sync.Mutex
}

func (s *rewrite20261125Steps) Run(ctx context.Context, request run.Request) (run.Record, string, error) {
	s.mu.Lock()
	if s.workerHits == nil {
		s.workerHits = map[string]int{}
		s.workerBase = map[string]string{}
	}
	s.workerHits[request.ItemID]++
	s.mu.Unlock()

	if baseBytes, err := os.ReadFile(filepath.Join(filepath.Dir(request.WorkingDir), "base_sha")); err == nil {
		s.mu.Lock()
		s.workerBase[request.ItemID] = strings.TrimSpace(string(baseBytes))
		s.mu.Unlock()
	}
	// Commit a clean change on the worktree so the returned item can land.
	_ = os.WriteFile(filepath.Join(request.WorkingDir, request.ItemID+".txt"), []byte("rebuilt on T_new\n"), 0644)
	_, _ = runGitOutput(request.WorkingDir, "add", request.ItemID+".txt")
	_, _ = runGitOutput(request.WorkingDir, "commit", "-m", "rebuild "+request.ItemID)
	exit := 0
	return run.Record{RunID: request.RunID, Backend: request.Backend, State: run.StateExited, ExitCode: &exit}, "", nil
}

func (s *rewrite20261125Steps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	if s.gated == nil {
		s.gated = map[string]Candidate{}
	}
	s.gated[c.ItemID] = c
	s.mu.Unlock()
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *rewrite20261125Steps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landMu.Lock()
	defer s.landMu.Unlock()
	trunkTip, err := runGitOutput(s.root, "rev-parse", "refs/heads/main")
	if err != nil {
		return LandOutcome{Result: LandRefused, Reason: err.Error()}, nil
	}
	trunkTip = strings.TrimSpace(trunkTip)
	sq, err := s.trunkSquash.Squash(c.BaseSHA, trunkTip, c.HeadSHA, time.Now().UTC())
	if err != nil {
		return LandOutcome{Result: LandRefused, Reason: err.Error()}, nil
	}
	if _, err := runGitOutput(s.root, "update-ref", "refs/heads/main", sq.Commit); err != nil {
		return LandOutcome{Result: LandRefused, Reason: err.Error()}, nil
	}
	s.mu.Lock()
	if s.landed == nil {
		s.landed = map[string]string{}
	}
	s.landed[c.ItemID] = sq.Commit
	s.mu.Unlock()
	return LandOutcome{Result: LandLanded, TrunkAfter: sq.Commit}, nil
}

func (s *rewrite20261125Steps) Verdict(_ context.Context, _ Candidate, _ string) error { return nil }
func (s *rewrite20261125Steps) ItemState(_ context.Context, _, _, _ string, _ ...item.WaitingOn) error {
	return nil
}
func (s *rewrite20261125Steps) Sync(_ context.Context) (SyncOutcome, error) {
	return SyncOutcome{Skipped: "fixture"}, nil
}

func TestRewriteHistory20261125FiveCandidatesAndConflict(t *testing.T) {
	ctx := context.Background()
	itemIDs := []string{"item-1", "item-2", "item-3", "item-4", "item-5", "item-conflict"}
	f := newRefusalLoopFixture(t, itemIDs...)

	// Build a pre-rewrite history on main with a secret file, an empty-after-scrub commit,
	// and removal of the secret file so T_old^{tree} == T_new^{tree}.
	if err := os.WriteFile(filepath.Join(f.root, "secret.txt"), []byte("secret-v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "secret.txt")
	runGit(t, f.root, "commit", "-m", "add secret")
	cSecret := runGit(t, f.root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(f.root, "secret.txt"), []byte("secret-v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "secret.txt")
	runGit(t, f.root, "commit", "-m", "secret-only edit (will be pruned)")
	cPruned := runGit(t, f.root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(f.root, "shared.txt"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-m", "add shared")
	cShared := runGit(t, f.root, "rev-parse", "HEAD")

	runGit(t, f.root, "rm", "secret.txt")
	runGit(t, f.root, "commit", "-m", "remove secret")
	tOld := runGit(t, f.root, "rev-parse", "HEAD")

	// Seed 5 clean waiting candidates (item-1..item-5) and 1 conflicted candidate (item-conflict).
	now := time.Now().UTC()
	bases := []string{cSecret, cPruned, cShared, tOld, tOld}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '') ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip, lost_tip=''`, tOld); err != nil {
			return err
		}
		for i, id := range itemIDs {
			laneID := fmt.Sprintf("lane-%d", i+1)
			runID := fmt.Sprintf("run-%s-a1", id)
			base := tOld
			if i < len(bases) {
				base = bases[i]
			} else {
				// item-conflict is based on cSecret where secret.txt still exists.
				base = cSecret
			}
			wt := filepath.Join(f.laneRoot, laneID, "worktree")
			runGit(t, wt, "checkout", "--force", "-B", LaneBranch(f.laneRoot, laneID), base)
			if err := os.WriteFile(filepath.Join(filepath.Dir(wt), BaseSHAFile), []byte(base+"\n"), 0644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(wt), ItemBaseSHAFile), []byte(base+"\n"), 0644); err != nil {
				return err
			}
			if id == "item-conflict" {
				if err := os.WriteFile(filepath.Join(wt, "secret.txt"), []byte("candidate edits scrubbed line\n"), 0644); err != nil {
					return err
				}
				runGit(t, wt, "add", "secret.txt")
			} else {
				fname := fmt.Sprintf("%s.txt", id)
				if err := os.WriteFile(filepath.Join(wt, fname), []byte("work "+id+"\n"), 0644); err != nil {
					return err
				}
				runGit(t, wt, "add", fname)
			}
			runGit(t, wt, "commit", "-m", "candidate "+id)
			head := runGit(t, wt, "rev-parse", "HEAD")
			runGit(t, f.root, "update-ref", drainmodel.PinRef(runID), head)

			// Write pre-rewrite gate.verdict.json and worker session files in RunDir(f.root, runID).
			runDir := RunDir(f.root, runID)
			if err := os.MkdirAll(runDir, 0755); err != nil {
				return err
			}
			sessUUID := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			if err := os.WriteFile(filepath.Join(runDir, SessionIDFile), []byte(sessUUID+"\n"), 0644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(runDir, ItemBaseSHAFile), []byte(base+"\n"), 0644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(runDir, "gate.verdict.json"), []byte(`{"base_sha":"`+base+`"}`), 0644); err != nil {
				return err
			}

			req := &run.Request{RunID: runID, ItemID: id, LaneID: laneID, Backend: "fixture", WorkingDir: wt}
			work := pendingWork{
				Decision: Decision{Action: ActionDispatch, ItemID: id, LaneID: laneID, RunRequest: req},
				BaseSHA:  base,
			}
			cand := Candidate{
				ItemID: id, RunID: runID, LaneID: laneID, Worktree: wt,
				BaseSHA: base, HeadSHA: head, ObservedTrunk: tOld,
				WorkerSession: &WorkerSession{SessionID: sessUUID, HeadSHA: head},
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, work, now); err != nil {
				return err
			}
			if err := appendEffect(tx, candidateGatedKind, runID, cand, now); err != nil {
				return err
			}
			if _, err := run.ClaimLease(ctx, tx, *req, laneID, now); err != nil {
				return err
			}
			if err := applyTerminal(tx, run.Record{
				RunID: runID, ItemID: id, LaneID: laneID, Backend: "fixture",
				State: run.StateExited, ExitCode: countPtr(0),
				StartedAt: now.Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
			}); err != nil {
				return err
			}
		}
		return nil
	})

	// Chained rewrite 1: S_0 -> S_1 (scrubs secret.txt and prunes cPruned).
	cSecretS1 := runGit(t, f.root, "commit-tree", cSecret+"^{tree}", "-m", "s1: initial")
	// Remove secret.txt from cSecretS1 tree by using cShared^{tree} for cSharedS1 and empty-pruned cPruned -> cSecretS1.
	cSharedTreeWithoutSecret := runGit(t, f.root, "commit-tree", tOld+"^{tree}", "-p", cSecretS1, "-m", "s1: shared without secret")
	// Make cSecretS1 also lack secret.txt so T_new^{tree} == T_old^{tree} cleanly.
	_ = cSecretS1
	cSecretCleanS1 := runGit(t, f.root, "commit-tree", tOld+"^{tree}", "-m", "s1: clean base")
	cSharedS1 := runGit(t, f.root, "commit-tree", tOld+"^{tree}", "-p", cSecretCleanS1, "-m", "s1: shared")
	_ = cSharedTreeWithoutSecret
	tMid := cSharedS1
	runGit(t, f.root, "update-ref", "refs/heads/main", tMid)

	map1 := filepath.Join(t.TempDir(), "map1")
	if err := os.WriteFile(map1, []byte(
		cSecret+" "+cSecretCleanS1+"\n"+
			cPruned+" "+cSecretCleanS1+"\n"+
			cShared+" "+cSharedS1+"\n"+
			tOld+" "+cSharedS1+"\n",
	), 0644); err != nil {
		t.Fatal(err)
	}
	res1, err := rewritehistory.RewriteHistory(ctx, rewritehistory.Request{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, CommitMapPath: map1, Now: now,
	})
	if err != nil {
		t.Fatalf("RewriteHistory 1: %v", err)
	}
	if len(res1.CarriedCandidates) != 5 || len(res1.ConflictedCandidates) != 1 {
		t.Fatalf("rewrite 1: res=%+v, carried=%d conflicted=%d, want 5 and 1", res1, len(res1.CarriedCandidates), len(res1.ConflictedCandidates))
	}

	// Chained rewrite 2: S_1 -> S_2.
	cSecretS2 := runGit(t, f.root, "commit-tree", cSecretCleanS1+"^{tree}", "-m", "s2: clean base")
	cSharedS2 := runGit(t, f.root, "commit-tree", cSharedS1+"^{tree}", "-p", cSecretS2, "-m", "s2: shared")
	tNew := cSharedS2
	runGit(t, f.root, "update-ref", "refs/heads/main", tNew)
	runGit(t, f.root, "checkout", "--force", "main")

	map2 := filepath.Join(t.TempDir(), "map2")
	if err := os.WriteFile(map2, []byte(
		cSecretCleanS1+" "+cSecretS2+"\n"+
			cSharedS1+" "+cSharedS2+"\n",
	), 0644); err != nil {
		t.Fatal(err)
	}
	res2, err := rewritehistory.RewriteHistory(ctx, rewritehistory.Request{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, CommitMapPath: map2, Now: now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("RewriteHistory 2: %v", err)
	}
	if len(res2.CarriedCandidates) != 5 {
		t.Fatalf("rewrite 2 carried = %d, want 5", len(res2.CarriedCandidates))
	}

	// Verify pre-rewrite gate.verdict.json was invalidated (renamed to gate.verdict.pre-rewrite.json).
	for i := 1; i <= 5; i++ {
		runDir := RunDir(f.root, fmt.Sprintf("run-item-%d-a1", i))
		if _, err := os.Stat(filepath.Join(runDir, "gate.verdict.json")); !os.IsNotExist(err) {
			t.Errorf("item-%d still has active gate.verdict.json", i)
		}
		if _, err := os.Stat(filepath.Join(runDir, "gate.verdict.pre-rewrite.json")); err != nil {
			t.Errorf("item-%d missing gate.verdict.pre-rewrite.json: %v", i, err)
		}
	}

	// Verify conflicted item recorded drain.candidate-rewrite-conflict and returned to in-queue.
	s := openFixture(t, f.storePath)
	defer s.Close()
	var conflictCount int
	var conflictState string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.candidate-rewrite-conflict'`).Scan(&conflictCount)
		_ = r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-conflict'`).Scan(&conflictState)
		return nil
	})
	if conflictCount != 1 || conflictState != "in-queue" {
		t.Fatalf("conflictCount=%d conflictState=%q, want 1 and in-queue", conflictCount, conflictState)
	}

	// Run Loop examination + landing for the 5 carried candidates and verify zero worker runs for them!
	trunk, err := land.OpenTrunk(f.root)
	if err != nil {
		t.Fatal(err)
	}
	steps := &rewrite20261125Steps{
		root:        f.root,
		trunkSquash: trunk,
	}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)

	// Verify planner schedules examination (never ActionDispatch) for the 5 carried
	// candidates.
	plans := mustPlan(t, l)
	settlePlans := map[string]plannedApplication{}
	for _, p := range plans {
		if p.decision.Action == ActionDispatch {
			for i := 1; i <= 5; i++ {
				if p.decision.ItemID == fmt.Sprintf("item-%d", i) {
					t.Fatalf("carried candidate %s scheduled for ActionDispatch instead of examination", p.decision.ItemID)
				}
			}
		}
		if p.decision.Action == ActionSettle || p.decision.Action == ActionJudge {
			settlePlans[p.decision.ItemID] = p
		}
	}
	if len(settlePlans) != 5 {
		for _, p := range plans {
			t.Logf("plan: item=%s action=%s reason=%s", p.decision.ItemID, p.decision.Action, p.decision.Reason)
		}
		t.Fatalf("settlePlans = %d, want 5 carried candidates", len(settlePlans))
	}

	drainDone := make(chan struct{})
	defer close(drainDone)
	go func() {
		for {
			select {
			case <-drainDone:
				return
			default:
				l.waitCompletion(10 * time.Millisecond)
			}
		}
	}()

	// Run loop pass: launches examination for all 5 carried candidates ->
	// Gate -> Trunk.Squash with 0 worker runs; once lanes free, next plan dispatches only item-conflict.
	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	l.examinations.Wait()
	t.Logf("pass 1 result: %+v", result)
	for _, id := range itemIDs {
		if flt, ok := faultOf(t, f, id); ok {
			t.Logf("fault(%s): reason=%s detail=%s", id, flt.Reason, flt.Detail)
		}
	}
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		evs, _ := r.EventsOfKind(0, RefusalKind)
		for _, ev := range evs {
			t.Logf("refusal(%s): %s", *ev.ObjectID, string(ev.Payload))
		}
		return nil
	})

	// Landing runs on goroutines that can outlive examinations.Wait(); wait for all five.
	waitUntil(t, func() bool {
		steps.mu.Lock()
		defer steps.mu.Unlock()
		return len(steps.landed) >= 5
	})
	steps.mu.Lock()
	defer steps.mu.Unlock()
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("item-%d", i)
		if steps.workerHits[id] != 0 {
			t.Errorf("%s had %d worker runs, want 0", id, steps.workerHits[id])
		}
		if _, ok := steps.gated[id]; !ok {
			t.Errorf("%s did not pass through Gate", id)
		}
		if _, ok := steps.landed[id]; !ok {
			t.Errorf("%s did not land via Trunk.Squash", id)
		}
	}

	// Verify planner dispatches only item-conflict to a worker on T_new.
	afterPlans := mustPlan(t, l)
	dispatched := map[string]bool{}
	for _, p := range afterPlans {
		if p.decision.Action == ActionDispatch {
			dispatched[p.decision.ItemID] = true
		}
	}
	if len(dispatched) != 1 || !dispatched["item-conflict"] {
		for _, p := range afterPlans {
			t.Logf("afterPlan: item=%s action=%s reason=%s", p.decision.ItemID, p.decision.Action, p.decision.Reason)
		}
		t.Fatalf("dispatched = %v, want only item-conflict", dispatched)
	}
	_ = json.Marshal
}
