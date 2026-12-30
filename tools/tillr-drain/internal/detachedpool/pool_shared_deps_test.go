package detachedpool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestPoolAcquireReconcilesSharedDependencies(t *testing.T) {
	t.Parallel()

	repo, rev1, _ := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[[pool.shared_deps]]\npath = \"node_modules\"\nlockfiles = [\"package-lock.json\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("add", ".gitignore", ".tillr.toml", "package-lock.json")
	runGit("commit", "-m", "add shared_deps config")
	revWithDeps := func() string {
		out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out[:len(out)-1])
	}()

	if err := os.MkdirAll(filepath.Join(repo, "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	tier1 := filepath.Join(t.TempDir(), "tier1")
	pool := New(Config{
		RepoRoot: repo,
		LaneRoot: filepath.Join(t.TempDir(), "lanes"),
		Getenv: func(key string) string {
			if key == EphemeralDirEnv {
				return tier1
			}
			return ""
		},
	})
	defer pool.Close()

	_ = rev1
	slot, release, err := pool.Acquire(context.Background(), revWithDeps)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer release()

	link := filepath.Join(slot, "node_modules")
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", link, err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(repo, "node_modules"))
	if err != nil {
		t.Fatal(err)
	}
	if target != want {
		t.Fatalf("slot node_modules target = %q, want %q", target, want)
	}
}
