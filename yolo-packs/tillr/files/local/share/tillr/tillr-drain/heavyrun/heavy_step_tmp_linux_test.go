//go:build linux

package heavyrun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHeavySupervisorLifelineCleansStepTmpOnParentSIGKILL(t *testing.T) {
	if readyFile := os.Getenv("TILLR_TEST_STEP_TMP_LIFELINE"); readyFile != "" {
		stepTmp := fmt.Sprintf("/tmp/th-%d-1", os.Getpid())
		if err := os.Mkdir(stepTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(t.Context(), HeavyUnownedKey{}, true)
		cmd := exec.CommandContext(ctx, "sh", "-c", `printf 'x\n' > "$1/work.txt"; printf '%s\n' "$1" > "$2"; while true; do sleep 1; done`, "sh", stepTmp, readyFile)
		cmd.Env = append(os.Environ(), HeavyStepTmpEnv+"="+stepTmp)
		if err := RunOwnedHeavy(ctx, cmd, "legacy"); err != nil {
			t.Logf("RunOwnedHeavy: %v", err)
		}
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "ready.fifo")
	if err := syscall.Mkfifo(readyFile, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	parent := exec.Command(self, "-test.run=^TestHeavySupervisorLifelineCleansStepTmpOnParentSIGKILL$")
	parent.Env = append(os.Environ(), "TILLR_TEST_STEP_TMP_LIFELINE="+readyFile)
	if err := parent.Start(); err != nil {
		t.Fatalf("start helper parent: %v", err)
	}
	defer func() {
		if parent.Process != nil {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()

	raw, err := os.ReadFile(readyFile)
	if err != nil {
		t.Fatalf("read ready fifo: %v", err)
	}
	stepTmp := strings.TrimSpace(string(raw))
	if stepTmp == "" {
		t.Fatal("helper child wrote empty stepTmp")
	}
	if _, err := os.Stat(filepath.Join(stepTmp, "work.txt")); err != nil {
		t.Fatalf("expected work.txt inside %q while running, got err=%v", stepTmp, err)
	}

	// Kill parent with SIGKILL so no parent defer can run; supervisor lifeline must clean stepTmp.
	if err := parent.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL helper parent: %v", err)
	}
	_ = parent.Wait()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(stepTmp); os.IsNotExist(err) {
			return
		}
		select {
		case <-t.Context().Done():
			t.Fatalf("supervisor lifeline did not remove %q after parent SIGKILL: %v", stepTmp, t.Context().Err())
		case <-ticker.C:
		}
	}
}
