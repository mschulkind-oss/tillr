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

// ResolveCandidateTreeSHA resolves tree(headSHA) in the candidate's worktree and falls back
// to the drain's root when that worktree is empty or cannot resolve the commit, so a
// candidate whose lane was removed still binds its tree. It returns "" when neither can.
func ResolveCandidateTreeSHA(worktree, root, headSHA string) string {
	if tree := CandidateTreeSHA(worktree, headSHA); tree != "" {
		return tree
	}
	return CandidateTreeSHA(root, headSHA)
}

// bindingCheck compares gate records against one candidate's (base, head) binding. It
// resolves the candidate tree at most once, and only when a record carries a tree to compare.
type bindingCheck struct {
	baseSHA, headSHA, worktree, root string
	tree                             string
	treeResolved                     bool
}

func (b *bindingCheck) expectedTree() string {
	if !b.treeResolved {
		b.tree = ResolveCandidateTreeSHA(b.worktree, b.root, b.headSHA)
		b.treeResolved = true
	}
	return b.tree
}

// mismatch names how a record binding (recBase, recTree) differs from the candidate, or ""
// when it agrees or carries nothing to compare. Empty fields are tolerated so minimal
// records still judge.
func (b *bindingCheck) mismatch(name, recBase, recTree string) string {
	if recBase != "" && recBase != b.baseSHA {
		return fmt.Sprintf("%s binds base_sha %s, not candidate base_sha %s", name, recBase, b.baseSHA)
	}
	if want := b.expectedTree(); want != "" && recTree != "" && recTree != want {
		return fmt.Sprintf("%s binds tree_sha %s, not candidate tree %s", name, recTree, want)
	}
	return ""
}

// VerdictBindingConflict names how a gate verdict's base_sha and tree_sha bind a different
// candidate than (baseSHA, headSHA in worktree or root), or "" when it binds the candidate
// or carries nothing to compare.
func VerdictBindingConflict(baseSHA, headSHA, worktree, root, verdictBase, verdictTree string) string {
	b := &bindingCheck{baseSHA: baseSHA, headSHA: headSHA, worktree: worktree, root: root}
	return b.mismatch(gateVerdictFileName, verdictBase, verdictTree)
}

// RecordBindingConflict names how the gate's verdict or plan record in runDir binds a
// different base or tree than (baseSHA, headSHA in worktree, or root when worktree cannot
// resolve it), or "" when it binds the candidate or carries nothing to compare. Empty fields
// are tolerated so minimal records still judge.
func RecordBindingConflict(runDir, baseSHA, headSHA, worktree, root string) string {
	b := &bindingCheck{baseSHA: baseSHA, headSHA: headSHA, worktree: worktree, root: root}
	verdictPlanID := ""
	if raw, err := os.ReadFile(filepath.Join(runDir, gateVerdictFileName)); err == nil {
		if _, v, err := gate.DecodeVerdict(raw); err == nil {
			if m := b.mismatch(gateVerdictFileName, v.BaseSHA, v.TreeSHA); m != "" {
				return m
			}
			verdictPlanID = v.PlanID
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, gatePlanFileName)); err == nil {
		if _, p, err := gate.DecodePlan(raw); err == nil {
			if m := b.mismatch(gatePlanFileName, p.BaseSHA, p.TreeSHA); m != "" {
				return m
			}
			if verdictPlanID != "" && p.PlanID != "" && verdictPlanID != p.PlanID {
				return fmt.Sprintf("%s plan_id %s does not match %s plan_id %s", gatePlanFileName, p.PlanID, gateVerdictFileName, verdictPlanID)
			}
		}
	}
	return ""
}
