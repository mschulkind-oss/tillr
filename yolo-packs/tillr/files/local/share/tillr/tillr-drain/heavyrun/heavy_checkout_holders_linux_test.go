//go:build linux

package heavyrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	// The survivor is started through startOwnedSurvivor: it is in userspace before the scan.
	cmd, stopSurvivor := startOwnedSurvivor(t, marker)
	defer stopSurvivor()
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

// The scanning process is not exempt from attribution: when the test process itself holds
// an open descriptor inside the checkout, the scan reports os.Getpid(), the guard is
// retained naming it, and once the descriptor closes the guard reconciles without an operator.
func TestCheckoutHoldersIncludesScannerHoldingCheckoutDescriptor(t *testing.T) {
	root, _ := heavyRepo(t)
	guard, checkout := deadSupervisorGuard(t, root, HeavyCleanupGuard+".self")
	dir := filepath.Dir(guard)
	raw, err := os.ReadFile(guard)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := parseHeavyCleanupMarker(raw)
	if err != nil {
		t.Fatal(err)
	}
	self := os.Getpid()
	file := filepath.Join(checkout, "held")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = fd.Close()
		}
	})

	holders, err := checkoutHolders(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPid(holders, self) {
		t.Fatalf("holders=%v, want the scanning process %d holding a checkout descriptor", holders, self)
	}
	msg, recovered, err := RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "processes [") || !strings.Contains(msg, strconv.Itoa(self)) || len(recovered) != 0 {
		t.Fatalf("msg=%q recovered=%v, want the guard retained naming scanner %d", msg, recovered, self)
	}
	if _, err := os.Stat(guard); err != nil {
		t.Fatalf("guard removed while the scanner holds the checkout: %v", err)
	}
	if _, err := os.Stat(checkout); err != nil {
		t.Fatalf("checkout removed while the scanner holds it: %v", err)
	}

	closed = true
	if err := fd.Close(); err != nil {
		t.Fatal(err)
	}
	holders, err = checkoutHolders(marker)
	if err != nil {
		t.Fatal(err)
	}
	if containsPid(holders, self) {
		t.Fatalf("holders=%v after the scanner closed its checkout descriptor", holders)
	}
	msg, recovered, err = RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil)
	if err != nil || msg != "" || len(recovered) != 1 {
		t.Fatalf("msg=%q recovered=%v err=%v, want the guard reconciled after the descriptor closed", msg, recovered, err)
	}
	if _, err := os.Stat(guard); !os.IsNotExist(err) {
		t.Fatalf("guard not reconciled after the scanner closed its descriptor: %v", err)
	}
	if _, err := os.Stat(checkout); !os.IsNotExist(err) {
		t.Fatalf("checkout not reconciled after the scanner closed its descriptor: %v", err)
	}
}
