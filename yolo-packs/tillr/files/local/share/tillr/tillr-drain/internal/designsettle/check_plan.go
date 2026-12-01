package designsettle

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// ValidateCompanionPlans validates any companion plan (*-plan.md) created or
// modified between baseSHA and headSHA using item.CheckCompanionPlan without
// opening .tillr/state.db. Any findings are returned as a structured refusal
// detail string so pre-gate admission returns the candidate to the warm plan
// session before landing.
func ValidateCompanionPlans(ctx context.Context, worktree, baseSHA, headSHA string, git GitRunner) (string, error) {
	if worktree == "" || baseSHA == "" || headSHA == "" || baseSHA == headSHA || git == nil {
		return "", nil
	}
	out, err := git(ctx, worktree, "diff", "--name-only", "--diff-filter=ACMRT", "-z", baseSHA+".."+headSHA)
	if err != nil {
		return "", err
	}
	var plans []string
	seen := map[string]bool{}
	for _, rawPath := range strings.Split(out, "\x00") {
		p := filepath.ToSlash(strings.TrimSpace(rawPath))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if !strings.HasSuffix(p, "-plan.md") || isExcludedMarkdownPath(p) {
			continue
		}
		plans = append(plans, p)
	}
	if len(plans) == 0 {
		return "", nil
	}
	sort.Strings(plans)
	var findings []string
	for _, p := range plans {
		report, err := item.CheckCompanionPlan(worktree, p)
		if err != nil {
			return "", err
		}
		for _, f := range report.Findings {
			if f.Heading != "" {
				findings = append(findings, fmt.Sprintf("%s: %s:%d (%s): %s", f.Rule, f.File, f.Line, f.Heading, f.Message))
			} else {
				findings = append(findings, fmt.Sprintf("%s: %s:%d: %s", f.Rule, f.File, f.Line, f.Message))
			}
		}
	}
	return strings.Join(findings, "; "), nil
}
