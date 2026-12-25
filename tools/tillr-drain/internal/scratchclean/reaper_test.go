package scratchclean

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// TestStageRemovalHoldsBatchAgainstConcurrentSweep blocks StageRemoval after its batch is
// flock-held and before the tree is renamed in. A concurrent sweep must skip the held batch
// and return; the batch must survive, and the tree must land intact once staging resumes.
func TestStageRemovalHoldsBatchAgainstConcurrentSweep(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "lane", "worktree")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	locked := make(chan struct{})
	release := make(chan struct{})
	prev := stageLockedHook
	stageLockedHook = func() {
		close(locked)
		<-release
	}
	t.Cleanup(func() { stageLockedHook = prev })

	type result struct {
		batch string
		err   error
	}
	staged := make(chan result, 1)
	go func() {
		batch, err := StageRemoval(root, target)
		staged <- result{batch, err}
	}()
	<-locked

	swept := make(chan error, 1)
	go func() { swept <- SweepRemovingDir(context.Background(), root, nil) }()
	select {
	case err := <-swept:
		if err != nil {
			t.Fatalf("sweep error while batch held: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("sweep blocked on a held staging batch")
	}
	if got := countBatches(t, root); got != 1 {
		t.Fatalf("held batch removed by sweep: %d batches remain, want 1", got)
	}

	close(release)
	res := <-staged
	if res.err != nil {
		t.Fatalf("StageRemoval: %v", res.err)
	}
	if _, err := os.Stat(filepath.Join(res.batch, "tree")); err != nil {
		t.Fatalf("staged tree missing: %v", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("target still present after staging: %v", err)
	}
}

// TestStageRemovalRenameFailureCleansBatchUnderLock makes the publish rename fail while the
// batch is flock-held and a sweep runs concurrently. Failure must surface unchanged (so an
// EXDEV caller can fall back and a non-EXDEV caller refuses), the original tree must stay
// untouched, and no batch may be left behind.
func TestStageRemovalRenameFailureCleansBatchUnderLock(t *testing.T) {
	for _, cause := range []error{syscall.EXDEV, errors.New("injected rename failure")} {
		t.Run(cause.Error(), func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "lane", "worktree")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			locked := make(chan struct{})
			release := make(chan struct{})
			prevHook, prevRename := stageLockedHook, stageRenameFn
			stageLockedHook = func() {
				close(locked)
				<-release
			}
			stageRenameFn = func(string, string) error { return cause }
			t.Cleanup(func() { stageLockedHook, stageRenameFn = prevHook, prevRename })

			type result struct {
				batch string
				err   error
			}
			staged := make(chan result, 1)
			go func() {
				batch, err := StageRemoval(root, target)
				staged <- result{batch, err}
			}()
			<-locked

			swept := make(chan error, 1)
			go func() { swept <- SweepRemovingDir(context.Background(), root, nil) }()
			select {
			case err := <-swept:
				if err != nil {
					t.Fatalf("sweep error during failing stage: %v", err)
				}
			case <-time.After(hangGuard):
				t.Fatal("sweep blocked on a held staging batch")
			}

			close(release)
			res := <-staged
			if !errors.Is(res.err, cause) && res.err != cause {
				t.Fatalf("StageRemoval error = %v, want %v", res.err, cause)
			}
			if res.batch != "" {
				t.Fatalf("failed staging returned batch %q", res.batch)
			}
			if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
				t.Fatalf("original tree touched by failed staging: %v", err)
			}
			if got := countBatches(t, root); got != 0 {
				t.Fatalf("%d batches left after failed staging, want 0", got)
			}
		})
	}
}

// countBatches counts rm-* batch directories under root's .removing directory.
func countBatches(t *testing.T, root string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, RemovingDirName))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), RemovingPrefix) {
			n++
		}
	}
	return n
}

// hangGuard bounds waits that only fire when a test hangs; it is not a timing expectation.
const hangGuard = 5 * time.Minute
