package scratchclean

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReaperReturnsRemovalToSerialBackgroundWorker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "item-a", "worktree")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "large"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	unblock := make(chan struct{})
	removed := make(chan string, 1)
	r := NewReaper(ReaperOptions{
		RemoveAll: func(ctx context.Context, path string) error {
			close(started)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-unblock:
			}
			return RemoveAllForceContext(ctx, path)
		},
		OnRemoved: func(path string) { removed <- path },
	})
	defer r.Close()

	batch, err := StageRemoval(root, target)
	if err != nil {
		t.Fatal(err)
	}
	if batch == "" {
		t.Fatal("StageRemoval returned an empty batch")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("target still visible after StageRemoval: %v", err)
	}
	r.Notify(root)
	select {
	case <-started:
	case <-time.After(5 * time.Minute):
		t.Fatal("reaper did not start removal")
	}
	select {
	case <-removed:
		t.Fatal("reaper unexpectedly completed blocked removal")
	default:
	}
	close(unblock)
	select {
	case got := <-removed:
		if got != batch {
			t.Fatalf("removed batch = %q, want %q", got, batch)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("reaper did not finish removal")
	}
	if _, err := os.Lstat(batch); !os.IsNotExist(err) {
		t.Fatalf("batch remains: %v", err)
	}
}

func TestSweepRemovingDirSkipsHeldBatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "worktree")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	batch, err := StageRemoval(root, target)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(batch, LiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := SweepRemovingDir(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(batch); err != nil {
		t.Fatalf("held batch removed: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := SweepRemovingDir(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(batch); !os.IsNotExist(err) {
		t.Fatalf("unlocked batch remains: %v", err)
	}
}

func TestStageRemovalUnlinksSymlinkOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	batch, err := StageRemoval(root, link)
	if err != nil {
		t.Fatal(err)
	}
	if batch != "" {
		t.Fatalf("symlink batch = %q", batch)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link remains: %v", err)
	}
	if _, err := os.Stat(real); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}
