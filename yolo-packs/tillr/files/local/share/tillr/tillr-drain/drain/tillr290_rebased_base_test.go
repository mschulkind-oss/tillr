package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-run/run"
)

type inspectStage func(StageSpec) error

func (s inspectStage) Stage(_ context.Context, spec StageSpec) error { return s(spec) }

func TestTILLR290FreshStageClearsPriorRebasedBase(t *testing.T) {
	_, l := passFixture(t, "item-a")
	laneDir := l.laneDirPath("lane-1")
	runID := "run-item-a-retry"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
	if err := os.WriteFile(receipt, []byte(`{"effective_base_sha":"stale"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	called := false
	l.cfg.Stage = inspectStage(func(StageSpec) error {
		called = true
		if _, err := os.Stat(receipt); !os.IsNotExist(err) {
			t.Fatalf("prior attempt receipt survived fresh staging: stat err = %v", err)
		}
		return nil
	})
	if err := l.stageLane(context.Background(), StageSpec{LaneID: "lane-1", ItemID: "item-a", RunID: runID}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("stage was not called")
	}
}

func TestTILLR290OrphanedEffectiveBaseIsRetryableRefusal(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-q", "-b", "tillr290-orphan", base)
	writeForkFile(t, filepath.Join(f.root, "orphan.txt"), "orphan\n")
	runGit(t, f.root, "add", "orphan.txt")
	runGit(t, f.root, "commit", "-qm", "orphaned effective base")
	orphan := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	runGit(t, l.laneTarget("lane-1"), "reset", "--hard", orphan)
	writeTILLR290Receipt(t, l, "run-item-a-orphan", trunkgreen.RebasedBase{
		StagedBaseSHA: base, PreviousBaseSHA: base, EffectiveBaseSHA: orphan,
		RebasedFromHead: base, RebasedToHead: orphan,
	})
	_, err := l.settleRebasedBase(ctx, "lane-1", "item-a", "run-item-a-orphan", base, time.Now())
	refusal := asLaneRefusal(err)
	if refusal == nil || refusal.Reason != ReasonStaleBase {
		t.Fatalf("settlement error = %v, want retryable %s refusal", err, ReasonStaleBase)
	}
}

func TestTILLR290MismatchedStagedAndRebasedFromIsRetryableRefusal(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-q", "-b", "tillr290-staged", base)
	writeForkFile(t, filepath.Join(f.root, "staged.txt"), "staged\n")
	runGit(t, f.root, "add", "staged.txt")
	runGit(t, f.root, "commit", "-qm", "staged receipt base")
	staged := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	writeTILLR290Receipt(t, l, "run-item-a-mismatch", trunkgreen.RebasedBase{
		StagedBaseSHA: staged, PreviousBaseSHA: base, EffectiveBaseSHA: base,
		RebasedFromHead: base, RebasedToHead: base,
	})
	_, err := l.settleRebasedBase(ctx, "lane-1", "item-a", "run-item-a-mismatch", base, time.Now())
	refusal := asLaneRefusal(err)
	if refusal == nil || refusal.Reason != ReasonStaleBase {
		t.Fatalf("settlement error = %v, want retryable %s refusal", err, ReasonStaleBase)
	}
}

func writeTILLR290Receipt(t *testing.T, l *Loop, runID string, rb trunkgreen.RebasedBase) {
	t.Helper()
	durableDir := run.DurableDir(l.laneDirPath("lane-1"), runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rb)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(durableDir, trunkgreen.RebasedBaseFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// An obstacle is authoritative without a candidate, so a stale rebased-base receipt
// must be recorded as base evidence rather than converting the obstacle to a no-op.
func TestLandingObstacleStaleRebasedBaseKeepsTypedOffer(t *testing.T) {
	ctx := context.Background()
	f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	rec := run.Record{RunID: d.RunRequest.RunID}
	base := l.laneBase(d.LaneID)
	if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID), landingOfferFile, landingOffer{
		CallID: "call-stale-obstacle", Tool: "obstacle", Base: base,
		Obstacle: &landingOfferObstacle{Kind: "access", Fields: map[string]string{
			"missing": "credential", "evidence": "access denied",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "checkout", "-q", "-b", "tillr471-obstacle-staged", base)
	writeForkFile(t, filepath.Join(f.root, "obstacle-staged.txt"), "staged\n")
	runGit(t, f.root, "add", "obstacle-staged.txt")
	runGit(t, f.root, "commit", "-qm", "staged receipt base")
	staged := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	writeTILLR290Receipt(t, l, rec.RunID, trunkgreen.RebasedBase{
		StagedBaseSHA: staged, PreviousBaseSHA: base, EffectiveBaseSHA: base,
		RebasedFromHead: base, RebasedToHead: base,
	})
	got, err := l.intakeLandingOffer(ctx, d, rec, base)
	if err != nil || got != landingOfferSubmitted {
		t.Fatalf("obstacle intake with stale rebased base = (%v, %v), want (%v, nil)", got, err, landingOfferSubmitted)
	}
}

// A normal landing offer whose run holds a stale rebased-base receipt is a no-op refusal
// the lane retries from the current trunk, not a settle-failed hold.
func TestLandingOfferAcceptsBaseThatAdvancedAfterSettlementSnapshot(t *testing.T) {
	ctx := context.Background()
	f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	rec := run.Record{RunID: d.RunRequest.RunID}
	oldBase := l.laneBase(d.LaneID)
	oldHead := runGit(t, l.laneTarget(d.LaneID), "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "new-trunk.txt"), "landed while worker ran\n")
	runGit(t, f.root, "add", "new-trunk.txt")
	runGit(t, f.root, "commit", "-qm", "advance trunk during worker run")
	newBase := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, l.laneTarget(d.LaneID), "rebase", "--onto", newBase, oldBase)
	newHead := runGit(t, l.laneTarget(d.LaneID), "rev-parse", "HEAD")

	writeTILLR290Receipt(t, l, rec.RunID, trunkgreen.RebasedBase{
		StagedBaseSHA: oldBase, PreviousBaseSHA: oldBase, EffectiveBaseSHA: newBase,
		RebasedFromHead: oldHead, RebasedToHead: newHead,
	})
	if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID), landingOfferFile, landingOffer{
		CallID: "call-rebased-after-snapshot", Base: newBase, Commit: newHead,
	}); err != nil {
		t.Fatal(err)
	}

	got, err := l.intakeLandingOffer(ctx, d, rec, oldBase)
	if err != nil || got != landingOfferSubmitted {
		t.Fatalf("intakeLandingOffer with live base %s and stale settlement snapshot %s = (%v, %v), want (%v, nil)", newBase, oldBase, got, err, landingOfferSubmitted)
	}
	if got := l.laneFile(d.LaneID, BaseSHAFile); got != newBase {
		t.Fatalf("lane base = %s, want effective base %s", got, newBase)
	}
	if got := l.laneFile(d.LaneID, ItemBaseSHAFile); got != newBase {
		t.Fatalf("item base = %s, want effective base %s", got, newBase)
	}
}

func TestLandingOfferStaleRebasedBaseIsRetryableNoOp(t *testing.T) {
	ctx := context.Background()
	f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	rec := run.Record{RunID: d.RunRequest.RunID}
	base := l.laneBase(d.LaneID)
	if got, err := l.intakeLandingOffer(ctx, d, rec, base); err != nil || got != landingOfferSubmitted {
		t.Fatalf("initial offer: %v, %v", got, err)
	}
	runGit(t, f.root, "checkout", "-q", "-b", "tillr290-intake-staged", base)
	writeForkFile(t, filepath.Join(f.root, "intake-staged.txt"), "staged\n")
	runGit(t, f.root, "add", "intake-staged.txt")
	runGit(t, f.root, "commit", "-qm", "staged receipt base")
	staged := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "main")
	writeTILLR290Receipt(t, l, rec.RunID, trunkgreen.RebasedBase{
		StagedBaseSHA: staged, PreviousBaseSHA: base, EffectiveBaseSHA: base,
		RebasedFromHead: base, RebasedToHead: base,
	})
	got, err := l.intakeLandingOffer(ctx, d, rec, base)
	if err != nil || got != landingOfferMissingCommit {
		t.Fatalf("intakeLandingOffer under stale rebased base = (%v, %v), want (%v, nil): a retryable no-op, not settle-failed", got, err, landingOfferMissingCommit)
	}
}
