package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckTurnGapTrunkGreen_StatesAndMonotonicAck(t *testing.T) {
	laneDir := t.TempDir()
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}

	stagedBase := "1111111111111111111111111111111111111111"
	target1 := "2222222222222222222222222222222222222222"
	target2 := "3333333333333333333333333333333333333333"

	// 1. Absent trunk-green.json -> silent.
	notice, err := CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("absent trunk-green.json: got (%q, %v), want empty", notice, err)
	}

	// 2. state == "base-proved" -> silent, no ack written.
	writeTG := func(st TrunkGreenStatus) {
		raw, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(laneDir, "trunk-green.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTG(TrunkGreenStatus{
		Seq:           1,
		State:         "base-proved",
		StagedBaseSHA: stagedBase,
		TargetSHA:     target1,
	})
	notice, err = CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("base-proved: got (%q, %v), want empty", notice, err)
	}
	if _, ok, _ := ReadTrunkGreenAck(durableDir); ok {
		t.Fatal("base-proved must not write trunk-green-ack.json")
	}

	// 3. state == "check-repaired-on-tip" -> delivers one notice and writes ack.
	writeTG(TrunkGreenStatus{
		Seq:            2,
		State:          "check-repaired-on-tip",
		StagedBaseSHA:  stagedBase,
		TargetSHA:      target1,
		RepairedChecks: []string{"go-test-tillr-drain"},
	})
	notice, err = CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice == "" {
		t.Fatalf("check-repaired-on-tip: got (%q, %v), want notice", notice, err)
	}
	if !strings.Contains(notice, "222222222222") || !strings.Contains(notice, "rebase_trunk") || !strings.Contains(notice, "go-test-tillr-drain") {
		t.Fatalf("unexpected notice: %q", notice)
	}
	ack, ok, err := ReadTrunkGreenAck(durableDir)
	if err != nil || !ok || ack.TargetSHA != target1 {
		t.Fatalf("ack = (%+v, %v, %v), want target %s", ack, ok, err, target1)
	}

	// 4. Repeated call with same target_sha -> silent.
	notice, err = CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("repeat same target_sha: got (%q, %v), want empty", notice, err)
	}

	// 5. Monotonic advance to target2 with green-advanced -> delivers new notice.
	writeTG(TrunkGreenStatus{
		Seq:           3,
		State:         "green-advanced",
		StagedBaseSHA: stagedBase,
		TargetSHA:     target2,
	})
	notice, err = CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "mcp__tillr__rebase_trunk")
	if err != nil || notice == "" {
		t.Fatalf("green-advanced: got (%q, %v), want notice", notice, err)
	}
	if !strings.Contains(notice, "333333333333") || !strings.Contains(notice, "mcp__tillr__rebase_trunk") {
		t.Fatalf("unexpected notice: %q", notice)
	}

	// 6. If rebased-base.json already advanced effectiveBase to target2 -> silent even without ack.
	_ = os.Remove(filepath.Join(durableDir, TrunkGreenAckFile))
	if err := WriteRebasedBaseAtomic(durableDir, RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  stagedBase,
		EffectiveBaseSHA: target2,
	}); err != nil {
		t.Fatal(err)
	}
	notice, err = CheckTurnGapTrunkGreen(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("already rebased to target2: got (%q, %v), want empty", notice, err)
	}
}

func TestCheckObstacleTrunkGuard(t *testing.T) {
	laneDir := t.TempDir()
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	_ = os.MkdirAll(worktree, 0o755)
	_ = os.MkdirAll(durableDir, 0o755)

	stagedBase := "1111111111111111111111111111111111111111"
	target := "2222222222222222222222222222222222222222"

	// Absent -> no guard.
	if msg := CheckObstacleTrunkGuard(durableDir, worktree, stagedBase, "go-test-a", "rebase_trunk"); msg != "" {
		t.Fatalf("absent: got %q", msg)
	}

	// check-repaired-on-tip: matches repaired check, does not match unrelated check.
	raw, _ := json.Marshal(TrunkGreenStatus{
		Seq:            1,
		State:          "check-repaired-on-tip",
		StagedBaseSHA:  stagedBase,
		TargetSHA:      target,
		RepairedChecks: []string{"go-test-a", "go-test-b"},
	})
	_ = os.WriteFile(filepath.Join(laneDir, "trunk-green.json"), raw, 0o644)

	if msg := CheckObstacleTrunkGuard(durableDir, worktree, stagedBase, "go-test-a", "rebase_trunk"); msg == "" {
		t.Fatal("expected guard when reported check is repaired")
	}
	if msg := CheckObstacleTrunkGuard(durableDir, worktree, stagedBase, "go-test-c", "rebase_trunk"); msg != "" {
		t.Fatalf("expected no guard for unrelated check, got %q", msg)
	}

	// green-advanced: clears any check.
	raw, _ = json.Marshal(TrunkGreenStatus{
		Seq:           2,
		State:         "green-advanced",
		StagedBaseSHA: stagedBase,
		TargetSHA:     target,
	})
	_ = os.WriteFile(filepath.Join(laneDir, "trunk-green.json"), raw, 0o644)
	if msg := CheckObstacleTrunkGuard(durableDir, worktree, stagedBase, "go-test-c", "mcp__tillr__rebase_trunk"); !strings.Contains(msg, "mcp__tillr__rebase_trunk") {
		t.Fatalf("expected guard for green-advanced, got %q", msg)
	}
}
