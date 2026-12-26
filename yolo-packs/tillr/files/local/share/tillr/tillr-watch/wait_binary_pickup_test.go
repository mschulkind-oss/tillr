package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func waitForAttached(t *testing.T, s *store.Store) {
	t.Helper()
	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='foreground' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})
}

func waitForGenerations(t *testing.T, genFile string, want int) {
	t.Helper()
	eventually(t, func() bool {
		data, err := os.ReadFile(genFile)
		if err != nil {
			return false
		}
		return len(strings.Fields(string(data))) >= want
	})
}

func TestWaitReexecsInPlaceWhenLauncherSymlinkRetargeted(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	v1 := filepath.Join(binDir, "v1")
	v2 := filepath.Join(binDir, "v2")
	for _, d := range []string{v1, v2} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyExecutable(t, self, filepath.Join(v1, "tillr-watch"))
	copyExecutable(t, self, filepath.Join(v2, "tillr-watch"))
	launcher := filepath.Join(binDir, "tillr-watch")
	if err := os.Symlink(filepath.Join(v1, "tillr-watch"), launcher); err != nil {
		t.Fatal(err)
	}

	s, rules := fixture(t, false)
	genFile := filepath.Join(t.TempDir(), "generations.log")
	child := startInstalledWatchChildEnv(t, launcher, []string{"TILLR_WATCH_TEST_GEN_FILE=" + genFile},
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30s")
	waitForAttached(t, s)
	pid := child.cmd.Process.Pid

	tmp := filepath.Join(binDir, "tillr-watch.tmp")
	if err := os.Symlink(filepath.Join(v2, "tillr-watch"), tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, launcher); err != nil {
		t.Fatal(err)
	}
	waitForGenerations(t, genFile, 2)
	if child.cmd.Process.Pid != pid {
		t.Fatalf("pid changed across re-exec: got %d, want %d", child.cmd.Process.Pid, pid)
	}
	waitForAttached(t, s)

	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
}

func TestWaitPicksUpManagedPackPointerSwapFromResolvedBuild(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	v1 := filepath.Join(binDir, "v1")
	v2 := filepath.Join(binDir, "v2")
	if err := os.Mkdir(v1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(v2, 0o755); err != nil {
		t.Fatal(err)
	}
	v1bin, v2bin := filepath.Join(v1, "tillr-watch"), filepath.Join(v2, "tillr-watch")
	copyExecutable(t, self, v1bin)
	copyExecutable(t, self, v2bin)
	current := filepath.Join(binDir, "current")
	if err := os.Symlink(v1bin, current); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(binDir, "managed-watch")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexport TILLR_WATCH_MANAGED_BIN=\""+current+"\"\nexec \""+v1bin+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	s, rules := fixture(t, false)
	genFile := filepath.Join(t.TempDir(), "generations.log")
	child := startInstalledWatchChildEnv(t, wrapper, []string{"TILLR_WATCH_TEST_GEN_FILE=" + genFile},
		"wait", "--store", s.Path(), "--owner", "operator-session", "--rules", rules, "--no-shipped-rules", "--no-reminders", "--seen-through", "0", "--timeout", "30s")
	eventually(t, func() bool {
		var attached int
		err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM foreground_delivery WHERE owner_handle='operator-session' AND waiting_since IS NOT NULL`).Scan(&attached)
		})
		return err == nil && attached == 1
	})
	pid := child.cmd.Process.Pid
	tmp := current + ".tmp"
	if err := os.Symlink(v2bin, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, current); err != nil {
		t.Fatal(err)
	}
	waitForGenerations(t, genFile, 2)
	if child.cmd.Process.Pid != pid {
		t.Fatalf("pid changed across managed-build re-exec: got %d, want %d", child.cmd.Process.Pid, pid)
	}
	if _, err := os.Stat(v1bin); err != nil {
		t.Fatalf("v1 image should remain intact: %v", err)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
	if !strings.Contains(child.out.String(), "--owner 'operator-session'") || !strings.Contains(child.out.String(), "--no-reminders") || !strings.Contains(child.out.String(), "--seen-through ") {
		t.Fatalf("re-arm did not preserve wait options: %q", child.out.String())
	}
}

func TestWaitReexecsInPlaceWhenParentDirectoryReplaced(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(bin, "tillr-watch")
	copyExecutable(t, self, installed)

	s, rules := fixture(t, false)
	genFile := filepath.Join(t.TempDir(), "generations.log")
	child := startInstalledWatchChildEnv(t, installed, []string{"TILLR_WATCH_TEST_GEN_FILE=" + genFile},
		"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30s")
	waitForAttached(t, s)

	// Replace the whole directory: the fsnotify watch on the old inode goes quiet.
	if err := os.Rename(bin, filepath.Join(root, "bin.old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	copyExecutable(t, self, installed)
	waitForGenerations(t, genFile, 2)
	waitForAttached(t, s)

	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	if err := child.wait(t); err != nil {
		t.Fatalf("expected exit 0 after notice, got err=%v out=%q stderr=%q", err, child.out.String(), child.stderr.String())
	}
}

func TestWaitExitsIncompatibleWhenRunningBinaryUnlinkedWithoutReplacement(t *testing.T) {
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
	waitForAttached(t, s)

	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	err = child.wait(t)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != record.ExitIncompatible {
		t.Fatalf("expected exit %d, got err=%v out=%q stderr=%q", record.ExitIncompatible, err, child.out.String(), child.stderr.String())
	}
	if !bytes.Contains(child.out.Bytes(), []byte("older than the installed")) {
		t.Fatalf("expected stale-build message, got %q", child.out.String())
	}
	if !bytes.Contains(child.out.Bytes(), []byte("re-arm: tillr watch wait --store ")) {
		t.Fatalf("expected re-arm command, got %q", child.out.String())
	}
}

func TestSchemaIncompatibleWaitReexecsIntoUpgradedBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	upgraded := filepath.Join(t.TempDir(), "tillr-watch")
	copyExecutable(t, self, upgraded)
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	bw := &buildWatcher{launcherPath: upgraded, installedPath: upgraded, runningInfo: info}
	cause := errors.New("store: schema version 11 is newer than supported version 10")

	var out bytes.Buffer
	code, err := schemaIncompatibleWait(&out, waitOptions{owner: "foreground", storePath: "/x/state.db"}, bw, cause)
	var reexec *reexecBuildError
	if code != 0 || !errors.As(err, &reexec) || reexec.installedPath != upgraded {
		t.Fatalf("expected re-exec into %s, got code=%d err=%v out=%q", upgraded, code, err, out.String())
	}
}

func TestSchemaIncompatibleWaitExitsWithReArmWithoutUpgrade(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	bw := &buildWatcher{launcherPath: self, installedPath: self, runningInfo: info}
	cause := errors.New("store: schema version 11 is newer than supported version 10")

	var out bytes.Buffer
	code, err := schemaIncompatibleWait(&out, waitOptions{owner: "foreground", storePath: "/x/state.db"}, bw, cause)
	if code != record.ExitIncompatible || err != cause {
		t.Fatalf("expected exit %d with cause, got code=%d err=%v", record.ExitIncompatible, code, err)
	}
	if !bytes.Contains(out.Bytes(), []byte("schema is incompatible")) || !bytes.Contains(out.Bytes(), []byte("re-arm: tillr watch wait --store ")) {
		t.Fatalf("expected schema notice and re-arm, got %q", out.String())
	}
}

func TestWaitExitsIncompatibleOnRuntimeStoreSchemaFailure(t *testing.T) {
	s, _ := fixture(t, false)
	var out, stderr bytes.Buffer
	hooks := &waitTestHooks{
		onEvaluate: func() error {
			return errors.New("store: schema version 11 is newer than supported version 10")
		},
	}
	opts := waitOptions{
		owner:     "foreground",
		storePath: s.Path(),
		timeout:   30 * time.Second,
		hooks:     hooks,
	}
	code, err := wait(context.Background(), watch.Evaluator{Store: s}, opts, &out, &stderr)
	if code != record.ExitIncompatible {
		t.Fatalf("expected exit %d, got %d err=%v out=%q", record.ExitIncompatible, code, err, out.String())
	}
	if err == nil || !strings.Contains(err.Error(), "newer than supported version") {
		t.Fatalf("expected schema cause on error, got %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("re-arm: tillr watch wait --store ")) {
		t.Fatalf("expected re-arm notice, got %q", out.String())
	}
}
