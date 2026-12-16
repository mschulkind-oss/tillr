package gatespans

import (
	"fmt"
	"strings"
)

// gateCheckDeclarationSignature is the installed gate's refusal to read a check declaration
// in the candidate's tree. A candidate based on an older trunk carries declarations the
// installed gate no longer accepts (for example a heavy check without timeout_ms), and the
// same installed gate answers the same on every pass.
const gateCheckDeclarationSignature = "could not judge: check declaration "

// GateCheckDeclarationError reports whether stderr or triage carries the gate's check
// declaration refusal, ignoring signal kills ("killed by a signal"), as GateNonAncestorError does.
func GateCheckDeclarationError(stderr, triage string) bool {
	if strings.Contains(strings.ToLower(stderr), "killed by a signal") ||
		strings.Contains(strings.ToLower(triage), "killed by a signal") {
		return false
	}
	return strings.Contains(strings.ToLower(stderr), gateCheckDeclarationSignature) ||
		strings.Contains(strings.ToLower(triage), gateCheckDeclarationSignature)
}

// GateCheckDeclarationDetail produces the deterministic hold detail for a candidate whose
// check declarations the installed gate refused: the refusing line and the remedy.
func GateCheckDeclarationDetail(headSHA, stderr, triage string) string {
	line := gateCheckDeclarationSignature
	for _, src := range []string{stderr, triage} {
		for _, raw := range strings.Split(src, "\n") {
			text := strings.TrimSpace(raw)
			if strings.Contains(strings.ToLower(text), gateCheckDeclarationSignature) {
				line = text
				break
			}
		}
	}
	return fmt.Sprintf(
		"gate check declarations refused for head_sha %s (%s); the candidate's base predates the declarations the installed gate accepts; remedy: rebase the candidate onto the current trunk and restage the lane",
		headSHA, line,
	)
}
