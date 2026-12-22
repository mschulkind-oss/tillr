package basereplaymemo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

// deadPID returns the pid of a process that has exited and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	return cmd.Process.Pid
}

func TestAcquireStaleZeroKeepsLiveOwnerLease(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	if s, err := store.Open(ctx, path, true); err != nil {
		t.Fatalf("store.Open: %v", err)
	} else if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	k := Key{BaseSHA: "sha", CheckID: "check", Digest: "d", Scope: "scope"}
	old := time.Now().Add(-3 * time.Hour)

	// The owner is this live test process; its lease started three hours ago.
	acquired, err := Acquire(ctx, path, k, os.Getpid(), "s", "run-owner", old, 0)
	if err != nil || !acquired {
		t.Fatalf("first Acquire = %v, %v; want true, nil", acquired, err)
	}
	acquired, err = Acquire(ctx, path, k, 2, "s", "run-other", time.Now(), 0)
	if err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
	if acquired {
		t.Fatal("stale <= 0 took over a lease whose owner is alive; want it kept")
	}
}

func TestAcquirePositiveStaleKeepsAgeCutOff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	if s, err := store.Open(ctx, path, true); err != nil {
		t.Fatalf("store.Open: %v", err)
	} else if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	k := Key{BaseSHA: "sha", CheckID: "check", Digest: "d", Scope: "scope"}
	old := time.Now().Add(-3 * time.Hour)
	if acquired, err := Acquire(ctx, path, k, 1, "s", "run-owner", old, 0); err != nil || !acquired {
		t.Fatalf("seed Acquire = %v, %v; want true, nil", acquired, err)
	}
	acquired, err := Acquire(ctx, path, k, 2, "s", "run-other", time.Now(), time.Hour)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if !acquired {
		t.Fatal("stale > 0 kept a lease older than stale; want the age cut-off to take it over")
	}
}

func TestAcquireTakesOverDeadOwner(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	if s, err := store.Open(ctx, path, true); err != nil {
		t.Fatalf("store.Open: %v", err)
	} else if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	k := Key{BaseSHA: "sha", CheckID: "check", Digest: "d", Scope: "scope"}
	if acquired, err := Acquire(ctx, path, k, deadPID(t), "s", "run-dead", time.Now(), 0); err != nil || !acquired {
		t.Fatalf("seed Acquire = %v, %v; want true, nil", acquired, err)
	}
	acquired, err := Acquire(ctx, path, k, 2, "s", "run-next", time.Now(), 0)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if !acquired {
		t.Fatal("stale <= 0 kept a lease whose owner is dead; want takeover")
	}
}
