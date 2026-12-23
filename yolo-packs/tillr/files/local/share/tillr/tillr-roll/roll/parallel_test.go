package roll

import (
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestVerificationTimeoutAllowsWholeShardProgress(t *testing.T) {
	if got := verificationTimeout(nil); got != "20m" {
		t.Fatalf("default whole-shard timeout = %q, want 20m", got)
	}
	if got := verificationTimeout(&Deps{VerificationTimeout: "30m"}); got != "30m" {
		t.Fatalf("explicit whole-shard timeout = %q, want 30m", got)
	}
}

func TestVerificationPrebuildsGateAndRunsModulesConcurrently(t *testing.T) {
	work := t.TempDir()
	root, _, git := setupRollFixture(t, work, "")
	var gateBuilds atomic.Int32
	var current atomic.Int32
	var maximum atomic.Int32
	var arrived atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	var mu sync.Mutex
	var commands [][]string
	var scratches []string
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if args[0] == "git" {
				return Run(args, opts, nil)
			}
			if len(args) >= 5 && args[0] == "go" && args[1] == "build" {
				gateBuilds.Add(1)
				return CmdResult{}, nil
			}
			if len(args) >= 2 && args[1] == "shards" {
				mu.Lock()
				commands = append(commands, append([]string(nil), args...))
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "--scratch" {
						scratches = append(scratches, args[i+1])
					}
				}
				mu.Unlock()
				n := current.Add(1)
				for {
					old := maximum.Load()
					if n <= old || maximum.CompareAndSwap(old, n) {
						break
					}
				}
				if arrived.Add(1) == DefaultVerificationJobs {
					releaseOnce.Do(func() { close(release) })
				}
				<-release
				current.Add(-1)
				return CmdResult{}, nil
			}
			return CmdResult{}, errors.New("unexpected command: " + strings.Join(args, " "))
		},
	}
	tip := git("rev-parse", "HEAD")
	if err := TestCommit(root, root, filepath.Join(work, "roll"), tip, filepath.Join(root, ".tillr", "state.db"), map[string]BuildFact{}, nil, deps); err != nil {
		t.Fatal(err)
	}
	if gateBuilds.Load() != 2 {
		t.Fatalf("tillr-gate builds = %d, want one per verification checkout", gateBuilds.Load())
	}
	if maximum.Load() < 3 {
		t.Fatalf("maximum concurrent modules = %d, want at least 3", maximum.Load())
	}
	for _, command := range commands {
		if got := flagValue(command, "--timeout"); got != DefaultVerificationTimeout {
			t.Fatalf("timeout in %v = %q, want %q", command, got, DefaultVerificationTimeout)
		}
	}
	unique := make(map[string]bool)
	for _, scratch := range scratches {
		unique[scratch] = true
	}
	if len(unique) != len(scratches) {
		t.Fatalf("module scratch dirs are not isolated: %v", scratches)
	}
}

func TestPreviouslyFailedTestsFailFastBeforeFullModuleSuite(t *testing.T) {
	work := t.TempDir()
	root, live, git := setupRollFixture(t, work, "")
	cache := ProofCache{"tillr-drain": {
		Revision:    "old",
		FailedTests: []FailedTest{{Package: "example.invalid/drain", Test: "TestBroken"}},
	}}
	if err := SaveProofCache(live, cache); err != nil {
		t.Fatal(err)
	}
	var fullDrain atomic.Bool
	deps := &Deps{
		Stdout: io.Discard,
		Stderr: io.Discard,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if args[0] == "git" {
				return Run(args, opts, nil)
			}
			if args[0] == "go" && args[1] == "build" {
				return CmdResult{}, nil
			}
			if args[0] == "go" && args[1] == "test" && flagValue(args, "-run") != "" {
				return CmdResult{Stdout: `{"Action":"fail","Package":"example.invalid/drain","Test":"TestBroken"}`}, &ExitError{ExitCode: 1, Stdout: `{"Action":"fail","Package":"example.invalid/drain","Test":"TestBroken"}`}
			}
			if len(args) > 2 && args[1] == "shards" {
				if args[2] == "tools/tillr-drain" {
					fullDrain.Store(true)
				}
				return CmdResult{}, nil
			}
			return CmdResult{}, errors.New("unexpected command: " + strings.Join(args, " "))
		},
	}
	proof, err := ScoreCommit(root, root, filepath.Join(work, "roll"), git("rev-parse", "HEAD"), filepath.Join(root, ".tillr", "state.db"), live, map[string]BuildFact{}, nil, deps)
	if err != nil {
		t.Fatal(err)
	}
	if fullDrain.Load() {
		t.Fatal("full tillr-drain shards ran after a previously failed test still failed")
	}
	if !reflect.DeepEqual(proof.FailedModules, []string{"tillr-drain"}) {
		t.Fatalf("failed modules = %v, want tillr-drain", proof.FailedModules)
	}
	saved := LoadProofCache(live)["tillr-drain"].FailedTests
	if !reflect.DeepEqual(saved, cache["tillr-drain"].FailedTests) {
		t.Fatalf("persisted failed tests = %v, want %v", saved, cache["tillr-drain"].FailedTests)
	}
}

func flagValue(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}
