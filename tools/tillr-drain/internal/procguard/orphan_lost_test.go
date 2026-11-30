package procguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// S13: each unconfirmed resumable session is named by the confirmation that failed.
func TestFailedSessionConfirmationNamesTheFailedConfirmation(t *testing.T) {
	const session = "123e4567-e89b-12d3-a456-426614174000"
	setup := func(t *testing.T) (root, lane, target string) {
		root = t.TempDir()
		lane, target = filepath.Join(root, "lane"), filepath.Join(root, "worktree")
		for _, dir := range []string{lane, target, filepath.Join(root, ".tillr", "loop", "run-a")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write := func(path, body string) {
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(lane, "run-a.log"), "log\n")
		write(filepath.Join(lane, "BRIEF.md"), "brief\n")
		write(filepath.Join(lane, run.SessionIDFile), session+"\n")
		return
	}
	check := func(root, lane, target string) string {
		failed, err := FailedSessionConfirmation(root, "run-a", lane, target, "BRIEF.md")
		if err != nil {
			t.Fatal(err)
		}
		return failed
	}
	t.Run("worktree", func(t *testing.T) {
		root, lane, target := setup(t)
		os.RemoveAll(target)
		if got := check(root, lane, target); !strings.HasPrefix(got, "worktree:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("log", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, "run-a.log"))
		if got := check(root, lane, target); !strings.HasPrefix(got, "log:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("brief", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, "BRIEF.md"))
		if got := check(root, lane, target); !strings.HasPrefix(got, "brief:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("session_id", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, run.SessionIDFile))
		if got := check(root, lane, target); !strings.HasPrefix(got, "session_id:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("session_id not staged for this run", func(t *testing.T) {
		root, lane, target := setup(t)
		if got := check(root, lane, target); !strings.HasPrefix(got, "session_id:") {
			t.Fatalf("an unstaged session was confirmed: %q", got)
		}
	})
}

func TestNotRecordedSpelling(t *testing.T) {
	if NotRecorded != "not recorded" {
		t.Fatalf("NotRecorded = %q", NotRecorded)
	}
}
