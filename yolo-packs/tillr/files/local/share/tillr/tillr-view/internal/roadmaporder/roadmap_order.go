// Architecture and invariants: docs/design/tillr-per-step-question-holds.md Section 5.3
package roadmaporder

import (
	"path"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-item/docshare"
)

var (
	roadmapLinkPattern    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	roadmapHeadingPattern = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	roadmapFencePattern   = regexp.MustCompile("^[ \t]{0,3}(```|~~~)")
	roadmapParked         = []string{"Icebox", "Exploration"}
	roadmapExcluded       = []string{"What this page does not cover", "What this file does not cover"}
)

// RoadmapDesignOrder is the ordered list of designs the mirrored roadmaps link outside their
// Icebox, in the order tillr-item's sync routes them (collectRoutedDesigns): each roadmap's
// links in file order, first mention only, then the roadmaps interleaved one entry at a time.
// scope names the selected roadmap files; nil means every `docs/**/roadmap.md`. This is the
// view's own copy of that rule, because importing tillr-item's package would register its
// tables in every store this program opens.
func RoadmapDesignOrder(docs []docshare.Document, scope []string) []string {
	byPath := make(map[string]docshare.Document, len(docs))
	for _, d := range docs {
		byPath[d.Path] = d
	}
	isRoadmap := func(file string) bool {
		if len(scope) > 0 {
			for _, s := range scope {
				if s == file {
					return true
				}
			}
			return false
		}
		return strings.HasPrefix(file, "docs/") && path.Base(file) == "roadmap.md"
	}
	var roadmaps []docshare.Document
	for _, d := range docs {
		if isRoadmap(d.Path) {
			roadmaps = append(roadmaps, d)
		}
	}
	// docs arrive sorted by path; a selection keeps the flag order.
	if len(scope) > 0 {
		ordered := roadmaps[:0:0]
		for _, s := range scope {
			for _, d := range roadmaps {
				if d.Path == s {
					ordered = append(ordered, d)
				}
			}
		}
		roadmaps = ordered
	}
	var spines [][]string
	seen := map[string]bool{}
	for _, rm := range roadmaps {
		var spine []string
		parkedDepth, excludedDepth := 0, 0
		inFence := false
		for _, line := range strings.Split(string(rm.Content), "\n") {
			if roadmapFencePattern.MatchString(line) {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if h := roadmapHeadingPattern.FindStringSubmatch(line); h != nil {
				depth, title := len(h[1]), strings.TrimSpace(h[2])
				if parkedDepth != 0 && depth <= parkedDepth {
					parkedDepth = 0
				}
				if excludedDepth != 0 && depth <= excludedDepth {
					excludedDepth = 0
				}
				for _, name := range roadmapParked {
					if strings.HasPrefix(title, name) && parkedDepth == 0 {
						parkedDepth = depth
					}
				}
				for _, name := range roadmapExcluded {
					if strings.HasPrefix(title, name) && excludedDepth == 0 {
						excludedDepth = depth
					}
				}
			}
			if parkedDepth != 0 || excludedDepth != 0 {
				continue
			}
			for _, m := range roadmapLinkPattern.FindAllStringSubmatch(line, -1) {
				target := roadmapLinkTarget(rm.Path, m[1])
				if target == "" || !strings.HasPrefix(target, "docs/") || seen[target] || isRoadmap(target) {
					continue
				}
				doc, exists := byPath[target]
				if !exists {
					continue
				}
				if strings.HasSuffix(target, "-plan.md") {
					if _, paired := byPath[strings.TrimSuffix(target, "-plan.md")+".md"]; paired {
						continue
					}
				}
				if strings.HasPrefix(target, "docs/reference/") && !strings.HasPrefix(string(doc.Content), "---") {
					continue
				}
				seen[target] = true
				spine = append(spine, target)
			}
		}
		spines = append(spines, spine)
	}
	var order []string
	for i := 0; ; i++ {
		more := false
		for _, spine := range spines {
			if i < len(spine) {
				more = true
				order = append(order, spine[i])
			}
		}
		if !more {
			return order
		}
	}
}

func roadmapLinkTarget(file, target string) string {
	if strings.Contains(target, ":") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "/") {
		return ""
	}
	target, _, _ = strings.Cut(target, "#")
	return path.Clean(path.Join(path.Dir(file), target))
}
