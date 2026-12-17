package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateInstallRoot makes the executable-relative and checkout rungs of install-root resolution
// find nothing: TILLR_INSTALL_ROOT is unset, the working directory is outside any checkout, and
// HOME is a fresh directory the test controls.
func isolateInstallRoot(t *testing.T) string {
	t.Helper()
	t.Setenv("TILLR_INSTALL_ROOT", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The user-cache rung self-extracts embedded support files under XDG_CACHE_HOME. A regular
	// file there makes that extraction fail, so the cache rung finds nothing as well.
	cacheFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(cacheFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", cacheFile)
	t.Chdir(t.TempDir())
	return home
}

func TestLoadWorkflowFallsBackToUserShareInstall(t *testing.T) {
	home := isolateInstallRoot(t)
	wfDir := filepath.Join(home, ".local", "share", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "scout-then-build@v1.json"), []byte(workflowFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := LoadWorkflow(t.TempDir(), "scout-then-build@v1", nil)
	if err != nil {
		t.Fatalf("LoadWorkflow via ~/.local/share/tillr failed: %v", err)
	}
	if w.Name != "scout-then-build" {
		t.Fatalf("loaded workflow %q, want scout-then-build", w.Name)
	}
}

func TestLoadWorkflowReportsUnlocatableInstallRoot(t *testing.T) {
	isolateInstallRoot(t)
	_, err := LoadWorkflow(t.TempDir(), "scout-then-build@v1", nil)
	if !errors.Is(err, ErrInstallRootUnavailable) {
		t.Fatalf("got %v, want ErrInstallRootUnavailable", err)
	}
	if !strings.Contains(err.Error(), "cannot locate tillr installation root; set TILLR_INSTALL_ROOT") {
		t.Fatalf("install-root error text = %q", err.Error())
	}
	if strings.Contains(err.Error(), "workflow-invalid") {
		t.Fatalf("install-root failure must not read as workflow-invalid: %v", err)
	}
}

func TestLoadWorkflowMissingFileIsNotInstallRootError(t *testing.T) {
	isolateInstallRoot(t)
	installRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(installRoot, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)
	_, err := LoadWorkflow(t.TempDir(), "scout-then-build@v1", nil)
	if err == nil {
		t.Fatal("LoadWorkflow of a workflow present in no location succeeded")
	}
	if errors.Is(err, ErrInstallRootUnavailable) || strings.Contains(err.Error(), "cannot locate tillr installation root") {
		t.Fatalf("missing workflow file reported as install-root failure: %v", err)
	}
}

func TestLoadWorkflowRepoFileNeedsNoInstallRoot(t *testing.T) {
	isolateInstallRoot(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "workflows", "scout-then-build@v1.json"), []byte(workflowFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorkflow(root, "scout-then-build@v1", nil); err != nil {
		t.Fatalf("LoadWorkflow of a repository workflow failed without an install root: %v", err)
	}
}
