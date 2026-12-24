// Architecture and invariants: docs/design/retire-block-after-trunk-take-in.md
package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/retiretaking"
	"github.com/mschulkind-oss/tillr/store"
)

type takeInConflict = retiretaking.Conflict

func (l *Loop) retirementBlockRef(ctx context.Context, candidate Candidate) (bodyRef string, required bool, err error) {
	return retiretaking.BlockRef(l.cfg.Store, candidateRetirementKind, candidate,
		func(fn func(*store.Reader) error) error { return l.readStore(ctx, fn) },
		isFiledRequest, isDesignItemWithSource)
}

func (l *Loop) blockAtCommit(ctx context.Context, commit, doc, itemID string) (bool, error) {
	return retiretaking.BlockAtCommit(ctx, commit, doc, itemID, func(ctx context.Context, command string, args ...string) (string, error) {
		return l.git(ctx, l.cfg.Root, append([]string{command}, args...)...)
	})
}

func (l *Loop) staleBaseTip(ctx context.Context, candidate Candidate) (string, error) {
	if l.cfg.Root == "" || l.cfg.Store == "" {
		return "", nil
	}
	return retiretaking.StaleBaseTip(ctx, candidate, retireTakeAdapter{l}.staleBaseOps())
}

func (l *Loop) takeInTrunkForRetirement(ctx context.Context, candidate Candidate, tip string) (Candidate, error) {
	return retiretaking.TakeInTrunk(ctx, candidate, tip, retireTakeAdapter{l}.takeInOps())
}

func (l *Loop) recoverTakeIn(ctx context.Context, candidate Candidate) (Candidate, error) {
	return l.recoverTakeInLoop(ctx, candidate)
}
