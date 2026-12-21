package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A directory named as the store is refused before SQLite sees it, with an error that
// wraps ErrPathIsDir and names the store file inside the directory. It is never
// normalized to that file.
func TestDirectoryPathIsRefusedNamingTheStoreFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	want := filepath.Join(dir, "state.db")

	check := func(t *testing.T, name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s on a directory succeeded", name)
		}
		if !errors.Is(err, ErrPathIsDir) {
			t.Fatalf("%s error does not wrap ErrPathIsDir: %v", name, err)
		}
		if !strings.Contains(err.Error(), "is a directory") || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s error does not name %s as the store file: %v", name, want, err)
		}
		if strings.Contains(err.Error(), "disk I/O error") {
			t.Fatalf("%s error leaked SQLite's disk I/O error: %v", name, err)
		}
	}

	s, err := OpenRead(ctx, dir)
	if s != nil {
		s.Close()
	}
	check(t, "OpenRead", err)

	s, err = Open(ctx, dir, false)
	if s != nil {
		s.Close()
	}
	check(t, "Open(create=false)", err)

	s, err = Open(ctx, dir, true)
	if s != nil {
		s.Close()
	}
	check(t, "Open(create=true)", err)

	err = ReadWithoutCreating(ctx, dir, func(*Store) error { return nil })
	check(t, "ReadWithoutCreating", err)

	s, _, err = Recover(ctx, dir)
	if s != nil {
		s.Close()
	}
	check(t, "Recover", err)

	// Refusing must not create the file it names.
	if _, statErr := os.Stat(want); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refusing a directory left %s behind: %v", want, statErr)
	}
}
