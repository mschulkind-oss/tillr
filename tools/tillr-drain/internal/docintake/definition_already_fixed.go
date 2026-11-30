package docintake

import (
	"regexp"
	"strings"
)

var (
	alreadyFixedPhrase = regexp.MustCompile(`(?i)\balready\s+(?:fixed|fixes|resolved|resolves|landed|implemented|implements|covered|covers|addressed|addresses|applied|patched|present|there|on\s+(?:the\s+)?(?:base|trunk|main))\b`)
	fixAlreadyPhrase   = regexp.MustCompile(`(?i)\b(?:fix|change|patch|work)\s+(?:is\s+)?already\s+(?:in|on|present|there|applied|landed|merged|committed)\b`)
	hexCommitSpan      = regexp.MustCompile(`[0-9a-fA-F]{7,40}`)
)

// EvidenceClaimsAlreadyFixed reports whether a definition obstacle's EVIDENCE
// states that the requested fix is already present on the base. It excludes
// plan-wrong obstacles and unrelated tree-contradiction evidence (such as a
// commit that removed a flag).
func EvidenceClaimsAlreadyFixed(evidence string) bool {
	trimmed := strings.TrimSpace(evidence)
	if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "plan-wrong:") {
		return false
	}
	return alreadyFixedPhrase.MatchString(trimmed) || fixAlreadyPhrase.MatchString(trimmed)
}

func isCommitBoundaryWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// EvidenceCommits extracts candidate git commit hashes (7-40 hex characters)
// from obstacle evidence text, skipping hex substrings embedded in hyphenated
// or underscored identifiers such as item-request-3a0ae4fd31.
func EvidenceCommits(evidence string) []string {
	matches := hexCommitSpan.FindAllStringIndex(evidence, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	var out []string
	for _, m := range matches {
		start, end := m[0], m[1]
		if start > 0 && isCommitBoundaryWordChar(evidence[start-1]) {
			continue
		}
		if end < len(evidence) && isCommitBoundaryWordChar(evidence[end]) {
			continue
		}
		sha := strings.ToLower(evidence[start:end])
		if seen[sha] {
			continue
		}
		seen[sha] = true
		out = append(out, sha)
	}
	return out
}

// ClaimCheck is the outcome of the read-only closing check behind an
// already-on-trunk claim. Neither field set means the check could not run, and the
// claim settles nothing.
type ClaimCheck struct {
	Resolved bool
	Unmet    string
}
