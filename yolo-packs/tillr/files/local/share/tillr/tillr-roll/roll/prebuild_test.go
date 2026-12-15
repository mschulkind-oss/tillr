package roll

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type prebuildCall struct {
	args   []string
	dir    string
	source string
	mode   string
}

func prebuildFixture(t *testing.T, programs ...string) (root string, deps *Deps, calls *[]prebuildCall, stderr *bytes.Buffer) {
	t.Helper()
	root = t.TempDir()
	for _, name := range programs {
		dir := filepath.Join(root, "yolo-packs", "tillr", "programs", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var recorded []prebuildCall
	stderr = &bytes.Buffer{}
	deps = &Deps{
		Stdout: &bytes.Buffer{},
		Stderr: stderr,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			c := prebuildCall{args: append([]string(nil), args...), dir: opts.Dir}
			for _, kv := range opts.Env {
				if v, ok := strings.CutPrefix(kv, "TILLR_SOURCE_ROOT="); ok {
					c.source = v
				}
				if v, ok := strings.CutPrefix(kv, "TILLR_LAUNCHER_PREBUILD="); ok {
					c.mode = v
				}
			}
			recorded = append(recorded, c)
			return CmdResult{}, nil
		},
	}
	calls = &recorded
	return root, deps, calls, stderr
}

// The positive control: each shared tillr-* launcher runs once in prebuild mode, from the
// checkout, and the statemap launcher is left out because it is not a tillr program.
func TestPrebuildLaunchersRunsEachSharedProgramInPrebuildMode(t *testing.T) {
	root, deps, calls, _ := prebuildFixture(t, "tillr", "tillr-drain", "tillr-view", "statemap")
	if err := PrebuildLaunchers(root, deps); err != nil {
		t.Fatalf("PrebuildLaunchers: %v", err)
	}
	var want []prebuildCall
	for _, name := range []string{"tillr", "tillr-drain", "tillr-view"} {
		want = append(want, prebuildCall{
			args:   []string{filepath.Join(root, "yolo-packs", "tillr", "programs", name, "run")},
			dir:    root,
			source: root,
			mode:   "1",
		})
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %+v, want %+v", *calls, want)
	}
}

// The negative control: a checkout without the tillr pack has nothing to prebuild and no error.
func TestPrebuildLaunchersWithoutTheTillrPackDoesNothing(t *testing.T) {
	root, deps, calls, _ := prebuildFixture(t)
	if err := os.RemoveAll(filepath.Join(root, "yolo-packs")); err != nil {
		t.Fatal(err)
	}
	if err := PrebuildLaunchers(root, deps); err != nil {
		t.Fatalf("PrebuildLaunchers without a pack: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("expected no launcher runs, got %+v", *calls)
	}
}

// A failed prebuild is reported by Roll as a skipped prebuild, and the roll still succeeds:
// the cache is an optimisation, and the installed binaries are already in place.
func TestRollSurvivesAFailedLauncherPrebuild(t *testing.T) {
	root, deps, _, stderr := prebuildFixture(t, "tillr-drain")
	live := filepath.Join(root, "bin")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	deps.Git = func(dir string, args ...string) (string, error) { return "deadbeef", nil }
	deps.RollCommit = func(root, live, tip string, noRequest bool, store string) (int, error) { return 0, nil }
	deps.Run = func(args []string, opts RunOpts) (CmdResult, error) {
		return CmdResult{}, os.ErrPermission
	}
	status, err := Roll(root, live, true, false, "", deps)
	if err != nil || status != 0 {
		t.Fatalf("Roll with a failed prebuild: status=%d err=%v", status, err)
	}
	if !strings.Contains(stderr.String(), "launcher prebuild skipped") {
		t.Fatalf("expected a skipped-prebuild notice, got stderr=%q", stderr.String())
	}
}
