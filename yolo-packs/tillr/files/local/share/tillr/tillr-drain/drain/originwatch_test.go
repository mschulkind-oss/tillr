package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/originwatch"
	"github.com/mschulkind-oss/tillr/settings"
)

func TestOriginSyncBareRemoteRetriesRefusedFastForwardWithoutSecondPush(t *testing.T) {
	f, l := passFixture(t, "item-a")
	originWriteFile(t, filepath.Join(f.root, ".tillr.toml"), "[push]\nremote = \"origin\"\nref = \"refs/heads/main\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure origin")
	remote := filepath.Join(t.TempDir(), "origin.git")
	git := mustExecPath(t, "git")
	cmd := exec.Command(git, "init", "--bare", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v: %s", err, out)
	}
	runGit(t, f.root, "remote", "add", "origin", remote)
	runGit(t, f.root, "push", "-u", "origin", "main")
	clone := filepath.Join(t.TempDir(), "other")
	cmd = exec.Command(git, "clone", "--branch", "main", remote, clone)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	runGit(t, clone, "config", "user.name", "Origin Test")
	runGit(t, clone, "config", "user.email", "origin@example.invalid")
	originWriteFile(t, filepath.Join(clone, "external.txt"), "pushed once\n")
	runGit(t, clone, "add", "external.txt")
	runGit(t, clone, "commit", "-m", "external push")
	runGit(t, clone, "push", "origin", "HEAD:main")
	remoteSHA := strings.TrimSpace(runGit(t, clone, "rev-parse", "HEAD"))
	localBefore := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))

	wrapperDir := t.TempDir()
	fetchLog := filepath.Join(wrapperDir, "fetches")
	wrapper := "#!/bin/sh\nif test \"$3\" = fetch; then echo fetch >> " + shellQuote(fetchLog) + "; fi\nexec " + shellQuote(git) + " \"$@\"\n"
	writeExecutable(t, filepath.Join(wrapperDir, "git"), wrapper)
	l.cfg.ChildEnv = append(l.cfg.ChildEnv, "PATH="+wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	fakeBridge := filepath.Join(t.TempDir(), "bridge")
	writeExecutable(t, fakeBridge, "#!/bin/sh\nsleep 60\n")
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	sup, err := originwatch.Start(context.Background(), originwatch.Options{
		Root: f.root, BridgeBin: fakeBridge,
		Watchers: []settings.OriginWatch{{Name: "fake", Mode: "adapter", Branch: "main", Adapter: []string{"fake"}}},
		Since:    func(context.Context) (string, error) { return localBefore, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Close()
	ctx := originwatch.WithContext(context.Background(), sup)

	gitDir := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--git-dir"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(f.root, gitDir)
	}
	lock := filepath.Join(gitDir, "index.lock")
	originWriteFile(t, lock, "held for the first attempt\n")
	sup.Pushed("fake", remoteSHA)
	if err := l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD")); got != localBefore {
		t.Fatalf("failed fast-forward moved trunk to %s", got)
	}
	if sup.Due(now) {
		t.Fatal("failed origin sync did not enter backoff")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := len(nonemptyLines(readTestFile(t, fetchLog))); got != 1 {
		t.Fatalf("unrelated early pass fetched %d times, want 1", got)
	}
	now = now.Add(5 * time.Second)
	if err := l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD")); got != remoteSHA {
		t.Fatalf("retry trunk = %s, want %s", got, remoteSHA)
	}
	if got := len(nonemptyLines(readTestFile(t, fetchLog))); got != 2 {
		t.Fatalf("fetch count = %d, want one per attempted pass", got)
	}
	if sup.Due(now) {
		t.Fatal("successful retry remained pending")
	}
}

func TestOriginSyncBareRemoteRefusesWrongBranchAndRecoversWithoutSecondPush(t *testing.T) {
	f, l := passFixture(t, "item-a")
	originWriteFile(t, filepath.Join(f.root, ".tillr.toml"), "[push]\nremote = \"origin\"\nref = \"refs/heads/main\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure origin")
	remote := filepath.Join(t.TempDir(), "origin.git")
	git := mustExecPath(t, "git")
	cmd := exec.Command(git, "init", "--bare", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v: %s", err, out)
	}
	runGit(t, f.root, "remote", "add", "origin", remote)
	runGit(t, f.root, "push", "-u", "origin", "main")
	clone := filepath.Join(t.TempDir(), "other")
	cmd = exec.Command(git, "clone", "--branch", "main", remote, clone)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	runGit(t, clone, "config", "user.name", "Origin Test")
	runGit(t, clone, "config", "user.email", "origin@example.invalid")
	originWriteFile(t, filepath.Join(clone, "external.txt"), "pushed once\n")
	runGit(t, clone, "add", "external.txt")
	runGit(t, clone, "commit", "-m", "external push")
	runGit(t, clone, "push", "origin", "HEAD:main")
	remoteSHA := strings.TrimSpace(runGit(t, clone, "rev-parse", "HEAD"))
	localBefore := strings.TrimSpace(runGit(t, f.root, "rev-parse", "main"))
	runGit(t, f.root, "checkout", "-b", "topic", localBefore)

	fakeBridge := filepath.Join(t.TempDir(), "bridge")
	writeExecutable(t, fakeBridge, "#!/bin/sh\nsleep 60\n")
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	sup, err := originwatch.Start(context.Background(), originwatch.Options{
		Root: f.root, BridgeBin: fakeBridge,
		Watchers: []settings.OriginWatch{{Name: "fake", Mode: "adapter", Branch: "main", Adapter: []string{"fake"}}},
		Since:    func(context.Context) (string, error) { return localBefore, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Close()
	ctx := originwatch.WithContext(context.Background(), sup)

	sup.Pushed("fake", remoteSHA)
	if err := l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "main")); got != localBefore {
		t.Fatalf("wrong-branch attempt moved main to %s", got)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "topic")); got != localBefore {
		t.Fatalf("wrong-branch attempt moved topic to %s", got)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ?`, OriginFastForwardedKind); got != 0 {
		t.Fatalf("wrong-branch attempt recorded %d success events", got)
	}
	if sup.Due(now) {
		t.Fatal("wrong-branch refusal did not arm retry backoff")
	}

	runGit(t, f.root, "checkout", "main")
	now = now.Add(5 * time.Second)
	if err := l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "main")); got != remoteSHA {
		t.Fatalf("scheduled retry main = %s, want %s", got, remoteSHA)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "topic")); got != localBefore {
		t.Fatalf("scheduled retry moved topic to %s", got)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ?`, OriginFastForwardedKind); got != 1 {
		t.Fatalf("success event count = %d, want 1", got)
	}
	if sup.Due(now) {
		t.Fatal("successful retry remained pending")
	}
}

func TestOriginWatchEventWakesIdleTriggerWithoutFallbackPoll(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.actors.Ensure()
	fakeBridge := filepath.Join(t.TempDir(), "bridge")
	writeExecutable(t, fakeBridge, "#!/bin/sh\nsleep 60\n")
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.cfg.StorePollInterval = time.Hour
	local := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
	sup, err := originwatch.Start(context.Background(), originwatch.Options{
		Root: f.root, BridgeBin: fakeBridge,
		Watchers: []settings.OriginWatch{{Name: "fake", Mode: "adapter", Branch: "main", Adapter: []string{"fake"}}},
		Since:    func(context.Context) (string, error) { return local, nil },
		Wake:     l.actors.SignalPass,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Close()
	ctx := originwatch.WithContext(context.Background(), sup)
	l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now))
	if l.idleState == nil {
		t.Fatal("idle fixture did not capture an idle snapshot")
	}
	done := make(chan struct{})
	go func() {
		_, _ = l.waitForTrigger(ctx, nil, now, &LoopResult{})
		close(done)
	}()
	sup.Pushed("fake", "remote")
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("idle trigger did not wake on origin event before fallback poll")
	}
	if l.idleUnchanged(ctx, now) {
		t.Fatal("idleUnchanged ignored due origin sync")
	}
}

func TestOriginWatchStartupRefusals(t *testing.T) {
	f, l := passFixture(t)
	originWriteFile(t, filepath.Join(f.root, ".tillr.toml"), `
[push]
remote = "missing-remote"
ref = "refs/heads/main"

[[origin.watch]]
name = "bad"
mode = "adapter"
adapter = ["fake"]
`)
	if _, _, err := l.startOriginWatch(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot resolve fetch target") {
		t.Fatalf("missing target error = %v", err)
	}
	l.nonLanding = true
	if _, _, err := l.startOriginWatch(context.Background()); err == nil || !strings.Contains(err.Error(), "non-landing") {
		t.Fatalf("non-landing error = %v", err)
	}
}

func mustExecPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func originWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	originWriteFile(t, path, body)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}
func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func nonemptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
