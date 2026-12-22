package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The run face takes --store through its own flag set, so it must refuse through the
// shared store discovery too, naming the expected path when a repository has no store.
func TestRunFaceRefusesRepositoryWithoutStoreNamingExpectedPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(root)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	var out bytes.Buffer
	_, code := runFace([]string{"--run", "run-x"}, &out)
	os.Stderr = saved
	w.Close()
	var stderr bytes.Buffer
	if _, err := stderr.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	if code != 2 {
		t.Fatalf("run without a store exited %d; want usage 2", code)
	}
	want := filepath.Join(root, ".tillr", "state.db")
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("refusal does not name the expected store path %q: %q", want, stderr.String())
	}
}
