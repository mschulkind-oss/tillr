package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// gitRepo makes a repository under a fresh parent that git will not climb out of, so
// discovery stays inside the test's own directories.
func gitRepo(t *testing.T) (root, ceiling string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ceiling = t.TempDir()
	root = filepath.Join(ceiling, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", ceiling)
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return root, ceiling
}

// runIn runs the view binary in dir and answers its exit code and combined output.
func runIn(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(viewBinPath(t), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatalf("running %v failed: %v", args, err)
	}
	return 0, string(out)
}

// makeStore writes a fixture store at path, creating its directory.
func makeStore(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatalf("creating the fixture store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// An explicit --store is authoritative: it is read from any directory, store or not.
func TestExplicitStoreIsAuthoritative(t *testing.T) {
	_, ceiling := gitRepo(t)
	path := filepath.Join(ceiling, "elsewhere", "board.sqlite3")
	makeStore(t, path)
	if code, out := runIn(t, ceiling, "lanes", "--store", path); code != 0 {
		t.Fatalf("explicit --store exited %d: %s", code, out)
	}
}

// Discovery finds <repo-root>/.tillr/state.db from the root itself.
func TestOmittedStoreFindsRepositoryRoot(t *testing.T) {
	root, _ := gitRepo(t)
	makeStore(t, filepath.Join(root, ".tillr", "state.db"))
	if code, out := runIn(t, root, "lanes"); code != 0 {
		t.Fatalf("repo-root discovery exited %d: %s", code, out)
	}
}

// Discovery from a subdirectory still answers the repository root's store.
func TestOmittedStoreFindsRepositoryFromSubdirectory(t *testing.T) {
	root, _ := gitRepo(t)
	makeStore(t, filepath.Join(root, ".tillr", "state.db"))
	sub := filepath.Join(root, "deep", "er")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := runIn(t, sub, "lanes"); code != 0 {
		t.Fatalf("subdirectory discovery exited %d: %s", code, out)
	}
}

// A repository with no store refuses, naming the path it expected.
func TestMissingStoreRefusesNamingExpectedPath(t *testing.T) {
	root, _ := gitRepo(t)
	code, out := runIn(t, root, "lanes")
	if code != 2 {
		t.Fatalf("missing store exited %d; want usage 2: %s", code, out)
	}
	if want := filepath.Join(root, ".tillr", "state.db"); !strings.Contains(out, want) {
		t.Fatalf("refusal does not name %q: %s", want, out)
	}
}

// Outside any repository there is no store to discover, so the face refuses.
func TestOmittedStoreRefusesOutsideRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if code, out := runIn(t, dir, "lanes"); code != 2 {
		t.Fatalf("outside a repository exited %d; want usage 2: %s", code, out)
	}
}
