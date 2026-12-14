package dirgc

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSizedFile(t *testing.T, path string, size int, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatalf("chtimes %s: %v", path, err)
		}
	}
}

func makeSizedDir(t *testing.T, dir string, fileName string, size int, modTime time.Time) {
	t.Helper()
	writeSizedFile(t, filepath.Join(dir, fileName), size, modTime)
	if !modTime.IsZero() {
		if err := os.Chtimes(dir, modTime, modTime); err != nil {
			t.Fatalf("chtimes dir %s: %v", dir, err)
		}
	}
}

func TestDefaultCacheDirBudgets(t *testing.T) {
	cacheHome := filepath.Join(t.TempDir(), "cache-home")
	budgets := DefaultCacheDirBudgets(cacheHome)
	if len(budgets) != 2 {
		t.Fatalf("expected 2 default cache budgets, got %d", len(budgets))
	}
	if budgets[0].Name != "tillr-bin" || budgets[0].Dir != filepath.Join(cacheHome, "tillr", "bin") {
		t.Fatalf("unexpected bin budget: %+v", budgets[0])
	}
	if budgets[0].MaxAge != DefaultBinCacheMaxAge || budgets[0].MaxBytes != DefaultBinCacheMaxBytes {
		t.Fatalf("unexpected bin budget limits: %+v", budgets[0])
	}
	if budgets[1].Name != "tillr-repo-gate" || budgets[1].Dir != filepath.Join(cacheHome, "tillr", "repo-gate") {
		t.Fatalf("unexpected repo-gate budget: %+v", budgets[1])
	}
	if budgets[1].MaxAge != DefaultRepoGateCacheMaxAge || budgets[1].MaxBytes != DefaultRepoGateCacheMaxBytes {
		t.Fatalf("unexpected repo-gate budget limits: %+v", budgets[1])
	}
}

func TestSweepCacheDirsEnforcesAgeAndByteCapAndProtectsPinnedAndLive(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cacheHome := t.TempDir()
	binDir := filepath.Join(cacheHome, "tillr", "bin")
	repoGateDir := filepath.Join(cacheHome, "tillr", "repo-gate")

	// Pinned active binary (even though old) + current-* symlink + .tree file.
	activeBin := filepath.Join(binDir, "tillr-drain-active1234")
	writeSizedFile(t, activeBin, 500, now.Add(-30*24*time.Hour))
	if err := os.Symlink(activeBin, filepath.Join(binDir, "current-tillr-drain-0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	writeSizedFile(t, filepath.Join(binDir, "current-tillr-drain-0123456789abcdef.tree"), 64, now.Add(-30*24*time.Hour))

	// Live-process binary (old, unpinned, but protected by HasLiveProcess).
	liveBin := filepath.Join(binDir, "tillr-view-live9999")
	writeSizedFile(t, liveBin, 400, now.Add(-20*24*time.Hour))

	// Expired binary -> pruned by age.
	expiredBin := filepath.Join(binDir, "tillr-drain-old0001")
	writeSizedFile(t, expiredBin, 300, now.Add(-10*24*time.Hour))

	// Recent binaries exceeding byte cap (cap = 500 -> oldest recent pruned).
	recentBinOld := filepath.Join(binDir, "tillr-drain-recent1")
	writeSizedFile(t, recentBinOld, 350, now.Add(-2*time.Hour))
	recentBinNew := filepath.Join(binDir, "tillr-drain-recent2")
	writeSizedFile(t, recentBinNew, 350, now.Add(-1*time.Hour))

	// repo-gate cache entries: one expired, one recent kept.
	expiredRG := filepath.Join(repoGateDir, "repo-gate-oldhash")
	writeSizedFile(t, expiredRG, 600, now.Add(-9*24*time.Hour))
	recentRG := filepath.Join(repoGateDir, "vantage-check-new.json")
	writeSizedFile(t, recentRG, 200, now.Add(-30*time.Minute))

	budgets := []CacheDirBudget{
		{Name: "tillr-bin", Dir: binDir, MaxAge: 7 * 24 * time.Hour, MaxBytes: 500},
		{Name: "tillr-repo-gate", Dir: repoGateDir, MaxAge: 7 * 24 * time.Hour, MaxBytes: 500},
	}

	// Dry-run first: nothing removed.
	dryRep, err := SweepCacheDirs(ctx, CacheSweepOptions{
		Dirs:           budgets,
		DryRun:         true,
		Now:            now,
		HasLiveProcess: func(p string) bool { return p == liveBin },
	})
	if err != nil {
		t.Fatalf("SweepCacheDirs dry-run: %v", err)
	}
	if len(dryRep.Pruned) != 3 {
		t.Fatalf("dry-run pruned = %d, want 3: %+v", len(dryRep.Pruned), dryRep.Pruned)
	}
	if !dirExists(expiredBin) || !dirExists(recentBinOld) || !dirExists(expiredRG) {
		t.Fatalf("dry-run should not remove any cache entries")
	}

	// Real sweep.
	rep, err := SweepCacheDirs(ctx, CacheSweepOptions{
		Dirs:           budgets,
		Now:            now,
		HasLiveProcess: func(p string) bool { return p == liveBin },
	})
	if err != nil {
		t.Fatalf("SweepCacheDirs: %v", err)
	}
	if len(rep.Pruned) != 3 {
		t.Fatalf("pruned = %d, want 3: %+v", len(rep.Pruned), rep.Pruned)
	}
	if rep.FreedBytes != 300+350+600 {
		t.Fatalf("freed_bytes = %d, want %d", rep.FreedBytes, 300+350+600)
	}

	// Verify pruned files are gone.
	for _, gone := range []string{expiredBin, recentBinOld, expiredRG} {
		if dirExists(gone) {
			t.Errorf("expected %s to be pruned", gone)
		}
	}
	// Verify protected and recent within-budget files remain.
	for _, kept := range []string{
		activeBin,
		filepath.Join(binDir, "current-tillr-drain-0123456789abcdef"),
		filepath.Join(binDir, "current-tillr-drain-0123456789abcdef.tree"),
		liveBin,
		recentBinNew,
		recentRG,
	} {
		if !dirExists(kept) {
			t.Errorf("expected %s to be preserved", kept)
		}
	}

	// Verify reasons.
	reasons := map[string]string{}
	for _, e := range rep.Pruned {
		reasons[filepath.Base(e.Path)] = e.Reason
	}
	if reasons["tillr-drain-old0001"] != "expired-age" {
		t.Errorf("expiredBin reason = %q, want expired-age", reasons["tillr-drain-old0001"])
	}
	if reasons["tillr-drain-recent1"] != "exceeds-byte-cap" {
		t.Errorf("recentBinOld reason = %q, want exceeds-byte-cap", reasons["tillr-drain-recent1"])
	}
	if reasons["repo-gate-oldhash"] != "expired-age" {
		t.Errorf("expiredRG reason = %q, want expired-age", reasons["repo-gate-oldhash"])
	}
}

func TestSweepStaleShardDirsEnforcesAgeAndByteCapAndProtectsWarmPool(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	scanRoot := t.TempDir()

	// Persistent warm slot pool must never be matched or pruned.
	warmPool := filepath.Join(scanRoot, "go-shards-slots")
	makeSizedDir(t, warmPool, "slot-0.dat", 1000, now.Add(-10*24*time.Hour))

	// Unrelated directory must never be touched.
	unrelated := filepath.Join(scanRoot, "other-data")
	makeSizedDir(t, unrelated, "keep.dat", 1000, now.Add(-10*24*time.Hour))

	// Expired sibling-cache and go-shards directories -> pruned by age.
	oldSibling := filepath.Join(scanRoot, "sibling-cache-abc123")
	makeSizedDir(t, oldSibling, "payload.bin", 400, now.Add(-48*time.Hour))
	oldShards := filepath.Join(scanRoot, "go-shards-xyz789")
	makeSizedDir(t, oldShards, "payload.bin", 500, now.Add(-30*time.Hour))
	oldBinCache := filepath.Join(scanRoot, ".go-bin-cache-111")
	makeSizedDir(t, oldBinCache, "payload.bin", 250, now.Add(-26*time.Hour))

	// Live process directory -> preserved even though old.
	liveShard := filepath.Join(scanRoot, "go-shards-live")
	makeSizedDir(t, liveShard, "payload.bin", 800, now.Add(-72*time.Hour))

	// Recent shard dirs exceeding byte cap (cap = 600 -> oldest recent pruned).
	recentShard1 := filepath.Join(scanRoot, "sibling-cache-recent1")
	makeSizedDir(t, recentShard1, "payload.bin", 400, now.Add(-2*time.Hour))
	recentShard2 := filepath.Join(scanRoot, "go-shards-recent2")
	makeSizedDir(t, recentShard2, "payload.bin", 400, now.Add(-1*time.Hour))

	rep, err := SweepStaleShardDirs(ctx, ShardSweepOptions{
		Roots:          []string{scanRoot},
		MaxAge:         24 * time.Hour,
		MaxBytes:       600,
		Now:            now,
		HasLiveProcess: func(p string) bool { return p == liveShard },
	})
	if err != nil {
		t.Fatalf("SweepStaleShardDirs: %v", err)
	}
	if len(rep.Pruned) != 4 {
		t.Fatalf("pruned = %d, want 4: %+v", len(rep.Pruned), rep.Pruned)
	}
	if rep.FreedBytes != 400+500+250+400 {
		t.Fatalf("freed_bytes = %d, want %d", rep.FreedBytes, 400+500+250+400)
	}
	if rep.KeptCount != 1 || rep.KeptBytes != 400 {
		t.Fatalf("kept = (%d, %d bytes), want (1, 400 bytes)", rep.KeptCount, rep.KeptBytes)
	}

	for _, gone := range []string{oldSibling, oldShards, oldBinCache, recentShard1} {
		if dirExists(gone) {
			t.Errorf("expected %s to be pruned", gone)
		}
	}
	for _, kept := range []string{warmPool, unrelated, liveShard, recentShard2} {
		if !dirExists(kept) {
			t.Errorf("expected %s to be preserved", kept)
		}
	}
}

func TestIsStaleShardDirName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"sibling-cache", true},
		{"sibling-cache-1234", true},
		{"go-shards", true},
		{"go-shards-abc", true},
		{".go-shards-bin-1", true},
		{".go-bin-cache-2", true},
		{".go-link-cache-3", true},
		{"go-shards-slots", false},
		{"lane-1", false},
		{"run-abc", false},
	}
	for _, tc := range cases {
		if got := IsStaleShardDirName(tc.name); got != tc.want {
			t.Errorf("IsStaleShardDirName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRunEnforcesLoopByteCapAndSweepsCacheAndShardDirs(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Create 3 recent terminal loop run dirs (500 bytes each); with MaxLoopBytes=700
	// only the newest 1 (500 bytes) should remain.
	loopDir := filepath.Join(root, ".tillr", "loop")
	runOld := filepath.Join(loopDir, "run-size-1")
	runMid := filepath.Join(loopDir, "run-size-2")
	runNew := filepath.Join(loopDir, "run-size-3")
	makeSizedDir(t, runOld, "log.txt", 500, now.Add(-3*time.Hour))
	makeSizedDir(t, runMid, "log.txt", 500, now.Add(-2*time.Hour))
	makeSizedDir(t, runNew, "log.txt", 500, now.Add(-1*time.Hour))

	// Create stale shard dir under <root>/.tillr/tmp and an extra shard root.
	repoTmpShard := filepath.Join(root, ".tillr", "tmp", "go-shards-stale1")
	makeSizedDir(t, repoTmpShard, "out.bin", 300, now.Add(-48*time.Hour))
	extraShardRoot := t.TempDir()
	extraSibling := filepath.Join(extraShardRoot, "sibling-cache-stale2")
	makeSizedDir(t, extraSibling, "out.bin", 350, now.Add(-48*time.Hour))

	// Create a cache home with expired bin and repo-gate entries.
	cacheHome := t.TempDir()
	oldBin := filepath.Join(cacheHome, "tillr", "bin", "tillr-drain-expired")
	writeSizedFile(t, oldBin, 200, now.Add(-10*24*time.Hour))
	oldRG := filepath.Join(cacheHome, "tillr", "repo-gate", "repo-gate-expired")
	writeSizedFile(t, oldRG, 250, now.Add(-10*24*time.Hour))

	rep, err := Run(ctx, noPendingCheckouts, Options{
		Root:            root,
		Store:           storePath,
		RetainAge:       7 * 24 * time.Hour,
		RetainAgeSet:    true,
		MaxLoopRuns:     10,
		MaxLoopRunsSet:  true,
		MaxLoopBytes:    700,
		MaxLoopBytesSet: true,
		CacheHome:       cacheHome,
		ShardScanRoots:  []string{extraShardRoot},
		Now:             now,
		GitEnv:          env,
	})
	if err != nil {
		t.Fatalf("dirgc.Run: %v", err)
	}

	if len(rep.PrunedLoopRuns) != 2 {
		t.Fatalf("pruned loop runs = %d, want 2: %+v", len(rep.PrunedLoopRuns), rep.PrunedLoopRuns)
	}
	for _, e := range rep.PrunedLoopRuns {
		if e.Reason != "exceeds-byte-cap" {
			t.Errorf("loop run %s reason = %q, want exceeds-byte-cap", e.Name, e.Reason)
		}
	}
	if rep.KeptLoopRuns != 1 || rep.KeptLoopBytes != 500 {
		t.Fatalf("kept loop = (%d, %d bytes), want (1, 500)", rep.KeptLoopRuns, rep.KeptLoopBytes)
	}
	if dirExists(runOld) || dirExists(runMid) || !dirExists(runNew) {
		t.Fatalf("expected run-size-1 and run-size-2 pruned and run-size-3 kept")
	}

	if len(rep.PrunedCache) != 2 {
		t.Fatalf("pruned cache = %d, want 2: %+v", len(rep.PrunedCache), rep.PrunedCache)
	}
	if dirExists(oldBin) || dirExists(oldRG) {
		t.Fatalf("expected expired cache entries to be pruned")
	}

	if len(rep.PrunedShards) != 2 {
		t.Fatalf("pruned shards = %d, want 2: %+v", len(rep.PrunedShards), rep.PrunedShards)
	}
	if dirExists(repoTmpShard) || dirExists(extraSibling) {
		t.Fatalf("expected stale shard dirs to be pruned")
	}

	// Verify MaxItemsPerPass bounds cache & shard pruning too.
	writeSizedFile(t, filepath.Join(cacheHome, "tillr", "bin", "old-a"), 100, now.Add(-10*24*time.Hour))
	writeSizedFile(t, filepath.Join(cacheHome, "tillr", "bin", "old-b"), 100, now.Add(-10*24*time.Hour))
	boundedRep, err := Run(ctx, noPendingCheckouts, Options{
		Root:            root,
		Store:           storePath,
		CacheHome:       cacheHome,
		MaxItemsPerPass: 1,
		Now:             now,
		GitEnv:          env,
	})
	if err != nil {
		t.Fatalf("bounded dirgc.Run: %v", err)
	}
	if len(boundedRep.PrunedCache) != 1 || boundedRep.DeferredCount < 1 {
		t.Fatalf("expected 1 pruned cache entry and >=1 deferred, got pruned=%d deferred=%d",
			len(boundedRep.PrunedCache), boundedRep.DeferredCount)
	}
}

func TestDefaultShardScanRootsIncludesEnvDirs(t *testing.T) {
	root := t.TempDir()
	durable := filepath.Join(t.TempDir(), "durable")
	ephemeral := filepath.Join(t.TempDir(), "ephemeral")
	t.Setenv("YOLO_DURABLE_DIR", durable)
	t.Setenv("TILLR_EPHEMERAL_DIR", ephemeral)

	roots := DefaultShardScanRoots(root)
	joined := strings.Join(roots, "\n")
	for _, want := range []string{filepath.Join(root, ".tillr", "tmp"), durable, ephemeral} {
		if !strings.Contains(joined, want) {
			t.Errorf("DefaultShardScanRoots missing %s in %v", want, roots)
		}
	}
}
