//go:build linux

package heavyrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// waitForFile polls for path, giving up early only if done reports an end first.
func waitForFile(t *testing.T, path string, done <-chan error) {
	t.Helper()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("ended before %s appeared: %v", filepath.Base(path), err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Cancelling an owned heavy run must hold the checkout and guard while its descendant is
// still cleaning up, and release them only after the descendant acknowledges and exits.
func TestHeavyCancelHoldsCheckoutUntilDescendantAcknowledges(t *testing.T) {
	dir := t.TempDir()
	checkout := filepath.Join(dir, "checkout")
	if err := os.Mkdir(checkout, 0755); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(checkout, "ready")
	cleaning := filepath.Join(checkout, "cleaning")
	release := filepath.Join(checkout, "release")
	ack := filepath.Join(checkout, "ack")
	guard := filepath.Join(dir, HeavyCleanupGuard+".lifecycle")
	// The judge's TERM handler reports that cleanup started, then blocks on an explicit
	// release from the test before it acknowledges and exits. Readiness is the file.
	script := "trap 'touch " + cleaning + "; while [ ! -e " + release + " ]; do sleep 0.01; done; touch " + ack + "; exit 0' TERM; touch " + ready + "; while :; do sleep 0.01; done"
	// The command carries the run context: cancelling it is what requests cleanup.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = checkout

	lock, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	owner, life, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	defer life.Close()
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })

	ctx = context.WithValue(ctx, HeavyOwnershipKey{}, HeavyOwnership{Lock: lock, Owner: owner, Guard: guard})
	done := make(chan error, 1)
	go func() { done <- RunOwnedHeavy(ctx, cmd, "legacy") }()

	waitForFile(t, ready, done)
	cancel()
	waitForFile(t, cleaning, done)
	// Supersession has requested cleanup and the descendant is still running it. The run
	// must not return, so the caller cannot release the checkout yet.
	select {
	case err := <-done:
		t.Fatalf("run returned while descendant cleanup was unacknowledged: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(guard); err != nil {
		t.Fatalf("guard released before cleanup was confirmed: %v", err)
	}
	if _, err := os.Stat(checkout); err != nil {
		t.Fatalf("checkout released before cleanup was confirmed: %v", err)
	}

	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	err = <-done
	if CleanupLost(err) {
		t.Fatalf("cleanup reported lost after the descendant acknowledged: %v", err)
	}
	if _, err := os.Stat(ack); err != nil {
		t.Fatalf("descendant did not acknowledge cleanup before the run returned: %v", err)
	}
	if _, err := os.Stat(guard); !os.IsNotExist(err) {
		t.Fatalf("guard still present after acknowledged cleanup: %v", err)
	}
}
