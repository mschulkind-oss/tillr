package gatespans

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

const (
	gateVerdictFileName = "gate.verdict.json"
	gatePlanFileName    = "gate.plan.json"
)

// CandidateTreeSHA resolves tree(headSHA) in worktree. It returns "" when the tree
// cannot be resolved, in which case tree binding is not checked.
func CandidateTreeSHA(worktree, headSHA string) string {
	if worktree == "" || headSHA == "" {
		return ""
	}
	out, err := exec.Command("git", "-C", worktree, "rev-parse", "--verify", "--quiet", headSHA+"^{tree}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// RecordBindingConflict names how the gate's verdict or plan record in runDir binds a
// different base or tree than (baseSHA, headSHA in worktree), or "" when it binds the
// candidate or carries nothing to compare. Empty fields are tolerated so minimal records
// still judge.
func RecordBindingConflict(runDir, baseSHA, headSHA, worktree string) string {
	expectedTree := ""
	treeKnown := false
	tree := func() string {
		if !treeKnown {
			expectedTree = CandidateTreeSHA(worktree, headSHA)
			treeKnown = true
		}
		return expectedTree
	}
	mismatch := func(name, recBase, recTree string) string {
		if recBase != "" && recBase != baseSHA {
			return fmt.Sprintf("%s binds base_sha %s, not candidate base_sha %s", name, recBase, baseSHA)
		}
		if want := tree(); want != "" && recTree != "" && recTree != want {
			return fmt.Sprintf("%s binds tree_sha %s, not candidate tree %s", name, recTree, want)
		}
		return ""
	}
	verdictPlanID := ""
	if raw, err := os.ReadFile(filepath.Join(runDir, gateVerdictFileName)); err == nil {
		if _, v, err := gate.DecodeVerdict(raw); err == nil {
			if m := mismatch(gateVerdictFileName, v.BaseSHA, v.TreeSHA); m != "" {
				return m
			}
			verdictPlanID = v.PlanID
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, gatePlanFileName)); err == nil {
		if _, p, err := gate.DecodePlan(raw); err == nil {
			if m := mismatch(gatePlanFileName, p.BaseSHA, p.TreeSHA); m != "" {
				return m
			}
			if verdictPlanID != "" && p.PlanID != "" && verdictPlanID != p.PlanID {
				return fmt.Sprintf("%s plan_id %s does not match %s plan_id %s", gatePlanFileName, p.PlanID, gateVerdictFileName, verdictPlanID)
			}
		}
	}
	return ""
}
