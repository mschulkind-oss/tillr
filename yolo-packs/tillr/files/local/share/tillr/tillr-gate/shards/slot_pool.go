package shards

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/mschulkind-oss/tillr-gate/internal/storage"
)

const shardSlotsDirName = "go-shards-slots"

// ShardSlot is an exclusively locked, reusable per-gate-slot directory tree.
//
// Warm subdirectories (GoCacheDir, LinkCacheDir) persist across consecutive
// invocations on the same slot so Go build/compile and link artifacts stay hot.
// Transient subdirectories (GoTmpDir, HomeDir, BinDir, BinCacheDir, RunDir)
// are wiped on acquire and release so per-run outputs never leak or accumulate.
type ShardSlot struct {
	SlotID       int
	Root         string
	Dir          string
	Spilled      bool
	GoCacheDir   string
	LinkCacheDir string
	GoTmpDir     string
	HomeDir      string
	BinDir       string
	BinCacheDir  string
	RunDir       string

	lockFD      int
	releaseOnce sync.Once
}

// ResolveScratchRoot returns the root directory for shards scratch and slot pools.
// When explicitRoot is non-empty (e.g. from --scratch or RunOptions.DurableDir),
// it is honored directly. Otherwise it resolves Tier 1 (TILLR_EPHEMERAL_DIR /
// os.TempDir()) with conservative Tier-2 spillover (TILLR_SCRATCH_DIR) via
// internal/storage.
func ResolveScratchRoot(explicitRoot string) string {
	root, _ := ResolveScratchRootWithStatus(explicitRoot)
	return root
}

// ResolveScratchRootWithStatus is ResolveScratchRoot plus a boolean reporting
// whether Tier-1 headroom was insufficient and allocation spilled to Tier 2 / fallback.
func ResolveScratchRootWithStatus(explicitRoot string) (string, bool) {
	if trimmed := strings.TrimSpace(explicitRoot); trimmed != "" {
		return canonicalizeRoot(trimmed), false
	}
	root, spilled := storage.ResolveEphemeralDirWithStatus(strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")))
	return canonicalizeRoot(root), spilled
}

func canonicalizeRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil && real != "" {
		return real
	}
	return abs
}

// AcquireShardSlot acquires the lowest free flock-guarded slot under the resolved
// scratch root (1-to-1 per concurrent gate invocation). Warm cache directories
// (go-shards-gocache, go-link-cache) are preserved across invocations on the same
// slot; transient per-run directories are wiped on acquire and on Release.
func AcquireShardSlot(explicitRoot string) (*ShardSlot, error) {
	root, spilled := ResolveScratchRootWithStatus(explicitRoot)
	if root == "" {
		return nil, errors.New("cannot resolve shards scratch root")
	}
	poolDir := filepath.Join(root, shardSlotsDirName)
	if err := os.MkdirAll(poolDir, 0o755); err != nil {
		return nil, fmt.Errorf("create shards slot pool %s: %w", poolDir, err)
	}

	slotID := 0
	var fd int
	for {
		lockPath := filepath.Join(poolDir, "slot-"+strconv.Itoa(slotID)+".lock")
		cand, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR, 0o666)
		if err != nil {
			return nil, fmt.Errorf("open shards slot lock %s: %w", lockPath, err)
		}
		err = syscall.Flock(cand, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			fd = cand
			break
		}
		_ = syscall.Close(cand)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			slotID++
			continue
		}
		return nil, fmt.Errorf("lock shards slot %s: %w", lockPath, err)
	}

	slotDir := filepath.Join(poolDir, "slot-"+strconv.Itoa(slotID))
	slot := &ShardSlot{
		SlotID:       slotID,
		Root:         root,
		Dir:          slotDir,
		Spilled:      spilled,
		GoCacheDir:   filepath.Join(slotDir, "go-shards-gocache"),
		LinkCacheDir: filepath.Join(slotDir, "go-link-cache"),
		GoTmpDir:     filepath.Join(slotDir, "go-shards-gotmp"),
		HomeDir:      filepath.Join(slotDir, "go-shards-home"),
		BinDir:       filepath.Join(slotDir, "go-shards-bin"),
		BinCacheDir:  filepath.Join(slotDir, "go-bin-cache"),
		RunDir:       filepath.Join(slotDir, "run"),
		lockFD:       fd,
	}

	for _, dir := range []string{
		slot.Dir,
		slot.GoCacheDir,
		slot.LinkCacheDir,
		slot.GoTmpDir,
		slot.HomeDir,
		slot.BinDir,
		slot.BinCacheDir,
		slot.RunDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			_ = syscall.Flock(fd, syscall.LOCK_UN)
			_ = syscall.Close(fd)
			return nil, fmt.Errorf("create shards slot dir %s: %w", dir, err)
		}
	}

	// Clean any transient debris left behind by an interrupted previous run on this slot,
	// while preserving warm GoCacheDir and LinkCacheDir entries.
	slot.CleanTransient()
	return slot, nil
}

// CleanTransient wipes only per-run temporary directories on the slot while
// preserving warm compile/link cache directories (GoCacheDir, LinkCacheDir).
func (s *ShardSlot) CleanTransient() {
	if s == nil {
		return
	}
	for _, dir := range []string{
		s.GoTmpDir,
		s.HomeDir,
		s.BinDir,
		s.BinCacheDir,
		s.RunDir,
	} {
		clearDirectoryContents(dir)
	}
}

// Release wipes transient per-run directories and releases the slot flock so the
// next gate invocation can reuse this slot's warm caches.
func (s *ShardSlot) Release() {
	if s == nil {
		return
	}
	s.releaseOnce.Do(func() {
		s.CleanTransient()
		_ = syscall.Flock(s.lockFD, syscall.LOCK_UN)
		_ = syscall.Close(s.lockFD)
	})
}

// PackageLinkCacheDir returns a stable per-package subdirectory inside the slot's
// warm link cache so consecutive runs on the same slot reuse cached linked binaries.
func (s *ShardSlot) PackageLinkCacheDir(importPath string) (string, error) {
	if s == nil || s.LinkCacheDir == "" {
		return "", errors.New("shard slot has no link cache dir")
	}
	sum := sha256.Sum256([]byte(importPath))
	dir := filepath.Join(s.LinkCacheDir, hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func hasHostGoCache(env map[string]string) bool {
	if strings.TrimSpace(env["GOCACHE"]) != "" {
		return true
	}
	if strings.TrimSpace(env["XDG_CACHE_HOME"]) != "" {
		return true
	}
	if strings.TrimSpace(env["HOME"]) != "" {
		return true
	}
	return false
}
