package drainmodel

import "strings"

// planTaskInvalidRule is the companion-plan rule that ValidateCompanionPlans reports
// (item.CheckCompanionPlanContent). A pre-gate fence refusal carrying it is a plan
// validation refusal about the plan's tasks, not a path or scope escape.
const planTaskInvalidRule = "plan-task-invalid"

// IsPlanTaskInvalidRefusal reports whether a fence refusal detail is a companion-plan
// task validation refusal. Findings are joined with "; ", so any segment may carry the rule.
func IsPlanTaskInvalidRefusal(detail string) bool {
	for _, seg := range strings.Split(detail, ";") {
		if strings.HasPrefix(strings.TrimSpace(seg), planTaskInvalidRule+":") {
			return true
		}
	}
	return false
}

// ShouldEscalateNoSplitFence reports whether a refused fence may climb the no-split ladder.
// A boundary refusal (a piece or read-only escape) or a plan-task-invalid refusal does not:
// the plan's diagnostics go back to the plan seat, never to a boundary conflict, even after
// the design seat answered SPLIT-ANSWER: no-split.
func ShouldEscalateNoSplitFence(hasEscape bool, detail string) bool {
	return !hasEscape && !IsPlanTaskInvalidRefusal(detail)
}
