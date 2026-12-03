package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases and constants re-exported from tools/tillr-drain/internal/fixerloop.
type fixerRebaseConflict = fixerloop.RebaseConflict

const FlakyRepairCriterion = fixerloop.FlakyRepairCriterion

func FlakyRepairBaseID(checkID string) string { return fixerloop.FlakyRepairBaseID(checkID) }

func asFixerRebaseConflict(err error) *fixerRebaseConflict { return fixerloop.AsRebaseConflict(err) }

func resolveCommit(ctx context.Context, root, sha string) (string, error) {
	return fixerloop.ResolveCommit(ctx, root, sha)
}

func awaitedFixers(r *store.Reader) (map[string]bool, error) { return fixerloop.AwaitedFixers(r) }

func fixerKeepsLive(r *store.Reader, fixerID string) (bool, error) {
	return fixerloop.FixerKeepsLive(r, fixerID, judgeLandedKind, runBelongsToItem)
}

func settleFixerRunRow(ctx context.Context, tx *store.Tx, runID string, at time.Time) error {
	return fixerloop.SettleFixerRunRow(ctx, tx, runID, at)
}

func disabledListAt(ctx context.Context, dir, commit, path string) (disabledtests.List, error) {
	return fixerloop.DisabledListAt(ctx, dir, commit, path)
}

func firstNonEmptyLine(path string) string { return fixerloop.FirstNonEmptyLine(path) }

func isSubpath(path, dir string) bool { return fixerloop.IsSubpath(path, dir) }

func firstLineStr(s string) string { return fixerloop.FirstLine(s) }
