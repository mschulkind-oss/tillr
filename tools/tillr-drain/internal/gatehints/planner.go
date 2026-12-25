package gatehints

import (
	"path"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

// CheckDecl is the scheduling view of one check declaration.
type CheckDecl struct {
	ID, Scope, Tier string
	Reads           []string
}

// RedTrunkHintSource is one red trunk check and the paths it covers.
type RedTrunkHintSource struct {
	SourceCheckID        string
	ScopePaths           []string
	PriorityUnitsByCheck map[string][]string
}

// CheckHint is the hint for one recipient check.
type CheckHint struct {
	FailFast      bool
	PriorityUnits []string
}

// OrdinaryCandidateGateHints maps recipient check IDs to their hints.
type OrdinaryCandidateGateHints struct {
	Active     bool
	CheckHints map[string]CheckHint
}

// PlanOrdinaryCandidateGateHints plans hints for an ordinary candidate gate. A whole-tree
// source reaches only its own declared check. A scoped source also reaches change-scoped
// declared checks whose reads overlap the changed paths inside its scope. Fork deliveries,
// empty inputs and undeclared sources produce no hints.
func PlanOrdinaryCandidateGateHints(changedPaths []string, sources []RedTrunkHintSource, checkDecls []CheckDecl, isForkDelivery bool) OrdinaryCandidateGateHints {
	if isForkDelivery || len(changedPaths) == 0 || len(sources) == 0 || len(checkDecls) == 0 {
		return OrdinaryCandidateGateHints{}
	}
	declared := make(map[string]bool, len(checkDecls))
	for _, d := range checkDecls {
		declared[d.ID] = true
	}
	recipients := map[string]bool{}
	units := map[string][]string{}
	for _, src := range sources {
		if !declared[src.SourceCheckID] {
			continue
		}
		_, overlap := heavy.ScopesOverlap(changedPaths, src.ScopePaths)
		if len(overlap) == 0 {
			continue
		}
		ids := []string{src.SourceCheckID}
		if !wholeTree(src.ScopePaths) {
			for _, d := range checkDecls {
				if d.ID == src.SourceCheckID || d.Scope != "change" {
					continue
				}
				if ok, _ := heavy.ScopesOverlap(overlap, d.Reads); ok {
					ids = append(ids, d.ID)
				}
			}
		}
		for _, id := range ids {
			recipients[id] = true
			units[id] = append(units[id], src.PriorityUnitsByCheck[id]...)
		}
	}
	if len(recipients) == 0 {
		return OrdinaryCandidateGateHints{}
	}
	out := OrdinaryCandidateGateHints{Active: true, CheckHints: make(map[string]CheckHint, len(recipients))}
	for id := range recipients {
		out.CheckHints[id] = CheckHint{FailFast: true, PriorityUnits: normalizeUnits(units[id])}
	}
	return out
}

// wholeTree reports whether a source's scope covers the whole repository.
func wholeTree(scope []string) bool {
	if len(scope) == 0 {
		return true
	}
	for _, p := range scope {
		if c := path.Clean(strings.TrimSpace(p)); c == "." || c == "" {
			return true
		}
	}
	return false
}

// normalizeUnits trims, drops empties, deduplicates and sorts unit IDs.
func normalizeUnits(in []string) []string {
	var out []string
	for _, u := range in {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}
