//go:build linux

package heavyrun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// A descendant that changes directory out of the checkout but keeps a checkout file open
// still uses the checkout, so its supervisor's exit does not confirm cleanup.
func TestCheckoutHoldersCountsSurvivorThatChangedDirectory(t *testing.T) {
	checkout := t.TempDir()
	file := filepath.Join(checkout, "held")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Open the checkout file on fd 3, move to /, then wait; readiness is the stderr line.
	cmd := exec.Command("sh", "-c", "exec 3<"+file+"; cd /; echo ready >&2; exec sleep 1000")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	buf := make([]byte, 6)
	if _, err := stderr.Read(buf); err != nil || string(buf) != "ready\n" {
		t.Fatalf("readiness=%q err=%v", buf, err)
	}
	holders, err := checkoutHolders(HeavyCleanupMarker{PID: 2147483646, StartTicks: "1", Checkout: checkout})
	if err != nil {
		t.Fatal(err)
	}
	if !containsPid(holders, cmd.Process.Pid) {
		t.Fatalf("holders=%v, want survivor %d that holds a checkout descriptor", holders, cmd.Process.Pid)
	}
}

// A descendant of the proof that changed directory, closed every checkout descriptor, and
// is not in the supervisor's group is still the proof's: its owner token keeps the checkout.
func TestCheckoutHoldersCountsOwnedSurvivorWithoutCheckoutFiles(t *testing.T) {
	checkout := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: checkout}
	// sleep is exec'd directly: Start returns only once the exec has succeeded, so the
	// environment and working directory are stable for the scan with no readiness wait.
	cmd := exec.Command("sleep", "1000")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	holders, err := checkoutHolders(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPid(holders, cmd.Process.Pid) {
		t.Fatalf("holders=%v, want owned survivor %d with no checkout files", holders, cmd.Process.Pid)
	}
}

// An unrelated process whose links cannot be read is not the proof's and holds nothing
// that can be shown: it must not block reconciliation.
func TestCheckoutHoldersIgnoresUnrelatedUnreadableProcess(t *testing.T) {
	procDir := t.TempDir()
	base := filepath.Join(procDir, "4242")
	if err := os.Mkdir(base, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "stat"), []byte("4242 (x) S 1 4242 4242 0"), 0644); err != nil {
		t.Fatal(err)
	}
	// A regular file where the cwd link should be cannot be read as a link.
	if err := os.WriteFile(filepath.Join(base, "cwd"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, HeavyCleanupMarker{PID: 2147483646, StartTicks: "1", Checkout: t.TempDir()})
	if err != nil {
		t.Fatalf("unrelated unreadable process failed the scan: %v", err)
	}
	if len(holders) != 0 {
		t.Fatalf("holders=%v, want none for an unrelated unreadable process", holders)
	}
}

// A process of the proof whose links cannot be read is still the proof's: the scan must
// report it as a holder so the checkout is retained, never an empty holder set.
func TestCheckoutHoldersRetainsUnreadableProofProcess(t *testing.T) {
	procDir := t.TempDir()
	const pid = "4242"
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "1", Checkout: t.TempDir()}
	base := filepath.Join(procDir, pid)
	if err := os.Mkdir(base, 0755); err != nil {
		t.Fatal(err)
	}
	// Process group 2147483646 is the supervisor's group.
	if err := os.WriteFile(filepath.Join(base, "stat"), []byte("4242 (x) S 1 2147483646 2147483646 0"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "cwd"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || strconv.Itoa(holders[0]) != pid {
		t.Fatalf("holders=%v, want the unreadable proof process %s", holders, pid)
	}
}

func containsPid(pids []int, pid int) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}
