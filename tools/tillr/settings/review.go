package settings

import (
	"path"
	"strings"
)

// DefaultComplianceDir is where a repository's own compliance rulebooks live when
// [review] compliance_dir is unset.
const DefaultComplianceDir = "config/tillr/compliance"

// Review is the optional [review] table. InScope lists repository-relative path globs or
// prefixes that restrict landing review; when it is empty every path is in scope unless
// OutOfScope matches it. ComplianceDir is empty when unset; use ComplianceRulebookDir.
type Review struct {
	InScope       []string
	OutOfScope    []string
	ComplianceDir string
}

// ComplianceRulebookDir returns the configured rulebook directory, or DefaultComplianceDir.
func (s Settings) ComplianceRulebookDir() string {
	if s.Review.ComplianceDir == "" {
		return DefaultComplianceDir
	}
	return s.Review.ComplianceDir
}

// InLandingScope reports whether landing review covers the repository-relative path:
// out_of_scope always excludes, and a non-empty in_scope must match.
func (r Review) InLandingScope(p string) bool {
	if MatchPath(r.OutOfScope, p) {
		return false
	}
	if len(r.InScope) == 0 {
		return true
	}
	return MatchPath(r.InScope, p)
}

func scopePatterns(value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		str, ok := item.(string)
		if !ok || !ValidPathGlob(str) {
			return nil, false
		}
		out = append(out, str)
	}
	return out, true
}

// ValidPathGlob checks a repository-relative path glob or prefix: no absolute paths, no
// ".." or empty segments, nothing in .git, no backslashes and no malformed segment glob.
// A trailing "/" is allowed and means a directory prefix.
func ValidPathGlob(pattern string) bool {
	if pattern == "" || strings.Contains(pattern, "\\") || strings.HasPrefix(pattern, "/") {
		return false
	}
	segs := strings.Split(strings.TrimSuffix(pattern, "/"), "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || (i == 0 && seg == ".git") {
			return false
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// MatchPath reports whether the slash-separated repository-relative path matches any
// pattern. "**" matches any number of whole segments, other segments follow path.Match,
// and a pattern also matches everything beneath a directory it matches, so a pattern with
// no glob characters is a prefix.
func MatchPath(patterns []string, p string) bool {
	for _, pattern := range patterns {
		if matchOne(pattern, p) {
			return true
		}
	}
	return false
}

func matchOne(pattern, p string) bool {
	pattern = strings.TrimSuffix(pattern, "/")
	if pattern == "" {
		return false
	}
	segs := strings.Split(pattern, "/")
	parts := strings.Split(p, "/")
	for n := 1; n <= len(parts); n++ {
		if matchSegments(segs, parts[:n]) {
			return true
		}
	}
	return false
}

func matchSegments(pat, parts []string) bool {
	if len(pat) == 0 {
		return len(parts) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(parts); i++ {
			if matchSegments(pat[1:], parts[i:]) {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], parts[0])
	return err == nil && ok && matchSegments(pat[1:], parts[1:])
}
