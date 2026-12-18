package workflow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/setupcheck"
)

// writeGitLeanRepo creates a repository whose .tillr.toml selects the built-in git-lean charter.
// It creates no config/tillr/workflows directory.
func writeGitLeanRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\nname = \"git-lean\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "tillr", "workflows")); !os.IsNotExist(err) {
		t.Fatalf("config/tillr/workflows must be absent, stat err = %v", err)
	}
	return root
}

// TestExplicitWorkflowResolvesFromBuiltinGitLeanWithoutRepoWorkflows covers a built-in git-lean
// repository with no config/tillr/workflows directory whose item names single-worker@v1
// explicitly. The name must resolve from the active built-in charter's embedded workflows and
// must not fail as a missing repository file.
func TestExplicitWorkflowResolvesFromBuiltinGitLeanWithoutRepoWorkflows(t *testing.T) {
	isolateInstallRoot(t)
	root := writeGitLeanRepo(t)

	charterPath, origin, found, err := setupcheck.ResolveCharterWorkflowFile(root, "single-worker@v1")
	if err != nil {
		t.Fatalf("ResolveCharterWorkflowFile: %v", err)
	}
	if !found {
		t.Fatal("ResolveCharterWorkflowFile found no built-in git-lean single-worker@v1")
	}
	if origin != setupcheck.WorkflowOriginBuiltinCharter {
		t.Fatalf("origin = %v, want built-in charter (path %s)", origin, charterPath)
	}

	w, err := LoadWorkflow(root, "single-worker@v1", nil)
	if err != nil {
		t.Fatalf("LoadWorkflow(single-worker@v1) = %v; want built-in resolution", err)
	}
	if len(w.Stages) != 1 || w.Stages[0].ID != "work" {
		t.Fatalf("stages = %+v, want one work stage", w.Stages)
	}
}

// TestRepoWorkflowOverrideWinsOverBuiltinGitLean covers a built-in git-lean repository that
// carries its own config/tillr/workflows/single-worker@v1.json. The repository override must
// win; the embedded graph is only the fallback when no override exists.
func TestRepoWorkflowOverrideWinsOverBuiltinGitLean(t *testing.T) {
	isolateInstallRoot(t)
	root := writeGitLeanRepo(t)
	dir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	override := `{"name":"single-worker","version":1,"stages":[{"id":"override-work","kind":"agent","seat":"build","access":"write","timeout_ms":2700000}],"edges":[]}`
	if err := os.WriteFile(filepath.Join(dir, "single-worker@v1.json"), []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := LoadWorkflow(root, "single-worker@v1", nil)
	if err != nil {
		t.Fatalf("LoadWorkflow(single-worker@v1) with repo override = %v", err)
	}
	if len(w.Stages) != 1 || w.Stages[0].ID != "override-work" {
		t.Fatalf("stages = %+v, want the repository override's override-work stage", w.Stages)
	}
}
