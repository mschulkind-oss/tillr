package run_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNormalExitEndsWorkerBackgroundChild(t *testing.T) {
	dir := scratch(t)
	pidFile := filepath.Join(dir, "child.pid")
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	req := run.Request{RunID: "children", Backend: "command", Command: []string{"sh", "-c", `sleep 300 >/dev/null 2>&1 & echo $! > "$1"`, "worker", pidFile}, WorkingDir: run.WorktreeDir}
	env, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.EndCause != run.EndNormalExit {
		t.Fatalf("end cause: %s", rec.EndCause)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proctest.Kill(t, pid) })
	// A killed orphan can remain a zombie until its new parent reaps it. Zombies
	// cannot write in the lane, and are not live processes for lane rotation.
	for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
		if !proctest.Alive(t, pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("normal exit left worker child %d alive", pid)
}

func TestHelperDetachedSession(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	role := os.Getenv("TILLR_TEST_ROLE")
	dir := os.Getenv("TILLR_TEST_DIR")
	self, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	switch role {
	case "worker":
		cmd := exec.Command(self, "-test.run=^TestHelperDetachedSession$")
		cmd.Env = append(os.Environ(), "TILLR_TEST_ROLE=detached")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(3)
		}
		readyFile := filepath.Join(dir, "ready")
		for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if os.Getenv("TILLR_TEST_MODE") == "exit" {
			os.Exit(0)
		}
		time.Sleep(300 * time.Second)
	case "detached":
		if err := os.WriteFile(filepath.Join(dir, "detached.pid"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			os.Exit(4)
		}
		cmd := exec.Command(self, "-test.run=^TestHelperDetachedSession$")
		cmd.Env = append(os.Environ(), "TILLR_TEST_ROLE=nested")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(5)
		}
		nestedFile := filepath.Join(dir, "nested.pid")
		for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
			if _, err := os.Stat(nestedFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = os.WriteFile(filepath.Join(dir, "ready"), []byte("ok"), 0o644)
		time.Sleep(300 * time.Second)
	case "nested":
		if err := os.WriteFile(filepath.Join(dir, "nested.pid"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			os.Exit(6)
		}
		time.Sleep(300 * time.Second)
	}
	os.Exit(0)
}

func assertProcessGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proctest.Kill(t, pid) })
	for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
		if !proctest.Alive(t, pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d from %s remained alive", pid, pidFile)
}

type manualDeadlineContext struct {
	context.Context
	cancel context.CancelFunc
	cause  func() error
}

func (c *manualDeadlineContext) Err() error {
	if c.Context.Err() == nil {
		return nil
	}
	return c.cause()
}

func newManualDeadlineContext(parent context.Context) (context.Context, func(), context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	wrapped := &manualDeadlineContext{
		Context: ctx,
		cancel:  func() { cancel(context.Canceled) },
		cause:   func() error { return context.Cause(ctx) },
	}
	return wrapped, func() { cancel(context.DeadlineExceeded) }, wrapped.cancel
}

func TestDetachedSessionAndNestedChildCleanedUpOnExitTimeoutCancelAndPause(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("normal-exit", func(t *testing.T) {
		dir := scratch(t)
		t.Setenv("GO_WANT_HELPER_PROCESS", "1")
		t.Setenv("TILLR_TEST_ROLE", "worker")
		t.Setenv("TILLR_TEST_DIR", dir)
		t.Setenv("TILLR_TEST_MODE", "exit")

		st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		req := run.Request{
			RunID:      "detached-exit",
			Backend:    "command",
			Command:    []string{self, "-test.run=^TestHelperDetachedSession$"},
			WorkingDir: run.WorktreeDir,
		}
		env, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if rec := recordOf(t, env); rec.EndCause != run.EndNormalExit {
			t.Fatalf("end cause: %s, want %s", rec.EndCause, run.EndNormalExit)
		}
		assertProcessGone(t, filepath.Join(dir, "detached.pid"))
		assertProcessGone(t, filepath.Join(dir, "nested.pid"))
	})

	t.Run("timeout", func(t *testing.T) {
		dir := scratch(t)
		t.Setenv("GO_WANT_HELPER_PROCESS", "1")
		t.Setenv("TILLR_TEST_ROLE", "worker")
		t.Setenv("TILLR_TEST_DIR", dir)
		t.Setenv("TILLR_TEST_MODE", "sleep")

		st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		wallReady := make(chan struct{})
		req := run.Request{
			RunID:      "detached-timeout",
			Backend:    "command",
			Command:    []string{self, "-test.run=^TestHelperDetachedSession$"},
			WorkingDir: run.WorktreeDir,
			TimeoutMS:  500,
		}
		opts := run.ExecOptions{
			LaneRoot: filepath.Join(dir, "lanes"),
			Now:      time.Now(),
			WallContext: func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
				wallCtx, expire, cancel := newManualDeadlineContext(parent)
				go func() {
					select {
					case <-wallReady:
						expire()
					case <-wallCtx.Done():
					}
				}()
				return wallCtx, cancel
			},
		}
		go func() {
			for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
				if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
					close(wallReady)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		env, err := run.Exec(context.Background(), st, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		if rec := recordOf(t, env); rec.EndCause != run.EndTimeLimit {
			t.Fatalf("end cause: %s, want %s", rec.EndCause, run.EndTimeLimit)
		}
		assertProcessGone(t, filepath.Join(dir, "detached.pid"))
		assertProcessGone(t, filepath.Join(dir, "nested.pid"))
	})

	t.Run("cancel", func(t *testing.T) {
		dir := scratch(t)
		t.Setenv("GO_WANT_HELPER_PROCESS", "1")
		t.Setenv("TILLR_TEST_ROLE", "worker")
		t.Setenv("TILLR_TEST_DIR", dir)
		t.Setenv("TILLR_TEST_MODE", "sleep")

		st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
				if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		req := run.Request{
			RunID:      "detached-cancel",
			Backend:    "command",
			Command:    []string{self, "-test.run=^TestHelperDetachedSession$"},
			WorkingDir: run.WorktreeDir,
		}
		env, err := run.Exec(ctx, st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if rec := recordOf(t, env); rec.EndCause != run.EndSignal {
			t.Fatalf("end cause: %s, want %s", rec.EndCause, run.EndSignal)
		}
		assertProcessGone(t, filepath.Join(dir, "detached.pid"))
		assertProcessGone(t, filepath.Join(dir, "nested.pid"))
	})

	t.Run("pause", func(t *testing.T) {
		dir := scratch(t)
		t.Setenv("GO_WANT_HELPER_PROCESS", "1")
		t.Setenv("TILLR_TEST_ROLE", "worker")
		t.Setenv("TILLR_TEST_DIR", dir)
		t.Setenv("TILLR_TEST_MODE", "sleep")

		ctx := context.Background()
		st, err := store.InitFixture(ctx, filepath.Join(dir, "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		adapterDir := filepath.Join(dir, "adapter")
		if err := os.MkdirAll(adapterDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(adapterDir, "pause-kind"), []byte(run.PauseCannotResume+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(adapterDir, "extract-report"), []byte("#!/bin/sh\nprev=; out=\nfor arg in \"$@\"; do [ \"$prev\" != --out ] || out=$arg; prev=$arg; done\nprintf 'This run report\\n' > \"$out\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		adapter := filepath.Join(adapterDir, "run-stub")
		script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestHelperDetachedSession$\n", self)
		if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		laneDir := filepath.Join(dir, "lanes", "lane")
		if err := os.MkdirAll(filepath.Join(laneDir, "worktree"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, "session-id"), []byte("12345678-1234-1234-1234-123456789abc\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fire := make(chan time.Time)
		req := run.Request{
			RunID:      "detached-pause",
			ItemID:     "item",
			LaneID:     "lane",
			Backend:    "stub",
			Command:    []string{adapter},
			WorkingDir: "worktree",
		}
		opts := run.ExecOptions{
			LaneRoot:    filepath.Join(dir, "lanes"),
			BackendsDir: dir,
			Now:         time.Now(),
			PausePoll:   20 * time.Millisecond,
			PauseAfter:  func(time.Duration) <-chan time.Time { return fire },
		}
		go func() {
			for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
				if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
					if err := run.RequestPause(ctx, st, req.RunID, 2*time.Second, time.Now()); err != nil {
						return
					}
					close(fire)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		env, err := run.Exec(ctx, st, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		if rec := recordOf(t, env); rec.State != run.StatePaused {
			t.Fatalf("state: %s, want %s", rec.State, run.StatePaused)
		}
		assertProcessGone(t, filepath.Join(dir, "detached.pid"))
		assertProcessGone(t, filepath.Join(dir, "nested.pid"))
	})
}

// A resumed run starts under a new execution id, so a process an earlier execution left
// behind (its runner was killed before cleaning up) carries an id nothing looks for. It
// still carries the run's id and the loop store, and the next execution of the run ends it.
func TestExecEndsEarlierExecutionsMarkedProcess(t *testing.T) {
	dir := scratch(t)
	t.Setenv("TILLR_LOOP_STORE", filepath.Join(dir, "state.db"))
	leftover := exec.Command("sleep", "300")
	leftover.Env = append(os.Environ(), "TILLR_RUN_ID=resumed", "TILLR_RUN_EXEC_ID=an-earlier-execution")
	leftover.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leftover.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = leftover.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = leftover.Process.Kill(); <-reaped })
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	req := run.Request{RunID: "resumed", Backend: "command", Command: []string{"true"}, WorkingDir: run.WorktreeDir}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reaped:
	case <-time.After(hangGuard):
		t.Fatal("an earlier execution's marked process survived the run's next execution")
	}
}

// Without a loop store the run id is not unique, so a process that merely shares it is
// not touched.
func TestExecLeavesSameRunIDProcessWithoutLoopStore(t *testing.T) {
	dir := scratch(t)
	t.Setenv("TILLR_LOOP_STORE", "")
	other := exec.Command("sleep", "300")
	other.Env = append(os.Environ(), "TILLR_RUN_ID=shared", "TILLR_LOOP_STORE="+filepath.Join(dir, "elsewhere.db"))
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = other.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-reaped })
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	req := run.Request{RunID: "shared", Backend: "command", Command: []string{"true"}, WorkingDir: run.WorktreeDir}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("a process of another store was ended: %v", err)
	}
}

func TestHelperSubreaperOrphan(t *testing.T) {
	if os.Getenv("GO_WANT_SUBREAPER_HELPER") != "1" {
		return
	}
	dir := os.Getenv("TILLR_TEST_DIR")
	role := os.Getenv("TILLR_TEST_ROLE")
	self, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	switch role {
	case "worker":
		cmd := exec.Command(self, "-test.run=^TestHelperSubreaperOrphan$")
		cmd.Env = append(os.Environ(),
			"GO_WANT_SUBREAPER_HELPER=1",
			"TILLR_TEST_DIR="+dir,
			"TILLR_TEST_ROLE=intermediate",
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(3)
		}
		_ = cmd.Wait()
		os.Exit(0)
	case "intermediate":
		r, w, err := os.Pipe()
		if err != nil {
			os.Exit(4)
		}
		// Pass the pid file path via argv since cmd.Env is empty. Close FD 3 in the
		// child after writing orphan.pid so intermediate blocks deterministically on pipe EOF.
		cmd := exec.Command("/bin/sh", "-c", `echo "$$" > "$1"; exec 3>&-; exec /bin/sleep 300`, "orphan", filepath.Join(dir, "orphan.pid"))
		cmd.Dir = "/tmp"
		cmd.Env = []string{}
		cmd.ExtraFiles = []*os.File{w}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(4)
		}
		_ = w.Close()
		var buf [1]byte
		_, _ = r.Read(buf[:])
		_ = r.Close()
		os.Exit(0)
	}
}

func TestSubreaperReapsDoubleForkSetsidEmptyEnvTmpOrphan(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PR_SET_CHILD_SUBREAPER runs on Linux")
	}
	dir := scratch(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_WANT_SUBREAPER_HELPER", "1")
	t.Setenv("TILLR_TEST_DIR", dir)
	t.Setenv("TILLR_TEST_ROLE", "worker")

	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	req := run.Request{
		RunID:      "subreaper-orphan",
		Backend:    "command",
		Command:    []string{self, "-test.run=^TestHelperSubreaperOrphan$"},
		WorkingDir: run.WorktreeDir,
	}
	env, err := run.Exec(context.Background(), st, req, run.ExecOptions{
		LaneRoot: filepath.Join(dir, "lanes"),
		Now:      time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := recordOf(t, env); rec.EndCause != run.EndNormalExit {
		t.Fatalf("end cause: %s, want %s", rec.EndCause, run.EndNormalExit)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "orphan.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proctest.Kill(t, pid) })
	if proctest.Alive(t, pid) {
		t.Fatalf("double-fork setsid env={} cwd=/tmp orphan %d survived Exec", pid)
	}
	if resolved := proctest.Resolve(pid); resolved != 0 {
		statRaw, statErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", resolved))
		t.Fatalf("orphan %d (resolved %d) was not wait4-reaped (proc stat err = %v, stat = %q)", pid, resolved, statErr, strings.TrimSpace(string(statRaw)))
	}
}

func TestExecPinsWorkerTempDirsToLaneScratch(t *testing.T) {
	dir := scratch(t)
	t.Setenv("TMPDIR", "/workspace/.yolo/durable/tmp")
	t.Setenv("GOTMPDIR", "/workspace/.yolo/durable/tmp")
	// An inherited root temp dir must not prevent scratch pinning.
	t.Setenv("TILLR_RUN_TMPDIR", dir)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seenPath := filepath.Join(dir, "seen.tmp")
	res, err := run.Exec(context.Background(), st, run.Request{
		RunID: "lane-temp-env", Backend: "command", WorkingDir: run.WorktreeDir,
		Command: []string{"/bin/sh", "-c", `printf '%s\n' "$TILLR_SCRATCH_DIR" "$TMPDIR" "$GOTMPDIR" > "$1"`, "worker", seenPath},
	}, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	seen, err := os.ReadFile(seenPath)
	if err != nil {
		t.Fatalf("reading spawned worker environment: %v (run: %v)", err, res)
	}
	got := strings.Split(strings.TrimSuffix(string(seen), "\n"), "\n")
	if len(got) != 3 || got[0] == "" || got[0] == os.Getenv("TMPDIR") || got[1] != got[0] || got[2] != got[0] {
		t.Fatalf("worker [scratch TMPDIR GOTMPDIR] = %q; want all three set to lane scratch", got)
	}
}

func TestRootLineageAndRunAllocateRecordsExecIDAndTmpdir(t *testing.T) {
	dir := scratch(t)
	// Clear any inherited root markers so this test exercises root stamping.
	for _, k := range []string{"TILLR_ROOT_RUN_EXEC_ID", "TILLR_ROOT_RUN_ID", "TILLR_ROOT_LANE_ID", "TILLR_ROOT_LOOP_STORE", "TILLR_RUN_TMPDIR"} {
		t.Setenv(k, "")
	}
	runTmpDir := filepath.Join(dir, "tr-custom")
	if err := os.MkdirAll(runTmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_RUN_TMPDIR", runTmpDir)

	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	envFile := filepath.Join(dir, "seen.env")
	req := run.Request{
		RunID:      "root-lineage-1",
		LaneID:     "lane-root-1",
		Backend:    "command",
		Command:    []string{"sh", "-c", `env > "$1"`, "worker", envFile},
		WorkingDir: run.WorktreeDir,
	}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{
		LaneRoot: filepath.Join(dir, "lanes"),
		Now:      time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	rawEnv, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, line := range strings.Split(string(rawEnv), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			seen[k] = v
		}
	}
	if seen["TILLR_ROOT_RUN_EXEC_ID"] == "" || seen["TILLR_ROOT_RUN_EXEC_ID"] != seen["TILLR_RUN_EXEC_ID"] {
		t.Fatalf("TILLR_ROOT_RUN_EXEC_ID=%q, TILLR_RUN_EXEC_ID=%q", seen["TILLR_ROOT_RUN_EXEC_ID"], seen["TILLR_RUN_EXEC_ID"])
	}
	if seen["TILLR_ROOT_RUN_ID"] != "root-lineage-1" {
		t.Fatalf("TILLR_ROOT_RUN_ID=%q, want root-lineage-1", seen["TILLR_ROOT_RUN_ID"])
	}
	if seen["TILLR_ROOT_LANE_ID"] != "lane-root-1" {
		t.Fatalf("TILLR_ROOT_LANE_ID=%q, want lane-root-1", seen["TILLR_ROOT_LANE_ID"])
	}
	wantStore, err := run.ProcessStoreIdentity(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if seen["TILLR_ROOT_LOOP_STORE"] != wantStore {
		t.Fatalf("TILLR_ROOT_LOOP_STORE=%q, want %q", seen["TILLR_ROOT_LOOP_STORE"], wantStore)
	}
	if seen["TILLR_RUN_TMPDIR"] != runTmpDir {
		t.Fatalf("TILLR_RUN_TMPDIR=%q, want %q", seen["TILLR_RUN_TMPDIR"], runTmpDir)
	}

	events, err := eventsOf(t, st)
	if err != nil {
		t.Fatal(err)
	}
	var payload string
	for _, ev := range events {
		if ev.Kind == run.AllocateKind {
			payload = string(ev.Payload)
		}
	}
	if payload == "" {
		t.Fatal("expected run.allocate event")
	}
	var alloc struct {
		ExecID    string `json:"exec_id"`
		RunTmpDir string `json:"run_tmpdir"`
	}
	if err := json.Unmarshal([]byte(payload), &alloc); err != nil {
		t.Fatal(err)
	}
	if alloc.ExecID != seen["TILLR_RUN_EXEC_ID"] {
		t.Fatalf("run.allocate exec_id=%q, want %q", alloc.ExecID, seen["TILLR_RUN_EXEC_ID"])
	}
	resolvedTmp, _ := filepath.EvalSymlinks(runTmpDir)
	if resolvedTmp == "" {
		resolvedTmp = runTmpDir
	}
	if alloc.RunTmpDir != resolvedTmp {
		t.Fatalf("run.allocate run_tmpdir=%q, want %q", alloc.RunTmpDir, resolvedTmp)
	}
}

func TestOuterExecReapsNestedAndOverriddenStoreChildren(t *testing.T) {
	dir := scratch(t)
	for _, k := range []string{"TILLR_ROOT_RUN_EXEC_ID", "TILLR_ROOT_RUN_ID", "TILLR_ROOT_LANE_ID", "TILLR_ROOT_LOOP_STORE", "TILLR_RUN_TMPDIR"} {
		t.Setenv(k, "")
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "outer.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	nestedPidFile := filepath.Join(dir, "nested.pid")
	overridePidFile := filepath.Join(dir, "override.pid")
	script := `
# Simulate a leaked nested tillr-run exec child (overwrote TILLR_RUN_ID/EXEC_ID/LOOP_STORE, kept TILLR_ROOT_*).
(
  export TILLR_RUN_ID=inner-run
  export TILLR_RUN_EXEC_ID=inner-exec
  export TILLR_LOOP_STORE=/tmp/inner-store.db
  setsid sleep 300 >/dev/null 2>&1 &
  echo $! > "$1"
)
# Simulate a drain.test child that overwrote TILLR_LOOP_STORE while keeping TILLR_ROOT_*.
(
  export TILLR_LOOP_STORE=/nonexistent/tillr-test-process-999/state.db
  setsid sleep 300 >/dev/null 2>&1 &
  echo $! > "$2"
)
`
	req := run.Request{
		RunID:      "outer-run",
		LaneID:     "outer-lane",
		Backend:    "command",
		Command:    []string{"sh", "-c", script, "worker", nestedPidFile, overridePidFile},
		WorkingDir: run.WorktreeDir,
	}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{
		LaneRoot: filepath.Join(dir, "lanes"),
		Now:      time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	assertProcessGone(t, nestedPidFile)
	assertProcessGone(t, overridePidFile)
}

func TestInnerExecPreservesRootMarkersAndLeavesOuterSiblingAlive(t *testing.T) {
	dir := scratch(t)
	outerStore := filepath.Join(dir, "outer.db")
	outerTmp := filepath.Join(dir, "tr-outer")
	t.Setenv("TILLR_ROOT_RUN_EXEC_ID", "outer-exec-id")
	t.Setenv("TILLR_ROOT_RUN_ID", "outer-run-id")
	t.Setenv("TILLR_ROOT_LANE_ID", "outer-lane-id")
	t.Setenv("TILLR_ROOT_LOOP_STORE", outerStore)
	t.Setenv("TILLR_RUN_TMPDIR", outerTmp)

	// Start an outer sibling process carrying outer markers.
	sibling := exec.Command("sleep", "300")
	sibling.Env = append(os.Environ(),
		"TILLR_RUN_ID=outer-run-id",
		"TILLR_RUN_EXEC_ID=outer-exec-id",
		"TILLR_LOOP_STORE="+outerStore,
	)
	sibling.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sibling.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = sibling.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = sibling.Process.Kill(); <-reaped })

	innerStore, err := store.Open(context.Background(), filepath.Join(dir, "inner.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer innerStore.Close()

	envFile := filepath.Join(dir, "inner.env")
	req := run.Request{
		RunID:      "inner-run-id",
		LaneID:     "inner-lane-id",
		Backend:    "command",
		Command:    []string{"sh", "-c", `env > "$1"`, "inner", envFile},
		WorkingDir: run.WorktreeDir,
	}
	if _, err := run.Exec(context.Background(), innerStore, req, run.ExecOptions{
		LaneRoot: filepath.Join(dir, "inner-lanes"),
		Now:      time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	rawEnv, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, line := range strings.Split(string(rawEnv), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			seen[k] = v
		}
	}
	if seen["TILLR_ROOT_RUN_EXEC_ID"] != "outer-exec-id" {
		t.Fatalf("inner TILLR_ROOT_RUN_EXEC_ID=%q, want outer-exec-id", seen["TILLR_ROOT_RUN_EXEC_ID"])
	}
	if seen["TILLR_ROOT_RUN_ID"] != "outer-run-id" {
		t.Fatalf("inner TILLR_ROOT_RUN_ID=%q, want outer-run-id", seen["TILLR_ROOT_RUN_ID"])
	}
	if seen["TILLR_ROOT_LANE_ID"] != "outer-lane-id" {
		t.Fatalf("inner TILLR_ROOT_LANE_ID=%q, want outer-lane-id", seen["TILLR_ROOT_LANE_ID"])
	}
	if seen["TILLR_ROOT_LOOP_STORE"] != outerStore {
		t.Fatalf("inner TILLR_ROOT_LOOP_STORE=%q, want %q", seen["TILLR_ROOT_LOOP_STORE"], outerStore)
	}
	if seen["TILLR_RUN_TMPDIR"] != outerTmp {
		t.Fatalf("inner TILLR_RUN_TMPDIR=%q, want %q", seen["TILLR_RUN_TMPDIR"], outerTmp)
	}
	if seen["TILLR_RUN_ID"] != "inner-run-id" {
		t.Fatalf("inner TILLR_RUN_ID=%q, want inner-run-id", seen["TILLR_RUN_ID"])
	}
	if seen["TILLR_RUN_EXEC_ID"] == "outer-exec-id" || seen["TILLR_RUN_EXEC_ID"] == "" {
		t.Fatalf("inner TILLR_RUN_EXEC_ID=%q was not rotated", seen["TILLR_RUN_EXEC_ID"])
	}
	if err := sibling.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("inner Exec killed outer sibling process: %v", err)
	}
}

type foreignChildHandshakeCase string

const (
	releaseBeforeExecDone   foreignChildHandshakeCase = "release-before-exec-done"
	execDoneBeforeRelease   foreignChildHandshakeCase = "exec-done-before-release"
	workerExitsBeforeFIFO   foreignChildHandshakeCase = "worker-exits-before-fifo"
	foreignReapedBeforePing foreignChildHandshakeCase = "foreign-child-reaped-before-ping"
)

func TestExecLeavesConcurrentForeignRunChildAlive(t *testing.T) {
	for _, tc := range []struct {
		mode foreignChildHandshakeCase
		want string
		err  error
	}{
		{mode: releaseBeforeExecDone, want: "alive\n"},
		{mode: execDoneBeforeRelease, want: "alive\n"},
		{mode: workerExitsBeforeFIFO, err: errWorkerExitedBeforeFIFO},
		{mode: foreignReapedBeforePing, err: syscall.EPIPE},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			reply, err := concurrentForeignRunChildReply(t, tc.mode)
			if !errors.Is(err, tc.err) || reply != tc.want {
				t.Fatalf("reply = %q, err = %v; want %q, %v", reply, err, tc.want, tc.err)
			}
		})
	}
}

func concurrentForeignRunChildReply(t *testing.T, mode foreignChildHandshakeCase) (string, error) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), filepath.Join(dir, "run.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	releaseFIFO := filepath.Join(dir, "release")
	if err := syscall.Mkfifo(releaseFIFO, 0o600); err != nil {
		t.Fatal(err)
	}
	worker := `IFS= read -r line < "$1" && [ "$line" = go ]`
	finishFIFO := filepath.Join(dir, "finish")
	switch mode {
	case releaseBeforeExecDone:
		if err := syscall.Mkfifo(finishFIFO, 0o600); err != nil {
			t.Fatal(err)
		}
		worker += ` && : < "$2"`
	case workerExitsBeforeFIFO:
		worker = `exit 0`
	}
	req := run.Request{
		RunID:      "run-a",
		LaneID:     "lane-a",
		Backend:    "command",
		Command:    []string{"sh", "-c", worker, "run-a", releaseFIFO, finishFIFO},
		WorkingDir: run.WorktreeDir,
	}
	ctx, cancel := context.WithCancel(context.Background())
	execDone := make(chan struct{})
	var execErr error
	var rec run.Record
	go func() {
		defer close(execDone)
		env, err := run.Exec(ctx, db, req, run.ExecOptions{
			LaneRoot: filepath.Join(dir, "lanes-a"),
			Now:      time.Now(),
		})
		if err == nil {
			err = json.Unmarshal(env.Payload, &rec)
		}
		execErr = err
	}()
	defer func() {
		cancel()
		select {
		case <-execDone:
		case <-time.After(hangGuard):
			t.Error("run.Exec did not stop after cancellation")
		}
	}()

	// Read the result only after execDone is closed.
	checkExecResult := func() error {
		if execErr != nil {
			return fmt.Errorf("run.Exec: %w", execErr)
		}
		if rec.ExitCode == nil || *rec.ExitCode != 0 {
			return fmt.Errorf("worker did not exit successfully: %+v", rec)
		}
		return nil
	}

	// The worker opening its end of the release FIFO proves it started after
	// run.Exec took snapshotSelfChildren. It cannot finish until it reads go.
	release, err := openWorkerFIFO(t, releaseFIFO, execDone)
	if err != nil {
		if errors.Is(err, errWorkerExitedBeforeFIFO) {
			if execErr := checkExecResult(); execErr != nil {
				return "", execErr
			}
		}
		return "", err
	}
	defer release.Close()

	foreign := exec.Command("sh", "-c", `IFS= read -r line && [ "$line" = ping ] && echo alive`)
	foreign.Env = append(os.Environ(),
		"TILLR_RUN_ID=run-b",
		"TILLR_LOOP_STORE="+filepath.Join(dir, "other.db"),
	)
	foreign.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Cmd.Wait must not close the parent's pipe ends before it reads the reply.
	inR, foreignIn, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer foreignIn.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer outW.Close()
	foreign.Stdin = inR
	foreign.Stdout = outW
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	_ = inR.Close()
	_ = outW.Close()
	foreignReaped := make(chan struct{})
	go func() { _ = foreign.Wait(); close(foreignReaped) }()
	reapForeign := func() {
		_ = foreign.Process.Kill()
		select {
		case <-foreignReaped:
		case <-time.After(hangGuard):
			t.Fatal("foreign child was not reaped after kill")
		}
	}
	defer reapForeign()

	releaseDone := make(chan error, 1)
	go func() {
		_, err := release.WriteString("go\n")
		err = errors.Join(err, release.Close())
		if mode == execDoneBeforeRelease {
			// Delay only the notification, after the write and close.
			select {
			case <-execDone:
			case <-ctx.Done():
				return
			}
		}
		releaseDone <- err
	}()
	// Once the FIFO is open, completion can race the writer's notification.
	// Only the writer's own result tells us if release succeeded.
	select {
	case err := <-releaseDone:
		if err != nil {
			return "", fmt.Errorf("release worker: %w", err)
		}
	case <-time.After(hangGuard):
		return "", errors.New("worker release did not finish")
	}
	if mode == releaseBeforeExecDone {
		finish, err := openWorkerFIFO(t, finishFIFO, execDone)
		if err != nil {
			return "", err
		}
		if err := finish.Close(); err != nil {
			return "", err
		}
	}
	select {
	case <-execDone:
		if err := checkExecResult(); err != nil {
			return "", err
		}
	case <-time.After(hangGuard):
		return "", errors.New("run.Exec did not finish")
	}

	if mode == foreignReapedBeforePing {
		reapForeign()
	}
	deadline := time.Now().Add(hangGuard)
	if err := foreignIn.SetWriteDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := outR.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := foreignIn.WriteString("ping\n"); err != nil {
		return "", fmt.Errorf("ping foreign child after run.Exec: %w", err)
	}
	return bufio.NewReader(outR).ReadString('\n')
}

var errWorkerExitedBeforeFIFO = errors.New("run.Exec returned before the worker opened the FIFO")

func openWorkerFIFO(t *testing.T, path string, execDone <-chan struct{}) (*os.File, error) {
	t.Helper()
	type openResult struct {
		f   *os.File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		opened <- openResult{f, err}
	}()
	var err error
	select {
	case result := <-opened:
		return result.f, result.err
	case <-execDone:
		err = errWorkerExitedBeforeFIFO
	case <-time.After(hangGuard):
		err = errors.New("worker did not open the FIFO")
	}

	// A nonblocking reader unblocks open even if the goroutine has not yet
	// reached the syscall. Hold it until the writer has opened and closed.
	reader, cleanupErr := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if cleanupErr != nil {
		t.Fatalf("unblock FIFO open: %v", cleanupErr)
	}
	defer reader.Close()
	select {
	case result := <-opened:
		if result.f != nil {
			_ = result.f.Close()
		}
	case <-time.After(hangGuard):
		t.Fatal("FIFO open did not stop after opening a reader")
	}
	return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
}
