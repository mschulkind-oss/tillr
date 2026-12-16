package packsync

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

const hangGuard = 5 * time.Minute

// TestStatemapPackLauncherCleansAndPrunesTreeTempfiles covers the statemap pack's
// launcher: SIGTERM mid-fingerprint leaves no .tree.<PID> file, and a later launch
// prunes dead-PID leftovers while keeping a live PID's.
func TestStatemapPackLauncherCleansAndPrunesTreeTempfiles(t *testing.T) {
	launcher := filepath.Join(findRepoRoot(), "yolo-packs", "statemap", "programs", "statemap", "run")

	home := t.TempDir()
	cacheDir := filepath.Join(home, "cache")
	binCacheDir := filepath.Join(cacheDir, "statemap", "bin")
	fakeBin := filepath.Join(home, "fakebin")
	root := filepath.Join(home, ".local", "share", "statemap")
	for _, d := range []string{fakeBin, filepath.Join(root, "cmd", "statemap")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(root, "go.mod"):                     "module example.com/statemap\n\ngo 1.24\n",
		filepath.Join(root, "cmd", "statemap", "main.go"): "package main\nfunc main() {}\n",
	}
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFakeGoStub(t, fakeBin, `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo ok' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`)

	realLS, err := exec.LookPath("ls")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "in-fingerprint")
	if err := syscall.Mkfifo(marker, 0o600); err != nil {
		t.Fatal(err)
	}
	// O_RDWR never blocks on open, so the read below can be raced against an early exit.
	fifo, err := os.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	lsStubPath := filepath.Join(fakeBin, "ls")
	slowLS := fmt.Sprintf("#!/bin/sh\nif [ \"${1:-}\" = \"-din\" ]; then\n  printf x > %q\n  sleep 30\nfi\nexec %q \"$@\"\n", marker, realLS)
	if err := os.WriteFile(lsStubPath, []byte(slowLS), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(launcher)
	cmd.Dir = home
	cmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{})
	go func() {
		_, _ = fifo.Read(make([]byte, 1))
		close(reached)
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case <-reached:
	case err := <-exited:
		t.Fatalf("launcher exited before tree_fingerprint: %v; stderr=%s", err, stderr.String())
	case <-time.After(hangGuard):
		_ = procgroup.Kill(cmd.Process.Pid)
		t.Fatalf("launcher never reached tree_fingerprint; stderr=%s", stderr.String())
	}
	if err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err == nil {
		t.Fatal("expected interrupted launcher to exit non-zero")
	}
	if leaked := findLeakedMetaTempfiles(t, binCacheDir); len(leaked) != 0 {
		t.Fatalf("interrupted run leaked tempfiles: %v", leaked)
	}
	if err := os.Remove(lsStubPath); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(binCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	var currentBase string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "current-statemap-") && !strings.Contains(e.Name(), ".") {
			currentBase = e.Name()
		}
	}
	if currentBase == "" {
		t.Fatalf("no current-statemap-* link in %s", binCacheDir)
	}

	deadPID := deadPIDString(t)
	dead := []string{currentBase + ".tree." + deadPID, currentBase + ".source." + deadPID, currentBase + ".hash." + deadPID}
	freshForeign := currentBase + ".tree.999998"
	live := currentBase + ".tree." + strconv.Itoa(os.Getpid())
	staleTime := time.Now().Add(-2 * time.Minute)
	for _, f := range dead {
		p := filepath.Join(binCacheDir, f)
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{freshForeign, live} {
		if err := os.WriteFile(filepath.Join(binCacheDir, f), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := exec.Command(launcher)
	run.Dir = home
	run.Env = launcherTestEnv(home, cacheDir, fakeBin)
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("launch failed: %v\n%s", err, out)
	}
	for _, f := range dead {
		if _, err := os.Stat(filepath.Join(binCacheDir, f)); !os.IsNotExist(err) {
			t.Fatalf("dead-PID tempfile %s was not pruned", f)
		}
	}
	if _, err := os.Stat(filepath.Join(binCacheDir, freshForeign)); err != nil {
		t.Fatalf("fresh foreign-PID tempfile %s was removed: %v", freshForeign, err)
	}
	if _, err := os.Stat(filepath.Join(binCacheDir, live)); err != nil {
		t.Fatalf("live-PID tempfile was removed: %v", err)
	}
}
