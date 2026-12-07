package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-land/land"
)

// lockTrunkHistory takes the lander's land.lock via land.OpenLock.
func (l *Loop) lockTrunkHistory(ctx context.Context) (func(), error) {
	return l.acquireTrunkHistory(ctx, true)
}

// Without wait, a nil release and nil error means another holder won. The lock
// protocol and mutual exclusion are identical when acquisition succeeds.
func (l *Loop) acquireTrunkHistory(ctx context.Context, wait bool) (func(), error) {
	raw, err := l.git(ctx, l.cfg.Root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	lock, err := land.OpenLock(filepath.Join(strings.TrimSpace(raw), "land.lock"))
	if err != nil {
		return nil, Externalf("opening trunk history lock: %v", err)
	}
	if !wait {
		acquired, err := lock.TryAcquire()
		if err != nil {
			return nil, Externalf("locking trunk history: %v", err)
		}
		if !acquired {
			return nil, nil
		}
		return lock.Release, nil
	}
	if _, err := lock.Acquire(ctx, 0); err != nil {
		return nil, Externalf("waiting for trunk history lock: %v", err)
	}
	return lock.Release, nil
}

func lockContended(err error) bool {
	return fixer.LockContended(err)
}

func acquireHistoryLock(path string) (*os.File, bool, error) {
	return fixer.AcquireHistoryLock(path)
}

func historyHolderDead(path string) bool {
	return fixer.HistoryHolderDead(path)
}
