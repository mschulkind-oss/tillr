package fixerloop

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
)

// RebaseConflict is a trunk fixer whose pre-landing rebase onto the trunk tip
// conflicted. The rebase is already aborted and the lane is back on the fixer's own head
// when this is answered, so nothing downstream finds the lane mid-rebase.
//
// On 2026-11-18 (build 4f1ac49ab) the loop answered this as an external fault and exited
// with lane-1 left mid-rebase: the next start could not preserve its unmerged index, and
// the operator had to run `git rebase --abort` by hand.
type RebaseConflict struct {
	ItemID, Tip string
	// Reports are the conflicted paths spelled as git's CONFLICT lines, the form a
	// landing conflict carries (LandOutcome.ConflictPaths), so the two key alike.
	Reports []string
	Cause   error
}

func (e *RebaseConflict) Error() string {
	return fmt.Sprintf("rebasing the fixer %s onto %s failed: %v", e.ItemID, boundary.ShortSHA(e.Tip), e.Cause)
}

// AsRebaseConflict answers the rebase conflict err wraps, or nil.
func AsRebaseConflict(err error) *RebaseConflict {
	var c *RebaseConflict
	if errors.As(err, &c) {
		return c
	}
	return nil
}

// ConflictReports spells the unmerged paths of a failed rebase (one per line, as
// `git diff --name-only --diff-filter=U` prints them) as git's CONFLICT lines.
func ConflictReports(unmerged string) []string {
	reports := []string{}
	for _, line := range strings.Split(unmerged, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			reports = append(reports, "CONFLICT (content): Merge conflict in "+path)
		}
	}
	return reports
}
