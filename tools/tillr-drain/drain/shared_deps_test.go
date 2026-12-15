package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestReconcileSharedDependenciesLinksMatchingIgnoredPath(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(root, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(worktree, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v1\n")
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}

	deps := []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}
	if err := reconcileSharedDependencies(context.Background(), root, worktree, deps, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	link := filepath.Join(worktree, "node_modules")
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", link)
	}
	if target, err := filepath.EvalSymlinks(link); err != nil || target != filepath.Join(root, "node_modules") {
		t.Fatalf("symlink target = %q, %v; want %q", target, err, filepath.Join(root, "node_modules"))
	}
	if status := sharedDepsGit(t, worktree, "status", "--porcelain"); status != "" {
		t.Fatalf("worktree is dirty after reuse: %q", status)
	}
	if _, err := os.Stat(filepath.Join(root, "node_modules")); err != nil {
		t.Fatalf("main dependency directory was modified: %v", err)
	}
}

func TestReconcileSharedDependenciesRemovesStaleSymlinkOnLockfileMismatch(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(worktree, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v2\n")
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(worktree, "node_modules")
	if err := os.Symlink(filepath.Join(root, "node_modules"), link); err != nil {
		t.Fatal(err)
	}

	deps := []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}
	if err := reconcileSharedDependencies(context.Background(), root, worktree, deps, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("stale symlink remains: %v", err)
	}
}

func TestReconcileSharedDependenciesRemovesStaleSymlinkWithoutLaneLockfile(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	if err := os.Remove(filepath.Join(worktree, "package-lock.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(worktree, "node_modules")
	if err := os.Symlink(filepath.Join(root, "node_modules"), link); err != nil {
		t.Fatal(err)
	}

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("stale symlink remains without a lane lockfile: %v", err)
	}
}

func TestReconcileSharedDependenciesMissingSourceIsNoOp(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(worktree, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v1\n")
	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(worktree, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("missing main target created a worktree path: %v", err)
	}
}

func TestReconcileSharedDependenciesNegativeControlPreservesRealDirectory(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(worktree, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v1\n")
	if err := os.MkdirAll(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(worktree, "node_modules")
	if err := os.Mkdir(local, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(local, "lane-owned")
	writeSharedDepsFile(t, marker, "keep\n")

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "keep\n" {
		t.Fatalf("real dependency directory was replaced: %q, %v", got, err)
	}
}

func TestReconcileSharedDependenciesRefusesUnignoredDestination(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	if err := os.Remove(filepath.Join(worktree, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}

	err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, "")
	if err == nil {
		t.Fatal("unignored shared dependency unexpectedly succeeded")
	}
	if _, statErr := os.Lstat(filepath.Join(worktree, "node_modules")); !os.IsNotExist(statErr) {
		t.Fatalf("unignored path was linked: %v", statErr)
	}
}

func TestReconcileSharedDependenciesMatchesExclusionByExactLine(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v1\n")
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	exclude := strings.TrimSpace(sharedDepsGit(t, worktree, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	writeSharedDepsFile(t, exclude, "/frontend/node_modules\r\n")

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	got, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "/frontend/node_modules\r\n/node_modules\n") {
		t.Fatalf("exact dependency exclusion was not appended: %q", got)
	}
}

func TestReconcileSharedDependenciesRejectsSymlinkedParentBeforeDestinationAccess(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "frontend"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "frontend", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(worktree, "frontend")); err != nil {
		t.Fatal(err)
	}
	outsideLink := filepath.Join(outside, "node_modules")
	if err := os.Symlink(filepath.Join(root, "frontend", "node_modules"), outsideLink); err != nil {
		t.Fatal(err)
	}
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v2\n")

	err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "frontend/node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "symlinked parent") {
		t.Fatalf("reconcile error = %v, want symlinked parent refusal", err)
	}
	if info, err := os.Lstat(outsideLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("outside symlink was touched: info=%v err=%v", info, err)
	}
}

func TestReconcileSharedDependenciesPreservesForeignSymlink(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(worktree, "node_modules")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	writeSharedDepsFile(t, filepath.Join(worktree, "package-lock.json"), "lock-v2\n")

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if target, err := os.Readlink(link); err != nil || target != outside {
		t.Fatalf("foreign symlink target = %q, %v; want %q", target, err, outside)
	}
}

func TestReconcileSharedDependenciesRefusesInfoExcludeAsIgnoreSource(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	if err := os.Remove(filepath.Join(worktree, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	exclude := strings.TrimSpace(sharedDepsGit(t, worktree, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	writeSharedDepsFile(t, exclude, "/node_modules/\n")

	err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "info/exclude") {
		t.Fatalf("reconcile error = %v, want info/exclude refusal", err)
	}
}

func TestReconcileSharedDependenciesDoesNotAppendWhenGitIgnoresSymlinkPath(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(worktree, ".gitignore"), "node_modules\n")
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	exclude := strings.TrimSpace(sharedDepsGit(t, worktree, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	writeSharedDepsFile(t, exclude, "# sentinel\n")

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	got, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# sentinel\n" {
		t.Fatalf("info/exclude changed despite already-ignored symlink path: %q", got)
	}
}

func TestReconcileSharedDependenciesRemovesManagedSymlinkForNonDirectorySource(t *testing.T) {
	root, worktree := sharedDepsRepos(t)
	writeSharedDepsFile(t, filepath.Join(root, "node_modules"), "not a directory\n")
	link := filepath.Join(worktree, "node_modules")
	absoluteSource, err := filepath.Abs(filepath.Join(root, "node_modules"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(absoluteSource, link); err != nil {
		t.Fatal(err)
	}

	if err := reconcileSharedDependencies(context.Background(), root, worktree, []settings.SharedDependency{{Path: "node_modules", Lockfiles: []string{"package-lock.json"}}}, nil, ""); err != nil {
		t.Fatalf("reconcileSharedDependencies: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("managed symlink remains for non-directory source: %v", err)
	}
}

func sharedDepsRepos(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	sharedDepsGit(t, root, "init", "-q")
	writeSharedDepsFile(t, filepath.Join(root, ".gitignore"), "node_modules/\n")
	writeSharedDepsFile(t, filepath.Join(root, "package-lock.json"), "lock-v1\n")
	sharedDepsGit(t, root, "add", ".gitignore", "package-lock.json")
	sharedDepsGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "base")
	worktree := filepath.Join(t.TempDir(), "worktree")
	sharedDepsGit(t, root, "worktree", "add", "-q", "--detach", worktree, "HEAD")
	return root, worktree
}

func writeSharedDepsFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sharedDepsGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
