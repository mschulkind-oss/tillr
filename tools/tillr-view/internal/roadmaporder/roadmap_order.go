// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 4.3
package roadmaporder

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-item/docshare"
)

var (
	roadmapLinkPattern    = regexp.MustCompile(`\]\(([^)\s]+)(?:\s+(?:"([^"]*)"|'([^']*)'))?\s*\)`)
	roadmapHeadingPattern = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	roadmapFencePattern   = regexp.MustCompile("^[ \t]{0,3}(```|~~~)")
	roadmapParked         = []string{"Icebox", "Exploration"}
	roadmapExcluded       = []string{"What this page does not cover", "What this file does not cover", "Reference"}
)

// RoadmapDesignOrder is the ordered list of designs the mirrored roadmaps link outside their
// Icebox, in the order tillr-item's sync routes them (collectRoutedDesigns): each roadmap's
// links in file order, first mention only, then the roadmaps interleaved one entry at a time.
// scope names the selected roadmap files; nil means every `docs/**/roadmap.md`. This is the
// view's own copy of that rule, because importing tillr-item's package would register its
// tables in every store this program opens.
func RoadmapDesignOrder(docs []docshare.Document, scope []string) []string {
	return RoadmapDesignOrderWithDirs(docs, scope, nil)
}

// RoadmapDesignOrderWithDirs is RoadmapDesignOrder with an explicit designDirs list
// (nil defaults to ["docs/design/"], matching [sync] design_dirs in .tillr.toml).
func RoadmapDesignOrderWithDirs(docs []docshare.Document, scope, designDirs []string) []string {
	if designDirs == nil {
		designDirs = []string{"docs/design/"}
	}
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
				if isReferenceLinkTitle(m) {
					continue
				}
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
				if !hasDesignStage(doc.Content) && !inDesignDir(target, designDirs) {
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

func isReferenceLinkTitle(m []string) bool {
	if len(m) < 4 {
		return false
	}
	title := m[2]
	if title == "" {
		title = m[3]
	}
	return strings.EqualFold(strings.TrimSpace(title), "reference")
}

func inDesignDir(target string, dirs []string) bool {
	target = path.Clean(filepath.ToSlash(target))
	for _, d := range dirs {
		d = strings.TrimSpace(filepath.ToSlash(d))
		if d == "" {
			continue
		}
		d = path.Clean(d)
		if d == "." {
			continue
		}
		prefix := strings.TrimSuffix(d, "/") + "/"
		if strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return false
}

func hasDesignStage(content []byte) bool {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return false
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			return false
		}
		if !strings.HasPrefix(line, "stage:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "stage:"))
		if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		if len(value) >= 2 && ((value[0] == '\'' && value[len(value)-1] == '\'') || (value[0] == '"' && value[len(value)-1] == '"')) {
			value = value[1 : len(value)-1]
		}
		return value != ""
	}
	return false
}
