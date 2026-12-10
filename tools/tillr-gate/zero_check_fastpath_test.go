package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestZeroCheckRunSkipsLogDirAndExpensiveSetup(t *testing.T) {
	t.Parallel()

	// Non-git worktree with an unreadable disabled-tests path: if RunWith attempted
	// disabled-test loading or git-based tree memory, it would fail.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"does-not-exist/dir/\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logsDir := filepath.Join(t.TempDir(), "should-not-exist")
	plan := planEnvelope(t, PlanPayload{
		PlanID:         "zero-check-plan",
		BaseSHA:        "base-sha",
		TreeSHA:        "tree-sha",
		RegistryDigest: "reg-digest",
		Checks:         []PlanCheck{},
	})

	started := time.Now()
	env, err := RunWith(plan, root, logsDir, RunOptions{measureLanding: true})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("RunWith empty plan failed: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("empty plan took %v, want < 1s", elapsed)
	}
	if _, statErr := os.Stat(logsDir); !os.IsNotExist(statErr) {
		t.Fatalf("zero-check run should not create logs dir %q (statErr=%v)", logsDir, statErr)
	}

	var verdict VerdictPayload
	if err := json.Unmarshal(env.Payload, &verdict); err != nil {
		t.Fatalf("decode verdict: %v", err)
	}
	if verdict.Result != ResultPass {
		t.Fatalf("verdict.Result = %q, want %q", verdict.Result, ResultPass)
	}
	if len(verdict.Checks) != 0 {
		t.Fatalf("verdict.Checks = %+v, want empty", verdict.Checks)
	}
	if verdict.WallMS == nil {
		t.Fatalf("expected WallMS to be recorded when measureLanding=true")
	}
}

func TestZeroCheckDisabledTreeCheckSkipsTreeMemory(t *testing.T) {
	t.Parallel()

	// Non-git directory: prepareTreeMemory would fail on git rev-parse/ls-tree/status
	// if it did not skip disabled tree checks.
	root := t.TempDir()
	plan := PlanPayload{
		PlanID:         "disabled-only",
		BaseSHA:        "base",
		TreeSHA:        "tree",
		RegistryDigest: "reg",
		Checks: []PlanCheck{
			{CheckID: "heavy-tree", Scope: "tree", Reads: []string{"src/"}, Command: []string{"true"}},
		},
	}
	mem, err := prepareTreeMemory(plan, root, map[string]bool{"heavy-tree": true})
	if err != nil {
		t.Fatalf("prepareTreeMemory with all checks disabled failed: %v", err)
	}
	if mem != nil {
		t.Fatalf("expected nil treeMemory when all tree checks are disabled, got %+v", mem)
	}
}

func TestZeroCheckScopedReadBindingIgnoresOutsideUntrackedTree(t *testing.T) {
	t.Parallel()

	rememberFalse := false
	got := concreteReadPathspecs([]PlanCheck{
		{CheckID: "a", Scope: "tree", Reads: []string{"docs/", "tools/gate/checks/a.json", "!docs/ignored/"}},
		{CheckID: "b", Scope: "tree", Reads: []string{"docs/"}},
		{CheckID: "disabled", Scope: "tree", Reads: []string{"."}},
		{CheckID: "no-remember", Scope: "tree", Remember: &rememberFalse, Reads: []string{"."}},
		{CheckID: "change-only", Scope: "change", Reads: []string{"."}},
	}, map[string]bool{"disabled": true})
	want := []string{"docs", "tools/gate/checks/a.json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("concreteReadPathspecs = %v, want %v", got, want)
	}

	// Whole-tree or glob reads fall back to nil (full scan).
	if specs := concreteReadPathspecs([]PlanCheck{{CheckID: "all", Scope: "tree", Reads: []string{"."}}}, nil); specs != nil {
		t.Fatalf("expected nil pathspecs for whole-tree read, got %v", specs)
	}
	if specs := concreteReadPathspecs([]PlanCheck{{CheckID: "glob", Scope: "tree", Reads: []string{"docs/**/*.md"}}}, nil); specs != nil {
		t.Fatalf("expected nil pathspecs for glob read, got %v", specs)
	}

	// Scoped readBinding ignores untracked files outside pathspecs while still
	// catching untracked files inside pathspecs and renames out of pathspecs.
	root, tree := memoryRepo(t)
	memoryWrite(t, filepath.Join(root, "untracked-monorepo-dir/file.txt"), "noise\n")

	state, err := readBinding(root, tree, []string{"input"})
	if err != nil {
		t.Fatalf("readBinding scoped: %v", err)
	}
	if state.DifferentHEAD || len(state.Paths) != 0 {
		t.Fatalf("scoped readBinding saw outside untracked file: %+v", state)
	}

	memoryWrite(t, filepath.Join(root, "input/new.txt"), "inside\n")
	state, err = readBinding(root, tree, []string{"input"})
	if err != nil {
		t.Fatalf("readBinding with inside untracked: %v", err)
	}
	if gotPath := state.unboundPath([]string{"input/"}); gotPath != "input/new.txt" {
		t.Fatalf("unboundPath = %q, want input/new.txt (state=%+v)", gotPath, state)
	}

	// DifferentHEAD skips git status altogether.
	state, err = readBinding(root, "0000000000000000000000000000000000000000", []string{"input"})
	if err != nil {
		t.Fatalf("readBinding different HEAD: %v", err)
	}
	if !state.DifferentHEAD || len(state.Paths) != 0 {
		t.Fatalf("expected DifferentHEAD=true with empty Paths, got %+v", state)
	}
}

func TestZeroCheckChecksFaceSkipsLogDirAndFinishesFast(t *testing.T) {
	t.Parallel()

	root := scratch(t, "zero-check-scope")
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(bytes.TrimSpace(out))
	}
	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init", "-q")
	writeFile("checks/docs-only.json", `{
  "id": "docs-only",
  "label": "docs check",
  "command": ["sh", "-c", "exit 99"],
  "scope": "tree",
  "tier": "fast",
  "budget_ms": 1000,
  "reads": ["docs/"]
}`)
	writeFile("docs/guide.md", "# Guide\n")
	writeFile("unrelated/note.txt", "v1\n")
	runGit("add", ".")
	runGit("commit", "-qm", "base")
	base := runGit("rev-parse", "HEAD")

	writeFile("unrelated/note.txt", "v2\n")
	runGit("add", "unrelated/note.txt")
	runGit("commit", "-qm", "unrelated change")
	head := runGit("rev-parse", "HEAD")

	bin := buildTillrGateBinary(t)
	logsDir := filepath.Join(t.TempDir(), "zero-check-logs")
	started := time.Now()
	cmd := exec.Command(bin, "checks", "--fast-tree", "--scope-to-change",
		"--base", base, "--head", head,
		"--worktree", root, "--checks", "checks", "--logs", logsDir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("checks --scope-to-change zero-match failed: %v\nstderr=%s", err, stderr.String())
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("zero-check checksFace took %v, want < 2s", elapsed)
	}
	if _, statErr := os.Stat(logsDir); !os.IsNotExist(statErr) {
		t.Fatalf("zero-check checksFace should not create logs dir %q (statErr=%v)", logsDir, statErr)
	}

	var envelope struct {
		Payload VerdictPayload `json:"payload"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("decode verdict: %v\nout=%s", err, stdout.String())
	}
	if envelope.Payload.Result != ResultPass {
		t.Fatalf("result = %q, want pass", envelope.Payload.Result)
	}
	if len(envelope.Payload.Checks) != 1 || envelope.Payload.Checks[0].CheckID != "docs-only" || envelope.Payload.Checks[0].Result != ResultSkipped {
		t.Fatalf("checks = %+v, want [docs-only: skipped]", envelope.Payload.Checks)
	}
}
