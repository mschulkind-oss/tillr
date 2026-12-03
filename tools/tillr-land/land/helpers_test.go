package land_test

import (
	"os"
	"testing"
)

// Scratch lives under os.TempDir() (per-check /tmp on tmpfs when run under tillr-gate or JudgeHeavy).
func scratchRoot() string {
	return os.TempDir()
}

func scratch(t *testing.T) string {
	t.Helper()
	root := scratchRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("cannot create the scratch root: %v", err)
	}
	dir, err := os.MkdirTemp(root, "tillr-land-test-")
	if err != nil {
		t.Fatalf("cannot create the scratch directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
