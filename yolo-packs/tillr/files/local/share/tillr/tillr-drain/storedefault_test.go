package main

import (
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/storepath"
)

// runStderrFace runs one face and returns its exit code and everything it wrote to stderr.
func runStderrFace(t *testing.T, face func([]string) int, args []string) (int, string) {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := face(args)
	os.Stderr = old
	_ = w.Close()
	return code, <-done
}

// why reads its store through its own flag set; outside any repository it must refuse
// through the shared discovery instead of reporting a bare missing --store.
func TestWhyRefusesOutsideRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	if code := whyFace([]string{}); code == 0 {
		t.Fatalf("why outside a repository exited 0; want a refusal")
	}
}

// plan and once refuse a repository without a store by naming the expected path and
// exiting with the usage code, even when their other required flags are present.
func TestPlanAndOnceNameExpectedStorePath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(resolved, ".tillr", "state.db")
	input := filepath.Join(repo, "tick.json")
	if err := os.WriteFile(input, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	cases := map[string]struct {
		face func([]string) int
		args []string
	}{
		"plan": {planFace, []string{"--input", input, "--output", filepath.Join(repo, "out.json")}},
		"once": {onceFace, []string{"--input", input, "--runner", "record-sink"}},
	}
	for name, c := range cases {
		code, stderr := runStderrFace(t, c.face, c.args)
		if code != record.ExitUsage {
			t.Fatalf("%s without a store exit = %d, want %d (stderr %q)", name, code, record.ExitUsage, stderr)
		}
		if !strings.Contains(stderr, expected) {
			t.Fatalf("%s refusal %q does not name the expected store path %q", name, stderr, expected)
		}
	}
}

// storeFlagSet is a flag set shaped like a face that takes --store and --root.
func storeFlagSet(t *testing.T) *flag.FlagSet {
	t.Helper()
	fs := flag.NewFlagSet("store-default-test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("store", "", "the store")
	fs.String("root", ".", "the repository")
	return fs
}

// initRepo makes a git repository with one commit and answers its resolved path.
func initRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// writeStore creates the repository's .tillr/state.db and answers its path.
func writeStore(t *testing.T, repo string) string {
	t.Helper()
	dir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// An explicit --store is authoritative: discovery never overrides it.
func TestStoreExplicitIsAuthoritative(t *testing.T) {
	repo := initRepo(t)
	writeStore(t, repo)
	t.Chdir(repo)
	fs := storeFlagSet(t)
	explicitPath := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := fs.Parse([]string{"--store", explicitPath}); err != nil {
		t.Fatal(err)
	}
	if err := storepath.Require(fs); err != nil {
		t.Fatalf("explicit store refused: %v", err)
	}
	if got := fs.Lookup("store").Value.String(); got != explicitPath {
		t.Fatalf("store = %q, want explicit %q", got, explicitPath)
	}
}

// --root names the repository whose .tillr/state.db is the default.
func TestStoreDefaultFromRootFlag(t *testing.T) {
	repo := initRepo(t)
	want := writeStore(t, repo)
	t.Chdir(t.TempDir())
	fs := storeFlagSet(t)
	if err := fs.Parse([]string{"--root", repo}); err != nil {
		t.Fatal(err)
	}
	if err := storepath.Require(fs); err != nil {
		t.Fatalf("repo-root discovery refused: %v", err)
	}
	if got := fs.Lookup("store").Value.String(); got != want {
		t.Fatalf("store = %q, want %q", got, want)
	}
}

// A working directory below the repository root discovers the same store.
func TestStoreDefaultFromSubdirectoryCWD(t *testing.T) {
	repo := initRepo(t)
	want := writeStore(t, repo)
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	fs := storeFlagSet(t)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := storepath.Require(fs); err != nil {
		t.Fatalf("subdirectory discovery refused: %v", err)
	}
	if got := fs.Lookup("store").Value.String(); got != want {
		t.Fatalf("store = %q, want %q", got, want)
	}
}

// A repository with no store refuses, naming the expected path.
func TestStoreMissingRefusalNamesExpectedPath(t *testing.T) {
	repo := initRepo(t)
	t.Chdir(repo)
	fs := storeFlagSet(t)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	err := storepath.Require(fs)
	want := filepath.Join(repo, ".tillr", "state.db")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("missing store error = %v, want one naming %q", err, want)
	}
}

// Outside any repository the refusal says there is no repository store to expect.
func TestStoreOutsideRepositoryRefusal(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	fs := storeFlagSet(t)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	err := storepath.Require(fs)
	if err == nil || !strings.Contains(err.Error(), "not inside a git repository") {
		t.Fatalf("outside-repo error = %v, want a not-inside-a-repository refusal", err)
	}
}

// A linked worktree answers the main checkout's store.
func TestStoreLinkedWorktreeUsesMainCheckout(t *testing.T) {
	repo := initRepo(t)
	want := writeStore(t, repo)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "--detach", wt).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	t.Chdir(wt)
	fs := storeFlagSet(t)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := storepath.Require(fs); err != nil {
		t.Fatalf("linked worktree refused: %v", err)
	}
	if got := fs.Lookup("store").Value.String(); got != want {
		t.Fatalf("store = %q, want main checkout store %q", got, want)
	}
}

// The store-requiring faces refuse a repository without a store by naming the expected
// path, and a subdirectory of that repository takes the same refusal. (profile use creates
// its store, so it is not refused here.)
func TestStoreRequiringFacesNameExpectedPathFromSubdirectory(t *testing.T) {
	repo := initRepo(t)
	sub := filepath.Join(repo, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(repo, ".tillr", "state.db")
	t.Chdir(sub)
	cases := map[string]func([]string) int{
		"clear-fault": clearFaultFace,
		"roll-failed": rollFailedFace,
		"workers":     reclaimWorkerFace,
		"acknowledge": acknowledgePatchMoveFace,
	}
	args := map[string][]string{
		"clear-fault": {"--item", "item_1", "--fault", "1"},
		"roll-failed": {"--commit", "abc", "--step", "build"},
		"workers":     {"run-1"},
		"acknowledge": {"--observation", "1", "--fork", "f", "--by", "me"},
	}
	for name, face := range cases {
		code, stderr := runStderrFace(t, face, args[name])
		if code != record.ExitUsage {
			t.Fatalf("%s exit = %d, want usage %d (stderr %q)", name, code, record.ExitUsage, stderr)
		}
		if !strings.Contains(stderr, expected) {
			t.Fatalf("%s refusal %q does not name %q", name, stderr, expected)
		}
	}
}
