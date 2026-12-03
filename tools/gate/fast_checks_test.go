package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fastChecksFixture struct {
	t       *testing.T
	bin     string
	laneDir string
	repo    string
	stubBin string
	env     []string
	first   string
	second  string
	head    string
}

func newFastChecksFixture(t *testing.T) *fastChecksFixture {
	t.Helper()
	bin := buildRepoGateForTest(t)
	root := t.TempDir()
	laneDir := filepath.Join(root, "lane-1")
	repo := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	stubBin := filepath.Join(root, "stub-bin")
	if err := os.MkdirAll(stubBin, 0o755); err != nil {
		t.Fatal(err)
	}
	goStub := `#!/bin/sh
if [ "$1" = "run" ] && [ "$2" = "-C" ] && [ "$3" = "tools/tillr" ] && [ "$4" = "./cmd/pack-sync-check" ]; then
    if [ "${PACK_SYNC_FAIL:-0}" = "1" ]; then
        echo "pack mirror diverged" >&2
        exit 1
    fi
    exit 0
fi
echo "unexpected go call: $*" >&2
exit 4
`
	if err := os.WriteFile(filepath.Join(stubBin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}
	uvxStub := `#!/bin/sh
if [ "$1" = "vantage-check" ] && [ "$2" = "version" ]; then
    echo "vantage-check 0.0.0"
    exit 0
fi
if [ "$1" = "vantage-check" ] && [ "$2" = "check" ]; then
    echo '{"tool":"vantage-check","version":"0.0.0","findings":[],"failures":[]}'
    exit 0
fi
echo "unexpected uvx call: $*" >&2
exit 4
`
	if err := os.WriteFile(filepath.Join(stubBin, "uvx"), []byte(uvxStub), 0o755); err != nil {
		t.Fatal(err)
	}
	gitconfig := filepath.Join(root, "gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[user]\n name = fixture\n email = fixture@example.invalid\n[init]\n defaultBranch = main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + stubBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL=" + gitconfig,
		"GIT_CONFIG_NOSYSTEM=1",
		"HOME=" + root,
	}
	f := &fastChecksFixture{t: t, bin: bin, laneDir: laneDir, repo: repo, stubBin: stubBin, env: env}
	f.git("init", "-q")
	f.first = f.commitFile("README.md", "first\n", "first")
	f.second = f.commitFile("README.md", "second\n", "second")
	f.head = f.commitFile("README.md", "third\n", "third")
	return f
}

func (f *fastChecksFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fastChecksFixture) commitFile(rel, content, msg string) string {
	f.t.Helper()
	full := filepath.Join(f.repo, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.git("add", rel)
	f.git("commit", "-q", "-m", msg)
	return f.git("rev-parse", "HEAD")
}

func (f *fastChecksFixture) run(extraEnv []string, args ...string) (int, string, string) {
	f.t.Helper()
	cmd := exec.Command(f.bin, append([]string{"fast-checks"}, args...)...)
	cmd.Dir = f.repo
	cmd.Env = append(append([]string(nil), f.env...), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			f.t.Fatal(err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func TestFastChecksPassesOnCleanCandidate(t *testing.T) {
	t.Parallel()
	f := newFastChecksFixture(t)
	code, out, errOut := f.run(nil)
	if code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{
		"ok   elapsed-time",
		"ok   documents",
		"ok   pack-sync",
		"ok   format",
		"fast-checks: PASSED",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestFastChecksRefusesUncommittedChanges(t *testing.T) {
	t.Parallel()
	f := newFastChecksFixture(t)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := f.run(nil)
	if code != 4 || !strings.Contains(errOut, "uncommitted changes") {
		t.Fatalf("code=%d err=%s", code, errOut)
	}
}

func TestFastChecksResolvesLaneBaseOrder(t *testing.T) {
	t.Parallel()
	f := newFastChecksFixture(t)
	if err := os.WriteFile(filepath.Join(f.laneDir, "base_sha"), []byte(f.first+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := f.run(nil)
	if code != 0 || !strings.Contains(out, "(base: ../base_sha)") || !strings.Contains(out, f.first[:12]) {
		t.Fatalf("../base_sha: code=%d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut = f.run([]string{"TILLR_GOAL_BASE=" + f.second})
	if code != 0 || !strings.Contains(out, "(base: TILLR_GOAL_BASE)") || !strings.Contains(out, f.second[:12]) {
		t.Fatalf("TILLR_GOAL_BASE: code=%d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut = f.run([]string{"TILLR_GOAL_BASE=" + f.second}, "--since", f.first)
	if code != 0 || !strings.Contains(out, "(base: --since)") || !strings.Contains(out, f.first[:12]) {
		t.Fatalf("--since: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestFastChecksReportsFailures(t *testing.T) {
	t.Parallel()
	f := newFastChecksFixture(t)
	f.commitFile("tools/sample/sample_test.go", "package sample\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestBad(t *testing.T) {\n\tbegan := time.Now()\n\twaited := time.Since(began)\n\tbound := time.Second\n\tif waited > bound {\n\t\t   t.Fatal(waited)\n\t}\n}\n", "add unformatted elapsed-time assertion")
	code, out, _ := f.run([]string{"PACK_SYNC_FAIL=1"})
	if code != 1 {
		t.Fatalf("expected exit 1, got %d\nout=%s", code, out)
	}
	for _, want := range []string{
		"FAIL elapsed-time",
		"FAIL pack-sync",
		"pack mirror diverged",
		"FAIL format",
		"fast-checks: FAILED",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
}
