package shards

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShardSlotDefaultsToTier1NeverBtrfs(t *testing.T) {
	tier1 := t.TempDir()
	tier2 := t.TempDir()
	durable := t.TempDir()

	t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
	t.Setenv("TILLR_SCRATCH_DIR", tier2)
	t.Setenv("YOLO_DURABLE_DIR", durable)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	slot, err := AcquireShardSlot("")
	if err != nil {
		t.Fatalf("AcquireShardSlot: %v", err)
	}
	defer slot.Release()

	if slot.Spilled {
		t.Fatalf("expected Tier-1 placement without spillover")
	}
	if !strings.HasPrefix(slot.Dir, tier1+string(filepath.Separator)) {
		t.Fatalf("slot.Dir = %q, want under Tier-1 %q", slot.Dir, tier1)
	}
	for name, dir := range map[string]string{
		"GoCacheDir":   slot.GoCacheDir,
		"LinkCacheDir": slot.LinkCacheDir,
		"GoTmpDir":     slot.GoTmpDir,
		"HomeDir":      slot.HomeDir,
		"BinDir":       slot.BinDir,
		"BinCacheDir":  slot.BinCacheDir,
		"RunDir":       slot.RunDir,
	} {
		if !strings.HasPrefix(dir, tier1+string(filepath.Separator)) {
			t.Fatalf("%s = %q, want under Tier-1 %q", name, dir, tier1)
		}
	}

	// AcquireInvocationScratch with empty durable also uses Tier 1.
	invDir, invRel, err := AcquireInvocationScratch("", "tier1-inv-key")
	if err != nil {
		t.Fatalf("AcquireInvocationScratch: %v", err)
	}
	defer invRel()
	if !strings.HasPrefix(invDir, tier1+string(filepath.Separator)) {
		t.Fatalf("AcquireInvocationScratch dir = %q, want under Tier-1 %q", invDir, tier1)
	}

	if entries, err := os.ReadDir(tier2); err != nil || len(entries) != 0 {
		t.Fatalf("Tier-2 dir unexpectedly touched: entries=%v err=%v", entries, err)
	}
	if entries, err := os.ReadDir(durable); err != nil || len(entries) != 0 {
		t.Fatalf("workspace btrfs YOLO_DURABLE_DIR unexpectedly touched: entries=%v err=%v", entries, err)
	}
}

func TestShardSlotSpillsConservativelyToTier2(t *testing.T) {
	tier1 := t.TempDir()
	tier2 := t.TempDir()
	durable := t.TempDir()

	t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
	t.Setenv("TILLR_SCRATCH_DIR", tier2)
	t.Setenv("YOLO_DURABLE_DIR", durable)
	// Require 1 EiB free on Tier 1 so conservative headroom check triggers Tier-2 spillover.
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	slot, err := AcquireShardSlot("")
	if err != nil {
		t.Fatalf("AcquireShardSlot: %v", err)
	}
	defer slot.Release()

	if !slot.Spilled {
		t.Fatalf("expected conservative Tier-1 -> Tier-2 spillover")
	}
	if !strings.HasPrefix(slot.Dir, tier2+string(filepath.Separator)) {
		t.Fatalf("slot.Dir = %q, want spilled under Tier-2 %q", slot.Dir, tier2)
	}

	invDir, invRel, err := AcquireInvocationScratch("", "tier2-spill-key")
	if err != nil {
		t.Fatalf("AcquireInvocationScratch: %v", err)
	}
	defer invRel()
	if !strings.HasPrefix(invDir, tier2+string(filepath.Separator)) {
		t.Fatalf("AcquireInvocationScratch dir = %q, want spilled under Tier-2 %q", invDir, tier2)
	}

	if entries, err := os.ReadDir(tier1); err != nil || len(entries) != 0 {
		t.Fatalf("Tier-1 dir unexpectedly touched during spillover: entries=%v err=%v", entries, err)
	}
	if entries, err := os.ReadDir(durable); err != nil || len(entries) != 0 {
		t.Fatalf("workspace btrfs YOLO_DURABLE_DIR unexpectedly touched during spillover: entries=%v err=%v", entries, err)
	}
}

func TestShardSlotReusePreservesGoCacheAndCleansGoTmp(t *testing.T) {
	tier1 := t.TempDir()
	t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	// First run acquires slot-0.
	slot0, err := AcquireShardSlot("")
	if err != nil {
		t.Fatalf("AcquireShardSlot #1: %v", err)
	}
	if slot0.SlotID != 0 {
		t.Fatalf("expected first slot to be slot-0, got slot-%d", slot0.SlotID)
	}

	// Concurrent second gate acquires distinct slot-1 (1-to-1 per concurrent gate).
	slot1, err := AcquireShardSlot("")
	if err != nil {
		slot0.Release()
		t.Fatalf("AcquireShardSlot concurrent: %v", err)
	}
	if slot1.SlotID != 1 {
		slot1.Release()
		slot0.Release()
		t.Fatalf("expected concurrent slot to be slot-1, got slot-%d", slot1.SlotID)
	}
	slot1.Release()

	// Seed warm artifacts in GoCacheDir and LinkCacheDir, plus transient outputs in GoTmpDir/HomeDir/BinDir/BinCacheDir/RunDir.
	warmGoCacheFile := filepath.Join(slot0.GoCacheDir, "ab", "ab123456-a")
	if err := os.MkdirAll(filepath.Dir(warmGoCacheFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(warmGoCacheFile, []byte("warm-compile-artifact"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgLinkDir, err := slot0.PackageLinkCacheDir("example.com/demo/pkg")
	if err != nil {
		t.Fatalf("PackageLinkCacheDir: %v", err)
	}
	warmLinkFile := filepath.Join(pkgLinkDir, "deadbeef")
	if err := os.WriteFile(warmLinkFile, []byte("warm-link-artifact"), 0o644); err != nil {
		t.Fatal(err)
	}

	transientFiles := []string{
		filepath.Join(slot0.GoTmpDir, "go-build-transient.tmp"),
		filepath.Join(slot0.HomeDir, "transient-home.txt"),
		filepath.Join(slot0.BinDir, "pkg-0.test"),
		filepath.Join(slot0.BinCacheDir, "helper-bin"),
		filepath.Join(slot0.RunDir, "package-0.test"),
	}
	for _, f := range transientFiles {
		if err := os.WriteFile(f, []byte("transient"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	slot0.Release()

	// After release, transient files must be gone while warm caches persist.
	for _, f := range transientFiles {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("expected transient file %q to be wiped on Release, stat err=%v", f, err)
		}
	}
	if data, err := os.ReadFile(warmGoCacheFile); err != nil || string(data) != "warm-compile-artifact" {
		t.Fatalf("expected warm gocache artifact to survive Release, data=%q err=%v", string(data), err)
	}
	if data, err := os.ReadFile(warmLinkFile); err != nil || string(data) != "warm-link-artifact" {
		t.Fatalf("expected warm link-cache artifact to survive Release, data=%q err=%v", string(data), err)
	}

	// Second sequential run reuses slot-0 and still sees the warm gocache & link-cache entries.
	reused, err := AcquireShardSlot("")
	if err != nil {
		t.Fatalf("AcquireShardSlot #2: %v", err)
	}
	defer reused.Release()
	if reused.SlotID != 0 || reused.Dir != slot0.Dir {
		t.Fatalf("expected second sequential run to reuse slot-0 (%q), got slot-%d (%q)", slot0.Dir, reused.SlotID, reused.Dir)
	}
	if data, err := os.ReadFile(warmGoCacheFile); err != nil || string(data) != "warm-compile-artifact" {
		t.Fatalf("expected warm gocache artifact to persist into reused slot, data=%q err=%v", string(data), err)
	}
	if data, err := os.ReadFile(warmLinkFile); err != nil || string(data) != "warm-link-artifact" {
		t.Fatalf("expected warm link-cache artifact to persist into reused slot, data=%q err=%v", string(data), err)
	}
}

func TestRunCachedTier1PlacementSpilloverAndSlotReuse(t *testing.T) {
	root := t.TempDir()
	mod := filepath.Join(root, "mod")
	if err := os.MkdirAll(filepath.Join(mod, "p1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/shardtier\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "p1", "a_test.go"), []byte("package p1\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide an empty edges file so root walk stops inside the fixture.
	if err := os.MkdirAll(filepath.Join(root, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("RunCached reuses warm gocache on Tier-1 slot across consecutive runs and cleans gotmp", func(t *testing.T) {
		tier1 := t.TempDir()
		durable := t.TempDir()
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", "")
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("GOCACHE", "")
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("HOME", "")
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		var seenGoCache, seenGoTmp, seenDurable []string
		stub := func(pkg, cwd string, names []string, index int, scratchKey, dur, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			seenGoCache = append(seenGoCache, baseEnv["GOCACHE"])
			seenGoTmp = append(seenGoTmp, baseEnv["GOTMPDIR"])
			seenDurable = append(seenDurable, dur)
			// Simulate Go writing a warm compile artifact into GOCACHE and a transient file into GOTMPDIR.
			if err := os.WriteFile(filepath.Join(baseEnv["GOCACHE"], "warm-entry"), []byte("compiled"), 0o644); err != nil {
				return nil, "", fmt.Errorf("write gocache: %w", err)
			}
			if err := os.WriteFile(filepath.Join(baseEnv["GOTMPDIR"], "per-run-tmp"), []byte("tmp"), 0o644); err != nil {
				return nil, "", fmt.Errorf("write gotmp: %w", err)
			}
			return []TestEvent{{Package: pkg, Action: goTestActionPass}}, "hit", nil
		}

		if _, err := RunCached(mod, 1, nil, "", "30s", RunOptions{Cache: true, runCachedGroupFn: stub}); err != nil {
			t.Fatalf("RunCached #1: %v", err)
		}
		if len(seenGoCache) != 1 || !strings.HasPrefix(seenGoCache[0], filepath.Join(tier1, shardSlotsDirName, "slot-0")) {
			t.Fatalf("run #1 GOCACHE = %v, want under %s/go-shards-slots/slot-0", seenGoCache, tier1)
		}
		if entries, err := os.ReadDir(seenGoTmp[0]); err != nil || len(entries) != 0 {
			t.Fatalf("expected GOTMPDIR %q to be cleaned after run #1, entries=%v err=%v", seenGoTmp[0], entries, err)
		}
		if _, err := os.Stat(filepath.Join(seenGoCache[0], "warm-entry")); err != nil {
			t.Fatalf("expected warm gocache entry to persist after run #1: %v", err)
		}

		// Second consecutive RunCached reuses the exact same slot-0 and warm GOCACHE.
		if _, err := RunCached(mod, 1, nil, "", "30s", RunOptions{Cache: true, runCachedGroupFn: stub}); err != nil {
			t.Fatalf("RunCached #2: %v", err)
		}
		if len(seenGoCache) != 2 || seenGoCache[1] != seenGoCache[0] {
			t.Fatalf("expected run #2 to reuse slot-0 GOCACHE %q, got %q", seenGoCache[0], seenGoCache[1])
		}
		if seenDurable[0] != tier1 || seenDurable[1] != tier1 {
			t.Fatalf("expected durable root to be Tier-1 %q, got %v", tier1, seenDurable)
		}
		if entries, err := os.ReadDir(durable); err != nil || len(entries) != 0 {
			t.Fatalf("workspace btrfs YOLO_DURABLE_DIR unexpectedly touched: entries=%v err=%v", entries, err)
		}
	})

	t.Run("RunCached spills to Tier-2 TILLR_SCRATCH_DIR when Tier-1 headroom is tight", func(t *testing.T) {
		tier1 := t.TempDir()
		tier2 := t.TempDir()
		durable := t.TempDir()
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", tier2)
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("GOCACHE", "")
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976")
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		var seenDurable, seenBinCache string
		stub := func(pkg, cwd string, names []string, index int, scratchKey, dur, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			seenDurable = dur
			seenBinCache = opts.binCacheDir
			return []TestEvent{{Package: pkg, Action: goTestActionPass}}, "hit", nil
		}

		if _, err := RunCached(mod, 1, nil, "", "30s", RunOptions{Cache: true, runCachedGroupFn: stub}); err != nil {
			t.Fatalf("RunCached spillover: %v", err)
		}
		if seenDurable != tier2 {
			t.Fatalf("expected spilled durable root %q, got %q", tier2, seenDurable)
		}
		if !strings.HasPrefix(seenBinCache, tier2+string(filepath.Separator)) {
			t.Fatalf("expected spilled binCacheDir under %q, got %q", tier2, seenBinCache)
		}
		if entries, err := os.ReadDir(tier1); err != nil || len(entries) != 0 {
			t.Fatalf("Tier-1 dir unexpectedly touched on spillover: entries=%v err=%v", entries, err)
		}
		if entries, err := os.ReadDir(durable); err != nil || len(entries) != 0 {
			t.Fatalf("workspace btrfs YOLO_DURABLE_DIR unexpectedly touched on spillover: entries=%v err=%v", entries, err)
		}
	})
}
