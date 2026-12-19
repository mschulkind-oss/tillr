package drain

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
)

// FixtureLaneRoot removes read-only shims before the parent directory cleanup runs.
func FixtureLaneRoot(t *testing.T, parent string) string {
	t.Helper()
	root := filepath.Join(parent, "lanes")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A worker the loop released but did not wait for can still be writing into its
		// scratch directory when cleanup starts, so removal can find a directory that
		// refills as it is emptied. Retry until the worker exits.
		deadline := time.Now().Add(30 * time.Second)
		for {
			err := lanepool.RemoveEndedDir(root)
			if err == nil {
				return
			}
			if !errors.Is(err, syscall.ENOTEMPTY) || time.Now().After(deadline) {
				t.Errorf("removing fixture lane root %s: %v", root, err)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return root
}

func TestFixtureLaneRootRemovesReadOnlyShimsWithoutChangingSymlinkTarget(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "outside")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	var root string
	t.Run("fixture", func(t *testing.T) {
		root = FixtureLaneRoot(t, parent)
		bin := filepath.Join(root, "lane-1", "shims", "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "kill"), nil, 0o555); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(bin, "outside")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(bin, 0o555); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("lane root after fixture cleanup: %v, want not found", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Errorf("symlink target permissions = %o, want 755", got)
	}
}
