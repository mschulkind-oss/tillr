package triage

import (
	"fmt"
	"regexp"
	"strings"
)

// InventedOutputKind is the obstacle kind a classify scout invents for a read-only declared
// output. It is not one of the closed kinds, so it is rejected as a kind, but the report is
// still a declared-output write fault: it routes as a mechanical runtime fault, not an owner
// obstacle (docs/design/classify-output-read-only-handling.md, D-COR2).
const InventedOutputKind = "delivery-output-read-only"

// classifyWriteFailure is a phrase that reports a failed write rather than a question about
// output. A bare "read-only" is not enough: a valid obstacle may ask about read-only output.
var classifyWriteFailure = []string{
	"cannot write", "could not write", "unable to write", "failed to write",
	"read-only file system", "read-only filesystem", "erofs", "permission denied",
	"not writable", "unwritable", "is read-only", "are read-only",
}

// classifyOutputRef names the declared output or its directory: the delivery file, the
// TILLR_OUTPUTS_DIR variable, the output directory, or the run's artifacts path.
var classifyOutputRef = regexp.MustCompile(`(?i)\bdelivery(\.json)?\b|tillr_outputs_dir|outputs? director|/artifacts\b`)

// IsClassifyOutputWrite answers whether a parsed classify obstacle reports that its declared
// output could not be written. It matches the obstacle's own fields: a write-failure phrase
// and a reference to the declared output in the same report. The invented kind counts on its
// own. A valid obstacle about something else keeps its existing route.
func IsClassifyOutputWrite(o Obstacle) bool {
	if o.Kind == InventedOutputKind {
		return true
	}
	var parts []string
	for _, value := range o.Fields {
		parts = append(parts, value)
	}
	text := strings.ToLower(strings.Join(parts, "\n"))
	if !containsAnyText(text, classifyWriteFailure) {
		return false
	}
	return classifyOutputRef.MatchString(text)
}

func containsAnyText(text string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// ClosedKindsText renders the closed obstacle kinds with the fields each requires, for a brief
// or a restart notice.
func ClosedKindsText() string {
	var kinds []string
	for _, kind := range ObstacleKinds() {
		var fields []string
		for _, name := range ObstacleRequired[kind] {
			fields = append(fields, "`"+name+":`")
		}
		kinds = append(kinds, fmt.Sprintf("`%s` (%s)", kind, strings.Join(fields, ", ")))
	}
	return strings.Join(kinds, "; ")
}

// ClassifyStopConditions is the stop-conditions section of a classify scout's brief. It names
// the closed obstacle contract so the scout does not invent kinds, and states that a
// declared-output write failure is a tooling obstacle.
func ClassifyStopConditions() string {
	return "## Stop conditions\n\nIf an obstacle prevents classifying delivery, end with `RESULT: blocked` and one `" + ObstacleField + ": <kind>` line with its required fields. " +
		"The kinds are closed: " + ClosedKindsText() + ". " +
		"Any other kind, such as `" + InventedOutputKind + "`, is rejected. " +
		"A failure to write the declared delivery file under `TILLR_OUTPUTS_DIR` is a `" + ObstacleTooling + "` obstacle, never `" + ObstacleOwner + "`; the target worktree stays read-only.\n"
}
