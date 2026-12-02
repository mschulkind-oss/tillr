package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func startInstalledWatchChildEnv(t *testing.T, bin string, extraEnv []string, args ...string) *cliChild {
	t.Helper()
	c := &cliChild{done: make(chan error, 1)}
	c.cmd = exec.Command(bin, append([]string{"-test.run=^TestWatchCLIChild$", "--"}, args...)...)
	c.cmd.Env = append(append(os.Environ(), "TEST_WATCH_CLI_CHILD=1", "TILLR_SQLITE_TRACE="), extraEnv...)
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

func startInstalledWatchChild(t *testing.T, bin string, args ...string) *cliChild {
	t.Helper()
	return startInstalledWatchChildEnv(t, bin, nil, args...)
}

func TestWaitReexecsInPlaceWhenInstalledBinaryReplaced(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	installed := filepath.Join(binDir, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	genFile := filepath.Join(t.TempDir(), "generations.log")
	child := startInstalledWatchChildEnv(t, installed, []string{"TILLR_WATCH_TEST_GEN_FILE=" + genFile},
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30s")

	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})
	pid := child.cmd.Process.Pid

	replacement := filepath.Join(binDir, "tillr-watch.new")
	copyExecutable(t, self, replacement)
	if err := os.Rename(replacement, installed); err != nil {
		t.Fatal(err)
	}

	eventually(t, func() bool {
		data, err := os.ReadFile(genFile)
		if err != nil {
			return false
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) < 2 {
			return false
		}
		var attached int
		err = s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})

	select {
	case err := <-child.done:
		t.Fatalf("wait exited instead of re-execing in place: err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	default:
	}
	if child.cmd.Process.Pid != pid {
		t.Fatalf("pid changed across re-exec: got %d, want %d", child.cmd.Process.Pid, pid)
	}

	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
	if !bytes.Contains(child.out.Bytes(), []byte("TILLR_WATCH_NOTICE")) {
		t.Fatalf("expected notice in stdout, got %q", child.out.String())
	}
	if child.stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", child.stderr.String())
	}
}

func TestWaitFallsBackToExit3WhenExecFails(t *testing.T) {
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
	if err := os.WriteFile(replacement, []byte("not an executable"), 0o644); err != nil {
		t.Fatal(err)
	}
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

func TestWaitEndsWhenInstalledBinaryReplacedAndReexecDisabled(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	installed := filepath.Join(binDir, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	child := startInstalledWatchChildEnv(t, installed, []string{disableReexecEnv + "=1"},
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

func TestNextReexecEnvLoopGuard(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	env := []string{"FOO=bar"}

	var ok bool
	for i := 1; i <= maxRapidReexecs; i++ {
		env, ok = nextReexecEnv(env, t0.Add(time.Duration(i)*time.Millisecond))
		if !ok {
			t.Fatalf("reexec %d/%d unexpectedly blocked", i, maxRapidReexecs)
		}
	}
	if _, ok := nextReexecEnv(env, t0.Add(time.Second)); ok {
		t.Fatalf("expected rapid reexec #%d to trip loop guard", maxRapidReexecs+1)
	}

	// After the loop window elapses, rapid re-exec count resets.
	env, ok = nextReexecEnv(env, t0.Add(reexecLoopWindow+time.Second))
	if !ok {
		t.Fatal("expected reexec after loop window to reset and succeed")
	}
	foundFoo := false
	foundState := false
	for _, entry := range env {
		if entry == "FOO=bar" {
			foundFoo = true
		}
		if strings.HasPrefix(entry, reexecStateEnv+"=") {
			foundState = true
		}
	}
	if !foundFoo || !foundState {
		t.Fatalf("expected FOO=bar and %s in env, got %v", reexecStateEnv, env)
	}
}

func TestWaitReexecPreservesSeenThroughCursor(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	installed := filepath.Join(binDir, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	var evalOut, evalErr bytes.Buffer
	if code := run(context.Background(), []string{
		"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules",
	}, &evalOut, &evalErr); code != 0 {
		t.Fatalf("initial eval failed: code=%d out=%q err=%q", code, evalOut.String(), evalErr.String())
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	var firstOut, firstErr bytes.Buffer
	if code := run(context.Background(), []string{
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "5s",
	}, &firstOut, &firstErr); code != 0 {
		t.Fatalf("initial wait failed: code=%d out=%q err=%q", code, firstOut.String(), firstErr.String())
	}
	if !bytes.Contains(firstOut.Bytes(), []byte("through_seq 3")) {
		t.Fatalf("expected through_seq 3 in initial wait, got %q", firstOut.String())
	}

	genFile := filepath.Join(t.TempDir(), "generations.log")
	child := startInstalledWatchChildEnv(t, installed, []string{"TILLR_WATCH_TEST_GEN_FILE=" + genFile},
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", "3", "--timeout", "30s")

	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})
	pid := child.cmd.Process.Pid

	replacement := filepath.Join(binDir, "tillr-watch.new")
	copyExecutable(t, self, replacement)
	if err := os.Rename(replacement, installed); err != nil {
		t.Fatal(err)
	}

	eventually(t, func() bool {
		data, err := os.ReadFile(genFile)
		if err != nil {
			return false
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) < 2 {
			return false
		}
		var attached int
		err = s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})

	if child.cmd.Process.Pid != pid {
		t.Fatalf("pid changed across re-exec: got %d, want %d", child.cmd.Process.Pid, pid)
	}

	fact(t, s, `{"item_id":"item-b"}`)
	fact(t, s, `{"item_id":"item-b"}`)

	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after second notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
	out := child.out.String()
	if strings.Contains(out, `"subject":"item-a"`) {
		t.Fatalf("re-exec'd wait re-emitted confirmed item-a notice: %q", out)
	}
	if !strings.Contains(out, `"subject":"item-b"`) {
		t.Fatalf("expected item-b notice after re-exec, got %q", out)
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
