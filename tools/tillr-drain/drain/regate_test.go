package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func regateRefusedFixture(t *testing.T) (refusalLoopFixture, *Loop, *acquittalRegateSteps, string, Candidate) {
	t.Helper()
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	reqID := fileFixtureRequestWith(t, f, "Re-gate refused candidate test\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", c.RunID, map[string]string{"result": GateFailed}, l.cfg.Now().UTC()); err != nil {
				return GateOutcome{}, err
			}
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				SuspectPaths:  []string{"request.txt"},
				CheckWatches:  map[string][]string{"unit": {"request.txt"}},
			}, nil
		},
	}
	l.cfg.Steps = steps
	l.cfg.ItemWorktrees = true

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if result.RefusedSteps[RefusalGate] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1", RefusalGate, result.RefusedSteps[RefusalGate])
	}
	if len(steps.runIDs) != 1 || len(steps.gateCalls) != 1 {
		t.Fatalf("runs=%d gates=%d, want 1 and 1", len(steps.runIDs), len(steps.gateCalls))
	}
	return f, l, steps, reqID, steps.gateCalls[0]
}

func TestRetryRegateGatesSameCommitAgainAndLandsWithoutNewRun(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, firstCand := regateRefusedFixture(t)

	var regate Regate
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		regate, err = AuthorizeRegate(ctx, tx, RegateRequest{
			StorePath: f.storePath,
			Root:      f.root,
			LaneRoot:  f.laneRoot,
			ItemID:    reqID,
			RunID:     firstCand.RunID,
			By:        "owner",
			Why:       "unrelated flake cleared",
			At:        l.cfg.Now(),
		})
		return err
	})
	if regate.RequestedBy != "owner" || regate.Reason != "unrelated flake cleared" || regate.HeadSHA != firstCand.HeadSHA {
		t.Fatalf("regate = %+v", regate)
	}

	steps.mu.Lock()
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", c.RunID, map[string]string{"result": GatePassed}, l.cfg.Now().UTC()); err != nil {
			return GateOutcome{}, err
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}
	steps.mu.Unlock()

	var reportBuf strings.Builder
	l.cfg.Report = &reportBuf
	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	if len(steps.runIDs) != 1 {
		t.Fatalf("worker runs = %v, want 1 (no new worker run)", steps.runIDs)
	}
	if len(steps.gateCalls) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(steps.gateCalls))
	}
	if steps.gateCalls[1].HeadSHA != firstCand.HeadSHA || steps.gateCalls[1].RunID != firstCand.RunID {
		t.Fatalf("second gate call = (%s, %s), want (%s, %s)", steps.gateCalls[1].RunID, steps.gateCalls[1].HeadSHA, firstCand.RunID, firstCand.HeadSHA)
	}
	if got := fixerState(t, f, reqID); got != StateLanded {
		t.Fatalf("item state = %s, want %s", got, StateLanded)
	}

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var verdicts []string
	var regateActor, regateReason string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, GateVerdictKind, CandidateRegateKind)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if ev.Kind == GateVerdictKind && ev.ObjectID != nil && *ev.ObjectID == firstCand.RunID {
				var p struct {
					Result string `json:"result"`
				}
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					return err
				}
				verdicts = append(verdicts, p.Result)
			}
			if ev.Kind == CandidateRegateKind && ev.ObjectID != nil && *ev.ObjectID == firstCand.RunID {
				var p Regate
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					return err
				}
				regateActor, regateReason = p.RequestedBy, p.Reason
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(verdicts) != 2 || verdicts[0] != GateFailed || verdicts[1] != GatePassed {
		t.Fatalf("gate.verdict results = %v, want [%s %s]", verdicts, GateFailed, GatePassed)
	}
	if regateActor != "owner" || regateReason != "unrelated flake cleared" {
		t.Fatalf("recorded regate = (%q, %q), want (owner, unrelated flake cleared)", regateActor, regateReason)
	}
}

func TestRetryRegateSecondFailureRecordsOrdinaryRefusal(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, firstCand := regateRefusedFixture(t)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRegate(ctx, tx, RegateRequest{
			StorePath: f.storePath,
			Root:      f.root,
			LaneRoot:  f.laneRoot,
			ItemID:    reqID,
			RunID:     firstCand.RunID,
			By:        "owner",
			Why:       "re-check after env fix",
			At:        l.cfg.Now(),
		})
		return err
	})

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	if len(steps.runIDs) != 1 {
		t.Fatalf("worker runs = %v, want 1 (no new worker run)", steps.runIDs)
	}
	if len(steps.gateCalls) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(steps.gateCalls))
	}
	if result.Rejected != 1 || result.RefusedSteps[RefusalGate] != 1 {
		t.Fatalf("second pass rejected=%d steps=%v, want one gate refusal", result.Rejected, result.RefusedSteps)
	}
	if steps.gateCalls[1].RunID != firstCand.RunID || steps.gateCalls[1].HeadSHA != firstCand.HeadSHA {
		t.Fatalf("re-gate judged %s at %s, want %s at %s", steps.gateCalls[1].RunID, steps.gateCalls[1].HeadSHA, firstCand.RunID, firstCand.HeadSHA)
	}
	if got := countStoreEvents(t, f.storePath, GateVerdictKind, firstCand.RunID); got != 2 {
		t.Fatalf("gate.verdict count = %d, want 2", got)
	}
	if got := countStoreEvents(t, f.storePath, RefusalKind, firstCand.RunID); got != 2 {
		t.Fatalf("drain.refusal count = %d, want 2", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, GateVerdictKind, RefusalKind, CandidateRegateKind)
		if err != nil {
			return err
		}
		want := []string{GateVerdictKind, RefusalKind, CandidateRegateKind, GateVerdictKind, RefusalKind}
		var i int
		for _, e := range events {
			if e.ObjectID == nil || *e.ObjectID != firstCand.RunID {
				continue
			}
			if i >= len(want) || e.Kind != want[i] {
				t.Fatalf("unexpected %s at seq %d for %s, want sequence %v", e.Kind, e.Seq, firstCand.RunID, want)
			}
			if e.Kind == RefusalKind {
				var p refusalPayload
				if err := json.Unmarshal(e.Payload, &p); err != nil {
					return err
				}
				if p.Step != RefusalGate {
					t.Fatalf("refusal at seq %d has step %q, want %q", e.Seq, p.Step, RefusalGate)
				}
			}
			i++
		}
		if i != len(want) {
			t.Fatalf("only %d events for %s, want sequence %v", i, firstCand.RunID, want)
		}
		return nil
	})
}

func TestRetryRegateRefusesWhenLaneNoLongerHoldsHead(t *testing.T) {
	ctx := context.Background()
	f, l, _, reqID, firstCand := regateRefusedFixture(t)

	// Advance the lane worktree to a different commit.
	target := filepath.Join(f.laneRoot, firstCand.LaneID, WorktreeDir)
	if err := os.WriteFile(filepath.Join(target, "other.txt"), []byte("moved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, target, "add", "other.txt")
	runGit(t, target, "commit", "-qm", "moved head")

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := AuthorizeRegate(ctx, tx, RegateRequest{
			StorePath: f.storePath,
			Root:      f.root,
			LaneRoot:  f.laneRoot,
			ItemID:    reqID,
			RunID:     firstCand.RunID,
			By:        "owner",
			Why:       "should refuse",
			At:        l.cfg.Now(),
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "no longer holds candidate head") {
		t.Fatalf("AuthorizeRegate err = %v, want refusal naming head mismatch", err)
	}
}

func TestRetryRegateMaterializesPinnedWorktreeWhenItemWorktreeAbsent(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, firstCand := regateRefusedFixture(t)

	// A pooled-slot run keeps its candidate at refs/tillr/runs/<run-id>; its per-item worktree is gone.
	runGit(t, f.root, "update-ref", drainmodel.PinRef(firstCand.RunID), firstCand.HeadSHA)
	target := filepath.Join(f.laneRoot, firstCand.LaneID, WorktreeDir)
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}

	var regate Regate
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		regate, err = AuthorizeRegate(ctx, tx, RegateRequest{
			StorePath: f.storePath,
			Root:      f.root,
			LaneRoot:  f.laneRoot,
			ItemID:    reqID,
			RunID:     firstCand.RunID,
			By:        "owner",
			Why:       "pooled slot worktree removed",
			At:        l.cfg.Now(),
		})
		return err
	})
	if regate.HeadSHA != firstCand.HeadSHA {
		t.Fatalf("regate head = %s, want pinned head %s", regate.HeadSHA, firstCand.HeadSHA)
	}
	if head := runGit(t, target, "rev-parse", "HEAD"); head != firstCand.HeadSHA {
		t.Fatalf("materialized worktree HEAD = %s, want pinned head %s", head, firstCand.HeadSHA)
	}

	// The loop pass now re-gates the preserved commit from the restored worktree.
	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if len(steps.runIDs) != 1 {
		t.Fatalf("worker runs = %v, want 1 (no new worker run)", steps.runIDs)
	}
	if len(steps.gateCalls) != 2 {
		t.Fatalf("gate calls = %d, want 2 (the preserved commit is gated again)", len(steps.gateCalls))
	}
}
