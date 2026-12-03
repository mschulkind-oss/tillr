package desk

import (
	"regexp"
	"strings"
)

var sectionHeading = regexp.MustCompile(`^(#{1,6})\s`)

// BlockSection answers the section that holds the item block with id: from the nearest
// heading above its directive to the next heading of the same or a higher level, outside
// code fences.
func BlockSection(raw, id string) (string, bool) {
	lines := strings.Split(raw, "\n")
	marker := `<!-- tillr: item id="` + id + `"`
	levels := make([]int, len(lines))
	at, inFence := -1, false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := sectionHeading.FindStringSubmatch(line); m != nil {
			levels[i] = len(m[1])
		}
		if at < 0 && strings.HasPrefix(trimmed, marker) {
			at = i
		}
	}
	if at < 0 {
		return "", false
	}
	start := -1
	for i := at; i >= 0; i-- {
		if levels[i] > 0 {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := at + 1; i < len(lines); i++ {
		if levels[i] > 0 && levels[i] <= levels[start] {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}
