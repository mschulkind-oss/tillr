package procgroup

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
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

// A direct kill with a zero or negative pid belongs only in this package.
var directGroupKill = regexp.MustCompile(`syscall\.Kill\(\s*(-|0\s*,)`)

func TestNoDirectGroupKillOutsideHelper(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "node_modules" || n == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.Contains(filepath.ToSlash(path), "/tillr/procgroup/") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if directGroupKill.MatchString(line) {
				rel, _ := filepath.Rel(root, path)
				offenders = append(offenders, rel+":"+strings.TrimSpace(line)+" (line "+itoa(i+1)+")")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("direct group kill outside tools/tillr/procgroup; use procgroup.Signal/Kill:\n%s", strings.Join(offenders, "\n"))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}
