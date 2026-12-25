package drain

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/testinputs"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// scrubMarkerEnv is set by the outermost test process once it has scrubbed its ambient worker
// environment. A test binary the suite re-executes inherits it, so the child keeps the variables
// its parent test set on purpose (probe flags, fault specs) instead of scrubbing them as ambient.
const scrubMarkerEnv = "TILLR_DRAIN_TESTMAIN_ENV_SCRUBBED"

// sandboxContextKeys describe the Landlock sandbox a test process runs under: the policy the
// gate enforces and the granted notify directory. They name no worker, so the scrub keeps them;
// without them the tests skip sibling alias handling and write where the sandbox forbids.
var sandboxContextKeys = []string{"TILLR_LANDLOCK_POLICY", "TILLR_NOTIFY_DIR"}

// ambientWorkerEnv returns environ without the lane worker's identity and hook state: every
// TILLR_* and BOARD_DRAIN_* variable (TILLR_REPO_ROOT and BOARD_DRAIN_RUN included), BASH_ENV,
// and the scratch, shim and git-guard entries on PATH, except the sandboxContextKeys. A test that
// runs git or a seat against the ambient environment would otherwise act as the worker that
// launched it. The kernel keeps enforcing the sandbox regardless of what the environment says.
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
	s.KeepKeys = append(s.KeepKeys, sandboxContextKeys...)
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

// TestAmbientWorkerEnvKeepsSandboxContext pins that the scrub keeps the Landlock sandbox context
// (the policy path and the granted notify directory) while still removing worker identity and
// hook variables. Without the policy path, the tests skip sibling alias handling and fall back to
// writes the sandbox forbids.
func TestAmbientWorkerEnvKeepsSandboxContext(t *testing.T) {
	environ := []string{
		"HOME=/home/worker",
		"TILLR_LANDLOCK_POLICY=/tmp/policy.json",
		"TILLR_NOTIFY_DIR=/tmp/th-1-1/n",
		"TILLR_RUN_ID=run-1",
		"TILLR_ITEM_ID=item-1",
		"TILLR_LAUNCHER=/worker/launch",
		"BOARD_DRAIN_RUN=run-1",
		"BASH_ENV=/worker/env.sh",
	}
	vals := map[string]string{}
	for _, kv := range ambientWorkerEnv(environ) {
		k, v, _ := strings.Cut(kv, "=")
		vals[k] = v
	}
	if vals["TILLR_LANDLOCK_POLICY"] != "/tmp/policy.json" {
		t.Errorf("TILLR_LANDLOCK_POLICY = %q, want kept", vals["TILLR_LANDLOCK_POLICY"])
	}
	if vals["TILLR_NOTIFY_DIR"] != "/tmp/th-1-1/n" {
		t.Errorf("TILLR_NOTIFY_DIR = %q, want kept", vals["TILLR_NOTIFY_DIR"])
	}
	for _, k := range []string{"TILLR_RUN_ID", "TILLR_ITEM_ID", "TILLR_LAUNCHER", "BOARD_DRAIN_RUN", "BASH_ENV"} {
		if _, ok := vals[k]; ok {
			t.Errorf("%s survived the scrub", k)
		}
	}
	set, unset := ambientWorkerDelta(environ)
	if set["TILLR_LANDLOCK_POLICY"] != "" || set["TILLR_NOTIFY_DIR"] != "" {
		t.Errorf("sandbox context changed by delta: set = %v", set)
	}
	sort.Strings(unset)
	want := []string{"BASH_ENV", "BOARD_DRAIN_RUN", "TILLR_ITEM_ID", "TILLR_LAUNCHER", "TILLR_RUN_ID"}
	if !reflect.DeepEqual(unset, want) {
		t.Errorf("unset = %v, want %v", unset, want)
	}
}

// sandboxProbeEnv marks the re-executed child of TestSandboxContextSurvivesTestMainScrub. The
// child drops the scrub marker the parent set, so its TestMain runs the real ambient scrub.
const sandboxProbeEnv = "TESTMAIN_SANDBOX_PROBE"

// TestSandboxContextSurvivesTestMainScrub re-executes this test binary without the scrub marker,
// so the child's TestMain scrubs its ambient worker environment as a real worker run would. The
// child must keep the sandbox context, drop worker identity, create no sibling alias in a
// detached-style checkout, and place socket directories under the granted notify directory.
//
// It needs the policy and notify directory the gate sets under --landlock. Without them it skips
// rather than passing on a stand-in policy, so a green run means the probe ran sandboxed.
func TestSandboxContextSurvivesTestMainScrub(t *testing.T) {
	if os.Getenv(sandboxProbeEnv) == "1" {
		probeSandboxContext(t)
		return
	}
	policy := os.Getenv(testinputs.LandlockPolicyEnv)
	notify := os.Getenv("TILLR_NOTIFY_DIR")
	if policy == "" || notify == "" {
		t.Skip("needs the Landlock policy and notify directory the gate sets under --landlock")
	}
	if len(notify) > 40 {
		t.Skipf("notify directory too long for a unix socket: %s", notify)
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case scrubMarkerEnv, sandboxProbeEnv:
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		sandboxProbeEnv+"=1",
		"TESTMAIN_SANDBOX_PROBE_NOTIFY="+notify,
		"TESTMAIN_SANDBOX_PROBE_POLICY="+policy,
		"TILLR_RUN_ID=run-probe",
		"TILLR_ITEM_ID=item-probe",
		"BOARD_DRAIN_RUN=run-probe",
	)
	cmd := exec.Command(os.Args[0], "-test.run=^TestSandboxContextSurvivesTestMainScrub$", "-test.v")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("re-executed child failed: %v\n%s", err, out)
	}
}

// probeSandboxContext runs in the re-executed child, after its TestMain scrub.
func probeSandboxContext(t *testing.T) {
	t.Helper()
	if got, want := os.Getenv(testinputs.LandlockPolicyEnv), os.Getenv("TESTMAIN_SANDBOX_PROBE_POLICY"); got == "" || got != want {
		t.Errorf("child TILLR_LANDLOCK_POLICY = %q, want %q", got, want)
	}
	if got, want := os.Getenv("TILLR_NOTIFY_DIR"), os.Getenv("TESTMAIN_SANDBOX_PROBE_NOTIFY"); got == "" || got != want {
		t.Errorf("child TILLR_NOTIFY_DIR = %q, want %q", got, want)
	}
	for _, k := range []string{"TILLR_RUN_ID", "TILLR_ITEM_ID", "BOARD_DRAIN_RUN"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s survived the TestMain scrub: %q", k, v)
		}
	}
	// A detached-style checkout below the temp directory: Track must not write the alias.
	module := filepath.Join(t.TempDir(), "detached", "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testinputs.Track(module); err != nil {
		t.Fatalf("Track under the sandbox: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(module, ".sibling-inputs")); !os.IsNotExist(err) {
		t.Errorf(".sibling-inputs created under the sandbox (lstat err = %v)", err)
	}
	// Check the production socket path without replacing the inherited directory
	// with an isolated test socket directory.
	socket, err := notify.SocketPath(filepath.Join(module, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if granted := os.Getenv("TESTMAIN_SANDBOX_PROBE_NOTIFY"); filepath.Dir(socket) != granted {
		t.Errorf("SocketPath = %q, want a child of %q", socket, granted)
	}
}
