package detachedpool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestDestroySlotReapsProcessGroupInsideSlot proves that releasing a detached
// slot kills a live process group whose member runs with its working directory
// inside the slot, so the slot directory is not removed under a running process.
func TestDestroySlotReapsProcessGroupInsideSlot(t *testing.T) {
	t.Parallel()
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()

	pool := New(Config{
		RepoRoot: repo,
		Getenv: func(key string) string {
			switch key {
			case EphemeralDirEnv:
				return tier1
			case Tier1MinFreeBytesEnv:
				return "1"
			case Tier1MinFreePctEnv:
				return "0"
			default:
				return ""
			}
		},
	})
	slot, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	slot, err = filepath.EvalSymlinks(slot)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	// The sleeper leads its own process group, so it is not the test's group.
	sleeper := exec.Command("sleep", "600")
	sleeper.Dir = slot
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatalf("starting sleeper: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- sleeper.Wait() }()
	t.Cleanup(func() { _ = sleeper.Process.Kill() })

	// Close makes the release destroy the slot instead of keeping it idle.
	pool.Close()
	release()

	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("process group inside released slot %q was not reaped", slot)
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("slot %q still exists after release (err=%v)", slot, err)
	}
}
