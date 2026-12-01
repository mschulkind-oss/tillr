package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func startInstalledWatchChild(t *testing.T, bin string, args ...string) *cliChild {
	t.Helper()
	c := &cliChild{done: make(chan error, 1)}
	c.cmd = exec.Command(bin, append([]string{"-test.run=^TestWatchCLIChild$", "--"}, args...)...)
	c.cmd.Env = append(os.Environ(), "TEST_WATCH_CLI_CHILD=1", "TILLR_SQLITE_TRACE=")
	c.cmd.Stdout, c.cmd.Stderr = &c.out, &c.stderr
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.cmd.Process.Kill()
		for range c.done {
		}
	})
	go func() { c.done <- c.cmd.Wait(); close(c.done) }()
	return c
}

func TestWaitEndsWhenInstalledBinaryReplaced(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	installed := filepath.Join(binDir, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	child := startInstalledWatchChild(t, installed,
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30s")

	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})

	replacement := filepath.Join(binDir, "tillr-watch.new")
	copyExecutable(t, self, replacement)
	if err := os.Rename(replacement, installed); err != nil {
		t.Fatal(err)
	}

	err = child.wait(t)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != record.ExitIncompatible {
		t.Fatalf("expected exit %d, got err=%v out=%q stderr=%q", record.ExitIncompatible, err, child.out.String(), child.stderr.String())
	}
	out := child.out.Bytes()
	if !bytes.Contains(out, []byte("older than the installed")) {
		t.Fatalf("expected stale-build message in stdout, got %q", out)
	}
	if !bytes.Contains(out, []byte("re-arm: tillr watch wait --store ")) {
		t.Fatalf("expected re-arm command in stdout, got %q", out)
	}
	if child.stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", child.stderr.String())
	}
}

func TestWaitKeepsWaitingWhenOnlyBinaryTimestampChanges(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	installed := filepath.Join(binDir, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	child := startInstalledWatchChild(t, installed,
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "10s")

	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})

	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(installed, future, future); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-child.done:
		t.Fatalf("wait exited after timestamp-only change: err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	case <-time.After(100 * time.Millisecond):
	}

	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
	if !bytes.Contains(child.out.Bytes(), []byte("TILLR_WATCH_NOTICE")) {
		t.Fatalf("expected notice in stdout, got %q", child.out.String())
	}
}
