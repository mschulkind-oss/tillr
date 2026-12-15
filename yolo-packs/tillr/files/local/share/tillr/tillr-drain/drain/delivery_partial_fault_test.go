package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type partialFaultSteps struct {
	*workflowSteps
	mu            sync.Mutex
	failFirstLand bool
	landAttempts  int
	landings      []string
	runsOn        []string
	runIDs        []string
	forkRunID     string
}

func (s *partialFaultSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	active, err := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, TargetFile))
	if err == nil {
		target = strings.TrimSpace(string(active))
	}
	s.mu.Lock()
	s.runsOn = append(s.runsOn, target)
	s.runIDs = append(s.runIDs, req.RunID)
	s.mu.Unlock()
	if req.NodeID == "classify" || req.NodeID == "plan" {
		dir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(dir, deliveryOutput), `{"kind":"both","fork":"pi","write_paths":["a.txt"]}`)
	} else {
		if err := os.MkdirAll(filepath.Join(target, "tools/"+req.ItemID), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/"+req.ItemID+"/delivered.txt"), req.RunID+"\n")
		runGit(s.t, target, "add", "tools/"+req.ItemID+"/delivered.txt")
		runGit(s.t, target, "commit", "-qm", "delivery piece "+req.RunID)
	}
	report := "RESULT: done\n"
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	writeForkFile(s.t, path, report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-15T00:00:00Z",
		FinishedAt:   "2026-11-15T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, nil
}

func (s *partialFaultSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		return appendEffect(tx, GateVerdictKind, c.RunID, map[string]any{
			"verdict_id": "v-" + c.RunID,
			"run_id":     c.RunID,
			"result":     "pass",
		}, time.Date(2026, 11, 15, 0, 1, 0, 0, time.UTC))
	})
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *partialFaultSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.mu.Lock()
	s.landAttempts++
	fail := s.failFirstLand && s.landAttempts == 1 && c.BaseRef == "refs/heads/patch/pi"
	if c.BaseRef == "refs/heads/patch/pi" {
		s.forkRunID = c.RunID
	}
	s.mu.Unlock()
	if fail {
		return LandOutcome{}, Externalf("simulated lander harness error")
	}
	var outcome LandOutcome
	if c.BaseRef == "refs/heads/patch/pi" {
		runGit(s.t, s.f.root, "fetch", "--no-tags", c.Worktree, "refs/heads/main:"+c.BaseRef)
		fixtureLanding(s.t, s.f.storePath, c)
		outcome = LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}
	} else {
		var err error
		outcome, err = s.workflowSteps.Land(ctx, c)
		if err != nil || outcome.Result != LandLanded {
			return outcome, err
		}
	}
	// The observer cancels the loop after both landing receipts are written.
	s.mu.Lock()
	s.landings = append(s.landings, c.BaseRef)
	s.mu.Unlock()
	return outcome, nil
}

func setupMixedForkFixture(t *testing.T) (refusalLoopFixture, *Loop, *partialFaultSteps) {
	t.Helper()
	f, l, steps := workflowLoopFixtureWithLanes(t, 3, "")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
	l.cfg.Policy.Seats["classify"] = "fixture"
	if err := os.Mkdir(filepath.Join(f.root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".forks/\n")
	runGit(t, f.root, "add", "bin/pi-forks.list", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "fork catalog")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='single-worker@v1',allowed_paths='["tools/item-a/"]',body_ref='' WHERE item_id='item-a'`)
		return err
	})
	// Independent commits can differ by a timestamp. Stage every lane from
	// the same commit so the next lane has no undelivered fork history.
	first := filepath.Join(f.root, ".forks/lanes", l.cfg.Lanes[0], "pi")
	if err := os.MkdirAll(first, 0755); err != nil {
		t.Fatal(err)
	}
	runGit(t, first, "init", "-qb", "main")
	writeForkFile(t, filepath.Join(first, "fork.txt"), "base\n")
	runGit(t, first, "add", "fork.txt")
	runGit(t, first, "commit", "-qm", "fork base")
	runGit(t, f.root, "fetch", "--no-tags", first, "refs/heads/main:refs/heads/patch/pi")
	tip := runGit(t, f.root, "rev-parse", "refs/heads/patch/pi")
	for _, lane := range l.cfg.Lanes {
		fork := filepath.Join(f.root, ".forks/lanes", lane, "pi")
		if fork != first {
			runGit(t, f.root, "clone", "-q", first, fork)
		}
		if head := runGit(t, fork, "rev-parse", "HEAD"); head != tip {
			t.Fatalf("%s fork starts at %s, want patch/pi tip %s", lane, head, tip)
		}
	}
	s := &partialFaultSteps{workflowSteps: steps}
	l.cfg.Steps = s
	return f, l, s
}

func TestPartialDeliveryAfterClearedLanderFaultDispatchesRepoPart(t *testing.T) {
	f, l, s := setupMixedForkFixture(t)
	s.failFirstLand = true
	l.cfg.ExitWhenDrained = false
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	var cleared bool
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !cleared {
					var seq int64
					fixtureRead(t, f, func(r *store.Reader) error {
						faults, err := ReadItemFaults(r)
						if err != nil {
							return err
						}
						if h, ok := faults["item-a"]; ok && h.Reason == ReasonLandHarnessError {
							seq = h.Seq
						}
						return nil
					})
					if seq > 0 {
						cleared = true
						fixtureWrite(t, f, func(tx *store.Tx) error {
							return ClearItemFault(tx, "item-a", seq, l.cfg.Now().UTC())
						})
					}
					continue
				}
				s.mu.Lock()
				n := len(s.landings)
				s.mu.Unlock()
				if n >= 2 {
					cancel()
					return
				}
			}
		}
	}()

	res, err := l.Run(ctx)
	if err != nil || len(s.landings) != 2 || s.landings[0] != "refs/heads/patch/pi" || s.landings[1] != "" {
		t.Fatalf("want 2 landings (fork + repo), got %d: %q (err=%v, stop=%s, runs=%v)", len(s.landings), s.landings, err, res.Stop, s.runIDs)
	}
}

func TestRetryOnPassedGateNeedsNoGateFailedAckAndDispatches(t *testing.T) {
	f, l, s := setupMixedForkFixture(t)
	at := time.Date(2026, 11, 15, 0, 2, 0, 0, time.UTC)
	runID := "run-item-a-a1-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref = ''`); err != nil {
			return err
		}
		rec := run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:01:00Z",
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		if err := appendEffect(tx, GateVerdictKind, runID, map[string]any{
			"verdict_id": "v-" + runID, "run_id": runID, "result": "pass",
		}, at); err != nil {
			return err
		}
		return appendEffectOn(tx, deliveryPartialKind, "item", "item-a", deliveryDecision{
			Kind: "both", Fork: "pi", ForkLanded: "abc123", ForkRun: runID,
		}, at)
	})

	// Passing --acknowledge gate-failed on a run whose gate passed must be refused
	// and point to the bare retry command.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath:   f.storePath,
			ItemID:      "item-a",
			RunID:       runID,
			By:          "operator",
			Why:         "dispatch repository piece",
			Acknowledge: RetryAckGateFailed,
			At:          at.Add(time.Minute),
		})
		if err == nil {
			t.Fatalf("AuthorizeRetry with --acknowledge gate-failed on a passed gate unexpectedly succeeded")
		}
		if !strings.Contains(err.Error(), "gate passed") || strings.Contains(err.Error(), "--acknowledge gate-failed") && strings.Contains(err.Error(), "accepted command: tillr drain retry --item item-a --run "+runID+" --by <who> --why <reason> --acknowledge gate-failed") {
			t.Fatalf("unexpected refusal message: %v", err)
		}
		return nil
	})

	// AuthorizeRetry on a run whose gate passed must succeed without --acknowledge gate-failed.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath,
			ItemID:    "item-a",
			RunID:     runID,
			By:        "operator",
			Why:       "dispatch repository piece",
			At:        at.Add(time.Minute),
		})
		if err != nil {
			t.Fatalf("AuthorizeRetry on passed gate refused without --acknowledge gate-failed: %v", err)
		}
		return nil
	})

	// Why must plan the operator retry on a free lane, and Loop.Run must dispatch it.
	l.cfg.ExitWhenDrained = true
	res, err := l.Run(context.Background())
	if err != nil {
		t.Fatalf("Loop.Run after passed-gate retry: %v (res=%+v)", err, res)
	}
	if len(s.landings) != 1 || s.landings[0] != "" {
		t.Fatalf("want 1 repo landing after accepted operator retry, got %v (runs=%v)", s.landings, s.runIDs)
	}
}
