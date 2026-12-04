package drain

import (
	"fmt"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-loop/loop"
	"github.com/mschulkind-oss/tillr/store"
)

// The loop process reads its store with the narrow selected-event cache on (loopFace), so
// this package's tests do too: every read the suite makes goes through the cache the loop
// uses without holding unselected event kinds in memory.
func TestMain(m *testing.M) {
	if os.Getenv("TILLR_DRAIN_EXEC_LOOP_ADAPTER") == "1" {
		_ = os.Unsetenv("TILLR_DRAIN_EXEC_LOOP_ADAPTER")
		os.Exit(loop.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if os.Getenv("TILLR_DRAIN_OUTSIDE_WRITER_PROBE") != "" {
		os.Exit(outsideWriterProbe(os.Getenv("TILLR_DRAIN_OUTSIDE_WRITER_PROBE")))
	}
	_ = os.Unsetenv("TILLR_LAUNCHER")
	os.Exit(runDrainTests(m))
}

func runDrainTests(m *testing.M) int {
	// Tests that exercise in-place restart must not inherit a live launcher from
	// the surrounding session or proof runner, and must not read the host's
	// installed tillr support-revision when running freshly built binaries.
	_ = os.Unsetenv("TILLR_LAUNCHER")
	_ = os.Setenv("TILLR_INSTALL_ROOT", "")
	if dataDir, err := os.MkdirTemp("", "tillr-xdg-data-"); err == nil {
		defer os.RemoveAll(dataDir)
		_ = os.Setenv("XDG_DATA_HOME", dataDir)
	}
	// Many cases drive passes and their background actors on a Loop without calling Run. The
	// suite stands for the running loop so those writes are accepted beside the unheld lock
	// files a fixture repository grows; production authorizes only Run, Examine and SetAside,
	// and the refusal of an outside writer is asserted in internal/boundary.
	if os.Getenv("TILLR_DRAIN_NO_LOOP_STANDIN") == "" {
		defer boundaryPkg.EnterLoop()()
	}
	// The stand-in `pi` programs these cases write do not answer `pi --features`, so the
	// features they stand for are stated to the adapter instead of probed.
	os.Setenv("TILLR_PI_FEATURES", "parked-tool-calls")
	if os.Getenv("TILLR_DRAIN_SKIP_EAGER_BINS") != "1" {
		if os.Getenv("TILLR_RUN_BIN") == "" {
			if tillrRunDir, err := filepath.Abs(filepath.Join("..", "..", "tillr-run")); err == nil {
				if _, err := os.Stat(filepath.Join(tillrRunDir, "go.mod")); err == nil {
					dir, err := os.MkdirTemp("", "tillr-run-bin-")
					if err != nil {
						return 1
					}
					defer os.RemoveAll(dir)
					bin := filepath.Join(dir, "tillr-run")
					build := exec.Command("go", "-C", tillrRunDir, "build", "-ldflags=-s -w", "-o", bin, ".")
					if out, err := build.CombinedOutput(); err != nil {
						os.Stderr.Write(out)
						return 1
					}
					os.Setenv("TILLR_RUN_BIN", bin)
				}
			}
		}
		if os.Getenv("TILLR_DRAIN_TEST_GATE_BIN") == "" {
			if tillrGateDir, err := filepath.Abs(filepath.Join("..", "..", "tillr-gate")); err == nil {
				if _, err := os.Stat(filepath.Join(tillrGateDir, "go.mod")); err == nil {
					dir, err := os.MkdirTemp("", "tillr-gate-bin-")
					if err != nil {
						return 1
					}
					defer os.RemoveAll(dir)
					bin := filepath.Join(dir, "tillr-gate")
					build := exec.Command("go", "-C", tillrGateDir, "build", "-ldflags=-s -w", "-o", bin, ".")
					if out, err := build.CombinedOutput(); err != nil {
						os.Stderr.Write(out)
						return 1
					}
					os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
					os.Setenv("TILLR_DRAIN_TEST_GATE_BIN", bin)
				}
			}
		}
	}
	// Give this test process a run-process identity of its own before any test runs so
	// tillr-run sweeps only match this process's own runs.
	_ = os.Setenv("TILLR_LOOP_STORE", fmt.Sprintf("/nonexistent/tillr-test-process-%d-%d/state.db", os.Getpid(), time.Now().UnixNano()))
	store.CacheSelectedEvents()
	defer runTestCleanups()
	return m.Run()
}

func TestTestMainStripsInheritedLauncher(t *testing.T) {
	t.Parallel()
	if os.Getenv("TILLR_DRAIN_TEST_LAUNCHER_PROBE") == "1" {
		if v, ok := os.LookupEnv("TILLR_LAUNCHER"); ok {
			t.Fatalf("TILLR_LAUNCHER inherited from parent environment: %q", v)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTestMainStripsInheritedLauncher$")
	cmd.Env = append(os.Environ(), "TILLR_DRAIN_TEST_LAUNCHER_PROBE=1", "TILLR_LAUNCHER=/bogus/tillr-drain")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("probe failed: %v\n%s", err, out)
	}
}
