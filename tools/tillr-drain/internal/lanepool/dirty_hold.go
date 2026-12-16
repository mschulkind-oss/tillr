package lanepool

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const DirtyHeldKind = "drain.trunk-path-dirty"

var ErrDirtyHeld = errors.New("landing waits on owner content")

func init() {
	if err := event.Register(DirtyHeldKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

func DirtyReason(paths []string) string {
	paths = append([]string(nil), paths...)
	sort.Strings(paths)
	return drainmodel.ReasonTrunkPathDirty + ": " + strings.Join(paths, ", ")
}

// DirtyHoldPaths rechecks a candidate's change reapplied onto today's trunk,
// returning the owner-dirty paths that still conflict. A merge conflict returns
// nil, nil so Land can record and route the conflict.
func DirtyHoldPaths(ctx context.Context, root, baseRef, baseSHA, headSHA, runID string) ([]string, error) {
	ref := baseRef
	if ref == "" {
		ref = TrunkBranchFor(root)
	}
	trunk, err := boundary.BoundaryGit(ctx, root, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	trunk = strings.TrimSpace(trunk)
	cmd := exec.CommandContext(ctx, "git", "-C", root, "merge-tree", "--write-tree", "--merge-base="+baseSHA, trunk, headSHA)
	subprocenv.Git(nil, "").Apply(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && bytes.Contains(out, []byte("CONFLICT")) {
			return nil, nil // Retry Land so it records and routes the conflict.
		}
		return nil, drainmodel.Externalf("reapplying retained candidate %s onto %s: %v: %s", runID, trunk, err, strings.TrimSpace(stderr.String()))
	}
	tree, _, _ := strings.Cut(string(out), "\n")
	if tree == "" {
		return nil, drainmodel.Externalf("reapplying retained candidate %s answered no tree", runID)
	}
	// The same prediction the lander makes: only a conflict between the owner's content
	// and the landed result holds the landing. Dirt that restores cleanly does not.
	landTrunk, err := land.OpenTrunk(root)
	if err != nil {
		return nil, drainmodel.Externalf("opening the trunk of %s: %v", root, err)
	}
	paths, err := landTrunk.PredictOwner(ref, trunk, tree)
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}
