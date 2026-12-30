package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr/store"
)

// SweepRefs is also the loop's settlement cleanup.
func SweepRefs(ctx context.Context, req RefSweepRequest) ([]RefDisposition, error) {
	return sweepRefs(ctx, req, 0)
}

func sweepRefs(ctx context.Context, req RefSweepRequest, mode refSweepMode) ([]RefDisposition, error) {
	return sweepRefsTrackingBusy(ctx, req, mode, nil)
}

func sweepRefsTrackingBusy(ctx context.Context, req RefSweepRequest, mode refSweepMode, busy *bool) ([]RefDisposition, error) {
	return lanepool.SweepRefs(ctx, req, mode, lanepool.RefSweepHooks{
		AcquireTrunkHistory: func(ctx context.Context, root, storePath string, now func() time.Time, block bool) (func(), error) {
			l := &Loop{cfg: LoopConfig{Root: root, Store: storePath, Now: now}}
			if block {
				return l.lockTrunkHistory(ctx)
			}
			unlock, err := l.acquireTrunkHistory(ctx, false)
			if busy != nil && unlock == nil && err == nil {
				*busy = true
			}
			return unlock, err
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
	return l.pruneRunRefsTrackingBusy(ctx, nil)
}

func (l *Loop) pruneRunRefsTrackingBusy(ctx context.Context, busy *bool) error {
	// Proof and operator refs alone need no lifecycle replay on an idle pass.
	if maybeAny, ok := boundaryPkg.HasAnyTillrRunOrLifecycleRefsFast(l.cfg.Root); ok && !maybeAny {
		return l.prunePreservedRepositories(ctx, "", sweepIfUnlocked, busy)
	}
	raw, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--count=1", "--format=%(refname)", "refs/tillr/runs", "refs/tillr/landed", preservedPrefix, endedWorkPrefix, remoteSyncRefPrefix)
	if err != nil {
		return err
	}
	if strings.TrimSpace(raw) == "" {
		// Include the root if an absent saved ref still needs a prune receipt.
		return l.prunePreservedRepositories(ctx, "", sweepIfUnlocked, busy)
	}
	root, err := filepath.Abs(l.cfg.Root)
	if err != nil {
		return err
	}
	// The pass's cleanup is opportunistic. A busy lander leaves these refs
	// for the next pass, not the finished workers waiting to be examined.
	refs, sweepErr := sweepRefsTrackingBusy(ctx, RefSweepRequest{Root: root, Store: l.cfg.Store, At: l.cfg.Now(), GitEnv: l.cfg.ChildEnv}, sweepIfUnlocked, busy)
	if sweepErr == nil {
		l.reportPrunedRefs(refs)
	}
	return errors.Join(sweepErr, l.prunePreservedRepositories(ctx, root, sweepIfUnlocked, busy))
}

func (l *Loop) pruneGCRefs(ctx context.Context, sweep bgactors.GCSweepMark) {
	lanes, runs := l.inFlightLanesAndRuns()
	var mark bgactors.GCRefPruneMark
	if sweep.Valid && len(lanes) == 0 && len(runs) == 0 {
		mark = bgactors.GCRefPruneMark{Trunk: sweep.Trunk, Green: sweep.Green, Seq: sweep.Seq, LaneWrites: sweep.LaneWrites, Valid: true}
		if anyRefs, ok := boundaryPkg.HasAnyTillrRunOrLifecycleRefsFast(l.cfg.Root); anyRefs || !ok {
			var refsErr, worktreeErr error
			mark.Refs, refsErr = l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/tillr", "refs/heads/tillr")
			mark.Worktrees, worktreeErr = l.git(ctx, l.cfg.Root, "worktree", "list", "--porcelain")
			mark.Valid = refsErr == nil && worktreeErr == nil
		}
	}
	if mark.Valid && mark == l.actors.GCRefPrune {
		return
	}
	var busy bool
	err := l.pruneRunRefsTrackingBusy(ctx, &busy)
	mark.Valid = mark.Valid && err == nil && !busy
	l.actors.GCRefPrune = mark
	l.reportRefSweepFailure(err)
}

func (l *Loop) reportPrunedRefs(refs []RefDisposition) {
	for _, ref := range refs {
		if ref.Remove {
			l.reportf("loop: removed %s (%s): %s\n", ref.Ref, ref.SHA, ref.Reason)
		}
	}
}

func (l *Loop) reportRefSweepFailure(err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		l.reportf("loop: ref sweep failed; will retry on a later pass: %v\n", err)
	}
}
