package drainmodel

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestLoopDirTier2StoragePrecedence(t *testing.T) {
	root := t.TempDir()
	configScratch := filepath.Join(root, "configured")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"configured\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_SCRATCH_DIR", "")
	want := filepath.Join(configScratch, settings.RepoStorageScope(root), LoopDirName)
	if got := LoopDir(root); got != want {
		t.Fatalf("LoopDir = %q, want %q", got, want)
	}
	if got := RunDir(root, "run-1"); got != filepath.Join(want, "run-1") {
		t.Fatalf("RunDir = %q", got)
	}
	envScratch := t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", envScratch)
	if got := LoopDir(root); got != filepath.Join(envScratch, settings.RepoStorageScope(root), LoopDirName) {
		t.Fatalf("env LoopDir = %q", got)
	}
}
