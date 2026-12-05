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
