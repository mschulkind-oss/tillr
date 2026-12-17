package run

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/tmpspill"
)

func TestRunTmpDirHonorsTmpRootEnv(t *testing.T) {
	root := filepath.Join(t.TempDir(), "relocated", "tmp")
	t.Setenv(tmpspill.RootEnv, root)
	dir, unlock := makeRunTmpDir()
	defer unlock()
	defer os.RemoveAll(dir)
	if dir == "" {
		t.Fatal("makeRunTmpDir returned no directory under TILLR_RUN_TMP_ROOT")
	}
	if filepath.Dir(dir) != root {
		t.Fatalf("run tmp dir %q is not directly under %q", dir, root)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("run tmp dir %q not created: %v", dir, err)
	}
}
