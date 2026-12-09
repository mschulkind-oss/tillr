package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type doneFixture struct {
	t      *testing.T
	bin    string
	repo   string
	log    string
	runner string
	env    []string
	first  string
	second string
	head   string
	stub   bool
}

var (
	doneTemplateOnce sync.Once
	doneTemplateRepo string
	doneTemplateErr  error
	doneFirstSHA     string
	doneSecondSHA    string
	doneHeadSHA      string
)

func initDoneTemplate(t *testing.T, gitconfig string) {
	t.Helper()
	doneTemplateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "done-template-*")
		if err != nil {
			doneTemplateErr = err
			return
		}
		registerTestBinDir(dir)
		doneTemplateRepo = filepath.Join(dir, "repo")
		if err := os.MkdirAll(doneTemplateRepo, 0o755); err != nil {
			doneTemplateErr = err
			return
		}
		env := append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+gitconfig,
			"GIT_CONFIG_NOSYSTEM=1",
		)
		runGit := func(args ...string) (string, error) {
			cmd := exec.Command("git", args...)
			cmd.Dir = doneTemplateRepo
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git %v: %v: %s", args, err, out)
			}
			return strings.TrimSpace(string(out)), nil
		}
		if _, err := runGit("init", "-q", "-b", "main"); err != nil {
			doneTemplateErr = err
			return
		}
		stream := "commit refs/heads/main\nmark :1\ncommitter fixture <fixture@example.invalid> 1700000000 +0000\ndata 5\nfirst\nM 100644 inline file.txt\ndata 6\nfirst\n\n" +
			"commit refs/heads/main\nmark :2\ncommitter fixture <fixture@example.invalid> 1700000001 +0000\ndata 6\nsecond\nfrom :1\nM 100644 inline file.txt\ndata 7\nsecond\n\n" +
			"commit refs/heads/main\nmark :3\ncommitter fixture <fixture@example.invalid> 1700000002 +0000\ndata 5\nthird\nfrom :2\nM 100644 inline file.txt\ndata 6\nthird\n\n"
		imp := exec.Command("git", "fast-import", "--quiet")
		imp.Dir = doneTemplateRepo
		imp.Env = env
		imp.Stdin = strings.NewReader(stream)
		if out, err := imp.CombinedOutput(); err != nil {
			doneTemplateErr = fmt.Errorf("git fast-import: %v: %s", err, out)
			return
		}
		if _, err := runGit("checkout", "-q", "main"); err != nil {
			doneTemplateErr = err
			return
		}
		revs, err := runGit("rev-list", "main")
		if err != nil {
			doneTemplateErr = err
			return
		}
		lines := strings.Split(strings.TrimSpace(revs), "\n")
		if len(lines) != 3 {
			doneTemplateErr = fmt.Errorf("expected 3 commits, got %q", revs)
			return
		}
		doneHeadSHA, doneSecondSHA, doneFirstSHA = lines[0], lines[1], lines[2]
	})
	if doneTemplateErr != nil {
		t.Fatal(doneTemplateErr)
	}
}

func newDoneFixture(t *testing.T) *doneFixture {
	t.Helper()
	root := t.TempDir()
	gitconfig := filepath.Join(root, "gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[user]\n name = fixture\n email = fixture@example.invalid\n[init]\n defaultBranch = main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	initDoneTemplate(t, gitconfig)
	repo := filepath.Join(root, "repo")
	if err := copyDirRecursive(doneTemplateRepo, repo); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(root, "runner.log")
	runner := filepath.Join(root, "runner")
	env := append(os.Environ(),
		"RUNNER_LOG="+logFile,
		"GIT_CONFIG_GLOBAL="+gitconfig,
		"GIT_CONFIG_NOSYSTEM=1",
	)
	f := &doneFixture{
		t:      t,
		repo:   repo,
		log:    logFile,
		runner: runner,
		env:    env,
		first:  doneFirstSHA,
		second: doneSecondSHA,
		head:   doneHeadSHA,
	}
	return f
}

func (f *doneFixture) writeRunnerScript() {
	f.t.Helper()
	f.bin = buildRepoGateForTest(f.t)
	runnerScript := `#!/bin/sh
{
  printf '['
  sep=''
  for a in "$@"; do
    printf '%s"%s"' "$sep" "$a"
    sep=','
  done
  printf ']\n'
} >> "$RUNNER_LOG"
kind=HEAVY
for a in "$@"; do
  if [ "$a" = "--fast-tree" ]; then
    kind=FAST
    break
  fi
done
eval "code=\${RUNNER_${kind}_CODE:-0}"
eval "silent=\${RUNNER_${kind}_SILENT:-0}"
eval "body=\${RUNNER_${kind}_JSON:-}"
if [ "$silent" = "1" ]; then
  exit "$code"
fi
if [ -z "$body" ]; then
  body='{"payload":{"checks":[{"check_id":"one","result":"pass","log_ref":"logs/one.log"}]}}'
fi
printf '%s\n' "$body"
exit "$code"
`
	if err := os.WriteFile(f.runner, []byte(runnerScript), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func newDoneStubFixture(t *testing.T) *doneFixture {
	t.Helper()
	root := t.TempDir()
	return &doneFixture{
		t:      t,
		repo:   root,
		runner: filepath.Join(root, "runner"),
		env:    os.Environ(),
		first:  "0000000000000000000000000000000000000001",
		second: "0000000000000000000000000000000000000002",
		head:   "0000000000000000000000000000000000000003",
		stub:   true,
	}
}

func (f *doneFixture) git(args ...string) string {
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

func (f *doneFixture) runDone(answers map[string]any, args ...string) (int, string, string, [][]string) {
	f.t.Helper()
	var calls [][]string
	var stdout, stderr bytes.Buffer
	fullArgs := append([]string{"--runner", f.runner}, args...)
	opts := doneOptions{
		dir:    f.repo,
		env:    f.env,
		stdout: &stdout,
		stderr: &stderr,
		runRunner: func(_ string, runnerArgs []string, _ string, _ []string) (int, []byte, error) {
			calls = append(calls, append([]string(nil), runnerArgs...))
			kind := "heavy"
			for _, a := range runnerArgs {
				if a == "--fast-tree" {
					kind = "fast"
					break
				}
			}
			exitCode := 0
			if m, ok := answers[kind].(map[string]any); ok {
				if codeVal, ok := m["code"].(int); ok {
					exitCode = codeVal
				}
				if silentVal, ok := m["silent"].(bool); ok && silentVal {
					return exitCode, nil, nil
				}
				if checksVal, ok := m["checks"].([][]string); ok {
					var checks []map[string]string
					for _, pair := range checksVal {
						checks = append(checks, map[string]string{
							"check_id": pair[0],
							"result":   pair[1],
							"log_ref":  "logs/" + pair[0] + ".log",
						})
					}
					raw, _ := json.Marshal(map[string]any{
						"payload": map[string]any{"checks": checks},
					})
					return exitCode, raw, nil
				}
			}
			return exitCode, []byte(`{"payload":{"checks":[{"check_id":"one","result":"pass","log_ref":"logs/one.log"}]}}`), nil
		},
	}
	if f.stub {
		opts.runGit = func(_ string, _ []string, gitArgs ...string) (string, error) {
			if len(gitArgs) > 0 && gitArgs[0] == "rev-parse" && len(gitArgs) > 1 && gitArgs[1] == "--show-toplevel" {
				return f.repo + "\n" + filepath.Join(f.repo, ".git") + "\n" + f.head, nil
			}
			return "", nil
		}
	}
	code := runDone(fullArgs, opts)
	return code, stdout.String(), stderr.String(), calls
}

func (f *doneFixture) runDoneCLI(answers map[string]any, args ...string) (int, string, string, [][]string) {
	f.t.Helper()
	f.writeRunnerScript()
	_ = os.WriteFile(f.log, nil, 0o644)
	env := append([]string(nil), f.env...)
	for k, v := range answers {
		m, ok := v.(map[string]any)
		if !ok {
			f.t.Fatalf("unexpected answer type for %s: %T", k, v)
		}
		prefix := "RUNNER_" + strings.ToUpper(k)
		if codeVal, ok := m["code"]; ok {
			env = append(env, fmt.Sprintf("%s_CODE=%v", prefix, codeVal))
		}
		if silentVal, ok := m["silent"].(bool); ok && silentVal {
			env = append(env, prefix+"_SILENT=1")
		}
		if checksVal, ok := m["checks"].([][]string); ok {
			var checks []map[string]string
			for _, pair := range checksVal {
				checks = append(checks, map[string]string{
					"check_id": pair[0],
					"result":   pair[1],
					"log_ref":  "logs/" + pair[0] + ".log",
				})
			}
			raw, _ := json.Marshal(map[string]any{
				"payload": map[string]any{"checks": checks},
			})
			env = append(env, prefix+"_JSON="+string(raw))
		}
	}
	fullArgs := append([]string{"done", "--runner", f.runner}, args...)
	cmd := exec.Command(f.bin, fullArgs...)
	cmd.Dir = f.repo
	cmd.Env = env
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
	logBytes, _ := os.ReadFile(f.log)
	var calls [][]string
	for _, line := range splitLines(string(logBytes)) {
		var c []string
		if json.Unmarshal([]byte(line), &c) == nil {
			calls = append(calls, c)
		}
	}
	return code, stdout.String(), stderr.String(), calls
}

func flagVal(call []string, flag string) string {
	for i := 0; i < len(call)-1; i++ {
		if call[i] == flag {
			return call[i+1]
		}
	}
	return ""
}

func TestDoneTwoPassesRunInOrderAndCleanTreePasses(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t)
	code, out, errOut, calls := f.runDoneCLI(nil)
	if code != 0 || len(calls) != 2 {
		t.Fatalf("code=%d calls=%v out=%s err=%s", code, calls, out, errOut)
	}
	if calls[0][0] != "checks" || calls[0][1] != "--fast-tree" || calls[1][0] != "checks" || calls[1][1] != "--heavy-tree" {
		t.Fatalf("calls=%v", calls)
	}
	if flagVal(calls[0], "--base") != f.second || flagVal(calls[0], "--head") != f.head {
		t.Fatalf("fast range: %v", calls[0])
	}
	if flagVal(calls[1], "--base") != f.head || flagVal(calls[1], "--head") != f.head {
		t.Fatalf("heavy range: %v", calls[1])
	}
	if flagVal(calls[0], "--checks") != "tools/gate/checks" || !strings.HasSuffix(strings.TrimSpace(out), "done: PASSED") {
		t.Fatalf("out=%s", out)
	}
}

func TestDoneUncommittedChangesRefusedBeforeAnyCheck(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t)
	if err := os.WriteFile(filepath.Join(f.repo, "file.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut, calls := f.runDone(nil)
	if code != 4 || len(calls) != 0 || !strings.Contains(errOut, "uncommitted changes") {
		t.Fatalf("code=%d calls=%v err=%s", code, calls, errOut)
	}
}

func TestDoneFailedCheckNamedWithLogAndHeavyStillRuns(t *testing.T) {
	t.Parallel()
	f := newDoneStubFixture(t)
	code, out, errOut, calls := f.runDone(map[string]any{
		"fast": map[string]any{"code": 1, "checks": [][]string{{"one", "pass"}, {"two", "fail"}}},
	})
	if code != 1 || len(calls) != 2 || !strings.Contains(out, "FAIL two: fail  log: logs/two.log") || !strings.Contains(out, "ok   one: pass") || !strings.HasSuffix(strings.TrimSpace(out), "done: FAILED") {
		t.Fatalf("code=%d calls=%v out=%s err=%s", code, calls, out, errOut)
	}
	code, out, _, _ = f.runDone(map[string]any{
		"heavy": map[string]any{"code": 0, "checks": [][]string{{"three", "stalled"}}},
	})
	if code != 1 {
		t.Fatalf("expected fail on stalled word, got %d out=%s", code, out)
	}
}

func TestDoneSkippedAndRememberedCountAsPassed(t *testing.T) {
	t.Parallel()
	f := newDoneStubFixture(t)
	code, out, _, _ := f.runDone(map[string]any{
		"heavy": map[string]any{"code": 0, "checks": [][]string{{"a", "skipped: no changed path is read"}, {"b", "remembered pass"}}},
	})
	if code != 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestDoneNoVerdictIsCouldNotJudgeAndStopsBeforeHeavy(t *testing.T) {
	t.Parallel()
	f := newDoneStubFixture(t)
	for _, ans := range []map[string]any{
		{"code": 4, "silent": true},
		{"code": 4, "checks": [][]string{{"one", "pass"}}},
	} {
		code, out, _, calls := f.runDone(map[string]any{"fast": ans})
		if code != 4 || len(calls) != 1 || !strings.HasSuffix(strings.TrimSpace(out), "done: COULD NOT JUDGE") {
			t.Fatalf("ans=%v: code=%d calls=%v out=%s", ans, code, calls, out)
		}
	}
}

func TestDoneFastAndOnlyEachRunOnePass(t *testing.T) {
	t.Parallel()
	f := newDoneStubFixture(t)
	code, _, _, calls := f.runDone(nil, "--fast")
	if code != 0 || len(calls) != 1 || calls[0][1] != "--fast-tree" {
		t.Fatalf("fast: code=%d calls=%v", code, calls)
	}
	code, _, _, calls = f.runDone(nil, "--only", "go-test-example")
	if code != 0 || len(calls) != 1 || calls[0][1] != "--heavy-tree" || flagVal(calls[0], "--only") != "go-test-example" {
		t.Fatalf("only: code=%d calls=%v", code, calls)
	}
}

func TestDoneBaseIsSinceThenProvedRefWhenHeadDescends(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t)
	f.git("update-ref", "refs/tillr/green", f.first)
	_, _, _, calls := f.runDone(nil, "--fast")
	if flagVal(calls[0], "--base") != f.first {
		t.Fatalf("expected green base %s, got %s", f.first, flagVal(calls[0], "--base"))
	}
	_, _, _, calls = f.runDone(nil, "--fast", "--since", f.second)
	if flagVal(calls[0], "--base") != f.second {
		t.Fatalf("expected --since base %s, got %s", f.second, flagVal(calls[0], "--base"))
	}
	other := f.git("commit-tree", "-m", "unrelated", "HEAD^{tree}")
	f.git("update-ref", "refs/tillr/green", other)
	_, _, _, calls = f.runDone(nil, "--fast")
	if flagVal(calls[0], "--base") != f.second {
		t.Fatalf("expected fallback to parent %s, got %s", f.second, flagVal(calls[0], "--base"))
	}
}
