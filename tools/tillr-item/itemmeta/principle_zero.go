package itemmeta

import (
	"path"
	"path/filepath"
	"strings"
)

// PrincipleZeroInput holds the deterministic attributes used to detect whether an
// unmilestoned request is a misfiled feature or multi-package/new-surface request that
// must be promoted onto the roadmap-backed design path.
type PrincipleZeroInput struct {
	ItemID           string
	Title            string
	Category         string
	Seat             string
	Workflow         string
	IntakeSource     string
	RoadmapMilestone string
	TrunkRepair      bool
	FiledBy          string
	WritePaths       []string
}

// ShouldPromoteFeatureRequest deterministically detects misfiled feature or
// multi-package/new-surface requests (Principle Zero, 2026-12-06) so they are routed
// onto the roadmap-backed design path instead of slipping through unmilestoned.
// Quick/tactical work (bug fixes, test flakes, small doc/config chores, single-scope
// operational repairs) returns false and stays on the fast request path.
func ShouldPromoteFeatureRequest(in PrincipleZeroInput) (bool, string) {
	if strings.TrimSpace(in.RoadmapMilestone) != "" {
		return false, ""
	}
	if in.TrunkRepair {
		return false, ""
	}
	src := strings.ToLower(strings.TrimSpace(in.IntakeSource))
	switch src {
	case "generated", "split", "idea", "sync", "sync-design", "sync-plan", "doc-triage":
		return false, ""
	}
	fb := strings.ToLower(strings.TrimSpace(in.FiledBy))
	if fb == "tillr-triage" || fb == "mechanic" || fb == "tillr-alert-route" {
		return false, ""
	}
	id := strings.ToLower(strings.TrimSpace(in.ItemID))
	if hasAnyPrefix(id, fixItemPrefixes) || hasAnyPrefix(id, maintenanceItemPrefixes) {
		return false, ""
	}
	// When classify has already determined that all write paths are docs, a request
	// stored as category=feature at filing time (due to an untagged title) is a pure
	// doc edit rather than a code feature implementation request.
	if allDocPaths(in.WritePaths) {
		return false, ""
	}

	cat := strings.ToLower(strings.TrimSpace(in.Category))
	if cat == "" {
		cat = ClassifyCategory(CategoryInput{
			ItemID:       in.ItemID,
			Title:        in.Title,
			Seat:         in.Seat,
			Workflow:     in.Workflow,
			IntakeSource: in.IntakeSource,
			FiledBy:      in.FiledBy,
			TrunkRepair:  in.TrunkRepair,
			AllowedPaths: in.WritePaths,
		})
	}
	if cat == CategoryFix || cat == CategoryDoc {
		return false, ""
	}
	if cat == CategoryFeature {
		return true, "category=feature"
	}
	// CategoryMaintenance: allow single-scope chores/repairs, but promote multi-package
	// or new-surface work onto the roadmap-backed design path.
	if hasNewSurfaceScope(in.WritePaths) {
		return true, "new-surface scope"
	}
	if hasMultiPackageScope(in.WritePaths) {
		return true, "multi-package scope"
	}
	return false, ""
}

func normalizeRepoPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	p = path.Clean(p)
	p = strings.TrimPrefix(p, "./")
	if p == "." || p == "" {
		return ""
	}
	return p
}

func isPackMirrorPath(p string) bool {
	return strings.HasPrefix(p, "yolo-packs/tillr/files/")
}

func hasMultiPackageScope(paths []string) bool {
	pkgs := map[string]bool{}
	for _, raw := range paths {
		p := normalizeRepoPath(raw)
		if p == "" || isPackMirrorPath(p) {
			continue
		}
		if strings.HasPrefix(p, "docs/") || strings.HasSuffix(p, ".md") {
			continue
		}
		dir := path.Dir(p)
		pkgs[dir] = true
		if len(pkgs) >= 2 {
			return true
		}
	}
	return false
}

func hasNewSurfaceScope(paths []string) bool {
	hasDesign := false
	hasCode := false
	for _, raw := range paths {
		p := normalizeRepoPath(raw)
		if p == "" || isPackMirrorPath(p) {
			continue
		}
		if strings.HasPrefix(p, "docs/design/") {
			hasDesign = true
			continue
		}
		if strings.HasPrefix(p, "config/tillr/workflows/") {
			return true
		}
		if !strings.HasPrefix(p, "docs/") && !strings.HasSuffix(p, ".md") {
			hasCode = true
		}
	}
	return hasDesign && hasCode
}
