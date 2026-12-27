package evidencenorm

import (
	"regexp"
	"strings"
)

var (
	evidenceTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	evidenceDuration  = regexp.MustCompile(`\b\d+(\.\d+)?\s?(ns|µs|us|ms|s|m|h)\b`)
	evidenceSHA       = regexp.MustCompile(`\b[0-9a-f]{40}\b|\b[0-9a-f]{64}\b`)
	evidenceTempDir   = regexp.MustCompile(`/(tmp|var/folders)/[^\s:'"]+`)
)

// Normalize strips from a check's output what differs between two runs that failed
// the same way: the run's own id, timestamps, durations, full commit and digest hashes,
// and temporary directories.
func Normalize(output, runID string) string {
	if runID != "" {
		output = strings.ReplaceAll(output, runID, "<run>")
	}
	output = evidenceTimestamp.ReplaceAllString(output, "<time>")
	output = evidenceSHA.ReplaceAllString(output, "<sha>")
	output = evidenceTempDir.ReplaceAllString(output, "<tmp>")
	output = evidenceDuration.ReplaceAllString(output, "<duration>")
	lines := []string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		// The gate's watchdog note is a fact about the host, not about the candidate.
		if line == "" || strings.HasPrefix(line, "watchdog unavailable:") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
