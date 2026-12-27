package testbin

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLazyOnceAndCleanupWithoutSharedCache(t *testing.T) {
	t.Setenv(CacheDirEnv, "")

	unused := New("unused-bin", t.TempDir(), ".")
	unused.buildFn = func(moduleDir, outPath, pkg string) error {
		t.Fatal("unused Binary must not invoke buildFn")
		return nil
	}
	unused.Cleanup()

	var builds atomic.Int32
	b := New("my-bin", t.TempDir(), ".")
	b.buildFn = func(moduleDir, outPath, pkg string) error {
		builds.Add(1)
		return os.WriteFile(outPath, []byte("#!/bin/sh\necho ok\n"), 0o755)
	}

	var wg sync.WaitGroup
	paths := make([]string, 8)
	for i := range paths {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			paths[idx] = b.Path(t)
		}(i)
	}
	wg.Wait()

	if got := builds.Load(); got != 1 {
		t.Fatalf("expected exactly 1 build call, got %d", got)
	}
	for i := 1; i < len(paths); i++ {
		if paths[i] != paths[0] {
			t.Fatalf("expected identical path across callers, got %q vs %q", paths[0], paths[i])
		}
	}
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatalf("expected built binary at %s: %v", paths[0], err)
	}

	b.Cleanup()
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("expected Cleanup to remove local temp binary %s, stat err=%v", paths[0], err)
	}
}

func TestSharedCacheSingleBuildAcrossConcurrentCallers(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "shared-bin-cache")
	modDir := t.TempDir()
	t.Setenv(CacheDirEnv, cacheDir)
	t.Setenv(EdgeInputsEnv, "edge-digest-1")

	var builds atomic.Int32
	const workers = 6
	resolved := make([]string, workers)
	instances := make([]*Binary, workers)
	for i := range workers {
		b := New("tool", modDir, ".")
		b.buildFn = func(dir, outPath, pkg string) error {
			builds.Add(1)
			return os.WriteFile(outPath, []byte("payload-1"), 0o755)
		}
		instances[i] = b
	}

	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resolved[idx] = instances[idx].Path(t)
		}(i)
	}
	wg.Wait()

	if got := builds.Load(); got != 1 {
		t.Fatalf("expected 1 shared build across %d callers, got %d", workers, got)
	}
	for i := 1; i < workers; i++ {
		if resolved[i] != resolved[0] {
			t.Fatalf("expected identical shared cache path, got %q vs %q", resolved[0], resolved[i])
		}
	}

	for _, b := range instances {
		b.Cleanup()
	}
	if _, err := os.Stat(resolved[0]); err != nil {
		t.Fatalf("shared cache binary must remain until outer cleanup: %v", err)
	}

	// Changing TILLR_GATE_EDGE_INPUTS must produce a distinct cache entry.
	t.Setenv(EdgeInputsEnv, "edge-digest-2")
	b2 := New("tool", modDir, ".")
	b2.buildFn = func(dir, outPath, pkg string) error {
		builds.Add(1)
		return os.WriteFile(outPath, []byte("payload-2"), 0o755)
	}
	p2 := b2.Path(t)
	if p2 == resolved[0] {
		t.Fatalf("expected distinct cache path for new %s, got same %q", EdgeInputsEnv, p2)
	}
	if got := builds.Load(); got != 2 {
		t.Fatalf("expected 2nd build for new edge digest, got %d", got)
	}

	// Changing target package must also produce a distinct cache entry.
	b3 := New("tool", modDir, "./cmd/other")
	b3.buildFn = func(dir, outPath, pkg string) error {
		builds.Add(1)
		return os.WriteFile(outPath, []byte("payload-3"), 0o755)
	}
	p3 := b3.Path(t)
	if p3 == p2 || p3 == resolved[0] {
		t.Fatalf("expected distinct cache path for different pkg, got %q", p3)
	}
	if got := builds.Load(); got != 3 {
		t.Fatalf("expected 3rd build for different pkg, got %d", got)
	}
}

func TestPureGoShardSkipsBuildAndEnvReadAndPreservesGoTestCache(t *testing.T) {
	tillrModDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "sample")
	cliDir := filepath.Join(modDir, "cmd", "samplecli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}

	goMod := fmt.Sprintf("module example.com/sample\n\ngo 1.26.0\n\nrequire github.com/mschulkind-oss/tillr v0.0.0\n\nreplace github.com/mschulkind-oss/tillr => %s\n", tillrModDir)
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliDir, "main.go"), []byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"hello-cli\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	suiteTest := `package sample_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

var cliBin = testbin.New("samplecli", ".", "./cmd/samplecli")

func TestMain(m *testing.M) {
	code := m.Run()
	cliBin.Cleanup()
	os.Exit(code)
}

func TestPureGo(t *testing.T) {}

func TestUsesCLI(t *testing.T) {
	out, err := exec.Command(cliBin.Path(t)).CombinedOutput()
	if err != nil {
		t.Fatalf("run cli: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "hello-cli") {
		t.Fatalf("unexpected cli output: %q", string(out))
	}
}
`
	if err := os.WriteFile(filepath.Join(modDir, "suite_test.go"), []byte(suiteTest), 0o644); err != nil {
		t.Fatal(err)
	}

	goCache := filepath.Join(tmp, "gocache")
	baseEnv := withEnvOverrides(os.Environ(), map[string]string{
		"GOCACHE": goCache,
	})

	runTest := func(runPat, binCacheDir string, extraArgs ...string) string {
		t.Helper()
		args := append([]string{"test", "-json"}, extraArgs...)
		args = append(args, "-run", runPat, ".")
		cmd := exec.Command("go", args...)
		cmd.Dir = modDir
		cmd.Env = append(append([]string(nil), baseEnv...), CacheDirEnv+"="+binCacheDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}

	// Pure-Go shard run 1 and run 2 with DIFFERENT TILLR_TEST_BIN_CACHE_DIR values:
	// zero `go build` invocations (bincache dirs are never created) and run 2 must still hit `(cached)`.
	binCache1 := filepath.Join(tmp, "bincache-1")
	binCache2 := filepath.Join(tmp, "bincache-2")
	outPure1 := runTest("^TestPureGo$", binCache1)
	if strings.Contains(outPure1, "(cached)") {
		t.Fatalf("expected cold miss on first pure-Go run, got:\n%s", outPure1)
	}
	outPure2 := runTest("^TestPureGo$", binCache2)
	if !strings.Contains(outPure2, "(cached)") {
		t.Fatalf("expected (cached) hit on pure-Go shard even when %s changed, got:\n%s", CacheDirEnv, outPure2)
	}
	if _, err := os.Stat(binCache1); !os.IsNotExist(err) {
		t.Fatalf("expected pure-Go shard not to touch %s, stat err=%v", binCache1, err)
	}
	if _, err := os.Stat(binCache2); !os.IsNotExist(err) {
		t.Fatalf("expected pure-Go shard not to touch %s, stat err=%v", binCache2, err)
	}

	// Two separate processes running TestUsesCLI with the same shared CacheDirEnv
	// must execute `go build -ldflags=-s -w` at most once.
	sharedBinCache := filepath.Join(tmp, "bincache-shared")
	_ = runTest("^TestUsesCLI$", sharedBinCache, "-count=1")

	// Break cmd/samplecli/main.go so a second `go build` would fail if attempted.
	if err := os.WriteFile(filepath.Join(cliDir, "main.go"), []byte("package main\nTHIS IS INVALID GO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = runTest("^TestUsesCLI$", sharedBinCache, "-count=1")
}

func withEnvOverrides(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, overridden := overrides[k]; overridden {
				continue
			}
		}
		out = append(out, entry)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// TestRealBuildIgnoresInheritedGitDir pins that a real build never reads the VCS state of
// the repository named by the caller's environment. A stray GIT_DIR that points nowhere makes
// `go build` fail while stamping VCS info, so the build must pass -buildvcs=false.
func TestRealBuildIgnoresInheritedGitDir(t *testing.T) {
	modDir := filepath.Join(t.TempDir(), "sample")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", modDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module example.com/sample\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "main.go"), []byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"hello-real\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing.git"))

	b := New("hello-real", modDir, ".")
	bin, err := b.Resolve()
	if err != nil {
		t.Fatalf("real build under a stray GIT_DIR failed: %v", err)
	}
	t.Cleanup(b.Cleanup)
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("run built binary: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "hello-real") {
		t.Fatalf("unexpected output: %q", string(out))
	}
}
