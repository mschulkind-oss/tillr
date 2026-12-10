package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
)

func checkStoreKey(checkID string) string {
	sum := sha256.Sum256([]byte(checkID))
	return hex.EncodeToString(sum[:])
}

func (store resultStore) lockCheck(checkID string) (*os.File, error) {
	dir := filepath.Join(store.dir, "locks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, checkStoreKey(checkID)), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func publishStoreJSON(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(raw); err != nil {
		file.Close()
		return err
	}
	// Rebuildable cache entry: rely on atomic rename rather than per-file fsync.
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// enableFace implements `tillr-gate enable`: removes a selector from the worktree's
// `[gate] disabled_tests` tracked list.
func enableFace(args []string) int {
	flags := flag.NewFlagSet("enable", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	check := flags.String("check", "", "the disabled check id or go-test selector to enable (required)")
	worktree := flags.String("worktree", ".", "a worktree of the repository that owns the disabled list")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: tillr-gate enable --check <selector> [--worktree <dir>]")
		flags.PrintDefaults()
	}
	if code, answered := parseFlags(flags, args); answered {
		return code
	}
	if *check == "" || flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "tillr-gate enable: specify --check <selector> with no positional arguments")
		return record.ExitUsage
	}
	if !disabledtests.ValidSelector(*check) {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: invalid selector %q\n", *check)
		return record.ExitUsage
	}
	absWorktree, err := filepath.Abs(*worktree)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: %v\n", externalf("resolving --worktree: %v", err))
		return record.ExitExternal
	}
	cfg, err := settings.Read(absWorktree)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: %v\n", externalf("reading settings: %v", err))
		return record.ExitExternal
	}
	relPath := cfg.DisabledTestsPath()
	listPath := filepath.Join(absWorktree, filepath.FromSlash(relPath))
	list, err := disabledtests.Load(listPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: %v\n", externalf("loading %s: %v", relPath, err))
		return record.ExitExternal
	}
	kept := make([]disabledtests.Entry, 0, len(list.Disabled))
	removed := false
	for _, entry := range list.Disabled {
		if entry.Selector == *check {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		fmt.Printf("%s: not listed in %s\n", *check, relPath)
		return record.ExitOK
	}
	list.Disabled = kept
	raw, err := list.Marshal()
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: %v\n", internalf("encoding %s: %v", relPath, err))
		return record.ExitInternal
	}
	if err := os.WriteFile(listPath, raw, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate enable: %v\n", externalf("writing %s: %v", relPath, err))
		return record.ExitExternal
	}
	fmt.Printf("%s: enabled; removed from %s\n", *check, relPath)
	return record.ExitOK
}
