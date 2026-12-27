package worktreebudget

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeCacheTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeBudgetCacheHitsAndInvalidation(t *testing.T) {
	laneRoot := t.TempDir()
	writeCacheTestFile(t, filepath.Join(laneRoot, "item-a", "worktree", "a.txt"), strings.Repeat("a", 128))
	writeCacheTestFile(t, filepath.Join(laneRoot, "item-a", "scratch", "run-1", "s.txt"), strings.Repeat("s", 64))
	writeCacheTestFile(t, filepath.Join(laneRoot, "item-b", "worktree", "b.txt"), strings.Repeat("b", 256))

	cache := NewCache(30 * time.Second)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// 1. Cold miss walks once.
	snap1, err := cache.MeasureAt(t0, laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureAt cold: %v", err)
	}
	if got := cache.Walks(); got != 1 {
		t.Fatalf("Walks after cold miss = %d, want 1", got)
	}
	if snap1.OnDisk != 2 || snap1.InUse != 1 || snap1.Idle != 1 {
		t.Fatalf("cold counts = onDisk:%d inUse:%d idle:%d, want 2/1/1", snap1.OnDisk, snap1.InUse, snap1.Idle)
	}
	if snap1.TotalBytes != 128+64+256 {
		t.Fatalf("cold TotalBytes = %d, want %d", snap1.TotalBytes, 128+64+256)
	}

	// Mutate caller's returned snapshot to verify cache isolation.
	snap1.TotalBytes = 0
	delete(snap1.Items, "item-a")

	// 2. Warm hit within TTL re-projects a different inUse map without walking.
	snap2, err := cache.MeasureAt(t0.Add(5*time.Second), laneRoot, map[string]bool{"item-a": true, "item-b": true})
	if err != nil {
		t.Fatalf("MeasureAt hit: %v", err)
	}
	if got := cache.Walks(); got != 1 {
		t.Fatalf("Walks after warm hit = %d, want 1", got)
	}
	if snap2.OnDisk != 2 || snap2.InUse != 2 || snap2.Idle != 0 {
		t.Fatalf("hit counts = onDisk:%d inUse:%d idle:%d, want 2/2/0", snap2.OnDisk, snap2.InUse, snap2.Idle)
	}
	if snap2.TotalBytes != 128+64+256 {
		t.Fatalf("hit TotalBytes = %d, want %d", snap2.TotalBytes, 128+64+256)
	}
	for _, wt := range snap2.LargestWorktrees {
		if !wt.InUse {
			t.Fatalf("expected LargestWorktrees entry %+v to reflect updated InUse=true", wt)
		}
	}

	// 3. Adding a new worktree directory invalidates the shallow fingerprint immediately.
	writeCacheTestFile(t, filepath.Join(laneRoot, "item-c", "worktree", "c.txt"), strings.Repeat("c", 512))
	snap3, err := cache.MeasureAt(t0.Add(6*time.Second), laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureAt after dir add: %v", err)
	}
	if got := cache.Walks(); got != 2 {
		t.Fatalf("Walks after directory change = %d, want 2", got)
	}
	if snap3.OnDisk != 3 || snap3.TotalBytes != 128+64+256+512 {
		t.Fatalf("after add = onDisk:%d total:%d, want 3/%d", snap3.OnDisk, snap3.TotalBytes, 128+64+256+512)
	}

	// 4. Explicit Invalidate (e.g. after reclaim) forces a fresh walk.
	cache.Invalidate(laneRoot)
	if _, err := cache.MeasureAt(t0.Add(7*time.Second), laneRoot, map[string]bool{"item-a": true}); err != nil {
		t.Fatalf("MeasureAt after invalidate: %v", err)
	}
	if got := cache.Walks(); got != 3 {
		t.Fatalf("Walks after Invalidate = %d, want 3", got)
	}

	// 5. TTL expiry forces a fresh walk even with unchanged directories.
	if _, err := cache.MeasureAt(t0.Add(7*time.Second+30*time.Second), laneRoot, map[string]bool{"item-a": true}); err != nil {
		t.Fatalf("MeasureAt after TTL: %v", err)
	}
	if got := cache.Walks(); got != 4 {
		t.Fatalf("Walks after TTL expiry = %d, want 4", got)
	}

	// 6. Removing a worktree invalidates immediately without waiting for TTL.
	if err := os.RemoveAll(filepath.Join(laneRoot, "item-c")); err != nil {
		t.Fatal(err)
	}
	snap6, err := cache.MeasureAt(t0.Add(38*time.Second), laneRoot, map[string]bool{"item-a": true})
	if err != nil {
		t.Fatalf("MeasureAt after remove: %v", err)
	}
	if got := cache.Walks(); got != 5 {
		t.Fatalf("Walks after remove = %d, want 5", got)
	}
	if snap6.OnDisk != 2 || snap6.TotalBytes != 128+64+256 {
		t.Fatalf("after remove = onDisk:%d total:%d, want 2/%d", snap6.OnDisk, snap6.TotalBytes, 128+64+256)
	}
}

func setupBenchmarkLaneRoot(b *testing.B, worktrees, filesPerWorktree int) string {
	b.Helper()
	laneRoot := b.TempDir()
	payload := strings.Repeat("x", 64)
	for i := range worktrees {
		wt := filepath.Join(laneRoot, fmt.Sprintf("item-%02d", i), "worktree", "pkg")
		if err := os.MkdirAll(wt, 0o755); err != nil {
			b.Fatal(err)
		}
		for j := range filesPerWorktree {
			p := filepath.Join(wt, fmt.Sprintf("file-%03d.go", j))
			if err := os.WriteFile(p, []byte(payload), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	return laneRoot
}

func BenchmarkMeasureLaneRootUncached(b *testing.B) {
	laneRoot := setupBenchmarkLaneRoot(b, 8, 150)
	inUse := map[string]bool{"item-00": true, "item-01": true}
	b.ResetTimer()
	for b.Loop() {
		if _, err := MeasureLaneRoot(laneRoot, inUse); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMeasureLaneRootCached(b *testing.B) {
	laneRoot := setupBenchmarkLaneRoot(b, 8, 150)
	inUse := map[string]bool{"item-00": true, "item-01": true}
	cache := NewCache(30 * time.Second)
	now := time.Now()
	if _, err := cache.MeasureAt(now, laneRoot, inUse); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := cache.MeasureAt(now, laneRoot, inUse); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMeasureForCollectionKeepsFromWalkFinishWithoutRenewal(t *testing.T) {
	laneRoot := t.TempDir()
	scratch := filepath.Join(laneRoot, "item-a", "scratch", "run-1", "data")
	writeCacheTestFile(t, scratch, "initial bytes")
	cache := NewCache(DefaultCacheTTL)
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	finished := started.Add(time.Minute)
	now := started
	read := func(clock func() time.Time) (Snapshot, bool, func()) {
		t.Helper()
		snap, reused, keep, err := cache.measureForCollection(clock, "", laneRoot, []string{"item-a"}, nil, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		return snap, reused, keep
	}
	first, reused, keep := read(func() time.Time {
		at := now
		now = finished // The clock advances between the start and finish samples.
		return at
	})
	if reused || keep == nil || cache.Walks() != 1 {
		t.Fatalf("first overshoot: reused=%v keep=%v walks=%d", reused, keep != nil, cache.Walks())
	}
	keep()
	writeCacheTestFile(t, scratch, "more bytes now")
	now = finished.Add(KeptMeasurementTTL - time.Nanosecond)
	if snap, reused, _ := read(func() time.Time { return now }); !reused || cache.Walks() != 1 || snap.TotalBytes != first.TotalBytes {
		t.Fatalf("before expiry: reused=%v walks=%d bytes=%d, want reused single walk with %d bytes", reused, cache.Walks(), snap.TotalBytes, first.TotalBytes)
	}
	now = finished.Add(KeptMeasurementTTL)
	if snap, reused, _ := read(func() time.Time { return now }); reused || cache.Walks() != 2 || snap.TotalBytes <= first.TotalBytes {
		t.Fatalf("at expiry: reused=%v walks=%d bytes=%d, want fresh second walk with more than %d bytes", reused, cache.Walks(), snap.TotalBytes, first.TotalBytes)
	}
}
