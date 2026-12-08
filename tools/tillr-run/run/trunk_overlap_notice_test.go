package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckTurnGapTrunkOverlap_SingleDeliveryAckDedup(t *testing.T) {
	laneDir := t.TempDir()
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stagedBase := strings.Repeat("a", 40)
	target1 := strings.Repeat("b", 40)
	target2 := strings.Repeat("c", 40)

	// 1. Absent trunk-overlap.json -> silent.
	notice, err := CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("absent trunk-overlap.json: got (%q, %v), want empty", notice, err)
	}

	// 2. Write trunk-overlap.json -> surfaces once and writes trunk-overlap-ack.json.
	writeOverlap := func(seq int, target string, paths []string) {
		t.Helper()
		raw, _ := json.Marshal(TrunkOverlapStatus{
			Seq:              seq,
			TargetSHA:        target,
			OverlappingPaths: paths,
			UpdatedAt:        "2026-12-08T00:00:00Z",
		})
		if err := os.WriteFile(filepath.Join(laneDir, "trunk-overlap.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeOverlap(1, target1, []string{"pkg/a.go", "pkg/b.go"})

	notice, err = CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil {
		t.Fatalf("CheckTurnGapTrunkOverlap(target1): %v", err)
	}
	if !strings.Contains(notice, target1[:12]) || !strings.Contains(notice, "pkg/a.go, pkg/b.go") || !strings.Contains(notice, "rebase_trunk") {
		t.Fatalf("unexpected overlap notice: %q", notice)
	}
	ack, ok, err := ReadTrunkOverlapAck(durableDir)
	if err != nil || !ok || ack.TargetSHA != target1 || ack.Seq != 1 {
		t.Fatalf("unexpected trunk-overlap-ack.json: ok=%v err=%v ack=%+v", ok, err, ack)
	}

	// 3. Repeated check at same target_sha -> deduplicated (empty).
	notice, err = CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("expected deduplicated empty notice at target1, got (%q, %v)", notice, err)
	}

	// 4. Advance target_sha -> surfaces once for target2, then deduplicates.
	writeOverlap(2, target2, []string{"pkg/c.go"})
	notice, err = CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "mcp__tillr__rebase_trunk")
	if err != nil {
		t.Fatalf("CheckTurnGapTrunkOverlap(target2): %v", err)
	}
	if !strings.Contains(notice, target2[:12]) || !strings.Contains(notice, "mcp__tillr__rebase_trunk") {
		t.Fatalf("unexpected target2 notice: %q", notice)
	}
	notice, err = CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "mcp__tillr__rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("expected deduplicated empty notice at target2, got (%q, %v)", notice, err)
	}

	// 5. If effectiveBase already equals target2, stay silent.
	if err := WriteRebasedBaseAtomic(durableDir, RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  stagedBase,
		EffectiveBaseSHA: target2,
		RebasedFromHead:  stagedBase,
		RebasedToHead:    target2,
	}); err != nil {
		t.Fatal(err)
	}
	writeOverlap(3, target2, []string{"pkg/c.go"})
	notice, err = CheckTurnGapTrunkOverlap(durableDir, worktree, stagedBase, "rebase_trunk")
	if err != nil || notice != "" {
		t.Fatalf("expected empty notice when already at target2, got (%q, %v)", notice, err)
	}
}
