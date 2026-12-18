package native

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeepGoingAcceptsReplyOnlyCommentRunAtCleanBase(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "doc.md"), []byte("doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "doc.md")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")

	ec := endingConfig{HasEndingContract: true, WorkDir: repo, DurableDir: t.TempDir(), BaseSHA: base}
	reply := "Replies written to replies.jsonl.\n\nRESULT: done"

	if got, nudge := keepGoingNudge(ec, StopEndTurn, reply, 0, 3); !nudge || !strings.Contains(got, "there is no commit") {
		t.Fatalf("reply-only run without AllowReplyOnly: got %q nudge=%v, want no-commit nudge", got, nudge)
	}

	ec.AllowReplyOnly = true
	if got, nudge := keepGoingNudge(ec, StopEndTurn, reply, 0, 3); nudge {
		t.Fatalf("reply-only run at clean base: got nudge %q, want settle", got)
	}
}
