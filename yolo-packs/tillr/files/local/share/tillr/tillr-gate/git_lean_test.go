package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// initGitLeanRepo creates a git repo whose .tillr.toml declares the git-lean charter and
// whose tools/gate/checks directory holds one declaration with the given command.
func initGitLeanRepo(t *testing.T, checkID string, command []string) (string, string) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	write := func(rel string, body []byte) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(map[string]any{
		"id":        checkID,
		"label":     checkID,
		"scope":     "tree",
		"tier":      "fast",
		"budget_ms": 1000,
		"command":   command,
	})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join("tools", "gate", "checks", checkID+".json"), raw)
	write(".tillr.toml", []byte("[charter]\nname = \"git-lean\"\n"))
	write("README.md", []byte("# Git lean\n"))
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "base")
	head := git("rev-parse", "HEAD")
	return root, head[:len(head)-1]
}

func TestGitLeanCharterChecksPassAndRefuse(t *testing.T) {
	logs := t.TempDir()

	pass, passHead := initGitLeanRepo(t, "lean-pass", []string{"true"})
	if code := checksFace([]string{"--fast-tree", "--base", passHead, "--head", passHead, "--worktree", pass, "--logs", filepath.Join(logs, "pass")}); code != 0 {
		t.Fatalf("git-lean repo with a passing check exited %d, want 0", code)
	}

	fail, failHead := initGitLeanRepo(t, "lean-fail", []string{"false"})
	if code := checksFace([]string{"--fast-tree", "--base", failHead, "--head", failHead, "--worktree", fail, "--logs", filepath.Join(logs, "fail")}); code != record.ExitNegative {
		t.Fatalf("git-lean repo with a failing check exited %d, want %d", code, record.ExitNegative)
	}
}
