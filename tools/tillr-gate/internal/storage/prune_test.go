package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAged(t *testing.T, root, rel string, age time.Duration, now time.Time) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-age)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestPruneGateCacheRemovesStaleKeepsProtected(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := 30 * 24 * time.Hour
	staleRes := writeAged(t, root, "results/enabled/a.json", old, now)
	staleEv := writeAged(t, root, "evidence/b.json", old, now)
	staleTV := writeAged(t, root, "test-verdicts/c.pass.json", old, now)
	staleWarm := writeAged(t, root, "go-build-warm-v1", old, now)
	liveRes := writeAged(t, root, "results/enabled/live.json", time.Hour, now)
	liveTV := writeAged(t, root, "test-verdicts/live.pass.json", time.Minute, now)
	var kept []string
	for _, rel := range []string{
		"results/locks/k.lock", "evidence/by-commit/deadbeef.lock",
		"heavy.running", "heavy.cleanup-pending",
		"heavy.json", "green-abc.json", "test-verdicts/k.forget.json",
	} {
		kept = append(kept, writeAged(t, root, rel, old, now))
	}
	n, err := PruneGateCache(root, PruneOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("removed %d, want 4", n)
	}
	for _, p := range []string{staleRes, staleEv, staleTV, staleWarm} {
		if exists(p) {
			t.Errorf("stale %s survived", p)
		}
	}
	for _, p := range append(kept, liveRes, liveTV) {
		if !exists(p) {
			t.Errorf("%s was pruned", p)
		}
	}
}

func TestPruneGateCacheEntryCapDropsOldestOnly(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	var paths []string
	for i := 0; i < 6; i++ {
		paths = append(paths, writeAged(t, root, "evidence/"+string(rune('a'+i))+".json", time.Duration(i+1)*time.Minute, now))
	}
	lock := writeAged(t, root, "results/locks/x", 24*time.Hour, now)
	evLock := writeAged(t, root, "evidence/by-commit/deadbeef.lock", 24*time.Hour, now)
	if _, err := PruneGateCache(root, PruneOptions{Now: now, MaxEntries: 4}); err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		if want := i < 4; exists(p) != want {
			t.Errorf("entry %d exists=%v want %v", i, exists(p), want)
		}
	}
	if !exists(lock) {
		t.Error("lock pruned")
	}
	if !exists(evLock) {
		t.Error("evidence lock pruned")
	}
}

func TestMaybePruneGateCacheIsRateLimited(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := writeAged(t, root, "evidence/old.json", 30*24*time.Hour, now)
	if n, err := MaybePruneGateCache(root); err != nil || n != 1 || exists(old) {
		t.Fatalf("first prune n=%d err=%v", n, err)
	}
	again := writeAged(t, root, "evidence/old2.json", 30*24*time.Hour, now)
	if n, _ := MaybePruneGateCache(root); n != 0 || !exists(again) {
		t.Fatalf("second prune within interval ran (n=%d)", n)
	}
	if n, err := MaybePruneGateCache(filepath.Join(root, "missing")); n != 0 || err != nil {
		t.Fatalf("missing root: n=%d err=%v", n, err)
	}
}

func TestPruneGateCacheKeepsPendingContradictions(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := 30 * 24 * time.Hour
	pending := writeAged(t, root, "test-verdicts/abc.contradiction.json", old, now)
	staleVerdict := writeAged(t, root, "test-verdicts/abc.pass.json", old, now)
	if _, err := PruneGateCache(root, PruneOptions{Now: now, MaxEntries: 1}); err != nil {
		t.Fatal(err)
	}
	if !exists(pending) {
		t.Error("pending contradiction record pruned before tillr-drain read it")
	}
	if exists(staleVerdict) {
		t.Error("stale verdict beside a contradiction survived")
	}
}
