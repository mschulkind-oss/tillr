package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/originwatch"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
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

// originRemoteFixture is a bare origin with a local trunk that starts at the pushed base.
// Its git wrapper counts fetches and, while the hold file exists, parks each fetch.
type originRemoteFixture struct {
	f        refusalLoopFixture
	l        *Loop
	remote   string
	clone    string
	base     string
	now      time.Time
	fetchLog string
	hold     string
	started  string
	release  string
}

func newOriginRemoteFixture(t *testing.T) *originRemoteFixture {
	t.Helper()
	f, l := passFixture(t, "item-a")
	originWriteFile(t, filepath.Join(f.root, ".tillr.toml"), "[push]\nremote = \"origin\"\nref = \"refs/heads/main\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure origin")
	remote := filepath.Join(t.TempDir(), "origin.git")
	git := mustExecPath(t, "git")
	if out, err := exec.Command(git, "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v: %s", err, out)
	}
	runGit(t, f.root, "remote", "add", "origin", remote)
	runGit(t, f.root, "push", "-u", "origin", "main")
	clone := filepath.Join(t.TempDir(), "other")
	if out, err := exec.Command(git, "clone", "--branch", "main", remote, clone).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	runGit(t, clone, "config", "user.name", "Origin Test")
	runGit(t, clone, "config", "user.email", "origin@example.invalid")
	wrapperDir := t.TempDir()
	o := &originRemoteFixture{
		f: f, l: l, remote: remote, clone: clone,
		base:     strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD")),
		now:      time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC),
		fetchLog: filepath.Join(wrapperDir, "fetches"),
		hold:     filepath.Join(wrapperDir, "hold"),
		started:  filepath.Join(wrapperDir, "started"),
		release:  filepath.Join(wrapperDir, "release"),
	}
	for _, fifo := range []string{o.started, o.release} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := "#!/bin/sh\nif test \"$3\" = fetch; then echo fetch >> " + shellQuote(o.fetchLog) +
		"; if test -e " + shellQuote(o.hold) + "; then echo s > " + shellQuote(o.started) +
		"; read _ < " + shellQuote(o.release) + "; fi; fi\nexec " + shellQuote(git) + " \"$@\"\n"
	writeExecutable(t, filepath.Join(wrapperDir, "git"), wrapper)
	l.cfg.ChildEnv = append(l.cfg.ChildEnv, "PATH="+wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = time.Hour
	l.cfg.Now = func() time.Time { return o.now }
	l.actors.Ensure()
	return o
}

// start runs one supervised fake watcher per entry, seeded from the current local trunk.
func (o *originRemoteFixture) start(t *testing.T, entries ...string) (*originwatch.Supervisor, context.Context) {
	t.Helper()
	fakeBridge := filepath.Join(t.TempDir(), "bridge")
	writeExecutable(t, fakeBridge, "#!/bin/sh\nsleep 60\n")
	var watchers []settings.OriginWatch
	for _, name := range entries {
		watchers = append(watchers, settings.OriginWatch{Name: name, Mode: "adapter", Branch: "main", Adapter: []string{"fake"}})
	}
	sup, err := originwatch.Start(context.Background(), originwatch.Options{
		Root: o.f.root, BridgeBin: fakeBridge, Watchers: watchers,
		Since: func(context.Context) (string, error) { return o.head(t), nil },
		Wake:  o.l.actors.SignalPass,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)
	return sup, originwatch.WithContext(context.Background(), sup)
}

func (o *originRemoteFixture) head(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, o.f.root, "rev-parse", "HEAD"))
}

// externalPush is the one push a remote receives from another clone.
func (o *originRemoteFixture) externalPush(t *testing.T, body string) string {
	t.Helper()
	originWriteFile(t, filepath.Join(o.clone, "external.txt"), body)
	runGit(t, o.clone, "add", "external.txt")
	runGit(t, o.clone, "commit", "-m", "external push")
	runGit(t, o.clone, "push", "origin", "HEAD:main")
	return strings.TrimSpace(runGit(t, o.clone, "rev-parse", "HEAD"))
}

func (o *originRemoteFixture) fetches(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(o.fetchLog)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(nonemptyLines(string(b)))
}

func (o *originRemoteFixture) kindCount(t *testing.T, kind string) int {
	t.Helper()
	return storeCount(t, o.f, `SELECT COUNT(*) FROM events WHERE kind = ? AND object_type = 'origin'`, kind)
}

func (o *originRemoteFixture) lastPayload(t *testing.T, kind string) map[string]any {
	t.Helper()
	var body string
	fixtureRead(t, o.f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, kind).Scan(&body)
	})
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// captureTriggerWait runs one waitForTrigger with its timer replaced by a recorder that fires at
// once, and returns the wait the trigger chose.
func captureTriggerWait(t *testing.T, l *Loop, ctx context.Context, at time.Time) time.Duration {
	t.Helper()
	var got time.Duration
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		got = d
		c := make(chan time.Time, 1)
		c <- at
		return c, func() {}
	}
	defer func() { l.triggerTimer = nil }()
	if _, err := l.waitForTrigger(ctx, nil, at, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOriginSyncFetchFailureTelemetryClampsWakeAndRecoversWithoutSecondPush(t *testing.T) {
	o := newOriginRemoteFixture(t)
	remoteSHA := o.externalPush(t, "pushed once\n")
	localBefore := o.head(t)
	sup, ctx := o.start(t, "fake")

	// A temporary fetch failure: the remote is unreachable for this attempt only.
	if err := os.Rename(o.remote, o.remote+".away"); err != nil {
		t.Fatal(err)
	}
	sup.Pushed("fake", remoteSHA)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != localBefore {
		t.Fatalf("failed fetch moved trunk to %s", got)
	}
	if got := o.kindCount(t, OriginFetchFailedKind); got != 1 {
		t.Fatalf("fetch-failed telemetry count = %d, want 1", got)
	}
	p := o.lastPayload(t, OriginFetchFailedKind)
	if p["attempt"] != float64(1) || p["next_retry_at"] != o.now.Add(originwatch.MinBackoff).Format(time.RFC3339Nano) {
		t.Fatalf("fetch-failed payload = %v", p)
	}
	if want := o.now.Add(5 * time.Second); !sup.NextRetry().Equal(want) {
		t.Fatalf("retry deadline = %v, want %v", sup.NextRetry(), want)
	}
	if sup.Due(o.now) {
		t.Fatal("failed fetch retried before its backoff")
	}
	o.l.setIdleState(o.l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, o.now))
	if got := o.l.idleState.nextExpiry; !got.Equal(o.now.Add(5 * time.Second)) {
		t.Fatalf("idle snapshot expiry = %v, want the origin retry deadline", got)
	}
	if got := captureTriggerWait(t, o.l, ctx, o.now); got != 5*time.Second {
		t.Fatalf("trigger wait = %v, want origin retry deadline 5s (not StorePollInterval)", got)
	}

	// Restore the remote. An unrelated pass before the deadline must not retry early.
	if err := os.Rename(o.remote+".away", o.remote); err != nil {
		t.Fatal(err)
	}
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.fetches(t); got != 1 {
		t.Fatalf("early pass fetched; fetch count = %d, want 1", got)
	}
	o.now = o.now.Add(5 * time.Second)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != remoteSHA {
		t.Fatalf("retry trunk = %s, want %s", got, remoteSHA)
	}
	if got := o.kindCount(t, OriginFastForwardedKind); got != 1 {
		t.Fatalf("fast-forward telemetry count = %d, want 1", got)
	}
	if sup.Due(o.now) || !sup.NextRetry().IsZero() {
		t.Fatal("successful retry remained pending")
	}
}

func TestOriginSyncFreshEventClearsBackoffAndWakesImmediately(t *testing.T) {
	o := newOriginRemoteFixture(t)
	remoteSHA := o.externalPush(t, "pushed once\n")
	sup, ctx := o.start(t, "fake")
	if err := os.Rename(o.remote, o.remote+".away"); err != nil {
		t.Fatal(err)
	}
	sup.Pushed("fake", remoteSHA)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if sup.Due(o.now) {
		t.Fatal("failed fetch did not arm backoff")
	}
	if err := os.Rename(o.remote+".away", o.remote); err != nil {
		t.Fatal(err)
	}
	// A fresh valid event clears the backoff: the wait is zero and the retry is due now.
	sup.Pushed("fake", remoteSHA)
	if !sup.Due(o.now) {
		t.Fatal("fresh event did not clear backoff")
	}
	if got := captureTriggerWait(t, o.l, ctx, o.now); got != 0 {
		t.Fatalf("trigger wait after fresh event = %v, want 0", got)
	}
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != remoteSHA {
		t.Fatalf("recovered trunk = %s, want %s", got, remoteSHA)
	}
	if got := o.fetches(t); got != 2 {
		t.Fatalf("fetch count = %d, want 2", got)
	}
	if got := o.kindCount(t, OriginFetchFailedKind); got != 1 {
		t.Fatalf("fetch-failed count = %d, want 1", got)
	}
}

func TestWaitForTriggerWakesAtOnceForDueOriginSyncOnlyWhenNoLandingActive(t *testing.T) {
	o := newOriginRemoteFixture(t)
	_, ctx := o.start(t, "fake")
	o.l.mu.Lock()
	o.l.gateLand.Land.Active = false
	o.l.mu.Unlock()
	o.l.setIdleState(o.l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, o.now))
	sup := originwatch.FromContext(ctx)
	sup.Pushed("fake", "remote")
	if got := captureTriggerWait(t, o.l, ctx, o.now); got != 0 {
		t.Fatalf("due origin sync waited %v, want 0", got)
	}
	o.l.mu.Lock()
	o.l.gateLand.Land.Active = true
	o.l.mu.Unlock()
	if got := captureTriggerWait(t, o.l, ctx, o.now); got != loopPassInterval {
		t.Fatalf("due origin sync during landing waited %v, want loopPassInterval %v (liveness cap, no hot loop)", got, loopPassInterval)
	}
}

func TestOriginSyncAlreadyContainedAndDivergedLeaveTrunkUntouched(t *testing.T) {
	o := newOriginRemoteFixture(t)
	originWriteFile(t, filepath.Join(o.f.root, "local.txt"), "local ahead\n")
	runGit(t, o.f.root, "add", "local.txt")
	runGit(t, o.f.root, "commit", "-m", "local ahead")
	localAhead := o.head(t)
	sup, ctx := o.start(t, "fake")

	sup.Pushed("fake", o.base)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != localAhead {
		t.Fatalf("already-contained moved trunk to %s", got)
	}
	if !sup.NextRetry().IsZero() || sup.Due(o.now.Add(time.Hour)) {
		t.Fatal("already-contained did not clear pending sync")
	}
	if got := o.kindCount(t, OriginFastForwardedKind) + o.kindCount(t, OriginDivergedKind); got != 0 {
		t.Fatalf("already-contained recorded %d origin outcome events", got)
	}

	remoteSHA := o.externalPush(t, "diverged\n")
	sup.Pushed("fake", remoteSHA)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != localAhead {
		t.Fatalf("diverged sync changed local trunk to %s, want %s (no merge, rebase or reset)", got, localAhead)
	}
	if got := strings.TrimSpace(runGit(t, o.remote, "rev-parse", "main")); got != remoteSHA {
		t.Fatalf("diverged sync changed the remote to %s", got)
	}
	if got := o.kindCount(t, OriginDivergedKind); got != 1 {
		t.Fatalf("diverged telemetry count = %d, want 1", got)
	}
	if p := o.lastPayload(t, OriginDivergedKind); p["remote"] != remoteSHA {
		t.Fatalf("diverged payload = %v", p)
	}
	if !sup.NextRetry().IsZero() || sup.Due(o.now.Add(time.Hour)) {
		t.Fatal("diverged did not clear pending sync")
	}
}

func TestOriginSyncFastForwardRunsTrunkObservationAndDocumentRefresh(t *testing.T) {
	o := newOriginRemoteFixture(t)
	remoteSHA := o.externalPush(t, "pushed once\n")
	sup, ctx := o.start(t, "fake")
	sup.Pushed("fake", remoteSHA)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.head(t); got != remoteSHA {
		t.Fatalf("fast-forward trunk = %s, want %s", got, remoteSHA)
	}
	if got := o.l.syncedTrunkSHA(); got != remoteSHA {
		t.Fatalf("document refresh synced %q, want the fast-forwarded trunk %s", got, remoteSHA)
	}
	if p := o.lastPayload(t, OriginFastForwardedKind); p["from"] != o.base || p["to"] != remoteSHA {
		t.Fatalf("fast-forward payload = %v", p)
	}
}

func TestOriginSyncBurstCoalescesAndInflightFollowUpStaysDue(t *testing.T) {
	o := newOriginRemoteFixture(t)
	remoteSHA := o.externalPush(t, "pushed once\n")
	sup, ctx := o.start(t, "a", "b")
	sup.Pushed("a", "x1")
	sup.Pushed("b", "x2")
	sup.Pushed("a", remoteSHA)
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.fetches(t); got != 1 {
		t.Fatalf("burst fetched %d times, want one per pass", got)
	}
	if got := o.head(t); got != remoteSHA {
		t.Fatalf("burst trunk = %s, want %s", got, remoteSHA)
	}
	if sup.Due(o.now) {
		t.Fatal("burst remained pending after its terminal sync")
	}

	// A follow-up event arrives while the fetch is in flight: the attempt's terminal
	// transition must not clear it, so the next pass still syncs.
	originWriteFile(t, o.hold, "hold\n")
	sup.Pushed("a", remoteSHA)
	done := make(chan error, 1)
	go func() { done <- o.l.runOriginSync(ctx, &LoopResult{}) }()
	// The wrapper writes to the started FIFO only once the fetch is in flight.
	started, err := os.Open(o.started)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(started); err != nil {
		t.Fatal(err)
	}
	started.Close()
	sup.Pushed("b", "x3")
	if err := os.Remove(o.hold); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.release, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !sup.Due(o.now) {
		t.Fatal("in-flight follow-up was cleared by the earlier attempt")
	}
	if err := o.l.runOriginSync(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := o.fetches(t); got != 3 {
		t.Fatalf("fetch count = %d, want 3 (burst, in-flight, follow-up)", got)
	}
	if sup.Due(o.now) {
		t.Fatal("follow-up pass left sync pending")
	}
}

func TestOriginWatchTelemetryKeepsIdleWithoutWakingTrigger(t *testing.T) {
	o := newOriginRemoteFixture(t)
	sup, ctx := o.start(t, "fake")
	_ = sup
	o.l.setIdleState(o.l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, o.now))
	if o.l.idleState == nil {
		t.Fatal("idle fixture did not capture an idle snapshot")
	}
	o.l.recordOriginTelemetry(ctx, originwatch.Telemetry{Kind: OriginWatchLineSkippedKind, Entry: "fake", Prefix: "junk"})
	o.l.recordOriginTelemetry(ctx, originwatch.Telemetry{Kind: OriginWatchExitedKind, Entry: "fake", Exit: 1, Stderr: "boom"})
	if !o.l.idleUnchanged(ctx, o.now) {
		t.Fatal("origin watch telemetry made the idle plan changed")
	}
	done := make(chan struct{})
	go func() {
		_, _ = o.l.waitForTrigger(ctx, nil, o.now, &LoopResult{})
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("origin watch telemetry woke the idle trigger")
	case <-time.After(200 * time.Millisecond):
	}
	sup.Pushed("fake", "remote")
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("valid origin event did not wake the idle trigger")
	}
}

const dupBridgeBlock = `[[tickets.bridge]]
name = "fb"
adapter = ["fake"]
mode = "bidirectional"
actor = "project:tillr/agent"
`

func TestOriginWatchStartupDuplicateBridgeDiagnosticIsNonFatalWithoutOrigin(t *testing.T) {
	f, l := passFixture(t)
	originWriteFile(t, filepath.Join(f.root, ".tillr.toml"), "\n"+dupBridgeBlock)
	if err := os.MkdirAll(filepath.Join(f.root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	originWriteFile(t, filepath.Join(f.root, ".tillr", "local.toml"), dupBridgeBlock)
	if _, sup, err := l.startOriginWatch(context.Background()); err != nil || sup != nil {
		t.Fatalf("duplicate bridge without origin watchers: sup=%v err=%v; want inert and non-fatal", sup, err)
	}
	originWriteFile(t, filepath.Join(f.root, ".tillr", "local.toml"), dupBridgeBlock+"\n[origin]\nwatch = 3\n")
	if _, _, err := l.startOriginWatch(context.Background()); err == nil {
		t.Fatal("invalid origin table alongside a duplicate bridge must still fail startup")
	}
}
