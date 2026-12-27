package landlock

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/mschulkind-oss/tillr-gate/internal/scratchclean"
)

// AcquireShortScratch gives a locked invocation slot a short, stable sandbox
// directory so Unix sockets fit in sun_path without changing Go test cache keys
// on every run. The caller must hold the original slot lock through cleanup.
func AcquireShortScratch(slot string) (string, func(), error) {
	root := fmt.Sprintf("/var/tmp/tg-%d", os.Geteuid())
	nestedPolicyRoot := false
	// A test running a nested gate must use the outer sandbox's private scratch.
	if policy := os.Getenv(PolicyEnv); filepath.IsAbs(policy) && filepath.Base(policy) == PolicyFileName {
		root = filepath.Dir(policy)
		nestedPolicyRoot = true
	} else if err := os.Mkdir(root, 0o700); err != nil && !os.IsExist(err) {
		return "", nil, fmt.Errorf("create Landlock scratch root: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", nil, fmt.Errorf("inspect Landlock scratch root: %w", err)
	}
	if !info.IsDir() || (!nestedPolicyRoot && info.Mode().Perm()&0o077 != 0) || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", nil, fmt.Errorf("Landlock scratch root %s is not a private directory owned by the current user", root)
	}
	// Resolve aliases to the locked slot so all holders use the same short path.
	slot, err = filepath.EvalSymlinks(slot)
	if err != nil {
		return "", nil, fmt.Errorf("resolve Landlock invocation slot: %w", err)
	}
	slot, err = filepath.Abs(slot)
	if err != nil {
		return "", nil, err
	}
	digest := sha256.Sum256([]byte(slot))
	dir := filepath.Join(root, fmt.Sprintf("s%x", digest[:6]))
	if err := scratchclean.RemoveAllForce(dir); err != nil {
		return "", nil, fmt.Errorf("clear stale Landlock scratch: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create Landlock slot scratch: %w", err)
	}
	return dir, sync.OnceFunc(func() { _ = scratchclean.RemoveAllForce(dir) }), nil
}
