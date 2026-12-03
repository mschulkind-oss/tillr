package steps

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

const (
	// RunStderrFile holds the run face's diagnostics, not the adapter's stream.
	RunStderrFile = "run.stderr"
	// RunRecordFile holds the record the run face prints on stdout.
	RunRecordFile = "run.record.json"
)

// RunOutputDir is where a run's per-run output files live: the run's record
// directory under root, or a ".runs" directory under laneRoot when the caller
// has no repository (it still needs per-run files, not pipes).
func RunOutputDir(root, laneRoot, runID string) string {
	if root != "" {
		return drainmodel.RunDir(root, runID)
	}
	return filepath.Join(laneRoot, ".runs", runID)
}

// RunOutputFiles is where Run puts the face's two streams. Run creates both
// before it starts the face, and the face and every descendant that inherits
// them hold them open for writing while they live.
func RunOutputFiles(root, laneRoot, runID string) []string {
	dir := RunOutputDir(root, laneRoot, runID)
	return []string{filepath.Join(dir, RunRecordFile), filepath.Join(dir, RunStderrFile)}
}

// RunOutputTail reads only the bounded end of the diagnostics. Older launchers
// recorded none; only that absence is normal, not other filesystem failures.
func RunOutputTail(dir string) (string, error) {
	path := filepath.Join(dir, RunStderrFile)
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "no output recorded", nil
	}
	if err != nil {
		return "", drainmodel.Externalf("reading run output %s: %v", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", drainmodel.Externalf("reading run output %s: %v", path, err)
	}
	var tail drainmodel.StderrTail
	var reader io.Reader = file
	if offset := info.Size() - drainmodel.StderrTailBytes; offset > 0 {
		// Seek one byte earlier so a cut that already lands on a line boundary
		// consumes that newline and keeps the complete line starting at offset.
		if _, err := file.Seek(offset-1, io.SeekStart); err != nil {
			return "", drainmodel.Externalf("reading run output %s: %v", path, err)
		}
		tail.Dropped = true
		buffered := bufio.NewReader(file)
		if _, err := buffered.ReadBytes('\n'); err != nil && !errors.Is(err, io.EOF) {
			return "", drainmodel.Externalf("reading run output %s: %v", path, err)
		}
		reader = buffered
	}
	if _, err := io.Copy(&tail, reader); err != nil {
		return "", drainmodel.Externalf("reading run output %s: %v", path, err)
	}
	return tail.String(), nil
}
