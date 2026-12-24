package drain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-loop/loop"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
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
	if specPath := os.Getenv(faultHelperEnv); specPath != "" {
		// The helper child's descendants carry the parent's proctest owner mark, so the
		// parent can prove it owns them after the child exits; the mark is process-wide.
		if raw, err := os.ReadFile(specPath); err == nil {
			var spec faultGateHelperSpec
			if json.Unmarshal(raw, &spec) == nil && spec.ProctestOwner != "" {
				_ = os.Setenv(proctest.OwnerEnv, spec.ProctestOwner)
			}
		}
	}
	if os.Getenv(scrubMarkerEnv) == "" {
		set, unset := ambientWorkerDelta(subprocenv.FromHost().Build())
		for _, k := range unset {
			_ = os.Unsetenv(k)
		}
		for k, v := range set {
			_ = os.Setenv(k, v)
		}
		_ = os.Setenv(scrubMarkerEnv, "1")
	}
	code := func() int {
		// Tests that exercise in-place restart must not inherit a live launcher from
		// the surrounding session or proof runner, and must not read the host's
		// installed tillr support-revision or prebuilt sibling binaries when running
		// against the candidate checkout under test.
		_ = os.Unsetenv("TILLR_LAUNCHER")
		_ = os.Unsetenv("TILLR_RUN_BIN")
		_ = os.Unsetenv("TILLR_DRAIN_TEST_GATE_BIN")
		// Items run on the single-worker@v1 graph, so fixture repositories that carry no
		// config/tillr/workflows resolve it from the source checkout's tools directory rather
		// than from the host's install or the (changing) working directory.
		installRoot := ""
		if abs, err := filepath.Abs(filepath.Join("..", "..")); err == nil && filepath.Base(abs) == "tools" {
			installRoot = abs
		}
		_ = os.Setenv("TILLR_INSTALL_ROOT", installRoot)
		// The surrounding lane or proof run names its own store; cases build their stores and
		// must not resolve the ambient one, so the suite drops it once for every case.
		_ = os.Unsetenv("TILLR_LOOP_STORE")
		// A runner that traces SQLite would put trace lines on the stderr and combined output
		// in-process cases read; cases that want tracing state it per instance (ChildEnv,
		// ActionBaseEnv, invokeEnv, cmd.Env), so the ambient toggle is dropped once here.
		_ = os.Unsetenv("TILLR_SQLITE_TRACE")
		// Every refusal-style fixture commits under one identity, so the suite states it once
		// here instead of each fixture setting GIT_CONFIG_GLOBAL and so refusing t.Parallel.
		if cfgDir, err := os.MkdirTemp("", "tillr-fixture-git-"); err == nil {
			defer os.RemoveAll(cfgDir)
			config := filepath.Join(cfgDir, "gitconfig")
			if err := os.WriteFile(config, []byte(fixtureGitConfigBody), 0o644); err == nil {
				_ = os.Setenv("GIT_CONFIG_GLOBAL", config)
				sharedFixtureGitConfig = config
			}
		}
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
						dir, err := tillrRunBinDir(tillrRunDir)
						if err != nil {
							return 1
						}
						bin := filepath.Join(dir, "tillr-run")
						build := exec.Command("go", "-C", tillrRunDir, "build", "-buildvcs=false", "-ldflags=-s -w", "-o", bin, ".")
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
						build := exec.Command("go", "-C", tillrGateDir, "build", "-buildvcs=false", "-ldflags=-s -w", "-o", bin, ".")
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
	}()
	removeSharedTempDirs()
	os.Exit(code)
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

// mapEnv is a getenv function over a fixed map, so a test injects the variables the code
// under test reads instead of setting them on the process.
func mapEnv(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// tillrRunBinDir returns the directory the eager tillr-run test binary is built into. It is one
// stable directory per tillr-run source tree under the temp root, so repeated, cancelled or killed
// test processes reuse it rather than each leaving a new tillr-run-bin-* directory behind.
func tillrRunBinDir(tillrRunDir string) (string, error) {
	sum := sha256.Sum256([]byte(tillrRunDir))
	dir := filepath.Join(os.TempDir(), "tillr-run-bin-"+hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func TestTillrRunBinDirIsReused(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	first, err := tillrRunBinDir("/src/tillr-run")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		again, err := tillrRunBinDir("/src/tillr-run")
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("binary dir changed across invocations: %s then %s", first, again)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want one tillr-run-bin directory under the temp root, got %d", len(entries))
	}
}
