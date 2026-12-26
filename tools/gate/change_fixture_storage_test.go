package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

// Gate fixtures write git repositories, render logs, go build output and subprocess
// TMPDIRs. Their temporary root comes from tillr-gate's exported storage seam,
// gate.ResolveEphemeralDir, the same rule the gate applies to its own check scratch: keep
// TILLR_EPHEMERAL_DIR (or TMPDIR) while it holds max(2 GiB, 25%) free bytes and inodes,
// otherwise spill to TILLR_SCRATCH_DIR, or to YOLO_DURABLE_DIR when TILLR_SCRATCH_DIR is
// unset. The root that seam returns is the one published as TMPDIR, so t.TempDir and every
// subprocess allocate from the capacity-checked directory.

// Environment names the seam reads. Its constants sit in an internal package, so the names
// are repeated here; they must stay identical to the seam's.
const (
	changeFixtureEphemeralDirEnv         = "TILLR_EPHEMERAL_DIR"
	changeFixtureDurableDirEnv           = "YOLO_DURABLE_DIR"
	changeFixtureScratchDirEnv           = "TILLR_SCRATCH_DIR"
	changeFixtureTier1MinFreeBytesEnv    = "TILLR_TIER1_MIN_FREE_BYTES"
	changeFixtureTier1MinFreePctEnv      = "TILLR_TIER1_MIN_FREE_PCT"
	changeFixtureTier1MinFreeInodesEnv   = "TILLR_TIER1_MIN_FREE_INODES"
	changeFixtureTier1MinFreeInodePctEnv = "TILLR_TIER1_MIN_FREE_INODE_PCT"
)

// changeFixtureTempEnv lists the subprocess variables that take their temporary files
// from the fixture temporary root.
var changeFixtureTempEnv = []string{"TMPDIR", "GOTMPDIR", "TILLR_RUN_TMPDIR"}

// changeFixtureTempRoot returns the capacity-checked temporary root for fixtures. Its
// spill fallback is YOLO_DURABLE_DIR, the same fallback the gate passes for its check scratch.
func changeFixtureTempRoot() string {
	return gate.ResolveEphemeralDir(strings.TrimSpace(os.Getenv(changeFixtureDurableDirEnv)))
}

// changeFixtureTempTarget returns the directory a process should publish as TMPDIR, or ""
// when the checked root is already the default temporary directory.
func changeFixtureTempTarget() string {
	root := changeFixtureTempRoot()
	if root == os.TempDir() {
		return ""
	}
	return root
}

// changeFixturePublishTemp publishes the checked fixture root for the rest of the test as
// TMPDIR and GOTMPDIR. testing.T.TempDir reads GOTMPDIR, not TMPDIR, so both are needed for
// the test's own temporary directories to follow the checked root.
func changeFixturePublishTemp(t *testing.T) {
	t.Helper()
	target := changeFixtureTempTarget()
	if target == "" {
		return
	}
	t.Setenv("TMPDIR", target)
	t.Setenv("GOTMPDIR", target)
}

// changeFixtureMkdir makes a directory under the current temporary directory before a test
// changes TMPDIR, so the test's own explicit paths do not depend on the change.
func changeFixtureMkdir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestChangeFixtureTempRootUsesCheckedFastTierNotTMPDIR pins the allocation root to the
// checked fast tier when TMPDIR names a different directory. Headroom is forced on so the
// seam keeps TILLR_EPHEMERAL_DIR; the stale TMPDIR must not win, and a temporary directory
// created after publishing the root must land under the fast tier.
func TestChangeFixtureTempRootUsesCheckedFastTierNotTMPDIR(t *testing.T) {
	fast := changeFixtureMkdir(t, "fast-tier-")
	stale := changeFixtureMkdir(t, "stale-tmpdir-")
	t.Setenv(changeFixtureEphemeralDirEnv, fast)
	t.Setenv("TMPDIR", stale)
	t.Setenv(changeFixtureTier1MinFreeBytesEnv, "0")
	t.Setenv(changeFixtureTier1MinFreePctEnv, "0")
	t.Setenv(changeFixtureTier1MinFreeInodesEnv, "0")
	t.Setenv(changeFixtureTier1MinFreeInodePctEnv, "0")
	if got := changeFixtureTempRoot(); got != fast {
		t.Fatalf("changeFixtureTempRoot() = %q with fast tier %q and TMPDIR %q, want fast tier", got, fast, stale)
	}
	root := changeFixtureTempTarget()
	if root != fast {
		t.Fatalf("changeFixtureTempTarget() = %q, want fast tier %q to publish as TMPDIR", root, fast)
	}
	t.Setenv("TMPDIR", root)
	dir, err := os.MkdirTemp("", "probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if !strings.HasPrefix(dir, fast+string(os.PathSeparator)) {
		t.Fatalf("temporary directory %q not under the checked fast tier %q", dir, fast)
	}
}

// TestChangeFixtureAdapterRunsUnderLowSpace drives a real newChangeFixture adapter check
// while Tier 1 is short. The Tier-1 floor is set beyond any filesystem's capacity, so the
// seam spills to scratch without filling a disk. It verifies the fixture repository, the
// render log and every subprocess temporary variable sit on the scratch tier, and that the
// documents adapter assertions still run and pass against the scratch-placed fixture.
func TestChangeFixtureAdapterRunsUnderLowSpace(t *testing.T) {
	// Warm the once-only template and gate binary caches while the real temp directory is
	// in effect; they are created with os.MkdirTemp("") and must outlive this test.
	_ = newChangeFixture(t, true)

	tier1 := changeFixtureMkdir(t, "tier1-")
	scratch := changeFixtureMkdir(t, "scratch-")
	t.Setenv(changeFixtureEphemeralDirEnv, tier1)
	t.Setenv(changeFixtureScratchDirEnv, scratch)
	t.Setenv(changeFixtureTier1MinFreeBytesEnv, "18446744073709551615")
	if root := changeFixtureTempRoot(); root != scratch {
		t.Fatalf("changeFixtureTempRoot() = %q under pressure, want scratch %q", root, scratch)
	}
	// The fixture's own temporary directories are created below a fresh per-test base,
	// so run them in a subtest whose base is first allocated after TMPDIR changes.
	t.Run("fixture", func(t *testing.T) {
		changeFixturePublishTemp(t)
		f := newChangeFixture(t, true)
		if !strings.HasPrefix(f.repo, scratch+string(os.PathSeparator)) {
			t.Fatalf("fixture repo %q not under scratch tier %q", f.repo, scratch)
		}
		if !strings.HasPrefix(f.renderLog, scratch+string(os.PathSeparator)) {
			t.Fatalf("render log %q not under scratch tier %q", f.renderLog, scratch)
		}
		for _, k := range changeFixtureTempEnv {
			if got := f.envMap[k]; got != scratch {
				t.Fatalf("fixture env %s = %q, want scratch %q", k, got, scratch)
			}
		}

		cmd := exec.Command("sh", "-c", `printf %s "$TMPDIR"`)
		cmd.Dir = f.repo
		cmd.Env = f.env
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != scratch {
			t.Fatalf("subprocess TMPDIR = %q, want scratch %q", out, scratch)
		}

		f.roadmap("# Roadmap\n\n## First\n\nOne.\n")
		if code, stdout, stderr := f.check("documents", "", ""); code != 0 {
			t.Fatalf("documents adapter under low space: code=%d out=%s err=%s", code, stdout, stderr)
		}
		if got := len(f.renders()); got == 0 {
			t.Fatal("documents adapter recorded no renders under low space")
		}
	})
}

// TestChangeFixtureSpillsToDurableDirWithoutScratch covers the configuration where
// TILLR_SCRATCH_DIR is unset: a short Tier 1 must spill to YOLO_DURABLE_DIR, the fallback the
// gate uses for its own check scratch, and the fixture must allocate there rather than on
// the short Tier 1.
func TestChangeFixtureSpillsToDurableDirWithoutScratch(t *testing.T) {
	// Warm the once-only template and gate binary caches while the real temp directory is
	// in effect, as the low-space adapter test does.
	_ = newChangeFixture(t, true)

	tier1 := changeFixtureMkdir(t, "tier1-")
	durable := changeFixtureMkdir(t, "durable-")
	t.Setenv(changeFixtureEphemeralDirEnv, tier1)
	t.Setenv(changeFixtureScratchDirEnv, "")
	t.Setenv(changeFixtureDurableDirEnv, durable)
	t.Setenv(changeFixtureTier1MinFreeBytesEnv, "18446744073709551615")
	if root := changeFixtureTempRoot(); root != durable {
		t.Fatalf("changeFixtureTempRoot() = %q with short Tier 1 %q and no scratch, want durable %q", root, tier1, durable)
	}
	t.Run("fixture", func(t *testing.T) {
		changeFixturePublishTemp(t)
		f := newChangeFixture(t, true)
		if !strings.HasPrefix(f.repo, durable+string(os.PathSeparator)) {
			t.Fatalf("fixture repo %q not under durable directory %q", f.repo, durable)
		}
		for _, k := range changeFixtureTempEnv {
			if got := f.envMap[k]; got != durable {
				t.Fatalf("fixture env %s = %q, want durable %q", k, got, durable)
			}
		}
	})
}
