package main

import (
	"context"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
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

// initRepoStore makes a repository's .tillr/state.db a real, openable store and answers its path.
func initRepoStore(t *testing.T, repo string) string {
	t.Helper()
	dir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// drainFaceCase is one face and the arguments that reach its store check.
type drainFaceCase struct {
	face func([]string) int
	args []string
}

// drainStoreFaces runs each store-requiring drain face with the minimum arguments that get it
// past its own argument checks, so the store refusal is the first thing it can report.
func drainStoreFaces() map[string]drainFaceCase {
	return map[string]drainFaceCase{
		"build-facts":      {buildFactsFace, nil},
		"answer-condition": {answerConditionFace, []string{"--condition", "c", "--by", "me", "--why", "w"}},
		"probe-conditions": {probeConditionsFace, nil},
		"split":            {splitFace, []string{"--item", "item_1"}},
		"split-call":       {splitCallFace, []string{"--by", "mechanic", "--item", "item_1"}},
		"acquit":           {func(a []string) int { return recoveryFace("acquit", a) }, []string{"--run", "run-1", "--why", "w"}},
		"examine":          {func(a []string) int { return recoveryFace("examine", a) }, []string{"--run", "run-1"}},
		"set-aside":        {func(a []string) int { return recoveryFace("set-aside", a) }, []string{"--item", "item_1", "--why", "w"}},
		"scale":            {scaleFace, []string{"--max-agents", "1"}},
		"cutoff":           {cutoffFace, []string{"--status"}},
		"restart":          {restartFace, nil},
		"retry":            {retryFace, []string{"--item", "item_1", "--run", "run-1", "--by", "me", "--why", "w"}},
		"push":             {pushFace, nil},
		"live-run":         {liveRunFace, nil},
		"workers":          {workersFace, nil},
		"method list":      {func(a []string) int { return methodFace(append([]string{"list"}, a...)) }, nil},
		"method record": {func(a []string) int {
			return methodFace(append([]string{"record", "--key", "k", "--summary", "s"}, a...))
		}, nil},
	}
}

// Every store-requiring drain face refuses a subdirectory of a repository without a store,
// naming the repository's expected store path.
func TestDrainStoreFacesNameExpectedPathFromSubdirectory(t *testing.T) {
	repo := initRepo(t)
	sub := filepath.Join(repo, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(repo, ".tillr", "state.db")
	t.Chdir(sub)
	for name, c := range drainStoreFaces() {
		code, stderr := runStderrFace(t, c.face, c.args)
		if code != record.ExitUsage {
			t.Fatalf("%s exit = %d, want usage %d (stderr %q)", name, code, record.ExitUsage, stderr)
		}
		if !strings.Contains(stderr, expected) {
			t.Fatalf("%s refusal %q does not name %q", name, stderr, expected)
		}
	}
}

// Outside any repository every store-requiring drain face refuses, saying there is no
// repository store to expect.
func TestDrainStoreFacesRefuseOutsideRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	for name, c := range drainStoreFaces() {
		code, stderr := runStderrFace(t, c.face, c.args)
		if code != record.ExitUsage {
			t.Fatalf("%s exit = %d, want usage %d (stderr %q)", name, code, record.ExitUsage, stderr)
		}
		if !strings.Contains(stderr, "not inside a git repository") {
			t.Fatalf("%s refusal %q does not say the directory is outside a repository", name, stderr)
		}
	}
}

// build-facts from a subdirectory discovers the repository's store and reads it.
func TestBuildFactsDiscoversRepoStoreFromSubdirectory(t *testing.T) {
	repo := initRepo(t)
	initRepoStore(t, repo)
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if code, stderr := runStderrFace(t, buildFactsFace, nil); code != record.ExitOK {
		t.Fatalf("build-facts from a subdirectory exit = %d, want %d (stderr %q)", code, record.ExitOK, stderr)
	}
}

// An explicit --store is authoritative for build-facts: a repository store the face would
// otherwise discover is ignored, and the named store is read instead.
func TestBuildFactsExplicitStoreIsAuthoritative(t *testing.T) {
	repo := initRepo(t)
	initRepoStore(t, repo)
	explicitPath := initRepoStore(t, t.TempDir())
	t.Chdir(repo)
	if code, stderr := runStderrFace(t, buildFactsFace, []string{"--store", explicitPath}); code != record.ExitOK {
		t.Fatalf("build-facts with explicit store exit = %d, want %d (stderr %q)", code, record.ExitOK, stderr)
	}
}

// build-facts with an explicit --store outside any repository does not need a repository.
func TestBuildFactsExplicitStoreOutsideRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	explicitPath := initRepoStore(t, t.TempDir())
	if code, stderr := runStderrFace(t, buildFactsFace, []string{"--store", explicitPath}); code != record.ExitOK {
		t.Fatalf("build-facts with explicit store outside a repository exit = %d, want %d (stderr %q)", code, record.ExitOK, stderr)
	}
}

// A discovered store moves --root from its default to the repository root, so a subdirectory
// run reads the repository's settings and lane root; an explicit --root is kept.
func TestStoreDiscoveryMovesDefaultRootToRepository(t *testing.T) {
	repo := initRepo(t)
	initRepoStore(t, repo)
	sub := filepath.Join(repo, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	fs := storeFlagSet(t)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	root := fs.Lookup("root").Value.String()
	if err := storepath.Default(fs); err != nil {
		t.Fatal(err)
	}
	rootPtr := new(string)
	*rootPtr = root
	if err := requireStore(fs, rootPtr); err != nil {
		t.Fatalf("requireStore refused a discoverable store: %v", err)
	}
	if *rootPtr != repo {
		t.Fatalf("root = %q, want repository %q", *rootPtr, repo)
	}
}
