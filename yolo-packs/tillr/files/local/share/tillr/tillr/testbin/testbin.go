// Package testbin provides lazy, sync.Once-backed CLI binary resolution for Go test suites.
// Pure-Go test shards that never request a binary execute zero child `go build` processes
// and never read the per-invocation binary cache environment variable, preserving Go's
// native test result cache.
package testbin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr/goflags"
)

const (
	// CacheDirEnv names the per-invocation shared binary cache directory exported by
	// `tillr-gate go-affected`. It is read only inside the lazy build path so pure-Go
	// shards never record it as a test-cache input.
	CacheDirEnv = "TILLR_TEST_BIN_CACHE_DIR"

	// EdgeInputsEnv names the per-shard edge-input digest exported by `tillr-gate`.
	EdgeInputsEnv = "TILLR_GATE_EDGE_INPUTS"
)

// Binary describes a lazily built CLI binary for a Go test suite.
type Binary struct {
	name      string
	moduleDir string
	pkg       string

	once         sync.Once
	path         string
	err          error
	localTempDir string

	buildFn func(moduleDir, outPath, pkg string) error
}

// New returns a lazy Binary builder for `pkg` inside `moduleDir`, producing an
// executable named `name` when `Resolve` or `Path` is first called.
// Empty `moduleDir` or `pkg` defaults to `"."`.
func New(name, moduleDir, pkg string) *Binary {
	if moduleDir == "" {
		moduleDir = "."
	}
	if pkg == "" {
		pkg = "."
	}
	return &Binary{
		name:      name,
		moduleDir: moduleDir,
		pkg:       pkg,
	}
}

// Resolve builds or retrieves the cached binary at most once per process and returns
// its executable path.
func (b *Binary) Resolve() (string, error) {
	b.once.Do(func() {
		b.path, b.err = b.resolve()
	})
	return b.path, b.err
}

// Path resolves the binary and fails the test if building fails.
func (b *Binary) Path(t testing.TB) string {
	t.Helper()
	p, err := b.Resolve()
	if err != nil {
		t.Fatalf("building %s: %v", b.name, err)
	}
	return p
}

// Cleanup removes any per-process temporary directory created when CacheDirEnv was unset.
// When Resolve was never called or used the shared CacheDirEnv directory, Cleanup is a no-op
// and does not read CacheDirEnv.
func (b *Binary) Cleanup() {
	if b.localTempDir != "" {
		_ = os.RemoveAll(b.localTempDir)
		b.localTempDir = ""
	}
}

func (b *Binary) resolve() (string, error) {
	cacheDir := os.Getenv(CacheDirEnv)
	if cacheDir != "" {
		return b.resolveShared(cacheDir)
	}
	return b.resolveLocal()
}

func (b *Binary) resolveLocal() (string, error) {
	tmpDir, err := os.MkdirTemp("", "testbin-"+b.name+"-")
	if err != nil {
		return "", err
	}
	outPath := filepath.Join(tmpDir, b.name)
	if err := b.runBuild(outPath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	b.localTempDir = tmpDir
	return outPath, nil
}

func (b *Binary) resolveShared(cacheDir string) (string, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	key := b.cacheKey()
	cachedBin := filepath.Join(cacheDir, key)
	lockPath := cachedBin + ".lock"

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}

	if fi, err := os.Stat(cachedBin); err == nil && fi.Mode().IsRegular() {
		return cachedBin, nil
	}

	tmpPath := fmt.Sprintf("%s.tmp.%d", cachedBin, os.Getpid())
	_ = os.Remove(tmpPath)
	if err := b.runBuild(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, cachedBin); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return cachedBin, nil
}

func (b *Binary) cacheKey() string {
	targetDir := b.moduleDir
	if abs, err := filepath.Abs(targetDir); err == nil {
		targetDir = abs
	}
	if realDir, err := filepath.EvalSymlinks(targetDir); err == nil {
		targetDir = realDir
	}
	edgeInputs := os.Getenv(EdgeInputsEnv)
	sum := sha256.Sum256([]byte(targetDir + "\x00" + b.pkg + "\x00" + edgeInputs))
	return hex.EncodeToString(sum[:])
}

func (b *Binary) runBuild(outPath string) error {
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		absOut = outPath
	}
	if b.buildFn != nil {
		return b.buildFn(b.moduleDir, absOut, b.pkg)
	}
	// -buildvcs=false keeps the build from reading the VCS state of whatever repository the
	// caller's environment names (for example a stray GIT_DIR); a test binary needs no stamp.
	args := []string{"build", "-C", b.moduleDir, "-buildvcs=false"}
	if goflags.TrimpathEnabledSlice(os.Environ()) {
		args = append(args, "-trimpath")
	}
	args = append(args, "-ldflags=-s -w", "-o", absOut, b.pkg)
	cmd := exec.Command("go", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build -C %s %s: %w\n%s", b.moduleDir, b.pkg, err, out)
	}
	return nil
}
