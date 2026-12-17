package heavy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusReadsConfiguredTrunkBranchWithoutMain(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Heavy Test",
			"GIT_AUTHOR_EMAIL=heavy-test@example.invalid",
			"GIT_COMMITTER_NAME=Heavy Test",
			"GIT_COMMITTER_EMAIL=heavy-test@example.invalid",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init", "-b", "dev")
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[trunk]\nbranch = \"dev\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".tillr.toml")
	runGit("commit", "-m", "init on dev")
	tip := runGit("rev-parse", "HEAD")

	st, err := ReadStatus(context.Background(), dir, "")
	if err != nil {
		t.Fatalf("ReadStatus: %v", err)
	}
	if st.TipCommit != tip {
		t.Fatalf("TipCommit = %q, want %q", st.TipCommit, tip)
	}
}

func TestStatusFromCurrentDirectoryReadsConfiguredTrunkBranch(t *testing.T) {
	dir := t.TempDir()
	gitIn := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Heavy Test",
			"GIT_AUTHOR_EMAIL=heavy-test@example.invalid",
			"GIT_COMMITTER_NAME=Heavy Test",
			"GIT_COMMITTER_EMAIL=heavy-test@example.invalid",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitIn("init", "-b", "dev")
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[trunk]\nbranch = \"dev\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn("add", ".tillr.toml")
	gitIn("commit", "-m", "init on dev")
	tip := gitIn("rev-parse", "HEAD")

	// An empty root means the current directory, as it does for git.
	t.Chdir(dir)
	st, err := ReadStatus(context.Background(), "", "")
	if err != nil {
		t.Fatalf("ReadStatus with empty root: %v", err)
	}
	if st.TipCommit != tip {
		t.Fatalf("TipCommit = %q, want %q", st.TipCommit, tip)
	}
}

func TestStatusFallsBackToMainOnlyWhenTrunkUnset(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("git", "-C", dir, "init", "-b", "main")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=Heavy Test", "GIT_AUTHOR_EMAIL=heavy-test@example.invalid",
		"GIT_COMMITTER_NAME=Heavy Test", "GIT_COMMITTER_EMAIL=heavy-test@example.invalid")
	commit := exec.Command("git", "-C", dir, "commit", "--allow-empty", "-m", "init on main")
	commit.Env = env
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	rev := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	tipRaw, err := rev.Output()
	if err != nil {
		t.Fatal(err)
	}
	st, err := ReadStatus(context.Background(), dir, "")
	if err != nil {
		t.Fatalf("ReadStatus with unset trunk: %v", err)
	}
	if want := strings.TrimSpace(string(tipRaw)); st.TipCommit != want {
		t.Fatalf("TipCommit = %q, want main tip %q", st.TipCommit, want)
	}
}
