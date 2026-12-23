//go:build linux

package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/tmpspill"
)

// triageSpillFixture is a repository-shaped tree: a repository root with a .tillr store, a lane
// root holding the triage lane and another lane, and the spill root tmpspill uses under the root.
type triageSpillFixture struct {
	root, store, lanesRoot, laneDir, workDir, durableDir, otherLane, itemsDir, loopDir, spillRoot string
}

func newTriageSpillFixture(t *testing.T) triageSpillFixture {
	t.Helper()
	// A short base keeps the spill path under the TMPDIR byte limit that tmpspill.Env applies.
	base, err := os.MkdirTemp("", "tsp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	root, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	fx := triageSpillFixture{root: root}
	fx.store = filepath.Join(root, ".tillr")
	fx.lanesRoot = filepath.Join(fx.store, "lanes")
	fx.laneDir = filepath.Join(fx.lanesRoot, "triage-1")
	fx.workDir = filepath.Join(fx.laneDir, "work")
	fx.durableDir = filepath.Join(fx.laneDir, "scratch", "run-1")
	fx.otherLane = filepath.Join(fx.lanesRoot, "other-1")
	fx.itemsDir = filepath.Join(fx.store, "items")
	fx.loopDir = filepath.Join(fx.store, "loop")
	fx.spillRoot = filepath.Join(root, ".yolo", "durable", "tillr-tmp")
	for _, d := range []string{fx.workDir, fx.durableDir, fx.otherLane, fx.itemsDir, fx.loopDir, fx.spillRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

// TestTriageSpillTempDirsWritableInNamespace drives the pre-model path end to end inside the real
// triage mount namespace: tmpspill.Spill selects a spill dir under the repository root because
// /tmp reports no room, tmpspill.Env feeds it into the child environment, prepareTriageExecCmd
// builds the mounts from that environment and the run's allocated temp dirs, and the real
// pi_require_features runs its pi-probe mktemp in TMPDIR before invoking pi. The repository, the
// store's items and loop, and another lane must stay read-only; the store itself stays writable
// for allowlisted record-triage writes.
func TestTriageSpillTempDirsWritableInNamespace(t *testing.T) {
	if !CanUseReadOnlyMountNS() {
		t.Skip("unprivileged CLONE_NEWNS unavailable on this host")
	}
	fx := newTriageSpillFixture(t)

	// Simulate /tmp pressure: no free space, so Spill chooses the spill root under the repository.
	t.Setenv(tmpspill.SpillDirEnv, fx.spillRoot)
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return 0, nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	spill, cleanupSpill, err := tmpspill.Spill(fx.laneDir)
	if err != nil {
		t.Fatalf("tmpspill.Spill: %v", err)
	}
	t.Cleanup(cleanupSpill)
	if spill == "" || !isUnder(spill, fx.root) {
		t.Fatalf("spill under pressure = %q, want a dir under the repository root %q", spill, fx.root)
	}

	harness, err := filepath.Abs("../backends/pi/pi-harness.sh")
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := filepath.Abs("../backends/preflight.sh")
	if err != nil {
		t.Fatal(err)
	}
	// A stand-in pi that answers the --features probe; no model is invoked.
	fakePi := filepath.Join(t.TempDir(), "pi")
	if err := os.WriteFile(fakePi, []byte("#!/bin/sh\ncase \"$1\" in\n--features) printf '%s\\n' '[\"parked-tool-calls\"]' ;;\n*) exit 2 ;;\nesac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runTmp := filepath.Join(fx.root, ".yolo", "durable", "run-tmp", "run-1")
	if err := os.MkdirAll(runTmp, 0o755); err != nil {
		t.Fatal(err)
	}

	script := `set -eu
PI_HARNESS_SOURCED=1
export PI_HARNESS_SOURCED
. "$PREFLIGHT"
. "$HARNESS"
PI_HARNESS_BIN=$FAKE_PI
export PI_HARNESS_BIN
pi_require_features
echo features-ok
touch "$TILLR_RUN_TMPDIR/run-probe"
touch "$GOTMPDIR/go-probe"
touch "$STORE_DIR/store-probe"
if touch "$REPO_ROOT/repo-probe" 2>/dev/null; then echo "repo root writable" >&2; exit 3; fi
if touch "$OTHER_LANE/lane-probe" 2>/dev/null; then echo "other lane writable" >&2; exit 4; fi
if touch "$ITEMS_DIR/items-probe" 2>/dev/null; then echo "items writable" >&2; exit 5; fi
if touch "$LOOP_DIR/loop-probe" 2>/dev/null; then echo "loop writable" >&2; exit 6; fi
echo mounts-ok
`
	base0 := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + fx.root,
		"TILLR_RUN_TMPDIR=" + runTmp,
		"REPO_ROOT=" + fx.root,
		"OTHER_LANE=" + fx.otherLane,
		"ITEMS_DIR=" + fx.itemsDir,
		"LOOP_DIR=" + fx.loopDir,
		"STORE_DIR=" + fx.store,
		"PREFLIGHT=" + preflight,
		"HARNESS=" + harness,
		"FAKE_PI=" + fakePi,
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = fx.workDir
	cmd.Env = tmpspill.Env(base0, spill)
	if got := lookupEnvValue(cmd.Env, "TMPDIR"); got != spill {
		t.Fatalf("effective TMPDIR = %q, want the spill dir %q", got, spill)
	}
	allocated := triageAllocatedTmpDirs(spill, runTmp, true)
	usedNS, err := prepareTriageExecCmd(cmd, "/bin/sh", []string{"-c", script}, fx.root, fx.lanesRoot, fx.laneDir, fx.workDir, fx.durableDir, "", fx.store, allocated...)
	if err != nil {
		t.Fatalf("prepareTriageExecCmd: %v", err)
	}
	if !usedNS {
		t.Fatalf("expected the triage mount namespace to be used")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("triage namespace probe failed: %v\nout: %s", err, out)
	}
	if !strings.Contains(string(out), "features-ok") || !strings.Contains(string(out), "mounts-ok") {
		t.Fatalf("pi feature check or mount probes did not pass inside the namespace: %s", out)
	}
	if _, err := os.Stat(filepath.Join(runTmp, "run-probe")); err != nil {
		t.Fatalf("run temp probe not created: %v", err)
	}
}

// TestTriageWritableTempDirsSelectedFromEffectiveEnv pins which temp dirs become writable: the
// effective TMPDIR, TILLR_RUN_TMPDIR and GOTMPDIR, each read independently, and only when allocated
// to this run. The repository root and other lanes never qualify.
func TestTriageWritableTempDirsSelectedFromEffectiveEnv(t *testing.T) {
	fx := newTriageSpillFixture(t)
	spill := filepath.Join(fx.spillRoot, "spill-1-1")
	runTmp := filepath.Join(fx.root, ".yolo", "durable", "run-tmp", "run-1")
	goTmp := filepath.Join(fx.root, ".yolo", "durable", "tillr-tmp", "spill-2-1")
	for _, d := range []string{spill, runTmp, goTmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"TMPDIR=" + spill, "TILLR_RUN_TMPDIR=" + runTmp, "GOTMPDIR=" + goTmp}
	allocated := []string{spill, runTmp, goTmp}

	got := triageWritableTempDirs(env, allocated, fx.root, fx.store, fx.lanesRoot, fx.laneDir, fx.workDir)
	want := []string{canonicalPathWithMissing(spill), canonicalPathWithMissing(runTmp), canonicalPathWithMissing(goTmp)}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("triageWritableTempDirs = %q, want %q", got, want)
	}

	mounts := triageMountOps(fx.root, fx.lanesRoot, fx.laneDir, fx.workDir, fx.durableDir, "", fx.store, got...)
	for _, dir := range want {
		seen := false
		for _, m := range mounts {
			if m.Dst == dir && !m.ReadOnly {
				seen = true
			}
		}
		if !seen {
			t.Fatalf("missing writable mount for temp dir %s in %+v", dir, mounts)
		}
	}
	for _, m := range mounts {
		if m.Dst == fx.root && !m.ReadOnly {
			t.Fatalf("repository root must stay read-only: %+v", mounts)
		}
	}
}

// TestTriageWritableTempDirsRefuseUnallocatedAndProtected: a temp variable opens nothing unless
// this run allocated it, and an allocated dir is still refused when it is the repository root, its
// ancestors, the store, the lane root, the workdir, or another lane's or the store's contents. A
// directory that merely matches a spill or run-tmp name elsewhere in the checkout is not allocated.
func TestTriageWritableTempDirsRefuseUnallocatedAndProtected(t *testing.T) {
	fx := newTriageSpillFixture(t)
	lookalikes := []string{
		filepath.Join(fx.root, "src", "tillr-tmp", "spill-9-9"),
		filepath.Join(fx.root, "src", "run-tmp", "run-9"),
		filepath.Join(fx.root, ".yolo", "durable", "tillr-tmp", "spill-other"),
		filepath.Join(fx.root, "src", "tmp"),
	}
	for _, dir := range lookalikes {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, key := range triageTempDirEnvKeys {
			env := []string{key + "=" + dir}
			// Not allocated to this run: refused, whatever its name.
			allocated := []string{filepath.Join(fx.spillRoot, "spill-1-1")}
			if got := triageWritableTempDirs(env, allocated, fx.root, fx.store, fx.lanesRoot, fx.laneDir, fx.workDir); len(got) != 0 {
				t.Errorf("unallocated %s=%s must not be writable, got %q", key, dir, got)
			}
		}
	}

	protected := []string{
		fx.root,
		filepath.Dir(fx.root),
		fx.store,
		filepath.Join(fx.store, "tillr-tmp", "spill-1-1"),
		fx.itemsDir,
		fx.loopDir,
		fx.lanesRoot,
		filepath.Join(fx.lanesRoot, "tillr-tmp", "spill-1-1"),
		fx.otherLane,
		filepath.Join(fx.otherLane, "tillr-tmp", "spill-1-1"),
		fx.laneDir,
		fx.workDir,
		filepath.Join(fx.workDir, "tmp"),
	}
	for _, dir := range protected {
		for _, key := range triageTempDirEnvKeys {
			env := []string{key + "=" + dir}
			// Even allocated, a protected path is refused.
			if got := triageWritableTempDirs(env, []string{dir}, fx.root, fx.store, fx.lanesRoot, fx.laneDir, fx.workDir); len(got) != 0 {
				t.Errorf("%s=%s must not be writable, got %q", key, dir, got)
			}
		}
	}

	// The run's own lane is already writable, so a temp dir inside it passes.
	own := filepath.Join(fx.laneDir, "tmp")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := triageWritableTempDirs([]string{"TMPDIR=" + own}, []string{own}, fx.root, fx.store, fx.lanesRoot, fx.laneDir, fx.workDir); len(got) != 1 {
		t.Fatalf("temp dir inside the run's own lane should pass, got %q", got)
	}
}

// TestTriageAllocatedTmpDirsOnlyOwnedRunTmp pins the production allocation the exec path passes to
// the namespace: the spill dir, and the run temp dir only when this run created it. A caller's
// inherited TILLR_RUN_TMPDIR under the checkout is not an allocation, so it gets no writable bind.
func TestTriageAllocatedTmpDirsOnlyOwnedRunTmp(t *testing.T) {
	fx := newTriageSpillFixture(t)
	spill := filepath.Join(fx.spillRoot, "spill-1-1")
	inherited := filepath.Join(fx.root, "src", "run-tmp", "caller-selected")
	if err := os.MkdirAll(inherited, 0o755); err != nil {
		t.Fatal(err)
	}
	got := triageAllocatedTmpDirs(spill, inherited, false)
	if len(got) != 1 || got[0] != spill {
		t.Fatalf("inherited run tmp must not be allocated, got %q", got)
	}
	env := []string{"TILLR_RUN_TMPDIR=" + inherited}
	if w := triageWritableTempDirs(env, got, fx.root, fx.store, fx.lanesRoot, fx.laneDir, fx.workDir); len(w) != 0 {
		t.Fatalf("inherited TILLR_RUN_TMPDIR must not be writable, got %q", w)
	}
	owned := triageAllocatedTmpDirs(spill, inherited, true)
	if len(owned) != 2 {
		t.Fatalf("owned run tmp should be allocated, got %q", owned)
	}
}
