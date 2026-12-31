package lanepool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/preserved"
)

func TestApplyPreservedWorkCleansUntrackedZeroByteNoBackup(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-m", "base")
	run("checkout", "-b", "preserved-branch")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("preserved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "-am", "preserved")
	run("update-ref", "refs/tillr/preserved/run-1", "HEAD")
	run("checkout", "-B", "main", "HEAD~1")

	nb := filepath.Join(repo, ".nobackup")
	if err := os.WriteFile(nb, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	host := RepoHost{
		Git: func(ctx context.Context, dir string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
			out, err := cmd.CombinedOutput()
			return string(out), err
		},
	}
	conflict, err := host.ApplyPreservedWork(ctx, "lane-1", repo, preserved.PreservedWork{
		Ref: "refs/tillr/preserved/run-1",
	})
	if err != nil {
		t.Fatalf("ApplyPreservedWork with untracked zero-byte .nobackup failed: %v", err)
	}
	if conflict != nil {
		t.Fatalf("unexpected conflict: %+v", conflict)
	}
	if _, err := os.Stat(nb); !os.IsNotExist(err) {
		t.Fatalf("expected untracked zero-byte .nobackup to be removed, stat err = %v", err)
	}
}
