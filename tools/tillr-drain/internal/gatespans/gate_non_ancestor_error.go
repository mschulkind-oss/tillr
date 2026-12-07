package gatespans

import (
	"fmt"
	"strings"
)

const (
	gateNonAncestorSignature    = "--base must resolve to an ancestor of --head"
	gateNonAncestorDetailPrefix = "gate precondition refused: candidate base_sha "
)

// GateNonAncestorError reports whether stderr or triage carries the gate's
// non-ancestor precondition refusal ("--base must resolve to an ancestor of --head",
// case-insensitive) while ignoring signal kills ("killed by a signal").
func GateNonAncestorError(stderr, triage string) bool {
	if strings.Contains(strings.ToLower(stderr), "killed by a signal") ||
		strings.Contains(strings.ToLower(triage), "killed by a signal") {
		return false
	}
	return strings.Contains(strings.ToLower(stderr), gateNonAncestorSignature) ||
		strings.Contains(strings.ToLower(triage), gateNonAncestorSignature)
}

func gateNonAncestorLine(stderr, triage string) string {
	for _, src := range []string{stderr, triage} {
		for _, raw := range strings.Split(src, "\n") {
			line := strings.TrimSpace(raw)
			if strings.Contains(strings.ToLower(line), gateNonAncestorSignature) {
				return line
			}
		}
	}
	if line := GateErrorLines(stderr, 3); line != "" {
		return line
	}
	return GateErrorLines(triage, 3)
}

// GateNonAncestorDetail produces a deterministic hold detail naming baseSHA, headSHA,
// the gate error line, and the restage/retry remedy.
func GateNonAncestorDetail(baseSHA, headSHA, stderr, triage string) string {
	line := gateNonAncestorLine(stderr, triage)
	if line == "" {
		line = gateNonAncestorSignature
	}
	return fmt.Sprintf(
		"%s%s is not an ancestor of head_sha %s (%s); remedy: restage the lane or run tillr drain retry",
		gateNonAncestorDetailPrefix, baseSHA, headSHA, line,
	)
}

// IsGateNonAncestorDetail reports whether detail was formatted by GateNonAncestorDetail.
func IsGateNonAncestorDetail(detail string) bool {
	return strings.HasPrefix(detail, gateNonAncestorDetailPrefix)
}
