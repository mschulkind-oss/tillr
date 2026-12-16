package drain

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
)

func TestScratchUnderDurableSweepsStaleAndRemovesReadOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slot-0")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOTMPDIR", root)

	// Active locked Test* dir (even with old mtime) must survive.
	activeDir, activeCleanup, err := scratchclean.MkdirTempLocked(root, "TestActiveOther-")
	if err != nil {
		t.Fatal(err)
	}
	defer activeCleanup()
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(activeDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Dead unlocked-lock Test* dir with read-only contents must be swept.
	deadDir := filepath.Join(root, "TestDeadLeaked-1")
	if err := os.MkdirAll(filepath.Join(deadDir, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, "ro", "f"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(deadDir, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir, scratchclean.LiveLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Fresh legacy Test* dir without lockfile must survive.
	freshDir := filepath.Join(root, "TestFreshLegacy-1")
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var parentDir string
	t.Run("sub", func(t *testing.T) {
		dir := scratchUnderDurable(t)
		parentDir = filepath.Dir(dir)
		roSub := filepath.Join(dir, "ro-sub")
		if err := os.MkdirAll(roSub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roSub, "file"), []byte("locked"), 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roSub, 0o555); err != nil {
			t.Fatal(err)
		}
	})

	if _, err := os.Stat(parentDir); !os.IsNotExist(err) {
		t.Errorf("parentDir %s should be removed including read-only tree, stat err=%v", parentDir, err)
	}
	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("activeDir %s should survive sweep: %v", activeDir, err)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Errorf("deadDir %s should be swept, stat err=%v", deadDir, err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Errorf("freshDir %s should survive sweep: %v", freshDir, err)
	}
}
