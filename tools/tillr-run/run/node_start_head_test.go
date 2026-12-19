package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteNodeStartHeadRecordsHeadOnceForConflictAnswer(t *testing.T) {
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "start")
	head := git("rev-parse", "HEAD")
	durable := t.TempDir()
	conflict := `{"kind":"conflict-answer"}`

	writeNodeStartHead(durable, work, conflict)
	raw, err := os.ReadFile(filepath.Join(durable, NodeStartHeadFile))
	if err != nil {
		t.Fatalf("node-start-head not written: %v", err)
	}
	if strings.TrimSpace(string(raw)) != head {
		t.Fatalf("node-start-head = %q, want HEAD %q", raw, head)
	}

	git("commit", "-q", "--allow-empty", "-m", "later")
	writeNodeStartHead(durable, work, conflict)
	again, _ := os.ReadFile(filepath.Join(durable, NodeStartHeadFile))
	if string(again) != string(raw) {
		t.Fatalf("a second call must keep the first start commit: %q -> %q", raw, again)
	}
}

func TestWriteNodeStartHeadSkipsOtherKindsAndNonGit(t *testing.T) {
	durable := t.TempDir()
	writeNodeStartHead(durable, t.TempDir(), `{"kind":"report"}`)
	writeNodeStartHead(durable, t.TempDir(), `{"kind":"conflict-answer"}`)
	if _, err := os.Stat(filepath.Join(durable, NodeStartHeadFile)); err == nil {
		t.Fatal("node-start-head must not be written for other kinds or outside a Git worktree")
	}
}
