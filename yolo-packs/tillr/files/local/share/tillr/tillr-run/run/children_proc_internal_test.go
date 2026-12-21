package run

import (
	"path/filepath"
	"testing"
)

func TestScanOwnedRunProcessesWithoutProcfsFindsNothing(t *testing.T) {
	saved := procRoot
	t.Cleanup(func() { procRoot = saved })
	procRoot = filepath.Join(t.TempDir(), "proc")

	procs, err := scanOwnedRunProcesses(execMark{execID: "no-such-exec"}, true)
	if err != nil {
		t.Fatalf("scanOwnedRunProcesses without procfs: %v", err)
	}
	if len(procs) != 0 {
		t.Fatalf("scanOwnedRunProcesses without procfs = %+v, want none", procs)
	}
}
