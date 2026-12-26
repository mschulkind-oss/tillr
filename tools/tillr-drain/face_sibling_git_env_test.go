package main_test

import (
	"path/filepath"
	"testing"
)

// The sibling binaries are built by a child `go build` that inherits this process's
// environment. When the test process runs under a git hook or a gate that exports GIT_DIR,
// go's VCS stamping reads that repository instead of the module's, fails with exit status
// 1, and faceSiblingBins caches the failure for every case in the package. A binary needs no
// VCS stamp, so the build must not depend on the git environment at all.
func TestFaceSiblingBuildIgnoresStrayGitDir(t *testing.T) {
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "no-such-repo.git"))
	out := filepath.Join(t.TempDir(), "tillr-run")
	if err := buildFaceSibling(faceSiblingSource("tillr-run"), out); err != nil {
		t.Fatalf("sibling build failed under a stray GIT_DIR: %v", err)
	}
}
