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

func TestPreferredTempRootRequiresDistinctBytesAndInodeHeadroom(t *testing.T) {
	primary := t.TempDir()
	alternate := t.TempDir()
	oldHeadroom := tempRootHeadroomFn
	oldSame := sameTempFilesystemFn
	t.Cleanup(func() {
		tempRootHeadroomFn = oldHeadroom
		sameTempFilesystemFn = oldSame
	})
	sameTempFilesystemFn = func(string, string) bool { return false }

	tempRootHeadroomFn = func(dir string) (uint64, uint64, uint64, uint64, error) {
		if dir == primary {
			return 100, 20, 100, 40, nil
		}
		return 100, 30, 100, 50, nil
	}
	if got := preferredTempRoot(primary, alternate); got != alternate {
		t.Fatalf("preferredTempRoot() = %q, want alternate with more bytes and inodes", got)
	}

	tempRootHeadroomFn = func(dir string) (uint64, uint64, uint64, uint64, error) {
		if dir == primary {
			return 100, 20, 100, 60, nil
		}
		return 100, 30, 100, 50, nil
	}
	if got := preferredTempRoot(primary, alternate); got != primary {
		t.Fatalf("preferredTempRoot() = %q, want primary when alternate has fewer inodes", got)
	}

	tempRootHeadroomFn = func(string) (uint64, uint64, uint64, uint64, error) {
		return 100, 30, 100, 50, nil
	}
	sameTempFilesystemFn = func(string, string) bool { return true }
	if got := preferredTempRoot(primary, alternate); got != primary {
		t.Fatalf("preferredTempRoot() = %q, want primary on the same filesystem", got)
	}
}

func TestResolveEphemeralDirHonorsExplicitTmpDirBeforeAutoSelection(t *testing.T) {
	explicit := t.TempDir()
	t.Setenv(EphemeralDirEnv, "")
	t.Setenv("TMPDIR", explicit)
	t.Setenv(Tier1MinFreeBytesEnv, "0")
	t.Setenv(Tier1MinFreePctEnv, "0")
	t.Setenv(Tier1MinFreeInodesEnv, "0")
	t.Setenv(Tier1MinFreeInodePctEnv, "0")

	if got, spilled := ResolveEphemeralDirWithStatus(""); got != explicit || spilled {
		t.Fatalf("ResolveEphemeralDirWithStatus() = (%q, %v), want (%q, false)", got, spilled, explicit)
	}
}

func TestResolveGateStorageConfigPrecedence(t *testing.T) {
	repo := t.TempDir()
	common := filepath.Join(repo, ".git")
	if err := os.MkdirAll(common, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"scratch\"\nephemeral_dir = \"ram\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	t.Setenv(ScratchDirEnv, "")
	t.Setenv(EphemeralDirEnv, "")
	if got := ResolveGateCacheRoot(common); !strings.HasPrefix(got, filepath.Join(repo, "scratch", "tillr-gate-cache")+string(filepath.Separator)) {
		t.Fatalf("configured cache root = %q", got)
	}
	t.Setenv(Tier1MinFreeBytesEnv, "0")
	t.Setenv(Tier1MinFreePctEnv, "0")
	t.Setenv(Tier1MinFreeInodesEnv, "0")
	t.Setenv(Tier1MinFreeInodePctEnv, "0")
	if got, spilled := ResolveEphemeralDirWithStatus(""); got != filepath.Join(repo, "ram") || spilled {
		t.Fatalf("configured ephemeral = (%q, %v)", got, spilled)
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

func TestEnvironmentOverridesStorageConfigAndSpillsToConfiguredScratch(t *testing.T) {
	repo := t.TempDir()
	common := filepath.Join(repo, ".git")
	if err := os.MkdirAll(common, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"configured-scratch\"\nephemeral_dir = \"configured-ram\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	envScratch := t.TempDir()
	envEphemeral := t.TempDir()

	t.Run("TILLR_SCRATCH_DIR beats configured scratch_dir for cache root", func(t *testing.T) {
		t.Setenv(ScratchDirEnv, envScratch)
		if got := ResolveGateCacheRoot(common); !strings.HasPrefix(got, filepath.Join(envScratch, "tillr-gate-cache")+string(filepath.Separator)) {
			t.Fatalf("cache root = %q, want under TILLR_SCRATCH_DIR %q", got, envScratch)
		}
		if got := ScratchDir(); got != envScratch {
			t.Fatalf("ScratchDir() = %q, want TILLR_SCRATCH_DIR %q", got, envScratch)
		}
	})

	t.Run("TILLR_EPHEMERAL_DIR beats configured ephemeral_dir when headroom holds", func(t *testing.T) {
		t.Setenv(ScratchDirEnv, "")
		t.Setenv(EphemeralDirEnv, envEphemeral)
		t.Setenv(Tier1MinFreeBytesEnv, "0")
		t.Setenv(Tier1MinFreePctEnv, "0")
		t.Setenv(Tier1MinFreeInodesEnv, "0")
		t.Setenv(Tier1MinFreeInodePctEnv, "0")
		got, spilled := ResolveEphemeralDirWithStatus("")
		if spilled || got != envEphemeral {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, false)", got, spilled, envEphemeral)
		}
	})

	t.Run("breached threshold spills to configured scratch_dir when TILLR_SCRATCH_DIR is unset", func(t *testing.T) {
		t.Setenv(ScratchDirEnv, "")
		t.Setenv(EphemeralDirEnv, envEphemeral)
		t.Setenv(Tier1MinFreeBytesEnv, "1152921504606846976") // 1 EiB forces spill
		t.Setenv(Tier1MinFreePctEnv, "0")
		got, spilled := ResolveEphemeralDirWithStatus(t.TempDir())
		want := filepath.Join(repo, "configured-scratch")
		if !spilled || got != want {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, true)", got, spilled, want)
		}
	})

	t.Run("breached threshold spills to TILLR_SCRATCH_DIR over configured scratch_dir", func(t *testing.T) {
		t.Setenv(ScratchDirEnv, envScratch)
		t.Setenv(EphemeralDirEnv, envEphemeral)
		t.Setenv(Tier1MinFreeBytesEnv, "1152921504606846976") // 1 EiB forces spill
		t.Setenv(Tier1MinFreePctEnv, "0")
		got, spilled := ResolveEphemeralDirWithStatus(t.TempDir())
		if !spilled || got != envScratch {
			t.Fatalf("ResolveEphemeralDirWithStatus = (%q, %v), want (%q, true)", got, spilled, envScratch)
		}
	})
}
