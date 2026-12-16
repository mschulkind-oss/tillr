package remotepush

import (
	"context"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

func ReplayRemoteSyncSuffix(ctx context.Context, trunk *land.Trunk, root string, st remotesync.RemoteSyncState, repair, before string) (*fixer.RewriteAbsorption, *remotesync.RemoteSyncState, error) {
	known := &fixer.RewriteAbsorption{
		Lost: before, Tip: repair, Pairs: make(map[string]string),
		Order:    append(append([]string{}, st.ReplayedOrder...), st.ConflictCommit),
		Evidence: "linear replay onto " + boundary.ShortSHA(st.RemoteTip) + " with conflict repair " + st.ItemID + " under the landing lock",
	}
	for old, replacement := range st.ReplayedPairs {
		known.Pairs[old] = replacement
	}
	known.Pairs[st.ConflictCommit] = repair
	listed, err := rawGit(ctx, root, nil, "rev-list", "--reverse", "--topo-order", "--parents", st.ConflictCommit+".."+before)
	if err != nil {
		return nil, nil, err
	}
	previous := st.ConflictCommit
	for _, line := range strings.Split(strings.TrimSpace(listed), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || f[1] != previous {
			return nil, nil, drainmodel.Externalf("commit %s is not part of the linear suffix after %s", boundary.ShortSHA(f[0]), boundary.ShortSHA(st.ConflictCommit))
		}
		old, parent := f[0], f[1]
		previous = old
		mt := exec.CommandContext(ctx, "git", "-C", root, "merge-tree", "--write-tree", "--name-only", "-z", "--merge-base="+parent, known.Tip, old)
		subprocenv.Git(nil, "").Apply(mt)
		var stderr strings.Builder
		mt.Stderr = &stderr
		out, err := mt.Output()
		if err != nil {
			paths, output := remotesync.ParseMergeTreeConflict(string(out))
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || len(paths) == 0 {
				return nil, nil, drainmodel.Externalf("replaying %s onto %s failed: %v\n%s", boundary.ShortSHA(old), boundary.ShortSHA(known.Tip), err, strings.TrimSpace(stderr.String()))
			}
			next := st
			next.FirstConflictParent = RemoteSyncFirstConflictParent(st)
			next.BaseSHA, next.OldTrunk = known.Tip, before
			next.ConflictCommit, next.ConflictParent = old, parent
			next.ConflictPaths, next.ConflictOutput = paths, output
			next.ReplayedOrder, next.ReplayedPairs = known.Order, known.Pairs
			return nil, &next, nil
		}
		tree, _, _ := strings.Cut(string(out), "\x00")
		currentTree, err := rawGit(ctx, root, nil, "rev-parse", known.Tip+"^{tree}")
		if err != nil {
			return nil, nil, err
		}
		if tree != strings.TrimSpace(currentTree) {
			known.Tip, err = CommitReplay(ctx, trunk, root, tree, known.Tip, old)
			if err != nil {
				return nil, nil, err
			}
		}
		known.Order = append(known.Order, old)
		known.Pairs[old] = known.Tip
	}
	return known, nil, nil
}

// CommitReplay keeps the original authorship and message, but Tillr is the
// committer of the replacement. Use the same protected config as a landing.
func CommitReplay(ctx context.Context, trunk *land.Trunk, root, tree, parent, old string) (string, error) {
	identity, err := trunk.LandingIdentity()
	if err != nil {
		return "", err
	}
	meta, err := rawGit(ctx, root, nil, "log", "-1", "--date=raw", "--format=%an%x00%ae%x00%ad", old)
	if err != nil {
		return "", err
	}
	author := strings.Split(strings.TrimSuffix(meta, "\n"), "\x00")
	if len(author) != 3 {
		return "", drainmodel.Externalf("commit %s has unreadable author data", boundary.ShortSHA(old))
	}
	msg, err := rawGit(ctx, root, nil, "log", "-1", "--format=%B", old)
	if err != nil {
		return "", err
	}
	ct := exec.CommandContext(ctx, "git", "-C", root, "commit-tree", tree, "-p", parent)
	subprocenv.Git(nil, "").WithMergeRaw(
		"GIT_AUTHOR_NAME="+author[0], "GIT_AUTHOR_EMAIL="+author[1], "GIT_AUTHOR_DATE="+author[2],
		"GIT_COMMITTER_NAME="+identity.Name, "GIT_COMMITTER_EMAIL="+identity.Email).Apply(ct)
	ct.Stdin = strings.NewReader(msg)
	var stderr strings.Builder
	ct.Stderr = &stderr
	out, err := ct.Output()
	if err != nil {
		return "", drainmodel.Externalf("recreating %s failed: %v: %s", boundary.ShortSHA(old), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func RemoteSyncFirstConflictParent(st remotesync.RemoteSyncState) string {
	if st.FirstConflictParent != "" {
		return st.FirstConflictParent
	}
	return st.ConflictParent
}

func RemoteSyncGreen(ctx context.Context, root string, st remotesync.RemoteSyncState, pairs map[string]string) (string, error) {
	green := OptionalCommit(ctx, root, gatespans.GreenRef)
	if green == "" {
		// Still identify an authoritative repair replay, without creating green.
		return st.MergeBase, nil
	}
	if preceded, err := trunkAncestor(ctx, root, green, RemoteSyncFirstConflictParent(st)); err != nil {
		return "", err
	} else if preceded {
		if mapped := pairs[green]; mapped != "" {
			return mapped, nil
		}
		return green, nil
	}
	base, err := rawGit(ctx, root, nil, "merge-base", green, st.MergeBase)
	return strings.TrimSpace(base), err
}
