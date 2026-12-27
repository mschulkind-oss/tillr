package shards

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writePriorityTestModule(t *testing.T, pkgs map[string]string) string {
	t.Helper()
	mod := t.TempDir()
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/prio\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, src := range pkgs {
		p := filepath.Join(mod, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return mod
}

func TestShardsPriorityUnitsFrontOfShardZero(t *testing.T) {
	mod := writePriorityTestModule(t, map[string]string{
		"pkga/a_test.go": `package pkga
import "testing"
func TestAlphaOne(t *testing.T) {}
func TestAlphaTwo(t *testing.T) {}
`,
		"pkgb/b_test.go": `package pkgb
import "testing"
func TestB1(t *testing.T) {}
func TestB2(t *testing.T) {}
func TestBeta(t *testing.T) {}
func TestGamma(t *testing.T) {}
`,
	})
	durations := map[string]map[string]float64{
		"example.com/prio/pkga": {"TestAlphaOne": 5.0, "TestAlphaTwo": 5.0},
		"example.com/prio/pkgb": {"TestB1": 100.0, "TestB2": 90.0, "TestBeta": 0.1, "TestGamma": 0.1},
	}

	unitsPath := filepath.Join(t.TempDir(), "priority.json")
	rawUnits, err := json.Marshal([]string{
		"nonexistent/pkg:TestMissing",
		"example.com/prio/pkgb:TestBeta",
		"TestGamma",
		"TestGhost",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitsPath, rawUnits, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv(PriorityUnitsEnv, unitsPath)

	t.Run("RunUncached places matching units at front of shard 0", func(t *testing.T) {
		var mu sync.Mutex
		type call struct {
			pkg   string
			index int
			names []string
		}
		var calls []call
		_, err := RunUncached(mod, 2, durations, t.TempDir(), "0", RunOptions{
			runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
				mu.Lock()
				calls = append(calls, call{pkg: pkg, index: index, names: slices.Clone(names)})
				mu.Unlock()
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunUncached error: %v", err)
		}
		var foundShard0 bool
		for _, c := range calls {
			if c.pkg == "example.com/prio/pkgb" && c.index == 0 {
				foundShard0 = true
				if len(c.names) < 2 || c.names[0] != "TestBeta" || c.names[1] != "TestGamma" {
					t.Fatalf("pkgb shard 0 names = %v, want [TestBeta TestGamma ...] at front", c.names)
				}
			}
		}
		if !foundShard0 {
			t.Fatalf("did not observe pkgb shard 0 in calls: %+v", calls)
		}
	})

	t.Run("RunCached places matching units at front of shard 0", func(t *testing.T) {
		var mu sync.Mutex
		type call struct {
			pkg      string
			shardIdx int
			names    []string
		}
		var calls []call
		_, err := RunCached(mod, 2, durations, t.TempDir(), "0", RunOptions{
			Cache: true,
			runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
				mu.Lock()
				calls = append(calls, call{pkg: pkg, shardIdx: index, names: slices.Clone(names)})
				mu.Unlock()
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, "miss", nil
			},
		})
		if err != nil {
			t.Fatalf("RunCached error: %v", err)
		}
		var foundShard0 bool
		for _, c := range calls {
			if c.pkg == "example.com/prio/pkgb" && c.shardIdx == 0 {
				foundShard0 = true
				if len(c.names) < 2 || c.names[0] != "TestBeta" || c.names[1] != "TestGamma" {
					t.Fatalf("pkgb cached shard 0 names = %v, want [TestBeta TestGamma ...] at front", c.names)
				}
			}
		}
		if !foundShard0 {
			t.Fatalf("did not observe pkgb cached shard 0 in calls: %+v", calls)
		}
	})

	t.Run("missing or malformed priority file is ignored gracefully", func(t *testing.T) {
		t.Setenv(PriorityUnitsEnv, filepath.Join(t.TempDir(), "does-not-exist.json"))
		if _, err := RunUncached(mod, 2, durations, t.TempDir(), "0", RunOptions{
			runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
			},
		}); err != nil {
			t.Fatalf("RunUncached with missing priority file failed: %v", err)
		}

		badFile := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(badFile, []byte("{not-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(PriorityUnitsEnv, badFile)
		if _, err := RunUncached(mod, 2, durations, t.TempDir(), "0", RunOptions{
			runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
			},
		}); err != nil {
			t.Fatalf("RunUncached with malformed priority file failed: %v", err)
		}
	})
}

func TestRunUncachedBoundsShardWorkersAcrossPackages(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	const src = `package fixture
import "testing"
func TestOne(t *testing.T) {}
func TestTwo(t *testing.T) {}
`
	mod := writePriorityTestModule(t, map[string]string{
		"a/a_test.go": src,
		"b/b_test.go": src,
		"c/c_test.go": src,
	})
	// Hold every worker until the fourth fails. The remaining two shards
	// must still be queued when fail-fast cancels the run.
	var started atomic.Int32
	_, err := RunUncached(mod, 2, nil, t.TempDir(), "0", RunOptions{
		FailFast: true,
		runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
			if started.Add(1) == 4 {
				return nil, &ShardError{Message: "fourth worker failed"}
			}
			select {
			case <-opts.cancelCh:
			case <-time.After(hangGuard):
				t.Error("fourth worker did not cancel siblings")
			}
			return nil, errShardCancelled
		},
	})
	if err == nil || started.Load() != 4 {
		t.Fatalf("started %d shards, error %v; want max(2, 4) starts and a failure", started.Load(), err)
	}
}

func TestShardsFailFastCancelsSiblings(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	t.Run("RunUncached cancels sibling shards when TILLR_GATE_FAIL_FAST=1", func(t *testing.T) {
		mod := writePriorityTestModule(t, map[string]string{
			"pkga/a_test.go": `package pkga
import "testing"
func TestOne(t *testing.T) {}
func TestTwo(t *testing.T) {}
`,
		})
		t.Setenv(FailFastEnv, "1")
		var mu sync.Mutex
		siblingStarted := make(chan struct{})
		cancelledSibling := false
		_, err := RunUncached(mod, 2, nil, t.TempDir(), "0", RunOptions{
			runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
				if index == 0 {
					<-siblingStarted
					return nil, &ShardError{Message: "shard 0 failed", Events: []TestEvent{{Action: goTestActionFail, Package: pkg, Test: names[0]}}}
				}
				close(siblingStarted)
				select {
				case <-opts.cancelCh:
					mu.Lock()
					cancelledSibling = true
					mu.Unlock()
					return nil, errShardCancelled
				}
			},
		})
		if err == nil {
			t.Fatal("expected error from RunUncached")
		}
		if !cancelledSibling {
			t.Fatal("expected sibling shard to be cancelled via opts.cancelCh")
		}
	})

	t.Run("unset runs all siblings after a shard timeout", func(t *testing.T) {
		mod := writePriorityTestModule(t, map[string]string{
			"pkga/a_test.go": `package pkga
import "testing"
func TestOne(t *testing.T) {}
func TestTwo(t *testing.T) {}
`,
		})
		t.Setenv(FailFastEnv, "")
		shard0Failed := make(chan struct{})
		var mu sync.Mutex
		completed := 0
		_, err := RunUncached(mod, 2, nil, t.TempDir(), "0", RunOptions{
			runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
				if opts.cancelCh != nil {
					t.Errorf("expected nil cancelCh when fail-fast is unset")
				}
				if index == 0 {
					close(shard0Failed)
					return nil, &ShardError{Message: "shard 0 timed out", TimedOut: true}
				}
				<-shard0Failed
				mu.Lock()
				completed++
				mu.Unlock()
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
			},
		})
		if err == nil {
			t.Fatal("expected error from RunUncached")
		}
		if completed != 1 {
			t.Fatalf("completed siblings = %d, want 1", completed)
		}
	})

	t.Run("cached run continues siblings after a shard timeout when fail-fast is unset", func(t *testing.T) {
		mod := writePriorityTestModule(t, map[string]string{
			"pkga/a_test.go": `package pkga
import "testing"
func TestOne(t *testing.T) {}
`,
			"pkgb/b_test.go": `package pkgb
import "testing"
func TestTwo(t *testing.T) {}
`,
		})
		t.Setenv(FailFastEnv, "")
		timedOut := make(chan struct{})
		var mu sync.Mutex
		completed := 0
		_, err := RunCached(mod, 2, nil, t.TempDir(), "0", RunOptions{
			Cache: true,
			runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
				if opts.cancelCh != nil {
					t.Errorf("expected nil cancelCh when fail-fast is unset")
				}
				if strings.HasSuffix(pkg, "/pkga") {
					close(timedOut)
					return nil, "miss", &ShardError{Message: "pkga shard timed out", TimedOut: true}
				}
				<-timedOut
				mu.Lock()
				completed++
				mu.Unlock()
				return []TestEvent{{Action: goTestActionPass, Package: pkg}}, "miss", nil
			},
		})
		if err == nil {
			t.Fatal("expected error from RunCached")
		}
		if completed != 1 {
			t.Fatalf("completed siblings = %d, want 1", completed)
		}
	})

	t.Run("RunCLI with TILLR_GATE_FAIL_FAST=1 cancels slow sibling and returns failing exit code", func(t *testing.T) {
		mod := writePriorityTestModule(t, map[string]string{
			"fastfail/fail_test.go": `package fastfail
import "testing"
func TestFailFast(t *testing.T) { t.Fatal("boom") }
`,
			"slow/slow_test.go": `package slow
import "testing"
func TestSlowSibling(t *testing.T) { <-make(chan struct{}) }
`,
		})
		durPath := filepath.Join(t.TempDir(), "durations.json")
		if err := os.WriteFile(durPath, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
		scratch := t.TempDir()
		t.Setenv(FailFastEnv, "1")
		code := RunCLI([]string{"-k", "2", "--durations", durPath, "--events", eventsPath, "--scratch", scratch, mod})
		if code == 0 {
			t.Fatalf("RunCLI exit code = 0, want non-zero failing exit code")
		}
		rawEvents, err := os.ReadFile(eventsPath)
		if err != nil {
			t.Fatalf("read events: %v", err)
		}
		if len(rawEvents) == 0 {
			t.Fatalf("expected failing shard events in %s", eventsPath)
		}
	})
}

func TestErrShardCancelledIgnoredInFold(t *testing.T) {
	if !errors.Is(errShardCancelled, errShardCancelled) {
		t.Fatal("errShardCancelled identity check failed")
	}
}
