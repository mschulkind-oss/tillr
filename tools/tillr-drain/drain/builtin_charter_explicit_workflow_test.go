package drain

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExplicitSingleWorkerSelectsFromBuiltinGitLeanWithoutRepoWorkflows covers item selection
// for a built-in git-lean repository with no config/tillr/workflows directory. An item whose
// workflow is the explicit single-worker@v1 must select the embedded workflow instead of
// holding as workflow-invalid.
func TestExplicitSingleWorkerSelectsFromBuiltinGitLeanWithoutRepoWorkflows(t *testing.T) {
	isolateExplicitWorkflowInstall(t)
	root := explicitGitLeanRepo(t)

	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, itemRow{
		ItemID:   "item-explicit-single-worker",
		Seat:     "build",
		Workflow: singleWorkerWorkflow,
	}, nil, nil)
	if err != nil {
		t.Fatalf("selectWorkflowFromStored(explicit %s) = %v; want built-in resolution", singleWorkerWorkflow, err)
	}
	if selected != singleWorkerWorkflow || source != "block" {
		t.Fatalf("selected=%q source=%q, want (%q, %q)", selected, source, singleWorkerWorkflow, "block")
	}
	if w == nil || len(w.Stages) != 1 || w.Stages[0].ID != "work" || w.Stages[0].Seat != "build" {
		t.Fatalf("workflow = %+v, want one work stage on seat build", w)
	}
}

// TestExplicitSingleWorkerRepoOverrideWinsOverBuiltinGitLean keeps a repository override
// authoritative: with config/tillr/workflows/single-worker@v1.json present, the explicit item
// selects the override's graph rather than the embedded one.
func TestExplicitSingleWorkerRepoOverrideWinsOverBuiltinGitLean(t *testing.T) {
	isolateExplicitWorkflowInstall(t)
	root := explicitGitLeanRepo(t)
	dir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	override := `{"name":"single-worker","version":1,"stages":[{"id":"override-work","kind":"agent","seat":"build","access":"write","timeout_ms":2700000}],"edges":[]}`
	if err := os.WriteFile(filepath.Join(dir, singleWorkerWorkflow+".json"), []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	w, _, _, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, itemRow{
		ItemID:   "item-explicit-single-worker",
		Seat:     "build",
		Workflow: singleWorkerWorkflow,
	}, nil, nil)
	if err != nil {
		t.Fatalf("selectWorkflowFromStored with repo override = %v", err)
	}
	if w == nil || len(w.Stages) != 1 || w.Stages[0].ID != "override-work" {
		t.Fatalf("workflow = %+v, want the repository override's override-work stage", w)
	}
}

// explicitGitLeanRepo creates a repository that selects the built-in git-lean charter and has
// no config/tillr/workflows directory.
func explicitGitLeanRepo(t *testing.T) string {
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

// isolateExplicitWorkflowInstall points HOME, the install root and the cache at empty places so
// only the embedded built-in charter can supply single-worker@v1.
func isolateExplicitWorkflowInstall(t *testing.T) {
	t.Helper()
	t.Setenv("TILLR_INSTALL_ROOT", "")
	t.Setenv("HOME", t.TempDir())
	cacheFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(cacheFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", cacheFile)
	t.Chdir(t.TempDir())
}
