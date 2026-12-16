package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/proctest"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, repo, "branch", "follower")
	return repo
}

const gitLagRule = `[[rule]]
id="follower-lag"
severity="warning"
[rule.source]
type="git"
repo="%s"
[rule.reads]
events=["ref.updated"]
projections=["git_refs:refs/heads/main,refs/heads/follower"]
[rule.when]
group_by="global"
pattern="lag_behind"
leader="refs/heads/main"
follower="refs/heads/follower"
threshold_commits=1
[rule.guidance]
summary="follower is {{count}} commits behind"
check=["look at the branches"]
do=["fast-forward the follower"]
[rule.delivery]
remediation="escalate"
receiver="*"
`

const refUpdatedRule = `[[rule]]
id="ref-moved"
severity="warning"
[rule.source]
type="git"
repo="%s"
[rule.reads]
events=["ref.updated"]
[rule.when]
group_by="ref"
pattern="count_in_window"
threshold=1
window="1h"
[rule.guidance]
summary="{{subject}} moved"
check=["look at the ref"]
do=["review the move"]
[rule.delivery]
remediation="escalate"
receiver="*"
`

func writeRule(t *testing.T, dir, name, doc string) string {
	t.Helper()
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, name), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return rules
}

func TestGitLagBehindOpensAndClearsWithStateAlone(t *testing.T) {
	repo := gitRepo(t)
	dir := t.TempDir()
	rules := writeRule(t, dir, "lag.toml", fmt.Sprintf(gitLagRule, repo))
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=0") {
		t.Fatalf("status = %q, want no alert while the branches agree", out)
	}
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "ahead")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--json", "--state", state, "--rules", rules); !strings.Contains(out, `"state":"open"`) {
		t.Fatalf("status = %q, want a lag alert once main moved ahead", out)
	}
	gitIn(t, repo, "branch", "-f", "follower", "main")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--json", "--state", state, "--rules", rules); !strings.Contains(out, `"alerts":[]`) {
		t.Fatalf("status = %q, want the episode resolved after the follower caught up", out)
	}
}

func TestGitRefUpdatedWakesWait(t *testing.T) {
	repo := gitRepo(t)
	dir := t.TempDir()
	rules := writeRule(t, dir, "moved.toml", fmt.Sprintf(refUpdatedRule, repo))
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	_, result := runWaitAsync(t, "wait", "--state", state, "--rules", rules, "--no-shipped-rules")
	time.Sleep(300 * time.Millisecond)
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "move main")
	code, out, errOut := result()
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") || !strings.Contains(out, "refs/heads/main moved") {
		t.Fatalf("code=%d out=%q err=%q, want a notice for the moved ref", code, out, errOut)
	}
}

const processRule = `[[rule]]
id="proc-exited"
severity="warning"
[rule.source]
type="process"
%s
poll_every="500ms"
[rule.reads]
events=["process.exited"]
projections=["process"]
[rule.when]
group_by="global"
pattern="predicate_match"
match='process.alive == false'
window="1h"
[rule.guidance]
summary="watched process exited"
check=["look at the process"]
do=["restart it"]
[rule.delivery]
remediation="escalate"
receiver="*"
`

func TestProcessExitWakesWaitWithinPollInterval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	waitReaped := func() {
		select {
		case <-reaped:
		case <-time.After(hangGuard):
			t.Error("sleep was not reaped before the hang guard")
		}
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); waitReaped() })
	dir := t.TempDir()
	rules := writeRule(t, dir, "proc.toml", fmt.Sprintf(processRule, "pid="+strconv.Itoa(pid)))
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	_, result := runWaitAsync(t, "wait", "--state", state, "--rules", rules, "--no-shipped-rules")
	time.Sleep(300 * time.Millisecond)
	_ = proctest.SignalOwned(pid, syscall.SIGKILL)
	waitReaped()
	code, out, errOut := result()
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") || !strings.Contains(out, "watched process exited") {
		t.Fatalf("code=%d out=%q err=%q, want an exit notice", code, out, errOut)
	}
}

func TestProcessSourceRefusesFastPoll(t *testing.T) {
	dir := t.TempDir()
	rules := writeRule(t, dir, "proc.toml", strings.Replace(fmt.Sprintf(processRule, "pid=1"), `"500ms"`, `"100ms"`, 1))
	code, _, errOut := cli(t, "eval", "--once", "--state", filepath.Join(dir, "watch.db"), "--rules", rules)
	if code == 0 || !strings.Contains(errOut, "poll_every") {
		t.Fatalf("code=%d err=%q, want poll_every under 500ms refused at load", code, errOut)
	}
}
