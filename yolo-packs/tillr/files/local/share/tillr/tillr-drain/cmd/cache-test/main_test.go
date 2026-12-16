package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
)

func TestPrepareSiblingCacheTempSweepsStaleAndRemovesReadOnlyOnCleanup(t *testing.T) {
	scratch := filepath.Join(t.TempDir(), "durable")
	now := time.Now()
	oldTime := now.Add(-2 * time.Hour)

	// Pre-create scratch with stale and active sibling-cache-* entries.
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Active locked sibling-cache-* dir (even with old mtime) must survive.
	activeDir, activeCleanup, err := scratchclean.MkdirTempLocked(scratch, "sibling-cache-")
	if err != nil {
		t.Fatal(err)
	}
	defer activeCleanup()
	if err := os.Chtimes(activeDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 2. Dead unlocked-lock sibling-cache-* dir with read-only tree must be swept.
	deadDir := filepath.Join(scratch, "sibling-cache-dead")
	if err := os.MkdirAll(filepath.Join(deadDir, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, "ro", "obj"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(deadDir, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, scratchclean.LiveLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Legacy unlocked sibling-cache-* older than grace must be swept.
	legacyOld := filepath.Join(scratch, "sibling-cache-legacy-old")
	if err := os.MkdirAll(legacyOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacyOld, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// 4. Legacy unlocked sibling-cache-* newer than grace must survive.
	legacyFresh := filepath.Join(scratch, "sibling-cache-legacy-fresh")
	if err := os.MkdirAll(legacyFresh, 0o755); err != nil {
		t.Fatal(err)
	}

	// 5. Unrelated directory must survive.
	unrelated := filepath.Join(scratch, "other-dir")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unrelated, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	temp, cleanup, err := prepareSiblingCacheTemp(scratch, now, scratchclean.DefaultStaleGrace)
	if err != nil {
		t.Fatalf("prepareSiblingCacheTemp: %v", err)
	}
	if _, err := os.Stat(temp); err != nil {
		t.Fatalf("created temp dir %s missing: %v", temp, err)
	}

	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("activeDir %s should survive sweep: %v", activeDir, err)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Errorf("deadDir %s should be swept, stat err=%v", deadDir, err)
	}
	if _, err := os.Stat(legacyOld); !os.IsNotExist(err) {
		t.Errorf("legacyOld %s should be swept, stat err=%v", legacyOld, err)
	}
	if _, err := os.Stat(legacyFresh); err != nil {
		t.Errorf("legacyFresh %s should survive sweep: %v", legacyFresh, err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("unrelated %s should survive sweep: %v", unrelated, err)
	}

	// Write a read-only file/dir inside temp and verify cleanup removes it.
	roSub := filepath.Join(temp, "ro-sub")
	if err := os.MkdirAll(roSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roSub, "readonly"), []byte("data"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roSub, 0o555); err != nil {
		t.Fatal(err)
	}

	cleanup()
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("cleanup should remove %s including read-only tree, stat err=%v", temp, err)
	}
}
