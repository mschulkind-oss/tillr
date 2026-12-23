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

// A dead supervisor's descendant that left the checkout's directory and closed every
// checkout descriptor still belongs to the proof: the guard and checkout stay until it
// exits, and the next recovery then reconciles them without an operator.
func TestHeavyOwnedSurvivorWithoutCheckoutFilesRetainsGuard(t *testing.T) {
	root, _ := heavyRepo(t)
	guard, checkout := deadSupervisorGuard(t, root, HeavyCleanupGuard+".owned")
	dir := filepath.Dir(guard)
	raw, err := os.ReadFile(guard)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := parseHeavyCleanupMarker(raw)
	if err != nil {
		t.Fatal(err)
	}

	// The survivor carries the supervisor's owner token, works outside the checkout, and
	// holds no checkout descriptor.
	// sleep is exec'd directly, so Start returns with a stable environment and working directory.
	survivor := exec.Command("sleep", "1000")
	survivor.Dir = "/"
	survivor.Env = append(os.Environ(), HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker))
	if err := survivor.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = survivor.Wait(); close(waited) }()
	t.Cleanup(func() { _ = survivor.Process.Kill(); <-waited })

	msg, _, err := RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, strconv.Itoa(survivor.Process.Pid)) {
		t.Fatalf("unconfirmed cleanup does not name the owned descendant %d: %q", survivor.Process.Pid, msg)
	}
	if _, err := os.Stat(guard); err != nil {
		t.Fatalf("guard removed while an owned descendant still runs: %v", err)
	}
	if _, err := os.Stat(checkout); err != nil {
		t.Fatalf("checkout removed while an owned descendant still runs: %v", err)
	}

	if err := survivor.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-waited
	msg, _, err = RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil)
	if err != nil || msg != "" {
		t.Fatalf("recovery after the owned descendant exited: msg=%q err=%v", msg, err)
	}
	if _, err := os.Stat(guard); !os.IsNotExist(err) {
		t.Fatalf("guard not reconciled after the owned descendant exited: %v", err)
	}
	if _, err := os.Stat(checkout); !os.IsNotExist(err) {
		t.Fatalf("checkout not reconciled after the owned descendant exited: %v", err)
	}
}
