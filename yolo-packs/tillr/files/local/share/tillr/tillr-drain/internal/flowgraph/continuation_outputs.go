package flowgraph

import (
	"path/filepath"
	"sort"
	"strings"
)

// ContinuationOutputsNotice names the current run's writable output directory and each
// declared output file for a continuation of a retained node session. A read-only stage or a
// stage with declared outputs gets it; any other stage gets nothing. The prior run's output
// directory is read-only, so the notice says so, and a resumed session replaces the absolute
// output paths it carried from its earlier turn.
func ContinuationOutputsNotice(dir, priorRunID string, stage WorkflowStage) string {
	if dir == "" || (stage.Access != "read_only" && len(stage.Outputs) == 0) {
		return ""
	}
	names := make([]string, 0, len(stage.Outputs))
	for name := range stage.Outputs {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("This run's writable output directory (TILLR_OUTPUTS_DIR) is " + dir + ". Write every declared output there, replacing any output path from earlier turns:\n")
	for _, name := range names {
		b.WriteString("Output " + name + " (" + stage.Outputs[name] + "): " + filepath.Join(dir, name) + "\n")
	}
	if priorRunID != "" {
		b.WriteString("The output directory of prior run " + priorRunID + " is read-only and must not be written to.\n")
	}
	return b.String()
}
