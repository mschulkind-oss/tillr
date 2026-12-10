package shards

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
	"github.com/mschulkind-oss/tillr/testbin"
)

func TestRunCachedSharesAndCleansBinCacheDir(t *testing.T) {
	root := requireTempDir(t)
	mod := filepath.Join(root, "mod")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/bincache\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"p1", "p2"} {
		pkgDir := filepath.Join(mod, pkg)
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := fmt.Sprintf("package %s\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", pkg)
		if err := os.WriteFile(filepath.Join(pkgDir, "a_test.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	durable := filepath.Join(root, "durable")
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	seen := make([]string, 0, 2)
	stub := func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
		if opts.binCacheDir == "" {
			return nil, "", fmt.Errorf("expected non-empty opts.binCacheDir for %s", pkg)
		}
		info, err := os.Stat(opts.binCacheDir)
		if err != nil {
			return nil, "", fmt.Errorf("stat opts.binCacheDir %s: %w", opts.binCacheDir, err)
		}
		if !info.IsDir() {
			return nil, "", fmt.Errorf("opts.binCacheDir %s is not a directory", opts.binCacheDir)
		}
		if err := os.WriteFile(filepath.Join(opts.binCacheDir, "marker-"+filepath.Base(pkg)), []byte("ok"), 0o644); err != nil {
			return nil, "", fmt.Errorf("write marker in opts.binCacheDir: %w", err)
		}
		mu.Lock()
		seen = append(seen, opts.binCacheDir)
		mu.Unlock()
		return []TestEvent{{Package: pkg, Action: goTestActionPass}}, "hit", nil
	}

	if _, err := RunCached(mod, 1, nil, filepath.Join(root, "scratch"), "60s", RunOptions{
		DurableDir:       durable,
		runCachedGroupFn: stub,
	}); err != nil {
		t.Fatalf("RunCached failed: %v", err)
	}

	if len(seen) != 2 {
		t.Fatalf("expected 2 jobs, got %d", len(seen))
	}
	if seen[0] != seen[1] {
		t.Fatalf("expected shared binCacheDir across jobs, got %q and %q", seen[0], seen[1])
	}
	if !strings.HasPrefix(seen[0], durable+string(filepath.Separator)) || filepath.Base(seen[0]) != "go-bin-cache" {
		t.Fatalf("unexpected binCacheDir path %q under durable %q", seen[0], durable)
	}
	if entries, err := os.ReadDir(seen[0]); err != nil || len(entries) != 0 {
		t.Fatalf("expected binCacheDir %q contents to be cleaned up after RunCached, entries=%v err=%v", seen[0], entries, err)
	}
}

func TestRunCachedGroupWithLandlockBinCacheEnvAndPolicy(t *testing.T) {
	runCase := func(t *testing.T, binCacheDir string, baseEnv map[string]string, withLandlock bool) (envSet bool, envVal string, pol landlock.Policy, hasPol bool) {
		t.Helper()
		root := requireTempDir(t)
		fakeBin := filepath.Join(root, "bin")
		if err := os.MkdirAll(fakeBin, 0o755); err != nil {
			t.Fatal(err)
		}
		envOut := filepath.Join(root, "env-out.txt")
		polOut := filepath.Join(root, "pol-out.json")
		fakeExe := filepath.Join(root, "tillr-gate")
		if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\nif [ \"$1\" = \"shards\" ] && [ \"$2\" = \"--shard-guard\" ]; then shift 4; exec \"$@\"; fi\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		fakeGo := filepath.Join(fakeBin, "go")
		script := fmt.Sprintf(`#!/bin/sh
if [ "${%s+x}" = "x" ]; then
  printf 'SET:%%s\n' "${%s}" > %q
else
  printf 'UNSET\n' > %q
fi
if [ -n "${%s:-}" ] && [ -f "${%s}" ]; then
  cp "${%s}" %q
fi
printf '{"Time":"2026-01-01T00:00:00Z","Action":"pass","Package":"example.com/p1","Test":"TestOne"}\n'
printf '{"Time":"2026-01-01T00:00:00Z","Action":"pass","Package":"example.com/p1"}\n'
`, testbin.CacheDirEnv, testbin.CacheDirEnv, envOut, envOut, landlock.PolicyEnv, landlock.PolicyEnv, landlock.PolicyEnv, polOut)
		if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		durable := filepath.Join(root, "durable")
		if err := os.MkdirAll(durable, 0o755); err != nil {
			t.Fatal(err)
		}
		cwd := filepath.Join(root, "repo")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}

		mergedBase := map[string]string{
			"PATH": fakeBin + ":" + os.Getenv("PATH"),
		}
		for k, v := range baseEnv {
			mergedBase[k] = v
		}

		var llOpts *landlock.PolicyOptions
		if withLandlock {
			llOpts = &landlock.PolicyOptions{
				RepoRoot: cwd,
			}
		}
		opts := RunOptions{
			DurableDir:  durable,
			ExePath:     fakeExe,
			binCacheDir: binCacheDir,
		}
		_, _, err := runCachedGroupWithLandlock(
			"example.com/p1",
			cwd,
			[]string{"TestOne"},
			0,
			"bin-cache-test",
			durable,
			"60s",
			mergedBase,
			nil,
			false,
			"",
			"^TestOne$",
			opts,
			nil,
			llOpts,
			"",
		)
		if err != nil {
			t.Fatalf("runCachedGroupWithLandlock failed: %v", err)
		}

		rawEnv, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatalf("read env output: %v", err)
		}
		line := strings.TrimSpace(string(rawEnv))
		if v, ok := strings.CutPrefix(line, "SET:"); ok {
			envSet = true
			envVal = v
		}

		if _, err := os.Stat(polOut); err == nil {
			p, perr := landlock.ReadPolicy(polOut)
			if perr != nil {
				t.Fatalf("ReadPolicy: %v", perr)
			}
			pol = p
			hasPol = true
		}
		return envSet, envVal, pol, hasPol
	}

	t.Run("sets env and landlock RW path", func(t *testing.T) {
		binCacheDir := filepath.Join(requireTempDir(t), "shared-bin-cache")
		if err := os.MkdirAll(binCacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		envSet, envVal, pol, hasPol := runCase(t, binCacheDir, nil, true)
		if !envSet || envVal != binCacheDir {
			t.Fatalf("expected %s=%q, got set=%v val=%q", testbin.CacheDirEnv, binCacheDir, envSet, envVal)
		}
		if !hasPol {
			t.Fatal("expected landlock policy to be written")
		}
		resolvedBinCache := binCacheDir
		if r, err := filepath.EvalSymlinks(binCacheDir); err == nil {
			resolvedBinCache = r
		}
		if !slices.Contains(pol.ReadWrite, binCacheDir) && !slices.Contains(pol.ReadWrite, resolvedBinCache) {
			t.Fatalf("expected landlock policy ReadWrite to include %q, got %v", binCacheDir, pol.ReadWrite)
		}
	})

	t.Run("unsets inherited env when binCacheDir empty", func(t *testing.T) {
		envSet, envVal, _, _ := runCase(t, "", map[string]string{
			testbin.CacheDirEnv: "/stale/bin-cache",
		}, false)
		if envSet {
			t.Fatalf("expected %s to be unset when binCacheDir is empty, got %q", testbin.CacheDirEnv, envVal)
		}
	})
}
