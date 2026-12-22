package drain

import (
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func actionFixture(t *testing.T) (*Loop, func(...string) string, func(string) string) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := actionCommand(context.Background(), root, "git", args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-b", TrunkRef)
	git("config", "core.hooksPath", filepath.Join(root, ".git", "hooks"))
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	commit := func(name string) string {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", "--", name)
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", name)
		return git("rev-parse", "HEAD")
	}
	l := &Loop{cfg: LoopConfig{Root: root, Store: filepath.Join(t.TempDir(), "store.db"), Now: time.Now, Report: &strings.Builder{}}}
	s, err := store.Open(context.Background(), l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return l, git, commit
}

// waitAction waits until every given post-landing action has finished running,
// ending when each action's completion channel closes or the test's context ends.
// It imposes no wall-clock deadline of its own.
func waitAction(t testing.TB, actions ...*landingAction) {
	t.Helper()
	ctx := t.Context()
	for {
		waited := false
		for _, a := range actions {
			done := a.idle()
			if done == nil {
				continue
			}
			waited = true
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatalf("post-landing action did not finish before test context ended: %v", ctx.Err())
			}
		}
		if !waited {
			return
		}
	}
}

// waitActionCondition waits until condition holds while action is running,
// failing if action finishes or the test's context ends first.
func waitActionCondition(t testing.TB, action *landingAction, condition func() bool) {
	t.Helper()
	ctx := t.Context()
	done := action.idle()
	for !condition() {
		if done == nil {
			t.Fatal("post-landing action is not running and awaited condition does not hold")
		}
		select {
		case <-done:
			if condition() {
				return
			}
			t.Fatal("post-landing action finished before awaited condition held")
		case <-ctx.Done():
			t.Fatalf("awaited condition did not hold before test context ended: %v", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestPostLandingRoll(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	ctx := context.Background()
	l.cfg.PostLanding.Roll = settings.Roll{Paths: []string{"tools/tillr*/"}, Command: `echo run >> runs; while [ ! -f release ]; do sleep .01; done`}
	l.afterLanding(ctx, commit("docs/no-roll"))
	if l.rollAction.busy() {
		t.Fatal("unmatched landing started a roll")
	}
	l.afterLanding(ctx, commit("tools/tillr-one/first"))
	runs := filepath.Join(l.cfg.Root, "runs")
	waitActionCondition(t, &l.rollAction, func() bool { b, _ := os.ReadFile(runs); return string(b) == "run\n" })
	for _, name := range []string{"second", "third", "fourth"} {
		l.afterLanding(ctx, commit("tools/tillr-one/"+name))
	}
	if err := os.WriteFile(filepath.Join(l.cfg.Root, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitAction(t, &l.rollAction)
	if b, err := os.ReadFile(runs); err != nil || string(b) != "run\nrun\n" {
		t.Fatalf("runs = %q, %v", b, err)
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events, err := s.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]bool{}
	for _, e := range events {
		if e.Kind != restart.RequestKind {
			continue
		}
		var req restart.Request
		if err := json.Unmarshal(e.Payload, &req); err != nil {
			t.Fatal(err)
		}
		roles[req.Role] = true
	}
	if !roles[restart.RoleDrain] || !roles[restart.RoleView] {
		t.Fatalf("restart roles = %v", roles)
	}
}

func TestPostLandingFailureAndDisabledDefaults(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	ctx := context.Background()
	cfg, err := settings.Read(l.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.PostLanding = cfg
	for i := range 10 {
		l.afterLanding(ctx, commit("default-"+string(rune('a'+i))))
	}
	if l.rollAction.busy() || l.pushAction.busy() {
		t.Fatal("missing settings enabled an action")
	}
	l.cfg.PostLanding.Roll = settings.Roll{Paths: []string{"src"}, Command: `echo discard; seq 1 20; exit 7`}
	tip := commit("src/change")
	l.afterLanding(ctx, tip)
	waitAction(t, &l.rollAction)
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var detail string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind='drain.post-landing-action' AND json_extract(payload,'$.action')='roll' AND object_id=?`, tip).Scan(&detail)
	})
	if err != nil || strings.Contains(detail, "discard") || !strings.Contains(detail, "exit status 7: 1\n2\n") || !strings.HasSuffix(detail, "\n20") {
		t.Fatalf("failure = %q, %v", detail, err)
	}
}

func TestPostLandingPushDoesNotBlockRestartAdmission(t *testing.T) {
	t.Parallel()
	l, _, _ := actionFixture(t)
	l.cfg.Restart = &RestartConfig{}
	ctx := context.Background()
	if _, err := restart.File(ctx, l.cfg.Store, restart.RoleDrain, time.Now()); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer func() { close(release); waitAction(t, &l.pushAction) }()
	l.pushAction.submit("tip", func(string) { <-release })
	_, unlock, err := l.lockRestartMechanical(ctx)
	if err != nil {
		t.Fatalf("push prevented another pass from admitting a landing: %v", err)
	}
	unlock()
}

func TestPostLandingPush(t *testing.T) {
	t.Parallel()
	l, git, commit := actionFixture(t)
	remote := filepath.Join(t.TempDir(), "upstream.git")
	git("init", "--bare", remote)
	git("remote", "add", "origin", remote)
	git("push", "-u", "origin", TrunkRef)
	hook := filepath.Join(l.cfg.Root, ".git", "hooks", "pre-push")
	script := `#!/bin/sh
 echo hook >> pushes
 if [ ! -f allow ]; then echo 'fixture rejected push' >&2; exit 1; fi
 while [ ! -f release ]; do sleep .01; done
 `
	if err := writeForkSafe(hook, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l.cfg.PostLanding.Push.What = settings.PushTip
	failed := commit("failed")
	l.afterLanding(ctx, failed)
	waitAction(t, &l.pushAction)
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var detail string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind='drain.post-landing-action' AND json_extract(payload,'$.action')='push' AND object_id=?`, failed).Scan(&detail)
	})
	if err != nil || !strings.Contains(detail, "fixture rejected push") {
		t.Fatalf("failure = %q, %v", detail, err)
	}
	touch := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(l.cfg.Root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	touch("allow")
	l.cfg.PostLanding.Push.Remote = "origin"
	l.cfg.PostLanding.Push.Ref = "refs/heads/published"
	l.afterLanding(ctx, commit("retry"))
	pushes := func() int {
		b, _ := os.ReadFile(filepath.Join(l.cfg.Root, "pushes"))
		return strings.Count(string(b), "hook\n")
	}
	waitActionCondition(t, &l.pushAction, func() bool { return pushes() == 2 })
	var tip string
	for _, name := range []string{"arrival-a", "arrival-b", "arrival-c"} {
		tip = commit(name)
		l.afterLanding(ctx, tip)
	}
	touch("release")
	waitAction(t, &l.pushAction)
	if pushes() != 3 || git("--git-dir="+remote, "rev-parse", "refs/heads/published") != tip {
		t.Fatal("pending landings were not covered by exactly one follow-up push")
	}
	// Rewind only the fixture's local trunk and land a divergent commit. A
	// forced push would overwrite the published tip; an ordinary push refuses.
	// The new commit also conflicts with the remote's, so the drain's rebase onto the
	// moved remote cannot replay it and changes nothing.
	git("reset", "--hard", failed)
	diverged := commit("diverged")
	if err := os.WriteFile(filepath.Join(l.cfg.Root, "arrival-a"), []byte("other\n"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "arrival-a")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "conflicts")
	diverged = git("rev-parse", "HEAD")
	l.afterLanding(ctx, diverged)
	waitAction(t, &l.pushAction)
	if git("rev-parse", "HEAD") != diverged || git("--git-dir="+remote, "rev-parse", "refs/heads/published") != tip {
		t.Fatal("rejected push moved either trunk")
	}
}

func (l *Loop) reported() string {
	l.reportMu.Lock()
	defer l.reportMu.Unlock()
	return l.cfg.Report.(*strings.Builder).String()
}

func lastPushDetail(t *testing.T, l *Loop, object string) (string, bool) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var detail string
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind='drain.post-landing-action' AND json_extract(payload,'$.action')='push' AND object_id=? ORDER BY seq DESC LIMIT 1`, object).Scan(&detail)
	})
	return detail, err == nil
}

// In green mode a landing pushes nothing; the green pointer's advance pushes the
// proven commit, never the newer tip, and a refused push is retried at the next advance.
func TestPostLandingPushGreen(t *testing.T) {
	t.Parallel()
	l, git, commit := actionFixture(t)
	remote := filepath.Join(t.TempDir(), "upstream.git")
	git("init", "--bare", remote)
	git("remote", "add", "origin", remote)
	git("push", "-u", "origin", TrunkRef)
	hook := filepath.Join(l.cfg.Root, ".git", "hooks", "pre-push")
	if err := writeForkSafe(hook, []byte("#!/bin/sh\necho hook >> pushes\nif [ -f refuse ]; then echo 'fixture rejected push' >&2; exit 1; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l.cfg.PostLanding.Push.What = settings.PushAfterPostGate
	remoteTip := func() string { return git("--git-dir="+remote, "rev-parse", "refs/heads/"+TrunkRef) }
	initial := remoteTip()
	pushes := func() int {
		b, _ := os.ReadFile(filepath.Join(l.cfg.Root, "pushes"))
		return strings.Count(string(b), "hook\n")
	}

	// Landings alone push nothing, however many.
	proved := commit("proved")
	l.afterLanding(ctx, proved)
	unproved := commit("unproved")
	l.afterLanding(ctx, unproved)
	if l.pushAction.busy() || pushes() != 0 || remoteTip() != initial {
		t.Fatal("a landing pushed in green mode")
	}

	// The pointer advances to the first commit while the tip is one commit past it.
	git("update-ref", GreenRef, proved)
	l.afterGreen(ctx, proved)
	waitAction(t, &l.pushAction)
	if remoteTip() != proved {
		t.Fatalf("remote = %s, want the proved commit %s (tip %s)", remoteTip(), proved, unproved)
	}
	if d, ok := lastPushDetail(t, l, proved); !ok || d != "" {
		t.Fatalf("success recorded %q, %v", d, ok)
	}
	if !strings.Contains(l.reported(), "loop: pushed after-post-gate "+proved[:12]) {
		t.Fatalf("loop log lacks the push line: %q", l.reported())
	}

	// Already on the remote: the condition "remote is behind green" is false, so no push.
	before := pushes()
	l.afterGreen(ctx, proved)
	waitAction(t, &l.pushAction)
	if pushes() != before {
		t.Fatal("pushed a green commit the remote already holds")
	}

	// A refused push is reported and holds nothing; the next advance recomputes and retries.
	second := unproved
	git("update-ref", GreenRef, second)
	if err := os.WriteFile(filepath.Join(l.cfg.Root, "refuse"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	l.afterGreen(ctx, second)
	waitAction(t, &l.pushAction)
	if d, _ := lastPushDetail(t, l, second); !strings.Contains(d, "fixture rejected push") || remoteTip() != proved {
		t.Fatalf("refusal detail = %q, remote %s", d, remoteTip())
	}
	if !strings.Contains(l.reported(), "loop: push of after-post-gate "+second[:12]+" failed") || !strings.Contains(l.reported(), "retried at the next green advance") {
		t.Fatalf("loop log lacks the failure line: %q", l.reported())
	}
	if err := os.Remove(filepath.Join(l.cfg.Root, "refuse")); err != nil {
		t.Fatal(err)
	}
	third := commit("third")
	git("update-ref", GreenRef, third)
	l.afterGreen(ctx, third)
	waitAction(t, &l.pushAction)
	if remoteTip() != third {
		t.Fatalf("retry did not publish the new green: remote %s want %s", remoteTip(), third)
	}
}

// A green commit that would not fast-forward the remote is refused by git and is
// never forced.
func TestPostLandingPushGreenNeverForces(t *testing.T) {
	t.Parallel()
	l, git, commit := actionFixture(t)
	remote := filepath.Join(t.TempDir(), "upstream.git")
	git("init", "--bare", remote)
	git("remote", "add", "origin", remote)
	git("push", "-u", "origin", TrunkRef)
	base := git("rev-parse", "HEAD")
	ahead := commit("remote-only")
	git("push", "origin", TrunkRef)
	git("reset", "--hard", base)
	if err := os.WriteFile(filepath.Join(l.cfg.Root, "remote-only"), []byte("other\n"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "remote-only")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "diverged-green")
	green := git("rev-parse", "HEAD")
	git("update-ref", GreenRef, green)
	l.cfg.PostLanding.Push.What = settings.PushAfterPostGate
	l.afterGreen(context.Background(), green)
	waitAction(t, &l.pushAction)
	if got := git("--git-dir="+remote, "rev-parse", "refs/heads/"+TrunkRef); got != ahead {
		t.Fatalf("remote moved to %s", got)
	}
	if d, _ := lastPushDetail(t, l, green); d == "" {
		t.Fatal("refused push was not recorded")
	}
}

// Without a green pointer there is nothing proven to push; the other modes ignore the advance.
func TestAfterGreenNeedsGreenMode(t *testing.T) {
	t.Parallel()
	l, git, commit := actionFixture(t)
	git("remote", "add", "origin", t.TempDir())
	for _, what := range []string{settings.PushNone, settings.PushTip, settings.PushAfterLand} {
		l.cfg.PostLanding.Push.What = what
		l.afterGreen(context.Background(), commit("x-"+what))
		if l.pushAction.busy() {
			t.Fatalf("what=%s pushed on a green advance", what)
		}
	}
	l.cfg.PostLanding.Push.What = settings.PushAfterPostGate
	l.afterGreen(context.Background(), git("rev-parse", "HEAD"))
	waitAction(t, &l.pushAction)
	if d, ok := lastPushDetail(t, l, git("rev-parse", "HEAD")); ok && d != "" {
		t.Fatalf("no pointer must not be a failure: %q", d)
	}
}

func TestPostLandingPushAfterLand(t *testing.T) {
	t.Parallel()
	l, git, commit := actionFixture(t)
	remote := filepath.Join(t.TempDir(), "upstream.git")
	git("init", "--bare", remote)
	git("remote", "add", "origin", remote)
	git("push", "-u", "origin", TrunkRef)
	ctx := context.Background()
	l.cfg.PostLanding.Push.What = settings.PushAfterLand
	tip := commit("landed")
	l.afterLanding(ctx, tip)
	waitAction(t, &l.pushAction)
	if got := git("--git-dir="+remote, "rev-parse", "refs/heads/"+TrunkRef); got != tip {
		t.Fatalf("remote = %s, want %s", got, tip)
	}
	if !strings.Contains(l.reported(), "loop: pushed after-land "+tip[:12]) {
		t.Fatalf("loop log lacks the after-land push line: %q", l.reported())
	}
}

type landStepsStub struct {
	Steps
	land func(context.Context, Candidate) (LandOutcome, error)
}

func (s landStepsStub) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	return s.land(ctx, c)
}

func TestPostLandingRollFailureRecordsFailingTestsAndShardLineWithoutTrace(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	ctx := context.Background()

	script := filepath.Join(l.cfg.Root, "roll-fail.sh")
	body := `#!/bin/sh
if [ -n "${TILLR_SQLITE_TRACE+set}" ]; then
  echo "LEAKED_TRACE=${TILLR_SQLITE_TRACE}" >&2
fi
echo "go-test-shards: example.com/drain shard 1 waiting for a test slot" >&2
echo "go-test-shards: example.com/drain shard 1 failed (exit 1): TestBrokenInRoll" >&2
echo "=== RUN   TestBrokenInRoll" >&2
echo "    heavy_refusal_test.go:83: guard did not fire: <nil>" >&2
echo "--- FAIL: TestBrokenInRoll (0.01s)" >&2
i=1
while [ "$i" -le 25 ]; do
  echo "=== RUN   TestPassAfter${i}" >&2
  echo "tillr-sqlite at=2026-11-20T19:00:00Z pid=1 tx=${i} store=\"/tmp/board.sqlite3\" operation=\"close\" phase=end elapsed=1ms error=\"\"" >&2
  echo "--- PASS: TestPassAfter${i} (0.01s)" >&2
  i=$((i + 1))
done
echo "--- PASS: TestRegistryLockCoversDetachedReplayAndLaneStaging (3.51s)" >&2
echo "FAIL" >&2
echo "tillr-roll: test tillr-drain: Command returned non-zero exit status 1." >&2
exit 1
`
	if err := writeForkSafe(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	l.cfg.PostLanding.Roll = settings.Roll{
		Paths:   []string{"tools/tillr*/"},
		Command: "./roll-fail.sh --no-request",
	}
	tip := commit("tools/tillr-drain/change.go")
	l.cfg.ActionBaseEnv = append(os.Environ(), "TILLR_SQLITE_TRACE=1")
	l.afterLanding(ctx, tip)
	waitAction(t, &l.rollAction)

	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var detail string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind='drain.post-landing-action' AND json_extract(payload,'$.action')='roll' AND object_id=?`, tip).Scan(&detail)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, surface := range []string{detail, l.reported()} {
		if strings.Contains(surface, "LEAKED_TRACE") {
			t.Fatalf("post-landing roll leaked TILLR_SQLITE_TRACE: %q", surface)
		}
		if !strings.Contains(surface, "go-test-shards: example.com/drain shard 1 failed (exit 1): TestBrokenInRoll") {
			t.Fatalf("missing shard runner failure line in %q", surface)
		}
		if !strings.Contains(surface, "TestBrokenInRoll") {
			t.Fatalf("missing failing test name in %q", surface)
		}
		for _, unwanted := range []string{"tillr-sqlite", "TestRegistryLockCoversDetachedReplayAndLaneStaging", "--- PASS:", "waiting for a test slot"} {
			if strings.Contains(surface, unwanted) {
				t.Fatalf("unexpected %q in %q", unwanted, surface)
			}
		}
	}
}

type ctxRecordingTB struct {
	recordingTB
	ctx context.Context
}

func (c *ctxRecordingTB) Context() context.Context { return c.ctx }

func TestWaitActionEndsOnCompletionOrContext(t *testing.T) {
	t.Parallel()
	t.Run("completion and cascading action", func(t *testing.T) {
		var first, second landingAction
		releaseFirst := make(chan struct{})
		releaseSecond := make(chan struct{})
		secondStarted := make(chan struct{})

		first.submit("one", func(string) {
			<-releaseFirst
			second.submit("two", func(string) {
				close(secondStarted)
				<-releaseSecond
			})
		})

		waited := make(chan struct{})
		go func() {
			defer close(waited)
			// Pass second before first to verify cascading actions wait in any order.
			waitAction(t, &second, &first)
		}()

		close(releaseFirst)
		<-secondStarted
		select {
		case <-waited:
			t.Fatal("waitAction returned before cascaded action finished")
		default:
		}

		close(releaseSecond)
		<-waited
		if first.busy() || second.busy() {
			t.Fatal("actions still busy after waitAction returned")
		}
	})

	t.Run("test context cancellation", func(t *testing.T) {
		var action landingAction
		release := make(chan struct{})
		defer func() {
			close(release)
			waitAction(t, &action)
		}()
		action.submit("stuck", func(string) { <-release })

		ctx, cancel := context.WithCancel(t.Context())
		rec := &ctxRecordingTB{ctx: ctx}
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			waitAction(rec, &action)
		}()

		cancel()
		<-finished
		if !strings.Contains(rec.message, context.Canceled.Error()) {
			t.Fatalf("failure = %q, want context canceled", rec.message)
		}
	})
}

func TestPostLandingRollWaitsForBusyStoreOnViewRestartRequest(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	ctx := context.Background()
	report := &lockedBuffer{}
	l.cfg.Report = report
	l.cfg.BackoffBase = 5 * time.Millisecond
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}

	started := filepath.Join(l.cfg.Root, "roll-started")
	goOn := filepath.Join(l.cfg.Root, "roll-go")
	l.cfg.PostLanding.Roll = settings.Roll{
		Paths:   []string{"tools/tillr*/"},
		Command: `touch "` + started + `"; while [ ! -f "` + goOn + `" ]; do sleep 0.01; done`,
	}

	tip := commit("tools/tillr-one/busy-restart")
	l.afterLanding(ctx, tip)

	waitActionCondition(t, &l.rollAction, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})

	holder, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(ctx, func(*store.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	released := false
	releaseLock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer releaseLock()

	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Wait until the post-landing roll has attempted the view restart request and
	// met the busy store while the roll action is still running (waiting, not failed).
	waitActionCondition(t, &l.rollAction, func() bool {
		return strings.Contains(report.String(), "store busy during view restart request")
	})

	releaseLock()
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	waitAction(t, &l.rollAction)

	if strings.Contains(report.String(), "failed:") {
		t.Fatalf("expected roll to complete after lock release without failing; report:\n%s", report.String())
	}

	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var viewState, drainState restart.State
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		viewState, err = restart.ReadState(r, restart.RoleView)
		if err != nil {
			return err
		}
		drainState, err = restart.ReadState(r, restart.RoleDrain)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(viewState.Pending) != 1 {
		t.Fatalf("view restart requests = %d, want 1", len(viewState.Pending))
	}
	if len(drainState.Pending) != 1 {
		t.Fatalf("drain restart requests = %d, want 1", len(drainState.Pending))
	}

	events, err := s.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var actionDetail string
	var sawAction bool
	for _, e := range events {
		if e.Kind == "drain.roll-failed" {
			t.Fatalf("unexpected drain.roll-failed event: %s", string(e.Payload))
		}
		if e.Kind == postLandingKind {
			var p struct {
				Action string `json:"action"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			if p.Action == "roll" {
				sawAction = true
				actionDetail = p.Detail
			}
		}
	}
	if !sawAction {
		t.Fatalf("missing %s roll event", postLandingKind)
	}
	if actionDetail != "" {
		t.Fatalf("post-landing roll detail = %q, want empty", actionDetail)
	}
}

func TestWhaleDutyActorAddressesForegroundHandoff(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	cfgDir := filepath.Join(root, "config", "tillr", "loops")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const configName = "watch-alert-response.json"
	config, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "loops", configName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, configName), config, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, filepath.Join(root, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	l := &Loop{cfg: LoopConfig{Root: root, Store: s.Path(), Now: func() time.Time { return now }, Report: &syncBuffer{}}}
	write := func(query string, args ...any) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	write(`INSERT INTO alert_episodes (alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json)
		VALUES ('alrt-blocker','test-rule','blocker',1,'open','warning','fp',1,?,1,?,'{}')`, now.Add(-time.Hour).UnixMilli(), now.UnixMilli())
	run := func() {
		t.Helper()
		stepped := make(chan struct{}, 1)
		l.actors.BugClassAudit.Timer = func(time.Duration) (<-chan time.Time, func()) {
			stepped <- struct{}{}
			return nil, func() {}
		}
		stop := l.startWhaleDutyActor(ctx, &LoopResult{})
		defer stop()
		select {
		case <-stepped:
		case <-time.After(5 * time.Second):
			t.Fatal("duty actor did not finish its pass")
		}
	}
	count := func(query string, want int) {
		t.Helper()
		var got int
		if err := s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(query).Scan(&got) }); err != nil || got != want {
			t.Fatalf("%s: got %d, want %d (err=%v)", query, got, want, err)
		}
	}
	run()
	count(`SELECT count(*) FROM events WHERE kind='whale.duty.delivered'`, 0)
	write(`INSERT INTO foreground_delivery (owner_handle,waiting_since) VALUES ('foreground',?)`, now.UnixMilli())
	run()
	count(`SELECT count(*) FROM events WHERE kind='whale.duty.delivered' AND json_extract(payload,'$.recipient')='foreground' AND json_extract(payload,'$.payload.oldest_subject')='alrt-blocker'`, 1)
	write(`UPDATE alert_episodes SET state='acknowledged',acked_at=? WHERE alert_id='alrt-blocker'`, now.UnixMilli())
	run()
	count(`SELECT count(*) FROM events WHERE kind='whale.duty.delivered'`, 1)
	count(`SELECT count(*) FROM whale_duty_progress`, 0)
	write(`UPDATE alert_episodes SET state='resolved',resolved_reason='condition-cleared',resolved_at=? WHERE alert_id='alrt-blocker'`, now.UnixMilli())
	run()
	run()
	count(`SELECT count(*) FROM whale_duty_progress WHERE responsibility='watch-alerts' AND fact_subject='alrt-blocker' AND advances_completion=1`, 1)
}
