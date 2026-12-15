package shards

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRunUncachedUnlinksPackageBinaries(t *testing.T) {
	root := requireTempDir(t)
	mod := filepath.Join(root, "mod")
	if err := os.MkdirAll(filepath.Join(mod, "p1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mod, "p2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/uncached\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "p1", "p1_test.go"), []byte("package p1\nimport \"testing\"\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "p2", "p2_test.go"), []byte("package p2\nimport \"testing\"\nfunc TestThree(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	scratch := filepath.Join(root, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}

	events, err := RunUncached(mod, 2, nil, scratch, "60s", RunOptions{})
	if err != nil {
		t.Fatalf("RunUncached failed: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("expected test events from RunUncached")
	}

	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "package-") && strings.HasSuffix(e.Name(), ".test") {
			t.Fatalf("expected uncached binary %s to be unlinked after completion", e.Name())
		}
	}
}

func TestRunCachedBoundsConcurrencyToMaxKOr4(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	root := requireTempDir(t)
	mod := filepath.Join(root, "mod")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/bounded\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		pkgDir := filepath.Join(mod, fmt.Sprintf("p%d", i))
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := fmt.Sprintf("package p%d\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", i)
		if err := os.WriteFile(filepath.Join(pkgDir, "a_test.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var cur atomic.Int64
	var maxSeen atomic.Int64
	arrived := make(chan struct{}, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	go func() {
		for i := 0; i < 4; i++ {
			<-arrived
		}
		releaseOnce.Do(func() { close(release) })
	}()
	stub := func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
		n := cur.Add(1)
		for {
			prev := maxSeen.Load()
			if n <= prev || maxSeen.CompareAndSwap(prev, n) {
				break
			}
		}
		arrived <- struct{}{}
		<-release
		cur.Add(-1)
		return []TestEvent{{Package: pkg, Action: goTestActionPass}}, "hit", nil
	}

	// count=2 -> bound is max(2, 4) = 4
	if _, err := RunCached(mod, 2, nil, filepath.Join(root, "s1"), "60s", RunOptions{
		DurableDir:       filepath.Join(root, "d1"),
		runCachedGroupFn: stub,
	}); err != nil {
		t.Fatalf("RunCached failed: %v", err)
	}
	if got := maxSeen.Load(); got > 4 {
		t.Fatalf("concurrent jobs exceeded max(k=2, 4): got %d", got)
	}
}

func TestLinkCacheMainDeduplicatesByBuildID(t *testing.T) {
	root := requireTempDir(t)
	cacheDir := filepath.Join(root, "link-cache")
	countFile := filepath.Join(root, "link-count")
	fakeLink := filepath.Join(root, "link")
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    out="$2"
    shift 2
    continue
  fi
  shift
done
printf 'linked-binary-payload\n' > "$out"
`, countFile)
	if err := os.WriteFile(fakeLink, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv(LinkCacheDirEnv, cacheDir)
	t.Setenv("TILLR_GATE_LINK_CACHE_COPY", "")

	out1 := filepath.Join(root, "b1", "pkg.test")
	out2 := filepath.Join(root, "b2", "pkg.test")
	if err := os.MkdirAll(filepath.Dir(out1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(out2), 0o755); err != nil {
		t.Fatal(err)
	}

	if code := LinkCacheMain([]string{fakeLink, "-o", out1, "-buildid=abc/123"}); code != 0 {
		t.Fatalf("first LinkCacheMain failed: %d", code)
	}
	if code := LinkCacheMain([]string{fakeLink, "-o", out2, "-buildid=abc/123"}); code != 0 {
		t.Fatalf("second LinkCacheMain failed: %d", code)
	}

	rawCount, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(rawCount), "\n"); lines != 1 {
		t.Fatalf("expected fake link to execute once, ran %d times", lines)
	}
	fi1, err := os.Stat(out1)
	if err != nil {
		t.Fatal(err)
	}
	fi2, err := os.Stat(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(fi1, fi2) {
		t.Fatalf("expected %s and %s to share the same hardlinked inode", out1, out2)
	}
}
