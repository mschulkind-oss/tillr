package itemmeta

import "strings"

// Closed set of item category values (docs/design/observatory-control-room.md §5.1).
const (
	CategoryFeature     = "feature"
	CategoryFix         = "fix"
	CategoryDoc         = "doc"
	CategoryMaintenance = "maintenance"
)

// Operational milestone labels for non-roadmap items in Tier 1.
const (
	MilestoneFixer        = "Fixer"
	MilestoneRequest      = "Request"
	MilestoneUnmilestoned = "Unmilestoned"
)

var validCategories = map[string]bool{
	CategoryFeature:     true,
	CategoryFix:         true,
	CategoryDoc:         true,
	CategoryMaintenance: true,
}

// Categories returns the closed set of category values in canonical order.
func Categories() []string {
	return []string{CategoryFeature, CategoryFix, CategoryDoc, CategoryMaintenance}
}

// ValidCategory reports whether v is one of the four closed category values.
func ValidCategory(v string) bool {
	return validCategories[v]
}

// CategoryInput holds the deterministic item attributes used to classify an item's category.
type CategoryInput struct {
	ItemID       string
	Title        string
	Seat         string
	Workflow     string
	IntakeSource string
	FiledBy      string
	TrunkRepair  bool
	AllowedPaths []string
}

var fixItemPrefixes = []string{
	"fixer-main-",
	"fixer-",
	"defect-",
	"flaky-",
	"revert-main-",
	"disable-main-",
	"repair-disabled-",
	"repair-",
}

var maintenanceItemPrefixes = []string{
	"gate-budget-",
	"sync-remote-",
	"rebase-fork-",
	"chore-",
	"refactor-",
	"infra-",
	"maint-",
}

var docItemPrefixes = []string{
	"item-design-",
	"doc-",
	"docs-",
}

// ClassifyCategory deterministically classifies an item into one of the closed categories
// (fix, doc, maintenance, feature) from its attributes. It is used both at filing/sync
// time when category is not explicitly set and as a read-time fallback for historical rows.
func ClassifyCategory(in CategoryInput) string {
	id := strings.ToLower(strings.TrimSpace(in.ItemID))
	title := strings.ToLower(strings.TrimSpace(in.Title))
	seat := strings.ToLower(strings.TrimSpace(in.Seat))
	wf := strings.ToLower(strings.TrimSpace(in.Workflow))
	src := strings.ToLower(strings.TrimSpace(in.IntakeSource))
	fb := strings.ToLower(strings.TrimSpace(in.FiledBy))

	if in.TrunkRepair || hasAnyPrefix(id, fixItemPrefixes) || seat == "mechanic" || seat == "triage" || fb == "tillr-triage" || fb == "mechanic" || fb == "tillr-alert-route" {
		return CategoryFix
	}
	if hasAnyPrefix(id, maintenanceItemPrefixes) {
		return CategoryMaintenance
	}
	if src == "generated" {
		return CategoryFix
	}
	if seat == "docs" || seat == "design" || wf == "doc-triage@v1" || src == "doc-triage" || hasAnyPrefix(id, docItemPrefixes) {
		return CategoryDoc
	}
	if allDocPaths(in.AllowedPaths) {
		return CategoryDoc
	}
	if hasTitleSignal(title, []string{"fix:", "fix(", "fix ", "bugfix", "hotfix", "defect", "repair ", "flake", "flaky", "revert ", "investigate resolved watch alert", "investigate watch alert"}) {
		return CategoryFix
	}
	if hasTitleSignal(title, []string{"docs:", "doc:", "design:", "document "}) {
		return CategoryDoc
	}
	if hasTitleSignal(title, []string{"chore:", "chore ", "refactor:", "refactor ", "maintenance:", "infra:", "gate-perf", "gate perf", "ci:", "build:", "deps:", "cleanup"}) {
		return CategoryMaintenance
	}
	if hasTitleSignal(title, []string{"feat:", "feat(", "feature:", "feature ", "add ", "implement ", "introduce ", "support ", "create ", "build "}) || strings.HasPrefix(title, "new ") {
		return CategoryFeature
	}
	return CategoryFix
}

// OperationalMilestone returns roadmapMilestone when non-empty, or the operational label
// (Fixer, Request, or Unmilestoned) for non-roadmap items.
func OperationalMilestone(roadmapMilestone, category, itemID, intakeSource string, trunkRepair bool) string {
	if strings.TrimSpace(roadmapMilestone) != "" {
		return roadmapMilestone
	}
	id := strings.ToLower(strings.TrimSpace(itemID))
	if trunkRepair || category == CategoryFix || hasAnyPrefix(id, fixItemPrefixes) || strings.EqualFold(strings.TrimSpace(intakeSource), "generated") {
		return MilestoneFixer
	}
	if strings.EqualFold(strings.TrimSpace(intakeSource), "request") {
		return MilestoneRequest
	}
	return MilestoneUnmilestoned
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func hasTitleSignal(title string, signals []string) bool {
	for _, sig := range signals {
		if strings.HasPrefix(title, sig) || strings.Contains(title, " "+sig) {
			return true
		}
	}
	return false
}

func allDocPaths(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		lp := strings.ToLower(strings.TrimSpace(p))
		if lp == "" {
			return false
		}
		if strings.HasPrefix(lp, "docs/") || strings.HasPrefix(lp, "readme") || strings.HasSuffix(lp, ".md") {
			continue
		}
		return false
	}
	return true
}
