package gatespans

import (
	"fmt"
	"strings"
)

const (
	gateHeadNotCheckedOutSignature = "--head is not checked out"
	gateHeadUnresolvedFragment     = "--head "
	gateHeadUnresolvedWord         = "could not be resolved"
	gatePreconditionDetailPrefix   = "gate precondition refused: candidate head_sha "
)

// gatePreconditionLine reports the first line of src carrying a head precondition
// refusal: "--head is not checked out", or a "--head ... could not be resolved" message.
func gatePreconditionLine(src string) string {
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		if strings.Contains(lower, gateHeadNotCheckedOutSignature) ||
			(strings.Contains(lower, gateHeadUnresolvedFragment) && strings.Contains(lower, gateHeadUnresolvedWord)) {
			return line
		}
	}
	return ""
}

// GatePreconditionError reports whether stderr or triage carries a deterministic
// candidate-binding refusal the gate makes before any verdict exists: "--head is not
// checked out" or an unresolvable "--head" (case-insensitive). Signal kills are never
// preconditions.
func GatePreconditionError(stderr, triage string) bool {
	if strings.Contains(strings.ToLower(stderr), "killed by a signal") ||
		strings.Contains(strings.ToLower(triage), "killed by a signal") {
		return false
	}
	return gatePreconditionLine(stderr) != "" || gatePreconditionLine(triage) != ""
}

// GatePreconditionDetail produces a deterministic hold detail naming headSHA (and
// baseSHA), the gate's refusal line, and the restage/retry remedy.
func GatePreconditionDetail(baseSHA, headSHA, stderr, triage string) string {
	line := gatePreconditionLine(stderr)
	if line == "" {
		line = gatePreconditionLine(triage)
	}
	if line == "" {
		line = gateHeadNotCheckedOutSignature
	}
	return fmt.Sprintf(
		"%s%s (base_sha %s) cannot be judged as checked out: %s; remedy: restage the lane or run tillr drain retry",
		gatePreconditionDetailPrefix, headSHA, baseSHA, line,
	)
}
