package trunkgreen

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestVerifyAndSettleRebasedBase(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "a.txt")
	runGitTest(t, root, "commit", "-m", "base")
	baseSHA := runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "b.txt")
	runGitTest(t, root, "commit", "-m", "trunk move")
	targetSHA := runGitTest(t, root, "rev-parse", "HEAD")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "lane/item-1", worktree, targetSHA)
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(baseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(baseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteMonotonic(ctx, root, laneDir, Status{
		State:         StateGreenAdvanced,
		StagedBaseSHA: baseSHA,
		TargetSHA:     targetSHA,
	}); err != nil {
		t.Fatal(err)
	}

	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    baseSHA,
		PreviousBaseSHA:  baseSHA,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  baseSHA,
		RebasedToHead:    targetSHA,
		TrunkGreenSeq:    1,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if got := readTrimmed(filepath.Join(laneDir, "base_sha")); got != targetSHA {
		t.Fatalf("base_sha = %s, want %s", got, targetSHA)
	}
	if got := readTrimmed(filepath.Join(laneDir, "item_base_sha")); got != targetSHA {
		t.Fatalf("item_base_sha = %s, want %s", got, targetSHA)
	}

	// Second call is idempotent (Advanced == false).
	res2, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil || !res2.Present || res2.Advanced {
		t.Fatalf("expected idempotent second call, got res=%+v err=%v", res2, err)
	}

	// Forged non-trunk effective_base_sha must be rejected.
	runGitTest(t, root, "checkout", "-b", "forged", baseSHA)
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "f.txt")
	runGitTest(t, root, "commit", "-m", "forged")
	forgedSHA := runGitTest(t, root, "rev-parse", "HEAD")
	runGitTest(t, root, "checkout", "main")
	forgedRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    baseSHA,
		PreviousBaseSHA:  baseSHA,
		EffectiveBaseSHA: forgedSHA,
		RebasedFromHead:  baseSHA,
		RebasedToHead:    forgedSHA,
		TrunkGreenSeq:    1,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), forgedRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA); err == nil {
		t.Fatal("expected refusal for forged effective_base_sha")
	}
}

func TestVerifyAndSettleRebasedBaseWithNodeBaseSHA(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "a.txt")
	runGitTest(t, root, "commit", "-m", "base")
	baseSHA := runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "trunk.txt"), []byte("trunk\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "trunk.txt")
	runGitTest(t, root, "commit", "-m", "trunk")
	targetSHA := runGitTest(t, root, "rev-parse", "HEAD")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "lane/item-1", worktree, targetSHA)
	runGitTest(t, worktree, "config", "user.name", "Test")
	runGitTest(t, worktree, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(worktree, "n1.txt"), []byte("n1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, worktree, "add", "n1.txt")
	runGitTest(t, worktree, "commit", "-m", "node 1")
	nodeEff := runGitTest(t, worktree, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(worktree, "n2.txt"), []byte("n2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, worktree, "add", "n2.txt")
	runGitTest(t, worktree, "commit", "-m", "node 2")
	headSHA := runGitTest(t, worktree, "rev-parse", "HEAD")

	if err := writeAtomic(laneDir, "base_sha", []byte("old-node-base\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(laneDir, "item_base_sha", []byte(baseSHA+"\n")); err != nil {
		t.Fatal(err)
	}
	tgRaw, _ := json.Marshal(Status{
		Seq:           2,
		State:         StateGreenAdvanced,
		StagedBaseSHA: baseSHA,
		TargetSHA:     targetSHA,
		UpdatedAt:     "2026-12-02T00:00:00Z",
	})
	if err := writeAtomic(laneDir, FileName, append(tgRaw, '\n')); err != nil {
		t.Fatal(err)
	}
	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:        baseSHA,
		PreviousBaseSHA:      baseSHA,
		EffectiveBaseSHA:     targetSHA,
		EffectiveNodeBaseSHA: nodeEff,
		RebasedFromHead:      headSHA,
		RebasedToHead:        headSHA,
		TrunkGreenSeq:        2,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != targetSHA || res.EffectiveNodeBaseSHA != nodeEff {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if got := readTrimmed(filepath.Join(laneDir, "base_sha")); got != nodeEff {
		t.Fatalf("base_sha = %s, want %s", got, nodeEff)
	}
	if got := readTrimmed(filepath.Join(laneDir, "item_base_sha")); got != targetSHA {
		t.Fatalf("item_base_sha = %s, want %s", got, targetSHA)
	}
}

func TestVerifyAndSettleRebasedBaseWithoutTrunkGreenJSON(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "a.txt")
	runGitTest(t, root, "commit", "-m", "base")
	baseSHA := runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "b.txt")
	runGitTest(t, root, "commit", "-m", "trunk move")
	targetSHA := runGitTest(t, root, "rev-parse", "HEAD")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "lane/item-1", worktree, targetSHA)
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(baseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(baseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    baseSHA,
		PreviousBaseSHA:  baseSHA,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  baseSHA,
		RebasedToHead:    targetSHA,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase without trunk-green.json: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if got := readTrimmed(filepath.Join(laneDir, "base_sha")); got != targetSHA {
		t.Fatalf("base_sha = %s, want %s", got, targetSHA)
	}
	if got := readTrimmed(filepath.Join(laneDir, "item_base_sha")); got != targetSHA {
		t.Fatalf("item_base_sha = %s, want %s", got, targetSHA)
	}
}

func TestVerifyAndSettleRebasedBaseWithRefusedLaneStagedBase(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "a.txt")
	runGitTest(t, root, "commit", "-m", "base")
	itemBaseSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Create a refused lane commit branched from itemBaseSHA (off-trunk).
	runGitTest(t, root, "checkout", "-b", "lane/refused", itemBaseSHA)
	if err := os.WriteFile(filepath.Join(root, "lane.txt"), []byte("lane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "lane.txt")
	runGitTest(t, root, "commit", "-m", "refused lane commit")
	refusedStagedSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Create an unrelated off-trunk commit not descended from itemBaseSHA.
	runGitTest(t, root, "checkout", "--orphan", "unrelated")
	if err := os.WriteFile(filepath.Join(root, "u.txt"), []byte("u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "u.txt")
	runGitTest(t, root, "commit", "-m", "unrelated")
	unrelatedSHA := runGitTest(t, root, "rev-parse", "HEAD")

	// Advance main twice ahead of itemBaseSHA.
	runGitTest(t, root, "checkout", "main")
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "b.txt")
	runGitTest(t, root, "commit", "-m", "trunk move 1")
	target1SHA := runGitTest(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "c.txt"), []byte("c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "c.txt")
	runGitTest(t, root, "commit", "-m", "trunk move 2")
	targetSHA := runGitTest(t, root, "rev-parse", "HEAD")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "lane/item-1", worktree, targetSHA)
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(refusedStagedSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate a second in-run rebase onto targetSHA where PreviousBaseSHA is target1SHA.
	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    refusedStagedSHA,
		PreviousBaseSHA:  target1SHA,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  refusedStagedSHA,
		RebasedToHead:    targetSHA,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase with refused lane staged base: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != targetSHA || res.PreviousBaseSHA != itemBaseSHA {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if got := readTrimmed(filepath.Join(laneDir, "base_sha")); got != targetSHA {
		t.Fatalf("base_sha = %s, want %s", got, targetSHA)
	}
	if got := readTrimmed(filepath.Join(laneDir, "item_base_sha")); got != targetSHA {
		t.Fatalf("item_base_sha = %s, want %s", got, targetSHA)
	}

	// Second call remains idempotent even after item_base_sha advanced to targetSHA
	// and PreviousBaseSHA was an intermediate trunk target.
	res2, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil || !res2.Present || res2.Advanced {
		t.Fatalf("expected idempotent second call, got res=%+v err=%v", res2, err)
	}

	// An unrelated off-trunk staged_base_sha must still be rejected when unsettled.
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(unrelatedSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    unrelatedSHA,
		PreviousBaseSHA:  itemBaseSHA,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  unrelatedSHA,
		RebasedToHead:    targetSHA,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), badRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA); err == nil {
		t.Fatal("expected refusal for unrelated staged_base_sha")
	}
}

func TestVerifyAndSettleRebasedBaseAllowsTrunkOverlapTarget(t *testing.T) {
	ctx := context.Background()
	root, stagedBase := initGitRepo(t)
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.txt")
	runGit("commit", "-m", "c1")
	c1 := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "b.txt")
	runGit("commit", "-m", "c2")
	c2 := runGit("rev-parse", "HEAD")

	laneDir := t.TempDir()
	durableDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// trunk-green.json is at older c1, while trunk-overlap.json is at newer c2.
	tgRaw, _ := json.Marshal(Status{Seq: 1, State: StateGreenAdvanced, StagedBaseSHA: stagedBase, TargetSHA: c1})
	if err := os.WriteFile(filepath.Join(laneDir, FileName), tgRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	toRaw, _ := json.Marshal(OverlapStatus{Seq: 1, TargetSHA: c2, OverlappingPaths: []string{"b.txt"}})
	if err := os.WriteFile(filepath.Join(laneDir, OverlapFileName), toRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  stagedBase,
		EffectiveBaseSHA: c2,
		RebasedFromHead:  stagedBase,
		RebasedToHead:    c2,
		TrunkOverlapSeq:  1,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, root, laneDir, durableDir, "", c2)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase with trunk-overlap.json: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != c2 || res.TrunkOverlapSeq != 1 {
		t.Fatalf("unexpected settlement: %+v", res)
	}
}

func TestVerifyAndSettleRebasedBaseIgnoresOrphanedTrunkOverlapTarget(t *testing.T) {
	ctx := context.Background()
	root, stagedBase := initGitRepo(t)
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// Create an orphaned pre-replay commit off stagedBase.
	if err := os.WriteFile(filepath.Join(root, "pre.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "pre.txt")
	runGit("commit", "-m", "pre-replay")
	orphanedSHA := runGit("rev-parse", "HEAD")

	// Replay main from stagedBase onto two new commits c1 -> c2.
	runGit("reset", "--hard", stagedBase)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.txt")
	runGit("commit", "-m", "c1")
	c1 := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "b.txt")
	runGit("commit", "-m", "c2")
	c2 := runGit("rev-parse", "HEAD")

	laneDir := t.TempDir()
	durableDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	toRaw, _ := json.Marshal(OverlapStatus{Seq: 1, TargetSHA: orphanedSHA, OverlappingPaths: []string{"pre.txt"}})
	if err := os.WriteFile(filepath.Join(laneDir, OverlapFileName), toRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  stagedBase,
		EffectiveBaseSHA: c2,
		RebasedFromHead:  stagedBase,
		RebasedToHead:    c2,
		TrunkOverlapSeq:  1,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Orphaned trunk-overlap.json target_sha must not block settlement onto on-trunk c2.
	res, err := VerifyAndSettleRebasedBase(ctx, root, laneDir, durableDir, "", c2)
	if err != nil {
		t.Fatalf("VerifyAndSettleRebasedBase with orphaned trunk-overlap.json: %v", err)
	}
	if !res.Present || !res.Advanced || res.EffectiveBaseSHA != c2 {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if _, ok, err := ReadOverlap(laneDir); err != nil || ok {
		t.Fatalf("expected stale trunk-overlap.json removed, got ok=%v err=%v", ok, err)
	}

	// An on-trunk trunk-overlap.json behind effective_base_sha (c1 < c2) is still enforced.
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(stagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	liveRaw, _ := json.Marshal(OverlapStatus{Seq: 2, TargetSHA: c1, OverlappingPaths: []string{"a.txt"}})
	if err := os.WriteFile(filepath.Join(laneDir, OverlapFileName), liveRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAndSettleRebasedBase(ctx, root, laneDir, durableDir, "", c2); err == nil {
		t.Fatal("expected refusal when live on-trunk trunk-overlap.json target_sha is behind effective_base_sha")
	}
}

// TestVerifyAndSettleRebasedBaseBehindEffectiveBaseOffStagedLineage: an item base that is an
// ancestor of the effective base but not of the staged base settles forward (D-OD19 rule 1).
// The item base here is a trunk commit between the staged and effective bases.
func TestVerifyAndSettleRebasedBaseBehindEffectiveBaseOffStagedLineage(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	commit := func(name string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, root, "add", name)
		runGitTest(t, root, "commit", "-m", name)
		return runGitTest(t, root, "rev-parse", "HEAD")
	}
	commit("a.txt")
	stagedSHA := commit("staged.txt")
	itemBaseSHA := commit("item.txt")
	targetSHA := commit("target.txt")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "lane/item-1", worktree, targetSHA)
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(stagedSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "item_base_sha"), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rbRaw, _ := json.Marshal(RebasedBase{
		StagedBaseSHA:    stagedSHA,
		PreviousBaseSHA:  stagedSHA,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  stagedSHA,
		RebasedToHead:    targetSHA,
	})
	if err := os.WriteFile(filepath.Join(durableDir, RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, "", targetSHA)
	if err != nil {
		t.Fatalf("item base behind the effective base must settle forward: %v", err)
	}
	if !res.Advanced || res.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected settlement: %+v", res)
	}
	if got := readTrimmed(filepath.Join(laneDir, "item_base_sha")); got != targetSHA {
		t.Fatalf("item_base_sha = %s, want %s", got, targetSHA)
	}
	if got := readTrimmed(filepath.Join(laneDir, "base_sha")); got != targetSHA {
		t.Fatalf("base_sha = %s, want %s", got, targetSHA)
	}
}
