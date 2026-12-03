package watch

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const processHangGuard = 2 * time.Minute

func newTestProcess(t *testing.T, cfg map[string]any) *ProcessSource {
	t.Helper()
	s, err := NewProcessSource(t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func pass(s *ProcessSource, restored SourceCursor, has bool) ([]Observation, SourceCursor) {
	s.BeginPass(restored, has, time.Now())
	obs, cur, _, _ := s.ReadWindow(context.Background(), 0, nil)
	return obs, cur
}

func kinds(obs []Observation) []string {
	var out []string
	for _, o := range obs {
		out = append(out, o.Kind)
	}
	return out
}

func TestProcessSourceLiveSubprocessAliveThenExited(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), processHangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	defer func() { _ = cmd.Process.Kill(); <-reaped }()
	s := newTestProcess(t, map[string]any{"pid": int64(cmd.Process.Pid)})
	if obs, _ := pass(s, SourceCursor{}, false); len(obs) != 0 {
		t.Fatalf("baseline pass reported %v, want nothing", kinds(obs))
	}
	if got, _ := s.Project(ctx, []string{ProcessProjection}); got["process.alive"] != true || got["process.pid"] != int64(cmd.Process.Pid) {
		t.Fatalf("projection = %v, want alive with the pid", got)
	}
	_ = cmd.Process.Kill()
	<-reaped
	obs, cur := pass(s, SourceCursor{}, false)
	if len(obs) != 1 || obs[0].Kind != "process.exited" || obs[0].Seq != 1 || cur.Seq != 1 {
		t.Fatalf("observations = %+v cursor=%+v, want one process.exited at seq 1", obs, cur)
	}
	if got, _ := s.Project(ctx, []string{ProcessProjection}); got["process.alive"] != false {
		t.Fatalf("projection = %v, want not alive", got)
	}
	if obs, _ := pass(s, SourceCursor{}, false); len(obs) != 1 {
		t.Fatalf("a later pass repeated the exit: %v", kinds(obs))
	}
}

func TestProcessSourceSimulatedStartTimeMismatchReportsExit(t *testing.T) {
	start := "100"
	s := newTestProcess(t, map[string]any{"pid": int64(4242)})
	s.startTime = func(int) (string, bool) { return start, true }
	pass(s, SourceCursor{}, false)
	start = "999" // the same PID, a newer process
	obs, _ := pass(s, SourceCursor{}, false)
	if len(obs) != 1 || obs[0].Kind != "process.exited" || obs[0].Fields["reason"] != "pid-reused" {
		t.Fatalf("observations = %+v, want process.exited with reason pid-reused", obs)
	}
	if obs, _ := pass(s, SourceCursor{}, false); len(obs) != 1 {
		t.Fatalf("the replacement must not be adopted as the original: %v", kinds(obs))
	}
	if got, _ := s.Project(context.Background(), []string{ProcessProjection}); got["process.alive"] != false {
		t.Fatalf("projection = %v, want the original reported not alive", got)
	}
}

func TestProcessSourceIdentitySurvivesRestartInSourceCursor(t *testing.T) {
	start := "100"
	first := newTestProcess(t, map[string]any{"pid": int64(4242)})
	first.startTime = func(int) (string, bool) { return start, true }
	_, cur := pass(first, SourceCursor{}, false)
	if cur.Extra == "" {
		t.Fatal("cursor carries no identity to persist")
	}
	start = "999" // reused while no process was watching
	second := newTestProcess(t, map[string]any{"pid": int64(4242)})
	second.startTime = func(int) (string, bool) { return start, true }
	obs, _ := pass(second, cur, true)
	if len(obs) != 1 || obs[0].Kind != "process.exited" {
		t.Fatalf("observations = %+v, want process.exited from the persisted start time", obs)
	}
}

func TestProcessSourceRealStartTimeIsStableForALiveProcess(t *testing.T) {
	a, ok := kernelStartTime(os.Getpid())
	b, ok2 := kernelStartTime(os.Getpid())
	if !ok || !ok2 || a == "" || a != b {
		t.Fatalf("start times %q (%v), %q (%v), want one stable identity", a, ok, b, ok2)
	}
	if _, alive := kernelStartTime(1 << 30); alive {
		t.Fatal("an impossible pid reported alive")
	}
}

func TestParseProcStatHandlesOddNamesAndZombies(t *testing.T) {
	line := "123 (we ) ird (x) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 777 20"
	if got, ok := parseProcStat(line); !ok || got != "777" {
		t.Fatalf("parseProcStat = %q, %v, want 777", got, ok)
	}
	if _, ok := parseProcStat(strings.Replace(line, ") S ", ") Z ", 1)); ok {
		t.Fatal("a zombie counts as exited")
	}
}

func TestProcessSourcePIDFileFollowsAFileThatAppearsAndChanges(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "app.pid")
	alive := map[int]string{}
	s, err := NewProcessSource(dir, map[string]any{"pid_file": "app.pid"})
	if err != nil {
		t.Fatal(err)
	}
	s.startTime = func(pid int) (string, bool) { st, ok := alive[pid]; return st, ok }
	if msg := s.NotReady(); !strings.HasPrefix(msg, "source not ready: missing ") {
		t.Fatalf("NotReady = %q", msg)
	}
	pass(s, SourceCursor{}, false)
	alive[10] = "a"
	if err := os.WriteFile(file, []byte("10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if obs, _ := pass(s, SourceCursor{}, false); len(obs) != 1 || obs[0].Kind != "process.alive" {
		t.Fatalf("observations = %+v, want process.alive for the new pid file", obs)
	}
	delete(alive, 10)
	alive[11] = "b"
	if err := os.WriteFile(file, []byte("11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	obs, _ := pass(s, SourceCursor{}, false)
	if got := strings.Join(kinds(obs), ","); got != "process.alive,process.exited,process.alive" {
		t.Fatalf("kinds = %s, want the old process exited and the new one alive", got)
	}
}

func TestProcessSourcePollEveryDefaultsAndRefusesUnderHalfSecond(t *testing.T) {
	s := newTestProcess(t, map[string]any{"pid": int64(1)})
	if _, every := s.WatchTargets(); every != 2*time.Second {
		t.Fatalf("default poll = %s, want 2s", every)
	}
	if _, err := NewProcessSource("", map[string]any{"pid": int64(1), "poll_every": "499ms"}); err == nil {
		t.Fatal("poll_every under 500ms was accepted")
	}
	if _, err := validateSourceTable(map[string]any{"type": "process", "pid": int64(1), "poll_every": "100ms"}); err == nil || !strings.Contains(err.Error(), "poll_every") {
		t.Fatalf("load-time validation err = %v, want poll_every refused", err)
	}
	if _, err := validateSourceTable(map[string]any{"type": "process", "pid": int64(1), "poll_every": "500ms"}); err != nil {
		t.Fatalf("500ms refused: %v", err)
	}
}

// TestFcntlLockHelperProcess is the child of the lock-file test: it takes a
// POSIX lock on the file it is given, says so, and waits for stdin to close.
func TestFcntlLockHelperProcess(t *testing.T) {
	path := os.Getenv("WATCH_TEST_LOCK_FILE")
	if path == "" {
		t.Skip("helper for TestProcessSourceLockFileHolder")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString("locked\n")
	_, _ = bufio.NewReader(os.Stdin).ReadByte()
}

func TestProcessSourceLockFileHolder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), processHangGuard)
	defer cancel()
	lock := filepath.Join(t.TempDir(), "app.lock")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFcntlLockHelperProcess$")
	cmd.Env = append(os.Environ(), "WATCH_TEST_LOCK_FILE="+lock)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	defer func() { _ = stdin.Close(); <-reaped }()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("helper said %q, %v", line, err)
	}
	s := newTestProcess(t, map[string]any{"lock_file": lock})
	pass(s, SourceCursor{}, false)
	if got, _ := s.Project(ctx, []string{ProcessProjection}); got["process.alive"] != true || got["process.pid"] != int64(cmd.Process.Pid) {
		t.Fatalf("projection = %v, want alive held by pid %d", got, cmd.Process.Pid)
	}
	_ = stdin.Close()
	<-reaped
	obs, _ := pass(s, SourceCursor{}, false)
	if len(obs) != 1 || obs[0].Kind != "process.exited" || obs[0].Fields["pid"] != int64(cmd.Process.Pid) {
		t.Fatalf("observations = %+v, want process.exited once the lock holder ended", obs)
	}
}

func TestProcessProjectionRuleLoadingRequiresProjectionAndPollFloor(t *testing.T) {
	register(t, "test.watch")
	body := func(source, reads, match string) string {
		return "[[rule]]\nid = \"p\"\nseverity = \"warning\"\n" + source + "\n[rule.reads]\nevents = [\"test.watch\"]\n" + reads +
			"[rule.when]\npattern = \"predicate_match\"\ngroup_by = \"global\"\nmatch = '" + match + "'\nwindow = \"1h\"\n" +
			"[rule.guidance]\nsummary = \"x\"\ncheck = [\"look\"]\ndo = [\"fix\"]\n[rule.delivery]\nremediation = \"escalate\"\n"
	}
	load := func(doc string) error {
		dir := t.TempDir()
		put(t, dir, "rule.toml", doc)
		_, err := LoadRuleLayersWithOptions(nil, dir, RuleLoadOptions{NoTillrStore: true})
		return err
	}
	src := "[rule.source]\ntype = \"process\"\npid = 5\n"
	if err := load(body(src, "projections = [\"process\"]\n", "process.alive == false")); err != nil {
		t.Fatalf("process projection rule refused: %v", err)
	}
	if err := load(body(src, "", "process.alive == false")); err == nil || !strings.Contains(err.Error(), "process projection") {
		t.Fatalf("err = %v, want process.alive refused without the projection", err)
	}
	fast := "[rule.source]\ntype = \"process\"\npid = 5\npoll_every = \"100ms\"\n"
	if err := load(body(fast, "projections = [\"process\"]\n", "process.alive == false")); err == nil || !strings.Contains(err.Error(), "poll_every") {
		t.Fatalf("err = %v, want poll_every under 500ms refused at load", err)
	}
}
