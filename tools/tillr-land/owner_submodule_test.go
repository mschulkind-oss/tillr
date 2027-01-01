package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

func setupNewSubmoduleRepo(t *testing.T) (repo, baseSHA, candSHA, subSHA string) {
	t.Helper()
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
		return strings.TrimSpace(string(out))
	}

	sub := t.TempDir()
	runGit(sub, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(sub, "mod.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(sub, "add", "mod.py")
	runGit(sub, "commit", "-m", "sub1")
	subSHA = runGit(sub, "rev-parse", "HEAD")

	repo = t.TempDir()
	runGit(repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")
	baseSHA = runGit(repo, "rev-parse", "HEAD")

	runGit(repo, "checkout", "-b", "cand")
	cmd := exec.Command("git", "-C", repo, "-c", "protocol.file.allow=always", "submodule", "add", sub, "site/packages/lab-journal")
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("submodule add: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "z-sibling.txt"), []byte("sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "z-sibling.txt")
	runGit(repo, "commit", "-m", "add submodule")
	candSHA = runGit(repo, "rev-parse", "HEAD")

	runGit(repo, "checkout", "main")
	if err := os.RemoveAll(filepath.Join(repo, "site")); err != nil {
		t.Fatal(err)
	}
	if status := runGit(repo, "status", "-s"); status != "" {
		t.Fatalf("expected clean main checkout, got %q", status)
	}
	return repo, baseSHA, candSHA, subSHA
}

func TestLandAddsNewSubmoduleOnCleanTrunk(t *testing.T) {
	t.Parallel()
	repo, baseSHA, candSHA, subSHA := setupNewSubmoduleRepo(t)

	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	held, err := trunk.PredictOwner("main", baseSHA, candSHA)
	if err != nil {
		t.Fatalf("PredictOwner: %v", err)
	}
	if len(held) > 0 {
		t.Fatalf("PredictOwner = %v, want empty", held)
	}

	plan, err := trunk.PlanOwner("main", "run-sub-add", baseSHA, candSHA)
	if err != nil {
		t.Fatalf("PlanOwner: %v", err)
	}
	if len(plan.Held()) > 0 {
		t.Fatalf("PlanOwner.Held = %v, want empty", plan.Held())
	}
	if _, err := trunk.MoveOwner(plan, "main", candSHA, baseSHA); err != nil {
		t.Fatalf("MoveOwner: %v", err)
	}

	runGit := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if got := runGit("rev-parse", "main"); got != candSHA {
		t.Fatalf("main = %s, want %s", got, candSHA)
	}
	subPath := filepath.Join(repo, "site", "packages", "lab-journal")
	info, err := os.Stat(subPath)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected %s to be a directory (err=%v)", subPath, err)
	}
	entries, err := os.ReadDir(subPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected %s to be empty, got %d entries", subPath, len(entries))
	}
	stage := runGit("ls-files", "--stage", "site/packages/lab-journal")
	if !strings.HasPrefix(stage, "160000 "+subSHA) {
		t.Fatalf("ls-files --stage = %q, want prefix %q", stage, "160000 "+subSHA)
	}
	if status := runGit("status", "-s"); status != "" {
		t.Fatalf("expected clean checkout after MoveOwner, got %q", status)
	}
}

func TestPredictOwnerNewSubmoduleConflictsWhenPathExistsOnDisk(t *testing.T) {
	t.Parallel()
	repo, baseSHA, candSHA, _ := setupNewSubmoduleRepo(t)

	subPath := filepath.Join(repo, "site", "packages", "lab-journal")
	if err := os.MkdirAll(filepath.Dir(subPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte("untracked\n"), 0o644); err != nil {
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
		t.Fatalf("PredictOwner = %v, want [site/packages/lab-journal]", held)
	}
}

func TestLandAddsNewSubmoduleUndoRemovesEmptyDir(t *testing.T) {
	repo, baseSHA, candSHA, _ := setupNewSubmoduleRepo(t)
	defer land.ResetOwnerHooks()

	land.OwnerHooks.InstallFault = func(path string) error {
		if path == "z-sibling.txt" {
			return errors.New("injected sibling fault")
		}
		return nil
	}

	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := trunk.PlanOwner("main", "run-sub-undo", baseSHA, candSHA)
	if err != nil {
		t.Fatalf("PlanOwner: %v", err)
	}
	if _, err := trunk.MoveOwner(plan, "main", candSHA, baseSHA); err == nil {
		t.Fatalf("expected MoveOwner to fail on injected fault")
	}

	if _, err := os.Stat(filepath.Join(repo, "site")); !os.IsNotExist(err) {
		t.Fatalf("expected site/ to be removed on undo, stat err = %v", err)
	}
	out, err := exec.Command("git", "-C", repo, "status", "-s").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("expected clean checkout after undo, got %q", string(out))
	}
}
