package drain

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/testinputs"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// scrubMarkerEnv is set by the outermost test process once it has scrubbed its ambient worker
// environment. A test binary the suite re-executes inherits it, so the child keeps the variables
// its parent test set on purpose (probe flags, fault specs) instead of scrubbing them as ambient.
const scrubMarkerEnv = "TILLR_DRAIN_TESTMAIN_ENV_SCRUBBED"

// ambientWorkerEnv returns environ without the lane worker's identity and hook state: every
// TILLR_* and BOARD_DRAIN_* variable (TILLR_REPO_ROOT and BOARD_DRAIN_RUN included), BASH_ENV,
// and the scratch, shim and git-guard entries on PATH. A test that runs git or a seat against
// the ambient environment would otherwise act as the worker that launched it.
func ambientWorkerEnv(environ []string) []string {
	if environ == nil {
		environ = []string{}
	}
	scratch := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && (k == "TILLR_SCRATCH_DIR" || k == "TILLR_SHIM_DIR") && v != "" {
			scratch = v
		}
	}
	s := subprocenv.WorkerIsolated(environ)
	s.StripPrefixes = append(s.StripPrefixes, "TILLR_", "BOARD_DRAIN_")
	s.StripKeys = append(s.StripKeys, "BASH_ENV")
	// proctest sets this process-local mark in init, before TestMain scrubs the
	// environment; detached test children need it after their parent exits.
	s.KeepKeys = append(s.KeepKeys, testinputs.LandlockPolicyEnv, proctest.OwnerEnv)
	env := s.Build()
	for i, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k != "PATH" {
			continue
		}
		var kept []string
		for _, dir := range filepath.SplitList(v) {
			if dir == "" || isWorkerPathEntry(dir, scratch) {
				continue
			}
			kept = append(kept, dir)
		}
		env[i] = "PATH=" + strings.Join(kept, string(os.PathListSeparator))
	}
	return env
}

// isWorkerPathEntry reports whether a PATH entry is the worker's: inside its scratch directory,
// or a shim or git-guard directory (a git program that announces itself as one).
func isWorkerPathEntry(dir, scratch string) bool {
	clean := filepath.Clean(dir)
	if scratch != "" && strings.HasPrefix(clean+string(os.PathSeparator), filepath.Clean(scratch)+string(os.PathSeparator)) {
		return true
	}
	if strings.Contains(filepath.ToSlash(clean)+"/", "/shims/bin/") {
		return true
	}
	head := make([]byte, 256)
	f, err := os.Open(filepath.Join(clean, "git"))
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.Read(head)
	return strings.Contains(string(head[:n]), "# tillr-git-guard") || strings.Contains(string(head[:n]), "# Lane shim:")
}

// ambientWorkerDelta returns the variables to set and to unset so that the process environment
// matches ambientWorkerEnv(environ). TestMain applies it before any test runs.
func ambientWorkerDelta(environ []string) (set map[string]string, unset []string) {
	cleaned := map[string]string{}
	for _, kv := range ambientWorkerEnv(environ) {
		k, v, _ := strings.Cut(kv, "=")
		cleaned[k] = v
	}
	set = map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if k == "" {
			continue
		}
		got, ok := cleaned[k]
		switch {
		case !ok:
			unset = append(unset, k)
		case got != v:
			set[k] = got
		}
	}
	return set, unset
}

// TestAmbientWorkerEnvScrubsWorkerIdentity pins the scrub a lane worker's suite run depends on:
// the worker's identity and hook variables go, the worker's PATH entries go, and everything the
// tests need from the host stays.
func TestAmbientWorkerEnvScrubsWorkerIdentity(t *testing.T) {
	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	shim := filepath.Join(root, "shims", "bin")
	guard := filepath.Join(root, "guard")
	plain := filepath.Join(root, "plain")
	for _, d := range []string{scratch + "/bin", shim, guard, plain} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(guard, "git"), []byte("#!/bin/sh\n# tillr-git-guard\n"), 0755); err != nil {
		t.Fatal(err)
	}
	environ := []string{
		"HOME=/home/worker",
		"KEEP_ME=yes",
		proctest.OwnerEnv + "=42",
		"TILLR_REPO_ROOT=/lane/worktree",
		"TILLR_RUN_ID=run-1",
		"TILLR_SCRATCH_DIR=" + scratch,
		"BOARD_DRAIN_RUN=run-1",
		"BOARD_DRAIN_SESSION=s-1",
		"BASH_ENV=/worker/env.sh",
		"TILLR_LANDLOCK_POLICY=/scratch/landlock-policy.json",
		"PATH=" + strings.Join([]string{scratch + "/bin", shim, guard, plain, "/usr/bin"}, string(os.PathListSeparator)),
	}
	got := ambientWorkerEnv(environ)
	vals := map[string]string{}
	for _, kv := range got {
		k, v, _ := strings.Cut(kv, "=")
		vals[k] = v
	}
	for _, k := range []string{"TILLR_REPO_ROOT", "TILLR_RUN_ID", "TILLR_SCRATCH_DIR", "BOARD_DRAIN_RUN", "BOARD_DRAIN_SESSION", "BASH_ENV"} {
		if _, ok := vals[k]; ok {
			t.Errorf("%s survived the scrub", k)
		}
	}
	if vals["HOME"] != "/home/worker" || vals["KEEP_ME"] != "yes" {
		t.Errorf("host variables changed: HOME=%q KEEP_ME=%q", vals["HOME"], vals["KEEP_ME"])
	}
	if vals[proctest.OwnerEnv] != "42" {
		t.Fatalf("proctest owner mark was scrubbed: %q", vals[proctest.OwnerEnv])
	}
	if vals[testinputs.LandlockPolicyEnv] != "/scratch/landlock-policy.json" {
		t.Errorf("Landlock marker was scrubbed: %q", vals[testinputs.LandlockPolicyEnv])
	}
	want := []string{plain, "/usr/bin"}
	if gotPath := filepath.SplitList(vals["PATH"]); !reflect.DeepEqual(gotPath, want) {
		t.Errorf("PATH = %v, want %v", gotPath, want)
	}
	if got := ambientWorkerEnv(nil); got == nil {
		t.Errorf("nil environ returned nil")
	}
}

// TestAmbientWorkerDeltaMatchesScrub checks that the delta TestMain applies to the process
// environment yields exactly the scrubbed environment: unset what is gone, set what changed.
func TestAmbientWorkerDeltaMatchesScrub(t *testing.T) {
	environ := []string{"HOME=/h", "TILLR_REPO_ROOT=/r", "BASH_ENV=/b", "PATH=/usr/bin:/shims/bin/x"}
	set, unset := ambientWorkerDelta(environ)
	if _, ok := set["HOME"]; ok {
		t.Errorf("unchanged HOME was set")
	}
	if !reflect.DeepEqual(set, map[string]string{"PATH": "/usr/bin"}) {
		t.Errorf("set = %v", set)
	}
	sort.Strings(unset)
	if !reflect.DeepEqual(unset, []string{"BASH_ENV", "TILLR_REPO_ROOT"}) {
		t.Errorf("unset = %v", unset)
	}
}
