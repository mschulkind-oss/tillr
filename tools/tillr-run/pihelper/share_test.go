package pihelper

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestResolvePiDirOperatedRepoUsesShareRoot(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("TILLR_INSTALL_ROOT", "")
	t.Setenv("TILLR_PI_ADAPTER_DIR", "")
	t.Setenv("TILLR_NON_LANDING", "")
	t.Chdir(repo)
	// No install is reachable from a bare repo: the operated-repo candidate is the answer.
	if got := resolvePiDir(""); got == "" {
		t.Fatal("expected a candidate")
	}
	// With an install root set, the share-rooted pi directory wins over the missing candidate.
	install := filepath.Join(root, "share", "tillr")
	t.Setenv("TILLR_INSTALL_ROOT", install)
	if got, want := resolvePiDir(""), filepath.Join(install, "tillr-run", "backends", "pi"); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}
