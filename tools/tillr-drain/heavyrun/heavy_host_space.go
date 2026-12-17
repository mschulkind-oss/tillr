package heavyrun

import (
	"os"
	"strings"
)

// hostNoSpaceText is the ENOSPC text a proof's output carries when the host ran out of space.
const hostNoSpaceText = "no space left on device"

// heavyHostNoSpace reports whether a failing heavy check was cut short by the host running out
// of space. Such a failure is environmental: no commit caused it, so it cannot be attributed.
// Every piece of evidence is inspected (detail, triage log, full-output log): ENOSPC present
// in any one of them is enough, even when another readable log is clean.
func heavyHostNoSpace(check HeavyCheck) bool {
	if strings.Contains(check.Detail, hostNoSpaceText) {
		return true
	}
	for _, logPath := range []string{check.LogRef, check.LogPath} {
		if logPath == "" {
			continue
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), hostNoSpaceText) {
			return true
		}
	}
	return false
}
