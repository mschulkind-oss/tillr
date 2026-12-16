package joinmerge

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunGitAllowConflictScrubsAmbientGitDir(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "elsewhere"))
	out, code, err := runGitAllowConflict(context.Background(), repo, "rev-parse", "--git-dir")
	if err != nil || code != 0 {
		t.Fatalf("rev-parse --git-dir: code=%d err=%v", code, err)
	}
	if got := strings.TrimSpace(out); got != ".git" {
		t.Errorf("--git-dir = %q, want .git: ambient GIT_DIR leaked into the call", got)
	}
}
