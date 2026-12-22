package storepath

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// needGit skips a test that needs the git binary, and pins discovery to stop at dir's
// parent so a checkout above a temporary directory cannot answer for it.
func needGit(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(withoutGitOverrides(os.Environ()), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newRepo makes a git repository at root with one commit and a store under .tillr.
func newRepo(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	needGit(t, root)
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Expected(root), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// sameDir compares two paths after resolving symlinks (temporary directories may sit
// behind one on some hosts).
func sameDir(t *testing.T, got, want string) bool {
	t.Helper()
	g, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := filepath.EvalSymlinks(want)
	if err != nil {
		t.Fatal(err)
	}
	return g == w
}

func TestResolveFromRepositoryRootAndSubdirectory(t *testing.T) {
	root := newRepo(t)
	sub := filepath.Join(root, "docs", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{root, sub} {
		store, gotRoot, err := Resolve(start)
		if err != nil {
			t.Fatal(err)
		}
		if store == "" || !sameDir(t, store, Expected(root)) || !sameDir(t, gotRoot, root) {
			t.Fatalf("Resolve(%s) = %q, %q; want %q under %q", start, store, gotRoot, Expected(root), root)
		}
	}
}

func TestResolveIgnoresNestedStoreOutsideRepositoryRoot(t *testing.T) {
	root := newRepo(t)
	nested := filepath.Join(root, "sub")
	if err := os.MkdirAll(filepath.Join(nested, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, ".tillr", "state.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	store, gotRoot, err := Resolve(nested)
	if err != nil {
		t.Fatal(err)
	}
	if !sameDir(t, store, Expected(root)) {
		t.Fatalf("nested store answered %q; want the repository store %q", store, Expected(root))
	}
	if !sameDir(t, gotRoot, root) {
		t.Fatalf("root = %q; want %q", gotRoot, root)
	}
}

func TestResolveLinkedWorktreeAnswersMainCheckoutStore(t *testing.T) {
	root := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitRun(t, root, "worktree", "add", "-q", "--detach", wt)
	store, _, err := Resolve(wt)
	if err != nil {
		t.Fatal(err)
	}
	if !sameDir(t, store, Expected(root)) {
		t.Fatalf("linked worktree answered %q; want the main checkout store %q", store, Expected(root))
	}
}

func TestResolveOutsideRepositoryAnswersNothing(t *testing.T) {
	outside := t.TempDir()
	needGit(t, outside)
	store, root, err := Resolve(outside)
	if err != nil {
		t.Fatal(err)
	}
	if store != "" || root != "" {
		t.Fatalf("outside a repository Resolve = %q, %q; want nothing", store, root)
	}
}

func TestRequireNamesExpectedPathWhenStoreMissing(t *testing.T) {
	root := newRepo(t)
	if err := os.Remove(Expected(root)); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("store", "", "")
	fs.String("root", root, "")
	err := Require(fs)
	if err == nil {
		t.Fatal("Require without a store answered nil")
	}
	if !strings.Contains(err.Error(), Expected(root)) && !strings.Contains(err.Error(), filepath.Join(filepath.Base(root), ".tillr", "state.db")) {
		t.Fatalf("refusal %q does not name the expected store path %q", err, Expected(root))
	}
}

func TestRequireRefusesOutsideRepository(t *testing.T) {
	outside := t.TempDir()
	needGit(t, outside)
	t.Chdir(outside)
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("store", "", "")
	err := Require(fs)
	if err == nil || !strings.Contains(err.Error(), "--store") {
		t.Fatalf("Require outside a repository = %v; want a --store refusal", err)
	}
	if !strings.Contains(err.Error(), ".tillr/state.db") {
		t.Fatalf("Require outside a repository = %q; want the repository-relative .tillr/state.db named", err)
	}
}

func TestExplicitStoreIsAuthoritative(t *testing.T) {
	root := newRepo(t)
	t.Chdir(root)
	explicit := filepath.Join(t.TempDir(), "other.db")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("store", "", "")
	fs.String("root", root, "")
	if err := fs.Parse([]string{"--store", explicit}); err != nil {
		t.Fatal(err)
	}
	if err := Require(fs); err != nil {
		t.Fatal(err)
	}
	if got := fs.Lookup("store").Value.String(); got != explicit {
		t.Fatalf("explicit --store became %q", got)
	}
}

func TestDefaultFillsStoreWithoutMarkingItExplicit(t *testing.T) {
	root := newRepo(t)
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("store", "", "")
	fs.String("root", root, "")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := Default(fs); err != nil {
		t.Fatal(err)
	}
	if got := fs.Lookup("store").Value.String(); !sameDir(t, got, Expected(root)) {
		t.Fatalf("Default store = %q; want %q", got, Expected(root))
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "store" {
			t.Fatal("Default marked --store as explicitly set")
		}
	})
}

// A --root that holds its own store answers that store, not the enclosing repository's.
func TestDefaultNamedRootBeatsEnclosingRepository(t *testing.T) {
	outer := newRepo(t)
	inner := filepath.Join(outer, "nested")
	if err := os.MkdirAll(filepath.Join(inner, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Expected(inner), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("store", "", "")
	fs.String("root", inner, "")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := Require(fs); err != nil {
		t.Fatal(err)
	}
	if got := fs.Lookup("store").Value.String(); !sameDir(t, got, Expected(inner)) {
		t.Fatalf("store = %q; want the named root's %q", got, Expected(inner))
	}
}
