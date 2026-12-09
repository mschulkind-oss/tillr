package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGofmtEnvWithProcs(t *testing.T) {
	baseEnv := []string{"PATH=/usr/bin", "GOGC=100"}

	env := gofmtEnvFrom(baseEnv, 0)
	if !slices.Contains(env, "GOGC=off") {
		t.Fatalf("expected GOGC=off in %v", env)
	}
	if slices.Contains(env, "GOGC=100") {
		t.Fatalf("expected GOGC=100 to be stripped from %v", env)
	}
	if !slices.Contains(env, "GOMEMLIMIT=512MiB") {
		t.Fatalf("expected GOMEMLIMIT=512MiB in %v", env)
	}
	if !slices.Contains(env, "GOMAXPROCS=1") {
		t.Fatalf("expected GOMAXPROCS=1 when defaultProcs<=0, got %v", env)
	}

	env3 := gofmtEnvFrom(baseEnv, 3)
	if !slices.Contains(env3, "GOMAXPROCS=3") {
		t.Fatalf("expected GOMAXPROCS=3, got %v", env3)
	}

	envPreserved := gofmtEnvFrom([]string{"PATH=/usr/bin", "GOMAXPROCS=7", "GOMEMLIMIT=256MiB"}, 3)
	if !slices.Contains(envPreserved, "GOMAXPROCS=7") {
		t.Fatalf("expected existing GOMAXPROCS=7 preserved, got %v", envPreserved)
	}
	if !slices.Contains(envPreserved, "GOMEMLIMIT=256MiB") {
		t.Fatalf("expected existing GOMEMLIMIT=256MiB preserved, got %v", envPreserved)
	}

	t.Setenv("GOGC", "100")
	t.Setenv("GOMAXPROCS", "5")
	t.Setenv("GOMEMLIMIT", "128MiB")
	envLive := gofmtEnvWithProcs(2)
	if !slices.Contains(envLive, "GOGC=off") || !slices.Contains(envLive, "GOMAXPROCS=5") || !slices.Contains(envLive, "GOMEMLIMIT=128MiB") {
		t.Fatalf("unexpected live gofmtEnvWithProcs result: %v", envLive)
	}
}

func captureCmdFormat(t *testing.T, args []string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wOut
	os.Stderr = wErr
	defer func() {
		os.Stdout = oldOut
		os.Stderr = oldErr
	}()

	var outBuf, errBuf bytes.Buffer
	outDone := make(chan struct{})
	errDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&outBuf, rOut)
		close(outDone)
	}()
	go func() {
		_, _ = io.Copy(&errBuf, rErr)
		close(errDone)
	}()

	code := cmdFormat(args)
	_ = wOut.Close()
	_ = wErr.Close()
	<-outDone
	<-errDone
	_ = rOut.Close()
	_ = rErr.Close()
	return code, outBuf.String(), errBuf.String()
}

func TestCmdFormatParallelBatching(t *testing.T) {
	repo := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "fmt-cache")
	t.Setenv("JUST_FORMAT_CACHE_DIR", cacheDir)
	t.Chdir(repo)

	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitRun("init", "-q")

	const totalFiles = 270
	pkgDir := filepath.Join(repo, "tools", "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < totalFiles; i++ {
		p := filepath.Join(pkgDir, fmt.Sprintf("f%03d.go", i))
		content := fmt.Sprintf("package pkg\n\nvar V%03d = %d\n", i, i)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun("add", "tools")

	// Cold cache: >= 256 unique files triggers parallel gofmt -l path.
	code, stdout, stderr := captureCmdFormat(t, []string{"--check"})
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("clean cold check: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Warm cache: should stay clean.
	code, stdout, stderr = captureCmdFormat(t, []string{"--check"})
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("clean warm check: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Make 3 files across different round-robin shards unformatted, with a fresh cache.
	if err := os.RemoveAll(cacheDir); err != nil {
		t.Fatal(err)
	}
	dirtyIndices := []int{0, 1, 259}
	for _, idx := range dirtyIndices {
		p := filepath.Join(pkgDir, fmt.Sprintf("f%03d.go", idx))
		bad := fmt.Sprintf("package pkg\nfunc F%03d(){println(%d)}\n", idx, idx)
		if err := os.WriteFile(p, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	code, stdout, stderr = captureCmdFormat(t, []string{"--check"})
	if code != 1 || stderr != "" {
		t.Fatalf("dirty check: want code=1 stderr=\"\", got code=%d stderr=%q", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != len(dirtyIndices) {
		t.Fatalf("dirty check: want %d lines, got %v", len(dirtyIndices), lines)
	}
	for _, idx := range dirtyIndices {
		want := fmt.Sprintf("tools/pkg/f%03d.go", idx)
		if !slices.Contains(lines, want) {
			t.Fatalf("dirty check: missing %s in %v", want, lines)
		}
	}

	// Format in place, then verify clean.
	code, stdout, stderr = captureCmdFormat(t, nil)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("format write: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = captureCmdFormat(t, []string{"--check"})
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("post-format check: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Syntax errors across multiple shards should merge stderr and return non-zero.
	if err := os.RemoveAll(cacheDir); err != nil {
		t.Fatal(err)
	}
	errIndices := []int{0, 1}
	for _, idx := range errIndices {
		p := filepath.Join(pkgDir, fmt.Sprintf("f%03d.go", idx))
		if err := os.WriteFile(p, []byte("package pkg\nfunc (\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, _, stderr = captureCmdFormat(t, []string{"--check"})
	if code == 0 {
		t.Fatalf("syntax error check: expected non-zero exit code, got 0")
	}
	for _, idx := range errIndices {
		want := fmt.Sprintf("tools/pkg/f%03d.go:", idx)
		if !strings.Contains(stderr, want) {
			t.Fatalf("syntax error check: stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestCleanDigestSet(t *testing.T) {
	dir := t.TempDir()
	cacheFile := filepath.Join(dir, "clean.bin")

	d1 := [32]byte{1, 2, 3}
	d2 := [32]byte{2, 3, 4}
	d3 := [32]byte{3, 4, 5}
	d4 := [32]byte{9, 9, 9}

	var s cleanDigestSet
	s.add(d2)
	saveCleanDigests(cacheFile, s, map[[32]byte]bool{d1: true, d3: true})

	loaded := loadCleanDigests(cacheFile)
	if len(loaded.sorted) != 96 || len(loaded.extra) != 0 {
		t.Fatalf("expected sorted slice without map, got sorted=%d extra=%d", len(loaded.sorted), len(loaded.extra))
	}
	for _, want := range [][32]byte{d1, d2, d3} {
		if !loaded.has(want) {
			t.Fatalf("loaded.has(%x) = false, want true", want[:4])
		}
	}
	if loaded.has(d4) {
		t.Fatalf("loaded.has(%x) = true, want false", d4[:4])
	}

	// Unsorted file falls back to map.
	unsorted := append(append([]byte(nil), d3[:]...), d1[:]...)
	if err := os.WriteFile(cacheFile, unsorted, 0o644); err != nil {
		t.Fatal(err)
	}
	loadedUnsorted := loadCleanDigests(cacheFile)
	if !loadedUnsorted.has(d1) || !loadedUnsorted.has(d3) || loadedUnsorted.has(d4) {
		t.Fatalf("unsorted fallback lookup failed")
	}
}

func TestTryReadGitIndexCandidates(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitRun("init", "-q")

	pkgDir := filepath.Join(repo, "tools", "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cleanFile := filepath.Join(pkgDir, "clean.go")
	if err := os.WriteFile(cleanFile, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirtyFile := filepath.Join(pkgDir, "dirty.go")
	if err := os.WriteFile(dirtyFile, []byte("package pkg\nvar A = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vendorFile := filepath.Join(repo, "tools", "vendor", "skip.go")
	if err := os.MkdirAll(filepath.Dir(vendorFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vendorFile, []byte("package vendor\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "tools")

	// Modify dirtyFile on disk after staging.
	if err := os.WriteFile(dirtyFile, []byte("package pkg\nvar A = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	candidates, diskIdxs, ok := tryReadGitIndexCandidates(func(string) bool { return true })
	if !ok {
		t.Fatalf("expected tryReadGitIndexCandidates to succeed")
	}
	if len(candidates) != 2 {
		t.Fatalf("got %d candidates, want 2: %+v", len(candidates), candidates)
	}
	if len(diskIdxs) == 0 {
		t.Fatalf("expected at least dirty.go in diskIdxs")
	}
	foundDirtyInDisk := false
	for _, idx := range diskIdxs {
		if candidates[idx].path == "tools/pkg/dirty.go" {
			foundDirtyInDisk = true
		}
	}
	if !foundDirtyInDisk {
		t.Fatalf("expected tools/pkg/dirty.go in diskIdxs, got %v", diskIdxs)
	}
}
