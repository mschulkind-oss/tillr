package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// storeRepo makes a real git repository with one commit and an empty store under .tillr.
func storeRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), filepath.Join(root, ".tillr", "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestListDefaultsStoreFromRepositoryRoot(t *testing.T) {
	root := storeRepo(t)
	t.Chdir(root)
	if code, out := RunInProcess([]string{"list"}, "", t.TempDir()); code != 0 {
		t.Fatalf("list from the repository root exited %d: %s", code, out)
	}
}

func TestListDefaultsStoreFromSubdirectory(t *testing.T) {
	root := storeRepo(t)
	sub := filepath.Join(root, "docs", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if code, out := RunInProcess([]string{"list"}, "", t.TempDir()); code != 0 {
		t.Fatalf("list from a subdirectory exited %d: %s", code, out)
	}
}

func TestListExplicitStoreIsAuthoritative(t *testing.T) {
	outside := t.TempDir()
	t.Chdir(outside)
	explicit := filepath.Join(storeRepo(t), ".tillr", "state.db")
	if code, out := RunInProcess([]string{"list", "--store", explicit}, "", t.TempDir()); code != 0 {
		t.Fatalf("explicit --store exited %d: %s", code, out)
	}
}

func TestListRefusesOutsideRepositoryNamingNoStore(t *testing.T) {
	outside := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	code, out := RunInProcessWithIO([]string{"list"}, "", map[string]string{
		"BOARD_DB":       "",
		"XDG_STATE_HOME": t.TempDir(),
	}, true)
	if code != 2 {
		t.Fatalf("list outside a repository exited %d; want refusal 2: %s", code, out)
	}
	if !strings.Contains(string(out), "--store") {
		t.Fatalf("refusal does not name --store: %s", out)
	}
}

func TestListRefusesRepositoryWithoutStoreNamingExpectedPath(t *testing.T) {
	root := storeRepo(t)
	if err := os.Remove(filepath.Join(root, ".tillr", "state.db")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	code, out := RunInProcessWithIO([]string{"list"}, "", map[string]string{
		"BOARD_DB":       "",
		"XDG_STATE_HOME": t.TempDir(),
	}, true)
	if code != 2 {
		t.Fatalf("list without a store exited %d; want refusal 2: %s", code, out)
	}
	want := filepath.Join(root, ".tillr", "state.db")
	if !strings.Contains(string(out), want) {
		t.Fatalf("refusal does not name the expected store path %q: %s", want, out)
	}
}
