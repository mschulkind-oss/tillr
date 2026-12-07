package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr/store"
)

// SweepRefs is also the loop's settlement cleanup.
func SweepRefs(ctx context.Context, req RefSweepRequest) ([]RefDisposition, error) {
	return sweepRefs(ctx, req, 0)
}

func sweepRefs(ctx context.Context, req RefSweepRequest, mode refSweepMode) ([]RefDisposition, error) {
	return lanepool.SweepRefs(ctx, req, mode, lanepool.RefSweepHooks{
		AcquireTrunkHistory: func(ctx context.Context, root, storePath string, now func() time.Time, block bool) (func(), error) {
			l := &Loop{cfg: LoopConfig{Root: root, Store: storePath, Now: now}}
			if block {
				return l.lockTrunkHistory(ctx)
			}
			return l.acquireTrunkHistory(ctx, false)
		},
		Git: func(ctx context.Context, root string, args ...string) (string, error) {
			l := &Loop{cfg: LoopConfig{Root: root, ChildEnv: req.GitEnv}}
			return l.git(ctx, root, args...)
		},
		TrunkRef: func(root string) string {
			l := &Loop{cfg: LoopConfig{Root: root}}
			return l.trunkRef()
		},
		ReadPending: func(r *store.Reader) ([]lanepool.PendingSweepWork, error) {
			current, history, err := readPendingHistory(r)
			if err != nil {
				return nil, err
			}
			out := make([]lanepool.PendingSweepWork, 0, len(history))
			for id, work := range history {
				out = append(out, lanepool.PendingSweepWork{
					RunID:       id,
					ItemID:      work.Decision.ItemID,
					ParentRunID: work.ParentRunID,
					InFlight:    !work.Done && current[work.Decision.ItemID] == work,
				})
			}
			return out, nil
		},
	})
}

func (l *Loop) pruneRunRefs(ctx context.Context) error {
	// Proof and operator refs alone need no lifecycle replay on an idle pass.
	if maybeAny, ok := boundaryPkg.HasAnyTillrRunOrLifecycleRefsFast(l.cfg.Root); ok && !maybeAny {
		return l.prunePreservedRepositories(ctx, "", sweepIfUnlocked)
	}
	raw, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--count=1", "--format=%(refname)", "refs/tillr/runs", "refs/tillr/landed", preservedPrefix, endedWorkPrefix, remoteSyncRefPrefix)
	if err != nil {
		return err
	}
	if strings.TrimSpace(raw) == "" {
		// Include the root if an absent saved ref still needs a prune receipt.
		return l.prunePreservedRepositories(ctx, "", sweepIfUnlocked)
	}
	root, err := filepath.Abs(l.cfg.Root)
	if err != nil {
		return err
	}
	// The pass's cleanup is opportunistic. A busy lander leaves these refs
	// for the next pass, not the finished workers waiting to be examined.
	refs, sweepErr := sweepRefs(ctx, RefSweepRequest{Root: root, Store: l.cfg.Store, At: l.cfg.Now(), GitEnv: l.cfg.ChildEnv}, sweepIfUnlocked)
	if sweepErr == nil {
		l.reportPrunedRefs(refs)
	}
	return errors.Join(sweepErr, l.prunePreservedRepositories(ctx, root, sweepIfUnlocked))
}

func (l *Loop) reportPrunedRefs(refs []RefDisposition) {
	for _, ref := range refs {
		if ref.Remove {
			l.reportf("loop: removed %s (%s): %s\n", ref.Ref, ref.SHA, ref.Reason)
		}
	}
}

func (l *Loop) reportRefSweepFailure(err error) {
	if err != nil {
		l.reportf("loop: ref sweep failed; will retry on a later pass: %v\n", err)
	}
}
