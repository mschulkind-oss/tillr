package lanepool

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func runGitMediaTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, string(out))
	}
	return string(out)
}

func initMediaTestRepo(t *testing.T) (repo, wt1, wt2 string) {
	t.Helper()
	base := t.TempDir()
	repo = filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitMediaTest(t, repo, "init", "-q")
	runGitMediaTest(t, repo, "config", "user.name", "test")
	runGitMediaTest(t, repo, "config", "user.email", "test@example.com")

	files := map[string]struct {
		data []byte
		mode os.FileMode
	}{
		"assets/video.mp4":     {data: bytes.Repeat([]byte("V"), 4096), mode: 0o644},
		"assets/tiny.png":      {data: bytes.Repeat([]byte("P"), 128), mode: 0o644},
		"src/big.txt":          {data: bytes.Repeat([]byte("T"), 4096), mode: 0o644},
		"bin/tool.bin":         {data: bytes.Repeat([]byte("B"), 4096), mode: 0o755},
		"models/character.glb": {data: bytes.Repeat([]byte("M"), 4096), mode: 0o644},
	}
	for rel, spec := range files {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, spec.data, spec.mode); err != nil {
			t.Fatal(err)
		}
	}
	runGitMediaTest(t, repo, "add", ".")
	runGitMediaTest(t, repo, "commit", "-qm", "init")

	lanesRoot := filepath.Join(base, "lanes")
	wt1 = filepath.Join(lanesRoot, "lane-1", "worktree")
	wt2 = filepath.Join(lanesRoot, "lane-2", "worktree")
	runGitMediaTest(t, repo, "worktree", "add", "-q", "-b", "lane-1", wt1, "HEAD")
	runGitMediaTest(t, repo, "worktree", "add", "-q", "-b", "lane-2", wt2, "HEAD")
	return repo, wt1, wt2
}

func inodeAndNlink(t *testing.T, path string) (dev uint64, ino uint64, nlink uint64, mode os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(%s): %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("expected *syscall.Stat_t for %s", path)
	}
	return uint64(st.Dev), st.Ino, uint64(st.Nlink), info.Mode().Perm()
}

func TestDedupWorktreeHardlinkAndUnshare(t *testing.T) {
	_, wt1, wt2 := initMediaTestRepo(t)
	ctx := context.Background()
	cacheDir := BlobCacheDir(filepath.Dir(filepath.Dir(wt1)), wt1)

	opts := DedupOptions{
		Mode:          settings.WorktreeDedupAuto,
		MinBytes:      1024,
		Patterns:      []string{"*.mp4", "bin/**"},
		CacheDir:      cacheDir,
		ForceHardlink: true,
	}

	res1, err := DedupWorktree(ctx, wt1, opts)
	if err != nil {
		t.Fatalf("DedupWorktree wt1: %v", err)
	}
	if res1.Hardlinked != 2 {
		t.Fatalf("wt1 Hardlinked = %d, want 2 (%+v)", res1.Hardlinked, res1)
	}

	res2, err := DedupWorktree(ctx, wt2, opts)
	if err != nil {
		t.Fatalf("DedupWorktree wt2: %v", err)
	}
	if res2.Hardlinked != 2 {
		t.Fatalf("wt2 Hardlinked = %d, want 2 (%+v)", res2.Hardlinked, res2)
	}

	// Verify same inode, nlink >= 3 (cache + wt1 + wt2), and read-only permissions.
	vid1 := filepath.Join(wt1, "assets", "video.mp4")
	vid2 := filepath.Join(wt2, "assets", "video.mp4")
	dev1, ino1, nlink1, mode1 := inodeAndNlink(t, vid1)
	dev2, ino2, nlink2, mode2 := inodeAndNlink(t, vid2)
	if dev1 != dev2 || ino1 != ino2 {
		t.Fatalf("expected shared inode for video.mp4, got (%d,%d) vs (%d,%d)", dev1, ino1, dev2, ino2)
	}
	if nlink1 < 3 || nlink2 < 3 {
		t.Fatalf("expected nlink >= 3, got %d and %d", nlink1, nlink2)
	}
	if mode1 != 0o444 || mode2 != 0o444 {
		t.Fatalf("expected 0444 read-only mode, got %04o and %04o", mode1, mode2)
	}

	// Verify executable bit is preserved as 0555.
	bin1 := filepath.Join(wt1, "bin", "tool.bin")
	_, _, _, binMode := inodeAndNlink(t, bin1)
	if binMode != 0o555 {
		t.Fatalf("expected 0555 read-only executable mode, got %04o", binMode)
	}

	// Non-matching and undersized files must remain unlinked and writable.
	_, _, tinyNlink, tinyMode := inodeAndNlink(t, filepath.Join(wt1, "assets", "tiny.png"))
	if tinyNlink != 1 || tinyMode&0o200 == 0 {
		t.Fatalf("tiny.png unexpectedly deduped: nlink=%d mode=%04o", tinyNlink, tinyMode)
	}
	_, _, txtNlink, txtMode := inodeAndNlink(t, filepath.Join(wt1, "src", "big.txt"))
	if txtNlink != 1 || txtMode&0o200 == 0 {
		t.Fatalf("src/big.txt unexpectedly deduped: nlink=%d mode=%04o", txtNlink, txtMode)
	}

	// Git status must remain clean.
	if status := runGitMediaTest(t, wt1, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean git status after hardlink dedup, got:\n%s", status)
	}

	// Re-running DedupWorktree is an idempotent no-op.
	resAgain, err := DedupWorktree(ctx, wt1, opts)
	if err != nil {
		t.Fatalf("DedupWorktree idempotent: %v", err)
	}
	if resAgain.Hardlinked != 0 || resAgain.AlreadyLinked != 2 {
		t.Fatalf("expected AlreadyLinked=2, Hardlinked=0, got %+v", resAgain)
	}

	// Clean copy-on-write / unshare of vid2 must give it a private writable inode
	// without affecting vid1.
	unshared, err := UnshareFile(vid2)
	if err != nil || !unshared {
		t.Fatalf("UnshareFile(vid2) = (%v, %v), want (true, nil)", unshared, err)
	}
	_, ino2After, nlink2After, mode2After := inodeAndNlink(t, vid2)
	if ino2After == ino1 {
		t.Fatalf("expected new inode after UnshareFile, still %d", ino2After)
	}
	if nlink2After != 1 || mode2After != 0o644 {
		t.Fatalf("expected nlink=1 mode=0644 after unshare, got nlink=%d mode=%04o", nlink2After, mode2After)
	}
	if err := os.WriteFile(vid2, []byte("modified-video"), 0o644); err != nil {
		t.Fatalf("writing unshared file: %v", err)
	}
	// wt1's hardlinked copy must still have the original content.
	got1, err := os.ReadFile(vid1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got1, bytes.Repeat([]byte("V"), 4096)) {
		t.Fatalf("wt1 video.mp4 was mutated through shared hardlink")
	}

	// Dirty file in wt2 must be skipped by DedupWorktree.
	resDirty, err := DedupWorktree(ctx, wt2, opts)
	if err != nil {
		t.Fatalf("DedupWorktree with dirty file: %v", err)
	}
	if resDirty.Skipped != 1 {
		t.Fatalf("expected dirty file skipped=1, got %+v", resDirty)
	}
	got2, err := os.ReadFile(vid2)
	if err != nil || string(got2) != "modified-video" {
		t.Fatalf("dirty file was clobbered: %q, err=%v", string(got2), err)
	}

	// UnshareWorktree on wt1 unshares all remaining hardlinked files cleanly.
	count, err := UnshareWorktree(wt1)
	if err != nil {
		t.Fatalf("UnshareWorktree: %v", err)
	}
	if count != 2 {
		t.Fatalf("UnshareWorktree count = %d, want 2", count)
	}
	_, _, vid1Nlink, vid1Mode := inodeAndNlink(t, vid1)
	_, _, bin1Nlink, bin1Mode := inodeAndNlink(t, bin1)
	if vid1Nlink != 1 || vid1Mode != 0o644 {
		t.Fatalf("vid1 after UnshareWorktree: nlink=%d mode=%04o", vid1Nlink, vid1Mode)
	}
	if bin1Nlink != 1 || bin1Mode != 0o755 {
		t.Fatalf("bin1 after UnshareWorktree: nlink=%d mode=%04o", bin1Nlink, bin1Mode)
	}
}

func TestScopeTouchesExcluded(t *testing.T) {
	excludes := []string{"assets/media", "models/**"}
	cases := []struct {
		name    string
		allowed []string
		want    bool
	}{
		{"empty scope is unrestricted", nil, true},
		{"unrelated code dir", []string{"tools/tillr/"}, false},
		{"exact match", []string{"assets/media"}, true},
		{"child inside excluded", []string{"assets/media/intro.mp4"}, true},
		{"parent of excluded", []string{"assets"}, true},
		{"glob overlap", []string{"models/hero.glb"}, true},
		{"sibling dir", []string{"assets/icons/logo.svg"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ScopeTouchesExcluded(tc.allowed, excludes); got != tc.want {
				t.Fatalf("ScopeTouchesExcluded(%v, %v) = %v, want %v", tc.allowed, excludes, got, tc.want)
			}
		})
	}
}

func TestSparseCheckoutExclusionAndDisable(t *testing.T) {
	repo, _, _ := initMediaTestRepo(t)
	ctx := context.Background()
	wt := filepath.Join(filepath.Dir(repo), "lanes", "lane-sparse", "worktree")
	runGitMediaTest(t, repo, "worktree", "add", "--no-checkout", "-q", "-b", "lane-sparse", wt, "HEAD")

	if err := ApplySparseCheckout(ctx, wt, []string{"models", "assets/*.mp4"}, nil); err != nil {
		t.Fatalf("ApplySparseCheckout: %v", err)
	}
	runGitMediaTest(t, wt, "checkout", "--force", "HEAD")

	if _, err := os.Stat(filepath.Join(wt, "src", "big.txt")); err != nil {
		t.Fatalf("expected src/big.txt to be checked out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "models", "character.glb")); !os.IsNotExist(err) {
		t.Fatalf("expected models/character.glb to be excluded, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "assets", "video.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected assets/video.mp4 to be excluded, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "assets", "tiny.png")); err != nil {
		t.Fatalf("expected assets/tiny.png to remain checked out: %v", err)
	}

	if err := DisableSparseCheckout(ctx, wt, nil); err != nil {
		t.Fatalf("DisableSparseCheckout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "models", "character.glb")); err != nil {
		t.Fatalf("expected models/character.glb restored after disable: %v", err)
	}
}
