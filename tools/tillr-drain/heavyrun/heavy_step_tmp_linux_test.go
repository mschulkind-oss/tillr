//go:build linux

package heavyrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"testing"
	"time"
)

func TestHeavySupervisorLifelineCleansStepTmpOnParentSIGKILL(t *testing.T) {
	if readyFile := os.Getenv("TILLR_TEST_STEP_TMP_LIFELINE"); readyFile != "" {
		stepTmp := readyFile + ".step"
		if err := os.Mkdir(stepTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		lock, err := os.OpenFile(filepath.Join(stepTmp, scratchclean.LiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(t.Context(), HeavyUnownedKey{}, true)
		ctx = WithSupervisorStarted(ctx, func(int) { _ = lock.Close() })
		cmd := exec.CommandContext(ctx, "sh", "-c", `printf 'x\n' > "$1/work.txt"; printf '%s\n' "$1" > "$2"; while true; do sleep 1; done`, "sh", stepTmp, readyFile)
		cmd.Env = append(os.Environ(), HeavyStepTmpEnv+"="+stepTmp)
		if err := RunOwnedHeavy(ctx, cmd, "legacy", lock); err != nil {
			t.Logf("RunOwnedHeavy: %v", err)
		}
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "ready")
	logFile, err := os.Create(filepath.Join(dir, "helper.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()

	// A real file keeps the helper's supervisor and judge descendants from
	// inheriting os/exec's test-output copy pipe from the outer test process.
	parent := exec.Command(self, "-test.run=^TestHeavySupervisorLifelineCleansStepTmpOnParentSIGKILL$")
	parent.Env = append(os.Environ(), "TILLR_TEST_STEP_TMP_LIFELINE="+readyFile)
	parent.Stdout = logFile
	parent.Stderr = logFile
	if err := parent.Start(); err != nil {
		t.Fatalf("start helper parent: %v", err)
	}
	parentDone := make(chan error, 1)
	go func() { parentDone <- parent.Wait() }()
	defer func() {
		_ = parent.Process.Kill()
		select {
		case <-parentDone:
		default:
		}
	}()

	var raw []byte
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	for {
		raw, err = os.ReadFile(readyFile)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			t.Fatalf("read ready file: %v", err)
		}
		select {
		case err := <-parentDone:
			log, _ := os.ReadFile(logFile.Name())
			t.Fatalf("helper parent exited before readiness: %v\n%s", err, log)
		case <-deadline.C:
			log, _ := os.ReadFile(logFile.Name())
			t.Fatalf("helper parent did not report readiness\n%s", log)
		case <-t.Context().Done():
			t.Fatalf("waiting for helper readiness: %v", t.Context().Err())
		case <-ticker.C:
		}
	}
	ticker.Stop()
	stepTmp := strings.TrimSpace(string(raw))
	if stepTmp == "" {
		t.Fatal("helper child wrote empty stepTmp")
	}
	if _, err := os.Stat(filepath.Join(stepTmp, "work.txt")); err != nil {
		t.Fatalf("expected work.txt inside %q while running, got err=%v", stepTmp, err)
	}

	// The helper has closed its own descriptor. A sweeper must still see the
	// supervisor's lock while the command tree owns the scratch.
	lock, err := os.Open(filepath.Join(stepTmp, scratchclean.LiveLockName))
	if err != nil {
		t.Fatal(err)
	}
	lockErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	_ = lock.Close()
	if lockErr != syscall.EWOULDBLOCK {
		t.Fatalf("live supervisor did not fence its scratch: %v", lockErr)
	}

	// Kill parent with SIGKILL so no parent defer can run; supervisor lifeline must clean stepTmp.
	if err := parent.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL helper parent: %v", err)
	}
	select {
	case <-parentDone:
	case <-time.After(10 * time.Second):
		log, _ := os.ReadFile(logFile.Name())
		t.Fatalf("helper parent did not exit after SIGKILL\n%s", log)
	}

	ticker = time.NewTicker(20 * time.Millisecond)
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
