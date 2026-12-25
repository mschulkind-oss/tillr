package drain

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestPendingRestartAdmittedDuringClaimPreparation: while a worker settlement claim is
// still preparing (its store-backed stop check is blocked before the claim's store open
// and CAS), the restart barrier is free, so a pending restart can take it. The claim must
// then complete once preparation resumes.
func TestPendingRestartAdmittedDuringClaimPreparation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	_, l, d, _ := savedFixture(t)
	if err := l.refreshSession(ctx, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.endSession()
		l.closeWALKeeper()
	})
	binPath := filepath.Join(t.TempDir(), "tillr-drain.bin")
	if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.Restart = fixtureRestartConfig(t, binPath, nil, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer closeRelease()
	l.pollOpenRead = func(ctx context.Context, path string, opts ...store.OpenOption) (*store.Store, error) {
		enterOnce.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return store.OpenRead(ctx, path, opts...)
	}

	type outcome struct {
		claimed bool
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		claim, err := l.claimWorkerSettlement(ctx, d.ItemID, d.RunRequest.RunID, l.cfg.Now())
		done <- outcome{claim.claimed, err}
	}()

	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatalf("claim preparation never reached its store-backed stop check: %v", ctx.Err())
	}
	if !barrierFree(l) {
		t.Fatal("restart barrier is held during claim preparation; a pending restart cannot be admitted")
	}
	closeRelease()
	select {
	case out := <-done:
		if out.err != nil || !out.claimed {
			t.Fatalf("claimWorkerSettlement after preparation resumed = claimed %t, err %v; want claimed", out.claimed, out.err)
		}
	case <-ctx.Done():
		t.Fatalf("claimWorkerSettlement never completed: %v", ctx.Err())
	}
}
