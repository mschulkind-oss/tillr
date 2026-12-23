package gatespans

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeavyStepTmpUsesEphemeralPolicyAndCleansUp(t *testing.T) {
	ephemeral, fallback := t.TempDir(), t.TempDir()
	t.Setenv("TILLR_EPHEMERAL_DIR", ephemeral)
	t.Setenv("TILLR_SCRATCH_DIR", fallback)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "0")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")
	for _, spill := range []bool{false, true} {
		if spill {
			t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "101")
		}
		dir, lock, cleanup := makeHeavyStepTmp(fallback)
		if dir == "" {
			t.Fatal("no heavy scratch allocated")
		}
		t.Cleanup(cleanup)
		want := ephemeral
		if spill {
			want = fallback
		}
		if filepath.Dir(dir) != want || !strings.HasPrefix(filepath.Base(dir), "th-") {
			t.Fatalf("heavy scratch = %q, want th-* under %q", dir, want)
		}
		cleanup()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("scratch directory survived cleanup: %v", err)
		}
		if _, err := lock.Stat(); err == nil {
			t.Fatal("scratch lock stayed open after cleanup")
		}
	}
}

func TestMakeHeavyStepTmpSweepsStaleRootsOnSpill(t *testing.T) {
	tier1, fallback := heavyStepTmpRoot(t), t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", fallback)
	t.Setenv("TILLR_NO_TMP_SWEEP", "")
	t.Setenv("TILLR_CONFINED_PID_NS", "")
	active, _, cleanupActive := makeHeavyStepTmp(fallback)
	if active == "" {
		t.Fatal("no heavy scratch allocated")
	}
	defer cleanupActive()
	fixture := func(pid int) string {
		t.Helper()
		path := filepath.Join(tier1, fmt.Sprintf("th-%d-9999", pid))
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".tillr-live.lock", "work"} {
			if err := os.WriteFile(filepath.Join(path, name), []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	dead := fixture(2147483647)
	finished := fixture(os.Getpid())
	live := fixture(os.Getppid())
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "101")
	dir, _, cleanup := makeHeavyStepTmp(fallback)
	if dir == "" {
		t.Fatal("no heavy scratch allocated on spill")
	}
	defer cleanup()
	for _, path := range []string{dead, finished} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("stale scratch %s survived new allocation: %v", path, err)
		}
	}
	for _, path := range []string{active, live} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("live scratch %s lost during sweep: %v", path, err)
		}
	}
}
