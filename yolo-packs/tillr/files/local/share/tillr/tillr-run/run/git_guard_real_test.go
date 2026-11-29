package run

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFindRealGitSkipsAnotherRunsLaneShimDirectory pins that a run started inside another
// lane run (its PATH still leads with the outer run's shim directory) does not take the outer
// shim as the real git. The outer shim forwards to the next git behind its own directory, which
// is the inner guard, which would exec the outer shim again, forever.
func TestFindRealGitSkipsAnotherRunsLaneShimDirectory(t *testing.T) {
	root := t.TempDir()
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outerBin := filepath.Join(root, "outer", "shims", "bin")
	write(filepath.Join(outerBin, "git"))
	write(filepath.Join(root, "outer", "shims", "lib", "shim-lib.sh"))
	realBin := filepath.Join(root, "real")
	write(filepath.Join(realBin, "git"))

	got := findRealGit(outerBin+string(os.PathListSeparator)+realBin, filepath.Join(root, "guard", "git"))
	if want := filepath.Join(realBin, "git"); got != want {
		t.Fatalf("findRealGit = %q, want %q (the outer lane shim must be skipped)", got, want)
	}
}
