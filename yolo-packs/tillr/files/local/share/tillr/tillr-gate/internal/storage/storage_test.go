package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveGateCacheRoot(t *testing.T) {
	repoCommon := filepath.Join(t.TempDir(), "repo-a", ".git")
	if err := os.MkdirAll(repoCommon, 0o755); err != nil {
		t.Fatal(err)
	}
	otherCommon := filepath.Join(t.TempDir(), "repo-b", ".git")
	if err := os.MkdirAll(otherCommon, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("unset TILLR_SCRATCH_DIR falls back to git-common-dir", func(t *testing.T) {
		t.Setenv(ScratchDirEnv, "")
		got := ResolveGateCacheRoot(repoCommon)
		want := filepath.Join(repoCommon, "tillr-gate")
		if got != want {
			t.Fatalf("ResolveGateCacheRoot = %q, want %q", got, want)
		}
	})

	t.Run("TILLR_SCRATCH_DIR relocates to per-repo hashed subdir", func(t *testing.T) {
		scratch := t.TempDir()
		t.Setenv(ScratchDirEnv, scratch)
		gotA1 := ResolveGateCacheRoot(repoCommon)
		gotA2 := ResolveGateCacheRoot(repoCommon)
		gotB := ResolveGateCacheRoot(otherCommon)

		if gotA1 != gotA2 {
			t.Fatalf("non-deterministic cache root: %q vs %q", gotA1, gotA2)
		}
		if gotA1 == gotB {
			t.Fatalf("distinct repos collided on cache root %q", gotA1)
		}
		if !strings.HasPrefix(gotA1, filepath.Join(scratch, "tillr-gate-cache")+string(filepath.Separator)) {
			t.Fatalf("cache root %q not under %q/tillr-gate-cache", gotA1, scratch)
		}
		if filepath.Base(gotA1) != "tillr-gate" {
			t.Fatalf("cache root base = %q, want tillr-gate", filepath.Base(gotA1))
		}
	})
}

func TestHasScratchHeadroomChecksBytesAndInodes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(Tier1MinFreeBytesEnv, "1152921504606846976") // 1 EiB
	t.Setenv(Tier1MinFreeInodesEnv, "0")
	if HasScratchHeadroom(dir) {
		t.Fatal("scratch with less than the configured byte floor reported headroom")
	}

	t.Setenv(Tier1MinFreeBytesEnv, "0")
	t.Setenv(Tier1MinFreeInodesEnv, "18446744073709551615")
	if HasScratchHeadroom(dir) {
		t.Fatal("scratch with fewer than the configured inode floor reported headroom")
	}

	t.Setenv(Tier1MinFreeInodesEnv, "0")
	if !HasScratchHeadroom(dir) {
		t.Fatal("scratch with zero byte and inode floors did not report headroom")
	}
}

func TestResolveEphemeralDirAndSpillover(t *testing.T) {
	tier1 := t.TempDir()
	tier2 := t.TempDir()
	fallback := t.TempDir()

	t.Run("uses TILLR_EPHEMERAL_DIR when headroom is satisfied", func(t *testing.T) {
		t.Setenv(EphemeralDirEnv, tier1)
		t.Setenv(ScratchDirEnv, tier2)
		t.Setenv(Tier1MinFreeBytesEnv, "1")
		t.Setenv(Tier1MinFreePctEnv, "0")

		got, spilled := ResolveEphemeralDirWithStatus(fallback)
		if spilled || got != tier1 {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, false)", got, spilled, tier1)
		}
	})

	t.Run("spills to TILLR_SCRATCH_DIR when byte floor is not met", func(t *testing.T) {
		t.Setenv(EphemeralDirEnv, tier1)
		t.Setenv(ScratchDirEnv, tier2)
		t.Setenv(Tier1MinFreeBytesEnv, "1152921504606846976") // 1 EiB
		t.Setenv(Tier1MinFreePctEnv, "0")

		got, spilled := ResolveEphemeralDirWithStatus(fallback)
		if !spilled || got != tier2 {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, true)", got, spilled, tier2)
		}
	})

	t.Run("spills to fallback when pct floor is not met and TILLR_SCRATCH_DIR unset", func(t *testing.T) {
		t.Setenv(EphemeralDirEnv, tier1)
		t.Setenv(ScratchDirEnv, "")
		t.Setenv(Tier1MinFreeBytesEnv, "0")
		t.Setenv(Tier1MinFreePctEnv, "101")

		got, spilled := ResolveEphemeralDirWithStatus(fallback)
		if !spilled || got != fallback {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, true)", got, spilled, fallback)
		}
	})

	t.Run("probes nearest existing ancestor for not-yet-created TILLR_EPHEMERAL_DIR", func(t *testing.T) {
		nested := filepath.Join(tier1, "nested", "ephemeral")
		t.Setenv(EphemeralDirEnv, nested)
		t.Setenv(ScratchDirEnv, tier2)
		t.Setenv(Tier1MinFreeBytesEnv, "1")
		t.Setenv(Tier1MinFreePctEnv, "0")

		got, spilled := ResolveEphemeralDirWithStatus(fallback)
		if spilled || got != nested {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, false)", got, spilled, nested)
		}
	})
}
