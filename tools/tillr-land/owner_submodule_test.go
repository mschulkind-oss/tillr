package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
)

func TestPredictOwnerSubmoduleIgnoresInnerUntrackedFiles(t *testing.T) {
	t.Parallel()

	sub := t.TempDir()
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
		return string(out)
	}
	runGit(sub, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(sub, "mod.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(sub, "add", "mod.py")
	runGit(sub, "commit", "-m", "sub1")
	if err := os.WriteFile(filepath.Join(sub, "mod.py"), []byte("x = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(sub, "add", "mod.py")
	runGit(sub, "commit", "-m", "sub2")

	repo := t.TempDir()
	runGit(repo, "init", "-b", "main")
	cmd := exec.Command("git", "-C", repo, "-c", "protocol.file.allow=always", "submodule", "add", sub, "site/packages/lab-journal")
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("submodule add: %v\n%s", err, out)
	}
	runGit(repo, "commit", "-m", "add submodule")
	baseSHA := string(runGit(repo, "rev-parse", "HEAD"))
	baseSHA = baseSHA[:len(baseSHA)-1]

	// Candidate updates the submodule gitlink.
	runGit(repo, "checkout", "-b", "cand")
	runGit(repo, "-C", "site/packages/lab-journal", "checkout", "HEAD~1")
	runGit(repo, "add", "site/packages/lab-journal")
	runGit(repo, "commit", "-m", "update submodule")
	candSHA := string(runGit(repo, "rev-parse", "HEAD"))
	candSHA = candSHA[:len(candSHA)-1]

	runGit(repo, "checkout", "main")
	// Untracked __pycache__/*.pyc inside the submodule on main must not be enumerated.
	pycache := filepath.Join(repo, "site", "packages", "lab-journal", "__pycache__")
	if err := os.MkdirAll(pycache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pycache, "mod.cpython-313.pyc"), []byte("pyc"), 0o644); err != nil {
		t.Fatal(err)
	}

	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	held, err := trunk.PredictOwner("main", baseSHA, candSHA)
	if err != nil {
		t.Fatalf("PredictOwner: %v", err)
	}
	if !slices.Equal(held, []string{"site/packages/lab-journal"}) {
		t.Fatalf("PredictOwner = %v, want only [site/packages/lab-journal]", held)
	}
}
