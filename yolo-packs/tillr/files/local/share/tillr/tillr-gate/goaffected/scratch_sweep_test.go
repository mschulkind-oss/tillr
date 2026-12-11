package goaffected

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/internal/scratchclean"
)

func TestGoAffectedTempDirCleanupAndSweep(t *testing.T) {
	durable := t.TempDir()
	now := time.Now()
	oldTime := now.Add(-2 * time.Hour)

	prefixes := []string{"go-affected-bincache-", "go-affected-linkcache-", "go-affected-sharded-bin-"}

	var activeDirs []string
	var cleanups []func()
	for _, p := range prefixes {
		dir, cleanup, err := scratchclean.MkdirTempLocked(durable, p)
		if err != nil {
			t.Fatalf("MkdirTempLocked(%s): %v", p, err)
		}
		if err := os.Chtimes(dir, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
		roDir := filepath.Join(dir, "ro")
		if err := os.MkdirAll(roDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roDir, "data"), []byte("x"), 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		activeDirs = append(activeDirs, dir)
		cleanups = append(cleanups, cleanup)

		dead := filepath.Join(durable, p+"dead")
		if err := os.MkdirAll(dead, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dead, scratchclean.LiveLockName), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := scratchclean.SweepStaleDirs(durable, prefixes, now, scratchclean.DefaultStaleGrace); err != nil {
		t.Fatalf("SweepStaleDirs: %v", err)
	}

	for i, p := range prefixes {
		if _, err := os.Stat(activeDirs[i]); err != nil {
			t.Errorf("active dir %s should survive sweep: %v", activeDirs[i], err)
		}
		dead := filepath.Join(durable, p+"dead")
		if _, err := os.Stat(dead); !os.IsNotExist(err) {
			t.Errorf("dead dir %s should be swept, stat err=%v", dead, err)
		}
		cleanups[i]()
		if _, err := os.Stat(activeDirs[i]); !os.IsNotExist(err) {
			t.Errorf("active dir %s should be removed on cleanup, stat err=%v", activeDirs[i], err)
		}
	}
}
