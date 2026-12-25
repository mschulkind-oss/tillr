package scratchclean

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRemoveAllForceHandlesReadOnlyTreeAndMissingPath(t *testing.T) {
	t.Parallel()
	if err := RemoveAllForce(""); err != nil {
		t.Fatalf("RemoveAllForce empty path: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if err := RemoveAllForce(missing); err != nil {
		t.Fatalf("RemoveAllForce missing path: %v", err)
	}

	root := t.TempDir()
	target := filepath.Join(root, "ro-tree")
	sub := filepath.Join(target, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(sub, "file.txt")
	if err := os.WriteFile(roFile, []byte("locked"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(target, 0o755)
		_ = os.Chmod(sub, 0o755)
	})

	if err := RemoveAllForce(target); err != nil {
		t.Fatalf("RemoveAllForce failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed, stat err=%v", target, err)
	}
}

func TestSweepStaleDirsRespectsLocksGraceSymlinksAndMissingRoot(t *testing.T) {
	t.Parallel()
	if err := SweepStaleDirs(filepath.Join(t.TempDir(), "missing-root"), []string{"Test"}, time.Now(), DefaultStaleGrace); err != nil {
		t.Fatalf("SweepStaleDirs missing root: %v", err)
	}

	root := t.TempDir()
	now := time.Now()
	grace := 10 * time.Minute
	oldTime := now.Add(-2 * time.Hour)

	// 1. Active locked dir (even if old mtime) must NOT be removed.
	activeDir, activeCleanup, err := MkdirTempLocked(root, "TestActive-")
	if err != nil {
		t.Fatal(err)
	}
	defer activeCleanup()
	if err := os.Chtimes(activeDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 2. Dead locked dir (lockfile exists, lock not held) MUST be removed immediately.
	deadDir := filepath.Join(root, "TestDead-unheld")
	if err := os.MkdirAll(filepath.Join(deadDir, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, "ro", "f"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(deadDir, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, LiveLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Legacy dir without lockfile older than grace MUST be removed.
	legacyOld := filepath.Join(root, "TestLegacyOld-123")
	if err := os.MkdirAll(legacyOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacyOld, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 4. Legacy dir without lockfile newer than grace must NOT be removed.
	legacyFresh := filepath.Join(root, "TestLegacyFresh-123")
	if err := os.MkdirAll(legacyFresh, 0o755); err != nil {
		t.Fatal(err)
	}

	// 5. Symlink with matching prefix must NOT be removed.
	symTarget := t.TempDir()
	symPath := filepath.Join(root, "TestSymlink-123")
	if err := os.Symlink(symTarget, symPath); err != nil {
		t.Fatal(err)
	}

	// 6. Unmatched dir and matching regular file must NOT be removed.
	otherDir := filepath.Join(root, "unrelated-dir")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(root, "TestRegularFile-123")
	if err := os.WriteFile(otherFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if err := SweepStaleDirs(root, []string{"Test"}, now, grace); err != nil {
		t.Fatalf("SweepStaleDirs: %v", err)
	}

	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("activeDir %s should survive: %v", activeDir, err)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Errorf("deadDir %s should be removed, stat err=%v", deadDir, err)
	}
	if _, err := os.Stat(legacyOld); !os.IsNotExist(err) {
		t.Errorf("legacyOld %s should be removed, stat err=%v", legacyOld, err)
	}
	if _, err := os.Stat(legacyFresh); err != nil {
		t.Errorf("legacyFresh %s should survive: %v", legacyFresh, err)
	}
	if _, err := os.Lstat(symPath); err != nil {
		t.Errorf("symPath %s should survive: %v", symPath, err)
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Errorf("otherDir %s should survive: %v", otherDir, err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Errorf("otherFile %s should survive: %v", otherFile, err)
	}
}

func TestSweepStaleDirsConcurrent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stale := filepath.Join(root, "sibling-cache-stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, LiveLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	activeDirs := make([]string, workers)
	cleanups := make([]func(), workers)

	for i := range workers {
		dir, cleanup, err := MkdirTempLocked(root, "sibling-cache-")
		if err != nil {
			t.Fatal(err)
		}
		activeDirs[i] = dir
		cleanups[i] = cleanup
	}
	defer func() {
		for _, c := range cleanups {
			c()
		}
	}()

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := SweepStaleDirs(root, []string{"sibling-cache-"}, time.Now(), DefaultStaleGrace); err != nil {
				t.Errorf("concurrent SweepStaleDirs: %v", err)
			}
		}()
	}
	wg.Wait()

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale dir %s should be removed, stat err=%v", stale, err)
	}
	for _, dir := range activeDirs {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("active dir %s should survive concurrent sweep: %v", dir, err)
		}
	}
}
