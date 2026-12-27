//go:build linux

package procguard

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSweepReleasedHeavyTmpWithLiveMapping(t *testing.T) {
	if path := os.Getenv("TILLR_TEST_HEAVY_MMAP"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := syscall.Mmap(int(f.Fd()), 0, 1, syscall.PROT_READ, syscall.MAP_PRIVATE)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.Munmap(data)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		fmt.Println("mapped")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	root := t.TempDir()
	dir := filepath.Join(root, fmt.Sprintf("th-%d-proof", os.Getpid()))
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mapped file")
	for _, name := range []string{path, filepath.Join(dir, tmpLiveLockName)} {
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	child := exec.Command(os.Args[0], "-test.run=^TestSweepReleasedHeavyTmpWithLiveMapping$")
	child.Env = append(os.Environ(), "TILLR_TEST_HEAVY_MMAP="+path)
	child.Stderr = os.Stderr
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if ready, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || ready != "mapped\n" {
		t.Fatalf("child readiness: %q, %v", ready, err)
	}
	// Use real proc files for both live processes without depending on whether
	// unrelated host processes are visible to the test UID.
	proc := t.TempDir()
	for _, pid := range []int{os.Getpid(), child.Process.Pid} {
		if err := os.Symlink(fmt.Sprintf("/proc/%d", pid), filepath.Join(proc, fmt.Sprint(pid))); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func() {
		t.Helper()
		if err := SweepStaleTmpDirsWith(root, proc, os.Getuid(), nil); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("mapped scratch was removed: %v", err)
	}
	_ = stdin.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	sweep()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("released scratch still exists: %v", err)
	}
}
