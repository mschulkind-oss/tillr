//go:build darwin

package heavyrun

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestHeavyProcessDisappearedHandlesDarwinSysctlErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		gone bool
	}{
		{"no error", nil, false},
		{"absent proc entry", os.ErrNotExist, true},
		{"raw vanished process", unix.ESRCH, true},
		{"sysctl EIO for exited pid", unix.EIO, true},
		{"wrapped sysctl EIO", fmt.Errorf("sysctl: %w", unix.EIO), true},
		{"permission denied", unix.EACCES, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := heavyProcessDisappeared(tc.err); got != tc.gone {
				t.Fatalf("heavyProcessDisappeared(%v) = %t, want %t", tc.err, got, tc.gone)
			}
		})
	}
}

func TestOwnedHeavyProcesses(t *testing.T) {
	all := map[int]HeavyProcess{
		1:  {PID: 1, Parent: 0},
		10: {PID: 10, Parent: 1},  // self
		11: {PID: 11, Parent: 10}, // direct child
		12: {PID: 12, Parent: 11}, // grandchild
		20: {PID: 20, Parent: 1},  // unrelated sibling
		30: {PID: 30, Parent: 31}, // cycle outside self
		31: {PID: 31, Parent: 30},
	}
	owned := ownedHeavyProcesses(all, 10)
	got := map[int]bool{}
	for _, p := range owned {
		got[p.PID] = true
	}
	if len(got) != 2 || !got[11] || !got[12] {
		t.Fatalf("ownedHeavyProcesses = %v, want PIDs 11 and 12", owned)
	}
}
