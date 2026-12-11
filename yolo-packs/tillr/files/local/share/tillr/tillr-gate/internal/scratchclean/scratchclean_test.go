package scratchclean

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoveAllForceHandlesReadOnlyTree(t *testing.T) {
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

func TestSweepStaleDirsRespectsLocksAndGrace(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	grace := 10 * time.Minute

	// 1. Active locked dir (even if old mtime) must NOT be removed.
	activeDir, activeCleanup, err := MkdirTempLocked(root, "go-shards-")
	if err != nil {
		t.Fatal(err)
	}
	defer activeCleanup()
	oldTime := now.Add(-2 * time.Hour)
	if err := os.Chtimes(activeDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 2. Dead locked dir (lockfile exists, lock released) MUST be removed immediately.
	deadDir, deadCleanup, err := MkdirTempLocked(root, "go-shards-")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate crash: create a dir with an unheld lockfile rather than calling deadCleanup.
	deadCleanup()
	deadDir2 := filepath.Join(root, "go-shards-dead-unheld")
	if err := os.MkdirAll(filepath.Join(deadDir2, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir2, "ro", "f"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(deadDir2, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir2, LiveLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = deadDir

	// 3. Legacy dir without lockfile older than grace MUST be removed.
	legacyOld := filepath.Join(root, ".go-bin-cache-old")
	if err := os.MkdirAll(legacyOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacyOld, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 4. Legacy dir without lockfile newer than grace must NOT be removed.
	legacyFresh := filepath.Join(root, ".go-bin-cache-fresh")
	if err := os.MkdirAll(legacyFresh, 0o755); err != nil {
		t.Fatal(err)
	}

	// 5. Unmatched dir and file must NOT be removed.
	otherDir := filepath.Join(root, "unrelated-dir")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(root, "go-shards-file")
	if err := os.WriteFile(otherFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if err := SweepStaleDirs(root, []string{"go-shards-", ".go-bin-cache-"}, now, grace); err != nil {
		t.Fatalf("SweepStaleDirs: %v", err)
	}

	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("activeDir %s should survive: %v", activeDir, err)
	}
	if _, err := os.Stat(deadDir2); !os.IsNotExist(err) {
		t.Errorf("deadDir2 %s should be removed, stat err=%v", deadDir2, err)
	}
	if _, err := os.Stat(legacyOld); !os.IsNotExist(err) {
		t.Errorf("legacyOld %s should be removed, stat err=%v", legacyOld, err)
	}
	if _, err := os.Stat(legacyFresh); err != nil {
		t.Errorf("legacyFresh %s should survive: %v", legacyFresh, err)
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Errorf("otherDir %s should survive: %v", otherDir, err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Errorf("otherFile %s should survive: %v", otherFile, err)
	}
}

func TestSweepStaleDirsKeepsNamedDirs(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	keep := filepath.Join(root, "go-shards-slots")
	gone := filepath.Join(root, "go-shards-leak")
	for _, d := range []string{keep, gone} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := SweepStaleDirs(root, []string{"go-shards-"}, time.Now(), DefaultStaleGrace, "go-shards-slots"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("kept dir removed: %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("leaked dir should be swept, stat err=%v", err)
	}
}
