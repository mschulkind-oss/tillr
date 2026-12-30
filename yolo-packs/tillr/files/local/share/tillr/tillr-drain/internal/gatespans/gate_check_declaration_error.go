package gatespans

import (
	"fmt"
	"strings"
)

// gateCheckDeclarationSignatures are the installed gate's deterministic refusals when a
// candidate's check declarations are missing, empty, unreadable, or incompatible with the
// installed gate (for example, branched before tools/gate/checks/ existed, or carrying an
// older heavy check without timeout_ms).
var gateCheckDeclarationSignatures = []string{
	"could not judge: check declaration ",
	"could not judge: check directory ",
	"could not judge: reading check directory ",
	"could not judge: reading the check registry: ",
	"timeout_ms is required for tier ",
	"budget_ms is required for tier ",
}

func matchGateCheckDeclarationSignature(text string) bool {
	lower := strings.ToLower(text)
	for _, sig := range gateCheckDeclarationSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

// GateCheckDeclarationError reports whether stderr or triage carries the gate's check
// declaration refusal, ignoring signal kills ("killed by a signal"), as GateNonAncestorError does.
func GateCheckDeclarationError(stderr, triage string) bool {
	if strings.Contains(strings.ToLower(stderr), "killed by a signal") ||
		strings.Contains(strings.ToLower(triage), "killed by a signal") {
		return false
	}
	return matchGateCheckDeclarationSignature(stderr) || matchGateCheckDeclarationSignature(triage)
}

// GateCheckDeclarationDetail produces the deterministic hold detail for a candidate whose
// check declarations the installed gate refused: the refusing line and the remedy.
func GateCheckDeclarationDetail(headSHA, stderr, triage string) string {
	line := gateCheckDeclarationSignatures[0]
	for _, src := range []string{stderr, triage} {
		for _, raw := range strings.Split(src, "\n") {
			text := strings.TrimSpace(raw)
			if matchGateCheckDeclarationSignature(text) {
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
