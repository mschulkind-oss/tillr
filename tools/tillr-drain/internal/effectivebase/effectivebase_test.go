package effectivebase

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")
	return dir
}

func commitFile(t *testing.T, dir, name, content, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", name)
	runGit(t, dir, "commit", "-m", msg)
	return runGit(t, dir, "rev-parse", "HEAD")
}

func TestEffectiveBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("worker-rebased commit returns head parent", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")
		t2 := commitFile(t, repo, "b.txt", "t2\n", "trunk 2")

		// Worker branches from t1 (even though recorded base is b0).
		runGit(t, repo, "checkout", "-b", "worker", t1)
		reapplyHead := commitFile(t, repo, "c.txt", "w1\n", "worker change")

		got, err := EffectiveBase(ctx, repo, b0, reapplyHead, t2)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != t1 {
			t.Fatalf("got %s, want %s", got, t1)
		}
	})

	t.Run("worker-rebased directly onto trunkSHA returns trunkSHA", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")

		runGit(t, repo, "checkout", "-b", "worker", t1)
		reapplyHead := commitFile(t, repo, "c.txt", "w1\n", "worker change")

		got, err := EffectiveBase(ctx, repo, b0, reapplyHead, t1)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != t1 {
			t.Fatalf("got %s, want %s", got, t1)
		}
	})

	t.Run("non-rebased commit returns baseSHA", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")

		runGit(t, repo, "checkout", "-b", "worker", b0)
		reapplyHead := commitFile(t, repo, "c.txt", "w1\n", "worker change")

		got, err := EffectiveBase(ctx, repo, b0, reapplyHead, t1)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != b0 {
			t.Fatalf("got %s, want %s", got, b0)
		}
	})

	t.Run("root commit returns baseSHA safely", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")

		runGit(t, repo, "checkout", "--orphan", "orphan")
		runGit(t, repo, "rm", "-rf", ".")
		rootCommit := commitFile(t, repo, "orphan.txt", "o\n", "root commit")

		got, err := EffectiveBase(ctx, repo, b0, rootCommit, t1)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != b0 {
			t.Fatalf("got %s, want %s", got, b0)
		}
	})

	t.Run("merge commit returns baseSHA safely", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")

		runGit(t, repo, "checkout", "-b", "side", t1)
		commitFile(t, repo, "side.txt", "s\n", "side")
		runGit(t, repo, "checkout", "-b", "worker", t1)
		commitFile(t, repo, "w.txt", "w\n", "worker")
		runGit(t, repo, "merge", "--no-ff", "-m", "merge side", "side")
		mergeCommit := runGit(t, repo, "rev-parse", "HEAD")

		got, err := EffectiveBase(ctx, repo, b0, mergeCommit, t1)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != b0 {
			t.Fatalf("got %s, want %s", got, b0)
		}
	})

	t.Run("parent not ancestor of trunkSHA returns baseSHA", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")

		runGit(t, repo, "checkout", "-b", "worker", b0)
		commitFile(t, repo, "w1.txt", "w1\n", "worker 1")
		reapplyHead := commitFile(t, repo, "w2.txt", "w2\n", "worker 2")

		got, err := EffectiveBase(ctx, repo, b0, reapplyHead, t1)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != b0 {
			t.Fatalf("got %s, want %s", got, b0)
		}
	})

	t.Run("multi-commit branch from newer trunk ancestor returns that ancestor", func(t *testing.T) {
		repo := initTestRepo(t)
		b0 := commitFile(t, repo, "a.txt", "v0\n", "base")
		t1 := commitFile(t, repo, "a.txt", "v1\n", "trunk 1")
		t2 := commitFile(t, repo, "b.txt", "t2\n", "trunk 2")

		runGit(t, repo, "checkout", "-b", "worker", t1)
		commitFile(t, repo, "w1.txt", "w1\n", "worker 1")
		reapplyHead := commitFile(t, repo, "w2.txt", "w2\n", "worker 2")

		got, err := EffectiveBase(ctx, repo, b0, reapplyHead, t2)
		if err != nil {
			t.Fatalf("EffectiveBase: %v", err)
		}
		if got != t1 {
			t.Fatalf("got %s, want %s", got, t1)
		}
	})
}
