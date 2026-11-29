package postgatereview

import (
	"path"
	"strings"

	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
)

// Skip reasons a classification can carry in Skipped. The first two are
// reviewrules.ClassifyCandidate's own.
const (
	SkipEmptyDiff    = "empty diff"
	SkipRevert       = "automatic revert"
	SkipStampRefresh = "mechanical companion-plan stamp refresh"
)

const stampPrefix = "**Design stamped at:**"

// Classify decides deterministically which readers a gated candidate needs. An empty
// diff, an automatic revert and a mechanical companion-plan stamp refresh skip every
// reader; otherwise reviewrules.ClassifyCandidate routes it, and a passing
// conflict-answer@v1 check artifact on head_sha satisfies the design fact audit so
// review does not run twice (D-RJ5, D-RJ6).
func Classify(books []reviewrules.Rulebook, scope settings.Review, c reviewrules.Candidate) reviewrules.Classification {
	if !c.Revert && StampRefreshOnly(c.Files) {
		return reviewrules.Classification{Skipped: SkipStampRefresh, Classes: map[string]string{}}
	}
	return reviewrules.ClassifyCandidate(books, scope, c)
}

// StampRefreshOnly reports whether every changed file is an existing companion plan
// (docs/design/*-plan.md) whose only changed lines are `**Design stamped at:**` lines:
// the mechanical refresh that re-stamps an unchanged plan against a new design blob.
func StampRefreshOnly(files []reviewrules.FileChange) bool {
	if len(files) == 0 {
		return false
	}
	for _, f := range files {
		if ok, _ := path.Match("docs/design/*-plan.md", path.Clean(f.Path)); !ok {
			return false
		}
		if f.Deleted || f.Before == "" || f.Before == f.After {
			return false
		}
		if withoutStamps(f.Before) != withoutStamps(f.After) {
			return false
		}
	}
	return true
}

func withoutStamps(doc string) string {
	lines := strings.Split(doc, "\n")
	kept := lines[:0:0]
	for _, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), stampPrefix) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// NeedsReaders reports whether a classification triggers any reader. When it does not,
// the candidate advances to landing directly after the green gate.
func NeedsReaders(cls reviewrules.Classification) bool {
	if cls.Skipped != "" {
		return false
	}
	return len(cls.Rulebooks) > 0 || cls.Landing.Triggered || cls.PlanReadiness.Triggered || cls.DesignAudit.Triggered
}
