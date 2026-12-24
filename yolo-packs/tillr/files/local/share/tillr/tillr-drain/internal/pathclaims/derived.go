package pathclaims

import (
	"path"
	"strings"
)

// DerivedPaths is the trusted set of repository paths a declared land regenerator writes
// (D-FP11). The zero value removes nothing.
type DerivedPaths struct{ patterns []string }

// NewDerivedPaths answers the exclusion set for patterns, which the settings reader has
// already normalized. The planner may leave a path out of a conflict set only when the
// lander regenerates it, so an unknown revision, two different revisions or a pattern that
// cannot be read removes nothing at all rather than part of the list.
func NewDerivedPaths(plannerRevision, landerRevision string, patterns []string) DerivedPaths {
	if plannerRevision == "" || plannerRevision != landerRevision {
		return DerivedPaths{}
	}
	for _, pattern := range patterns {
		if !validDerivedPattern(pattern) {
			return DerivedPaths{}
		}
	}
	return DerivedPaths{patterns: append([]string(nil), patterns...)}
}

func validDerivedPattern(pattern string) bool {
	if pattern == "" || path.IsAbs(pattern) || path.Clean(pattern) != pattern {
		return false
	}
	named := false
	for _, segment := range strings.Split(pattern, "/") {
		if segment == ".." || segment == "." {
			return false
		}
		if _, err := path.Match(segment, ""); err != nil {
			return false
		}
		named = named || segment != "**"
	}
	return named // a pattern of nothing but "**" names the repository root
}

// Remove answers paths without the derived ones, in order.
func (d DerivedPaths) Remove(paths []string) []string {
	if len(d.patterns) == 0 {
		return paths
	}
	var kept []string
	for _, p := range paths {
		if !d.matches(p) {
			kept = append(kept, p)
		}
	}
	return kept
}

func (d DerivedPaths) matches(p string) bool {
	segments := strings.Split(p, "/")
	for _, pattern := range d.patterns {
		if matchSegments(strings.Split(pattern, "/"), segments) {
			return true
		}
	}
	return false
}

// matchSegments matches one path against one pattern, where "**" spans any number of
// segments and every other segment follows path.Match.
func matchSegments(pattern, segments []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for skip := 0; skip <= len(segments); skip++ {
				if matchSegments(pattern[1:], segments[skip:]) {
					return true
				}
			}
			return false
		}
		if len(segments) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], segments[0]); err != nil || !ok {
			return false
		}
		pattern, segments = pattern[1:], segments[1:]
	}
	return len(segments) == 0
}
