package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A pass that hid failed tests is never remembered: the next proof of the same read set
// runs the check again, so a test that still fails is disabled and listed again.
func TestAPassThatDisabledTestsIsNotRemembered(t *testing.T) {
	root := scratch(t, "disabled-not-remembered")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("src/main.go", "package main\n")
	ran := filepath.Join(root, "heavy.ran")
	decl, _ := json.Marshal(map[string]any{
		"id": "heavy-disabling", "label": "x", "scope": "tree", "tier": "heavy", "timeout_ms": 5000,
		"reads":   []string{"src/"},
		"command": []string{"sh", "-c", "echo ran >> '" + ran + "'; if [ -n \"$DISABLE_ONCE\" ]; then printf x > \"$TILLR_GO_SHARDS_DISABLE_FAILED_OUT\"; fi"},
	})
	write("checks/heavy-disabling.json", string(decl))
	git("add", ".")
	git("commit", "-qm", "base")

	run := func(disable bool) string {
		t.Helper()
		cmd := exec.Command(gateBinary(t), "checks", "--heavy-tree", "--base", "HEAD", "--head", "HEAD", "--worktree", root,
			"--checks", "checks", "--logs", scratch(t, "disabled-logs"))
		cmd.Env = os.Environ()
		if disable {
			cmd.Env = append(cmd.Env, "DISABLE_ONCE=1", "TILLR_GO_SHARDS_DISABLE_FAILED_OUT="+filepath.Join(root, "out.json"))
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("heavy checks: %v\n%s", err, &stderr)
		}
		var v struct {
			Payload struct {
				Checks []struct{ Result, Memory string } `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &v); err != nil || len(v.Payload.Checks) != 1 || v.Payload.Checks[0].Result != "pass" {
			t.Fatalf("verdict %s (%v)", out, err)
		}
		return v.Payload.Checks[0].Memory
	}
	if got := run(true); got != "not remembered" {
		t.Fatalf("a pass that disabled tests: memory = %q, want not remembered", got)
	}
	_ = os.Remove(filepath.Join(root, "out.json"))
	if got := run(true); got != "not remembered" {
		t.Fatalf("second proof: memory = %q, want not remembered", got)
	}
	if n := strings.Count(readFile(t, ran), "ran\n"); n != 2 {
		t.Fatalf("check ran %d times, want 2: the second proof must not reuse a pass that hid failures", n)
	}
	_ = os.Remove(filepath.Join(root, "out.json"))
	if got := run(false); got != "passed" {
		t.Fatalf("a clean pass is remembered as before: memory = %q", got)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
