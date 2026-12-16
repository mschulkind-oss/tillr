package procgroup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func record(t *testing.T) *[]int {
	t.Helper()
	var calls []int
	restore := SwapKillForTest(func(pid int, _ syscall.Signal) error {
		calls = append(calls, pid)
		return nil
	})
	t.Cleanup(restore)
	return &calls
}

func TestSignalRefusesUnsafeGroups(t *testing.T) {
	calls := record(t)
	own, _ := syscall.Getpgid(0)
	parent, _ := syscall.Getpgid(os.Getppid())
	for _, pgid := range []int{1, 0, -1, -5, own, parent} {
		if err := Kill(pgid); !errors.Is(err, ErrRefused) {
			t.Errorf("Kill(%d) = %v, want ErrRefused", pgid, err)
		}
		if err := Signal(pgid, 0); !errors.Is(err, ErrRefused) {
			t.Errorf("Signal(%d, 0) = %v, want ErrRefused", pgid, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("signals were sent: %v", *calls)
	}
}

func TestSignalSendsToOtherGroup(t *testing.T) {
	calls := record(t)
	pgid := 1 << 22
	if err := Kill(pgid); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != -pgid {
		t.Fatalf("calls = %v, want [%d]", *calls, -pgid)
	}
}

func TestKillOwnGroupRefusesWithoutOwnSession(t *testing.T) {
	calls := record(t)
	if LeadsOwnSession() {
		t.Skip("test process leads its own session")
	}
	if err := KillOwnGroup(); !errors.Is(err, ErrNotSessionLeader) {
		t.Fatalf("KillOwnGroup = %v, want ErrNotSessionLeader", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("signals were sent: %v", *calls)
	}
}

func TestKillOwnGroupSignalsOwnGroupWhenLeader(t *testing.T) {
	calls := record(t)
	oldPid, oldSid, oldPgid := getpid, getsid, getpgid
	t.Cleanup(func() { getpid, getsid, getpgid = oldPid, oldSid, oldPgid })
	getpid = func() int { return 4242 }
	getsid = func(int) (int, error) { return 4242, nil }
	getpgid = func(int) (int, error) { return 4242, nil }
	if err := KillOwnGroup(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != -4242 {
		t.Fatalf("calls = %v", *calls)
	}
}

// TestNoDirectGroupKillOutsideHelper fails on any raw syscall.Kill or unix.Kill under tools/ that
// the call rules forbid (see ScanRawKills), in production and test files alike.
func TestNoDirectGroupKillOutsideHelper(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	findings, err := ScanRawKills(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) > 0 {
		var lines []string
		for _, f := range findings {
			lines = append(lines, f.String())
		}
		t.Fatalf("raw kill outside tools/tillr/procgroup and tools/tillr/proctest:\n%s", strings.Join(lines, "\n"))
	}
}
