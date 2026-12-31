package ephemeraltag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarkNoBackupAndCacheDir(t *testing.T) {
	dir := t.TempDir()

	MarkNoBackup(dir)
	nbPath := filepath.Join(dir, NoBackupFile)
	data, err := os.ReadFile(nbPath)
	if err != nil {
		t.Fatalf("expected .nobackup marker: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("expected empty .nobackup, got %q", string(data))
	}
	// Idempotent second call.
	MarkNoBackup(dir)

	cacheDir := filepath.Join(dir, "caches")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	MarkCacheDir(cacheDir)
	tagPath := filepath.Join(cacheDir, CacheDirTagFile)
	tagData, err := os.ReadFile(tagPath)
	if err != nil {
		t.Fatalf("expected CACHEDIR.TAG marker: %v", err)
	}
	if !strings.HasPrefix(string(tagData), "Signature: 8a477f597d28d172789f06886806bc55") {
		t.Fatalf("unexpected CACHEDIR.TAG content: %q", string(tagData))
	}
	// Idempotent second call.
	MarkCacheDir(cacheDir)
}

func TestSkipsGitWorktrees(t *testing.T) {
	root := t.TempDir()

	// Repo with .git directory.
	repoDir := filepath.Join(root, "repo-dir")
	subDir := filepath.Join(repoDir, "nested", "pkg")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	MarkNoBackup(repoDir)
	MarkCacheDir(repoDir)
	MarkNoBackup(subDir)
	MarkCacheDir(subDir)
	for _, p := range []string{
		filepath.Join(repoDir, NoBackupFile),
		filepath.Join(repoDir, CacheDirTagFile),
		filepath.Join(subDir, NoBackupFile),
		filepath.Join(subDir, CacheDirTagFile),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected no marker inside git repo at %s (err=%v)", p, err)
		}
	}

	// Linked worktree with .git file.
	wtDir := filepath.Join(root, "wt")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: /tmp/gitdir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	MarkNoBackup(wtDir)
	if _, err := os.Stat(filepath.Join(wtDir, NoBackupFile)); !os.IsNotExist(err) {
		t.Fatalf("expected no marker in linked git worktree (err=%v)", err)
	}

	// Ephemeral .tillr/lanes/lane-1 inside a git repo still gets marked.
	laneDir := filepath.Join(repoDir, ".tillr", "lanes", "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	MarkNoBackup(laneDir)
	if _, err := os.Stat(filepath.Join(laneDir, NoBackupFile)); err != nil {
		t.Fatalf("expected .nobackup in .tillr/lanes/lane-1: %v", err)
	}
}
