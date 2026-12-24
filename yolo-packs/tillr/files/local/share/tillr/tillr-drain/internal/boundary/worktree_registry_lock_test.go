package boundary

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAcquireRegistryLockBoundsContendedGuard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worktree-registry.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := os.OpenFile(path+".guard", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Flock(int(guard.Fd()), syscall.LOCK_UN)
		_ = guard.Close()
	}()

	old := worktreeRegistryLockWait
	worktreeRegistryLockWait = 75 * time.Millisecond
	t.Cleanup(func() { worktreeRegistryLockWait = old })

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = AcquireRegistryLock(ctx, path)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("AcquireRegistryLock succeeded while the registry guard was held")
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("AcquireRegistryLock waited %s, want a bounded timeout", elapsed)
	}
	if ctx.Err() != nil {
		t.Fatalf("AcquireRegistryLock returned from the caller deadline, not the registry timeout: %v", err)
	}
	if !IsRegistryLockWaitError(err) {
		t.Fatalf("AcquireRegistryLock error is not marked retryable: %T %v", err, err)
	}
}
