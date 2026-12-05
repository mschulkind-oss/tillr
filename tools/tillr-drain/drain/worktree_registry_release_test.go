package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDeskReleaseTakesLandLockBeforeSQLiteWriter(t *testing.T) {
	f, l, c := heldCandidateFixtureInLane(t, "desk-review")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	s, err := store.Open(ctx, f.storePath, true, store.WithBusyTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lock, err := land.OpenLock(filepath.Join(f.root, ".git", "land.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Acquire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	type outcome struct {
		released bool
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		released, err := l.releaseHeldCandidate(ctx, &pendingWork{Candidate: &c}, "gate-harness-error")
		done <- outcome{released, err}
	}()
	// Wait until releaseHeldCandidate has pinned refs/tillr/items/<id> and entered
	// registry lock coordination (blocked on land.lock held above).
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if exec.CommandContext(ctx, "git", "-C", f.root, "show-ref", "--verify", "--quiet", "refs/tillr/items/"+c.ItemID).Run() == nil {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("release did not reach registry coordination: %+v", got)
		case <-ctx.Done():
			t.Fatal("release did not reach registry coordination")
		case <-ticker.C:
		}
	}
	time.Sleep(50 * time.Millisecond)
	select {
	case got := <-done:
		t.Fatalf("release bypassed land.lock: %+v", got)
	default:
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("INSERT INTO meta(key,value) VALUES('competing-land','written')")
		return err
	})
	if err != nil {
		t.Errorf("landing's SQLite writer blocked by a desk release waiting for land.lock: %v", err)
	}
	lock.Release()
	select {
	case got := <-done:
		if got.err != nil || !got.released {
			t.Fatalf("release=%+v", got)
		}
	case <-ctx.Done():
		t.Fatal("desk release did not complete after landing released its lock")
	}
	if _, err := os.Stat(c.Worktree); !os.IsNotExist(err) {
		t.Fatalf("desk checkout remains: %v", err)
	}
	if head := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+c.RunID); head != c.HeadSHA {
		t.Fatalf("candidate pin changed: %s", head)
	}
}
