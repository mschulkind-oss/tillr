package graphpolicy

import (
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// DefaultMover names the repair that clears a red check when its trunk-red fact names no
// mechanic item yet.
const DefaultMover = "mechanic"

// RedChecksFor returns the red trunk checks a candidate must wait on, as Facts.RedChecks
// maps them (check id to mover). A check holds the candidate only when all of these hold:
//   - its trunk-red fact is still red (not cleared);
//   - it is not disabled by a trunk-check-disabled fact;
//   - the owner has not released this candidate past it (owner-release);
//   - the candidate changes a path the check declares in its reads, so there is
//     candidate-specific evidence that the change touches the check's inputs.
//
// A check with no reads, or with a whole-tree read, gives no such evidence, so it never
// holds an unrelated candidate.
func RedChecksFor(reds []graphstore.TrunkRedFact, disabled map[string]bool, released map[string]bool, candidatePaths []string) map[string]string {
	out := map[string]string{}
	for _, r := range reds {
		if r.Status != graphstore.TrunkRedStatusRed || disabled[r.CheckID] || released[r.CheckID] {
			continue
		}
		if !touchesReads(candidatePaths, r.Reads) {
			continue
		}
		mover := r.RemedyItemID
		if mover == "" {
			mover = DefaultMover
		}
		out[r.CheckID] = mover
	}
	return out
}

// touchesReads reports whether any candidate path lies under a declared read path. A
// whole-tree read ("", ".", "*", "**", "/") is not evidence and never matches.
func touchesReads(paths, reads []string) bool {
	for _, r := range reads {
		r = strings.TrimSuffix(strings.TrimSpace(r), "/")
		if r == "" || r == "." || r == "*" || r == "**" || r == "/" || strings.Contains(r, "**") {
			continue
		}
		for _, p := range paths {
			p = strings.TrimPrefix(strings.TrimSpace(p), "./")
			if p == r || strings.HasPrefix(p, r+"/") {
				return true
			}
		}
	}
	return false
}

// SortedChecks returns the check ids of a RedChecks map in order, for stable reporting.
func SortedChecks(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for c := range m {
		names = append(names, c)
	}
	sort.Strings(names)
	return names
}

// NarrowReads reports whether reads name paths narrower than the whole tree. A missing read
// or a whole-tree read ("", ".", "*", "**", "/") gives no candidate-specific evidence.
func NarrowReads(reads []string) bool {
	if len(reads) == 0 {
		return false
	}
	for _, r := range reads {
		switch strings.TrimSuffix(strings.TrimSpace(r), "/") {
		case "", ".", "*", "**", "/":
			return false
		}
	}
	return true
}

// SplitNarrowChecks partitions checks into those whose reads are narrow (they can hold a
// candidate) and the rest (their failure is inherited, never a hold).
func SplitNarrowChecks(checks []string, reads map[string][]string) (narrow, wide []string) {
	for _, c := range checks {
		if NarrowReads(reads[c]) {
			narrow = append(narrow, c)
		} else {
			wide = append(wide, c)
		}
	}
	return narrow, wide
}

// DropChecks returns checks without the excluded ones.
func DropChecks(checks []string, excluded map[string]bool) []string {
	var out []string
	for _, c := range checks {
		if !excluded[c] {
			out = append(out, c)
		}
	}
	return out
}

// TrunkRedWaitReason is the waiting reason of a candidate held behind red trunk checks. The
// paths part stays last, because the drain's disjointTrunkWait parses the text after "; paths: ".
func TrunkRedWaitReason(redChecks []string, fixerID, mechanic string, intersectingPaths []string) string {
	reason := "trunk-already-red: " + strings.Join(redChecks, ", ")
	if len(intersectingPaths) > 0 {
		reason += " (fixer " + fixerID
		if mechanic != "" {
			reason += "; mechanic " + mechanic
		}
		reason += "; paths: " + strings.Join(intersectingPaths, ", ") + ")"
	}
	return reason
}

// MechanicOf names the mechanic that moves the hold on checks: the first linked mechanic in
// check order, or "" when none is linked.
func MechanicOf(mechanics map[string]string, checks []string) string {
	sorted := append([]string(nil), checks...)
	sort.Strings(sorted)
	for _, c := range sorted {
		if m := mechanics[c]; m != "" {
			return m
		}
	}
	return ""
}
