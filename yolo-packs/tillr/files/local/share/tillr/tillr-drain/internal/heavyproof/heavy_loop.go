package heavyproof

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
)

func HeavyStatusLine(status gatespans.HeavyStatus) string {
	return fmt.Sprintf("green=%s proved_age=%s %s", boundary.ShortSHA(status.GreenCommit), heavy.ProofAge(status, time.Now()), heavyStatusFacts(status))
}

// HeavyStatusProofKey is the status line without the proof age. The age advances with the
// clock, so a log deduplicated on the rendered line would repeat an unchanged proof each tick.
func HeavyStatusProofKey(status gatespans.HeavyStatus) string {
	return fmt.Sprintf("green=%s %s", boundary.ShortSHA(status.GreenCommit), heavyStatusFacts(status))
}

func heavyStatusFacts(status gatespans.HeavyStatus) string {
	return fmt.Sprintf("landings_since=%d heavy=%s unavailable=%s failing=%s disabled=%d", status.LandingsSince, status.Result, strings.Join(HeavyIDs(status.UnavailableChecks), ","), strings.Join(HeavyIDs(status.FailingChecks), ","), status.DisabledCount)
}

func HeavyIDs(checks []gatespans.HeavyCheck) []string {
	ids := []string{}
	for _, check := range checks {
		ids = append(ids, check.CheckID)
	}
	return ids
}

// LegacyLogTail is the part of a check's log a brief quotes: the last failing lines
// (test names, panics, the runner's own FAIL) and then the log's final lines, in file
// order, each once. It is bounded; the whole file stays on disk.
func LegacyLogTail(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return "(the log could not be read: " + err.Error() + ")"
	}
	defer file.Close()
	const window = 64 << 10
	info, err := file.Stat()
	if err != nil {
		return "(the log could not be read: " + err.Error() + ")"
	}
	start := info.Size() - window
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(buf, start); err != nil && err != io.EOF {
		return "(the log could not be read: " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line is cut mid-way
	}
	const failing, ending = 15, 5
	keep := map[int]bool{}
	picked := 0
	for i := len(lines) - 1; i >= 0 && picked < failing; i-- {
		if strings.Contains(lines[i], "FAIL") || strings.Contains(lines[i], "panic:") {
			keep[i] = true
			picked++
		}
	}
	for i := max(0, len(lines)-ending); i < len(lines); i++ {
		keep[i] = true
	}
	out := []string{}
	for i, line := range lines {
		if keep[i] {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
