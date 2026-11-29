package shards

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// GuardMain reached without its own session must refuse and signal nothing,
// even though its lifeline is already closed (which is what triggers the kill).
func TestGuardMainRefusesWithoutOwnSession(t *testing.T) {
	if procgroup.LeadsOwnSession() {
		t.Skip("test process leads its own session")
	}
	var sent []int
	restore := procgroup.SwapKillForTest(func(pid int, _ syscall.Signal) error {
		sent = append(sent, pid)
		return nil
	})
	defer restore()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close() // lifeline already closed: EOF on first read
	defer r.Close()

	if code := GuardMain(int(r.Fd()), []string{"true"}); code != GuardRefusedExit {
		t.Fatalf("GuardMain = %d, want %d", code, GuardRefusedExit)
	}
	time.Sleep(100 * time.Millisecond) // a lifeline goroutine, if started, would have fired
	if len(sent) != 0 {
		t.Fatalf("signals sent: %v", sent)
	}
}

func TestKillGroupRefusesUnsafeGroups(t *testing.T) {
	var sent []int
	restore := procgroup.SwapKillForTest(func(pid int, _ syscall.Signal) error {
		sent = append(sent, pid)
		return nil
	})
	defer restore()
	own, _ := syscall.Getpgid(0)
	for _, g := range []int{1, 0, -1, own} {
		KillGroup(g)
	}
	if len(sent) != 0 {
		t.Fatalf("signals sent: %v", sent)
	}
}
