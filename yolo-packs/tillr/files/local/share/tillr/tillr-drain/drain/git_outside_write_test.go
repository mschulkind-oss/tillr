package drain

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// holdGitFact arranges for the first git answer a write gathers to block until release is
// closed. It returns a channel closed once that answer is being computed.
func holdGitFact(t *testing.T, release <-chan struct{}) <-chan struct{} {
	t.Helper()
	entered := make(chan struct{})
	var once sync.Once
	prev := gitFactObserve
	gitFactObserve = func() {
		once.Do(func() { close(entered) })
		<-release
	}
	t.Cleanup(func() { gitFactObserve = prev })
	return entered
}

// competingWriteFinishes runs a control write from a second store handle and reports whether
// it finished within a bound. A write blocked behind the held git answer times out.
func competingWriteFinishes(t *testing.T, f refusalLoopFixture) bool {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		s, err := store.Open(context.Background(), f.storePath, true)
		if err != nil {
			done <- err
			return
		}
		defer s.Close()
		done <- s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET updated_at = updated_at WHERE item_id = 'item-b'`)
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("competing write failed: %v", err)
		}
		return true
	case <-time.After(hangGuard):
		return false
	}
}

// TestClearLandedItemFaultsDoesNotHoldWriteLockForGit pins the rule: a git answer the sweep
// needs is computed before the write lock is taken, so a competing control write finishes
// while the answer is still pending.
func TestClearLandedItemFaultsDoesNotHoldWriteLockForGit(t *testing.T) {
	root, commits := rollTrunk(t)
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Root = root
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "boom", ClearKind: "item", ClearItem: "item-b"})
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := appendRollEvent(tx, "drain.build-started", "drain", map[string]any{"role": "drain", "revision": commits[0]}); err != nil {
			return err
		}
		seq, err := appendRollEvent(tx, "drain.post-landing-action", commits[1], map[string]any{"landing": commits[1]})
		if err != nil {
			return err
		}
		if err := landRollBlocker(tx, "item-b", commits[1], seq); err != nil {
			return err
		}
		_, err = appendRollEvent(tx, "drain.roll-pending", commits[1], map[string]any{"commit": commits[1]})
		return err
	})
	release := make(chan struct{})
	entered := holdGitFact(t, release)
	errc := make(chan error, 1)
	go func() { errc <- l.clearLandedItemFaults(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(hangGuard):
		close(release)
		t.Fatal("the sweep never asked git for an answer")
	}
	finished := competingWriteFinishes(t, f)
	close(release)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if !finished {
		t.Fatal("a competing control write waited behind a git answer inside the sweep's write lock")
	}
	if !itemFaultActive(t, f, "item-a") {
		t.Fatal("fault cleared although the rolled build lags the landed commit")
	}
}

// TestRecordTrunkProofStateDoesNotHoldWriteLockForGit pins the same rule for a proved trunk
// tip clearing a trunk-red hold: the ancestry check runs before the write lock is taken.
func TestRecordTrunkProofStateDoesNotHoldWriteLockForGit(t *testing.T) {
	root, commits := rollTrunk(t)
	f, l := passFixture(t, "item-a")
	l.cfg.Root = root
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, release_predicate, release_after_attempt, release_tip_sha, input_digest, created_at, updated_at) VALUES ('hold-red', 'item-a', 'active', 1, 'trunk-red', 'drain', '', 0, ?, '', 0, 0)`, commits[0])
		return err
	})
	release := make(chan struct{})
	entered := holdGitFact(t, release)
	done := make(chan struct{})
	go func() {
		l.recordTrunkProofState(context.Background(), commits[2], "proved")
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(hangGuard):
		close(release)
		t.Fatal("the proof never asked git for an answer")
	}
	finished := competingWriteFinishes(t, f)
	close(release)
	<-done
	if !finished {
		t.Fatal("a competing control write waited behind a git answer inside the proof's write lock")
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM holds WHERE hold_id = 'hold-red'`).Scan(&state)
	})
	if state != "cleared" {
		t.Fatalf("trunk-red hold state = %q, want cleared after a proved descendant tip", state)
	}
}

// TestCommitContainsHonorsCancellation pins that a cancelled context answers not contained
// rather than running git to completion.
func TestCommitContainsHonorsCancellation(t *testing.T) {
	root, commits := rollTrunk(t)
	l := &Loop{}
	l.cfg.Root = root
	if !l.commitContains(context.Background(), commits[2], commits[0]) {
		t.Fatal("ancestor not contained with a live context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if l.commitContains(ctx, commits[2], commits[0]) {
		t.Fatal("cancelled context still answered contained")
	}
}
