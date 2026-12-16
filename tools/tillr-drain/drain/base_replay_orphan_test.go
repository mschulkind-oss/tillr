package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

func TestOrphanedBaseReplaySubprocessHelper(t *testing.T) {
	if os.Getenv("TILLR_ORPHAN_REPLAY_HELPER") != "1" {
		return
	}
	root := os.Getenv("TILLR_ORPHAN_ROOT")
	laneRoot := os.Getenv("TILLR_ORPHAN_LANE_ROOT")
	storePath := os.Getenv("TILLR_ORPHAN_STORE")
	baseSHA := os.Getenv("TILLR_ORPHAN_BASE_SHA")
	runID := os.Getenv("TILLR_ORPHAN_RUN_ID")
	itemID := os.Getenv("TILLR_ORPHAN_ITEM_ID")
	mode := os.Getenv("TILLR_ORPHAN_MODE")

	steps := &ProcessSteps{
		Root:     root,
		LaneRoot: laneRoot,
	}
	candidate := Candidate{
		ItemID:  itemID,
		RunID:   runID,
		BaseSHA: baseSHA,
	}
	var checks []string
	switch mode {
	case "default":
		steps.ReplayProgram = os.Getenv("TILLR_ORPHAN_REPLAY_PROG")
		checks = []string{"unit"}
	case "go":
		steps.ReplayProgram = DefaultReplayProgram
		logPath := os.Getenv("TILLR_ORPHAN_GATE_LOG")
		candidate.ReplayCheckLogs = map[string]string{
			gatespans.GoAffectedCheckID: logPath,
		}
		checks = []string{gatespans.GoAffectedCheckID}
	default:
		t.Fatalf("unknown TILLR_ORPHAN_MODE=%q", mode)
	}

	loop := &Loop{
		sessionID: "session-dead-loop",
		cfg: LoopConfig{
			Root:     root,
			LaneRoot: laneRoot,
			Store:    storePath,
			Steps:    steps,
			Report:   io.Discard,
			Now:      time.Now,
		},
	}
	_, _ = loop.runReplay(context.Background(), steps, candidate, baseSHA, checks)
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pid file %s", path)
	return 0
}

func waitForReplayStartedEvent(t *testing.T, storePath, runID, baseSHA string) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		st, err := store.OpenRead(context.Background(), storePath)
		if err == nil {
			evs, evErr := st.Events(context.Background(), 0)
			_ = st.Close()
			if evErr == nil {
				for _, ev := range evs {
					if ev.Kind != BaseReplayStartedKind {
						continue
					}
					var p BaseReplayStartedPayload
					if json.Unmarshal(ev.Payload, &p) == nil && p.RunID == runID && p.BaseSHA == baseSHA {
						return
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s for run=%s base=%s", BaseReplayStartedKind, runID, baseSHA)
}

func orphanProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err == nil {
		if rparen := strings.LastIndex(string(stat), ")"); rparen >= 0 && rparen+2 < len(stat) {
			state := stat[rparen+2]
			return state != 'Z' && state != 'X'
		}
	}
	return syscall.Kill(pid, 0) == nil
}

func killPIDCleanup(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() {
		if pid > 0 {
			_ = procgroup.Kill(pid)
			_ = proctest.SignalOwned(pid, syscall.SIGKILL)
		}
	})
}

func waitForProcessDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if !orphanProcessAlive(pid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process %d is still alive", pid)
}

type noopStager struct{}

func (noopStager) Stage(context.Context, StageSpec) error { return nil }

func minimalDrainPolicy() *policy.Policy {
	return &policy.Policy{
		Backends: map[string]policy.Backend{
			"fixture": {},
		},
	}
}

func initEmptyStore(t *testing.T, storePath string) {
	t.Helper()
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
}

func TestStartingLoopEndsDeadLoopsDefaultBaseReplayAndRecordsEndEvent(t *testing.T) {
	root, tip := committedRoot(t)
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	initEmptyStore(t, storePath)

	pidFile := filepath.Join(tmp, "replay.pid")
	prog := executable(t, fmt.Sprintf(`printf '%%d\n' "$$" > %q
exec sleep 60
`, pidFile))

	ephemeralDir := filepath.Join(tmp, "ephemeral")
	runID := "run-orphan-default"
	itemID := "item-orphan-default"
	cmd := exec.Command(os.Args[0], "-test.run=^TestOrphanedBaseReplaySubprocessHelper$")
	cmd.Env = append(os.Environ(),
		EphemeralDirEnv+"="+ephemeralDir,
		detachedpool.Tier1MinFreeBytesEnv+"=1",
		detachedpool.Tier1MinFreePctEnv+"=1",
		"TILLR_ORPHAN_REPLAY_HELPER=1",
		"TILLR_ORPHAN_MODE=default",
		"TILLR_ORPHAN_ROOT="+root,
		"TILLR_ORPHAN_LANE_ROOT="+laneRoot,
		"TILLR_ORPHAN_STORE="+storePath,
		"TILLR_ORPHAN_BASE_SHA="+tip,
		"TILLR_ORPHAN_RUN_ID="+runID,
		"TILLR_ORPHAN_ITEM_ID="+itemID,
		"TILLR_ORPHAN_REPLAY_PROG="+prog,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting helper: %v", err)
	}
	helperDone := make(chan error, 1)
	go func() { helperDone <- cmd.Wait() }()

	childPID := waitForPIDFile(t, pidFile)
	killPIDCleanup(t, childPID)
	waitForReplayStartedEvent(t, storePath, runID, tip)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("killing helper: %v", err)
	}
	<-helperDone

	if !orphanProcessAlive(childPID) {
		t.Fatalf("expected orphaned replay child %d to remain alive after SIGKILL of first loop", childPID)
	}
	replayDir := EphemeralReplayRoot(root, ephemeralDir)
	entries, err := os.ReadDir(replayDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected ephemeral replay entries after SIGKILL of first loop, got %v, err=%v", entries, err)
	}

	qCmd := executable(t, "")
	itemBin := executable(t, `printf '{"kind":"item.sync","payload":{}}\n'`)
	loop2, err := NewLoop(LoopConfig{
		ExitWhenDrained: true,
		Root:            root,
		Store:           storePath,
		LaneRoot:        laneRoot,
		Lanes:           []string{"lane-1"},
		Policy:          minimalDrainPolicy(),
		Steps:           &ProcessSteps{Root: root, LaneRoot: laneRoot, ItemBin: itemBin, ChildEnv: []string{EphemeralDirEnv + "=" + ephemeralDir}},
		Stage:           noopStager{},
		QuestionsCmd:    []string{qCmd},
		Report:          io.Discard,
		Now:             time.Now,
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	if _, err := loop2.Run(ctx); err != nil {
		t.Fatalf("loop2.Run: %v", err)
	}

	waitForProcessDead(t, childPID)

	entriesAfter, err := os.ReadDir(replayDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir(%s): %v", replayDir, err)
	}
	if len(entriesAfter) != 0 {
		t.Fatalf("expected .replay to be empty after second loop startup, got %v", entriesAfter)
	}

	st, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	evs, err := st.Events(context.Background(), 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var ended []BaseReplayEndedPayload
	for _, ev := range evs {
		if ev.Kind == BaseReplayEndedKind {
			var p BaseReplayEndedPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal ended payload: %v", err)
			}
			ended = append(ended, p)
		}
	}
	if len(ended) != 1 {
		t.Fatalf("got %d %s events, want 1: %+v", len(ended), BaseReplayEndedKind, ended)
	}
	if ended[0].RunID != runID || ended[0].BaseSHA != tip || ended[0].Outcome != storelog.BaseReplayOutcomeOwnerLoopGone {
		t.Fatalf("ended payload = %+v, want run=%s base=%s outcome=%s", ended[0], runID, tip, storelog.BaseReplayOutcomeOwnerLoopGone)
	}
}

func TestStartingLoopEndsDeadLoopsScopedGoReplayAndRecordsEndEvent(t *testing.T) {
	root, _ := committedRoot(t)
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	initEmptyStore(t, storePath)

	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/orphan\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package orphan

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestSlowReplay(t *testing.T) {
	if path := os.Getenv("TILLR_ORPHAN_GO_PID_FILE"); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	}
	time.Sleep(60 * time.Second)
}
`
	if err := os.WriteFile(filepath.Join(root, "orphan_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("add", "go.mod", "orphan_test.go")
	runGit("commit", "-m", "add go module for replay test")
	tip := runGit("rev-parse", "HEAD")

	gateLog := filepath.Join(tmp, "go-affected.log")
	logText := "go-affected: failing packages and tests:\n  example.com/orphan: TestSlowReplay\n"
	if err := os.WriteFile(gateLog, []byte(logText), 0o644); err != nil {
		t.Fatal(err)
	}

	ephemeralDir := filepath.Join(tmp, "ephemeral")
	pidFile := filepath.Join(tmp, "go-replay.pid")
	runID := "run-orphan-go"
	itemID := "item-orphan-go"
	cmd := exec.Command(os.Args[0], "-test.run=^TestOrphanedBaseReplaySubprocessHelper$")
	cmd.Env = append(os.Environ(),
		EphemeralDirEnv+"="+ephemeralDir,
		detachedpool.Tier1MinFreeBytesEnv+"=1",
		detachedpool.Tier1MinFreePctEnv+"=1",
		"TILLR_ORPHAN_REPLAY_HELPER=1",
		"TILLR_ORPHAN_MODE=go",
		"TILLR_ORPHAN_ROOT="+root,
		"TILLR_ORPHAN_LANE_ROOT="+laneRoot,
		"TILLR_ORPHAN_STORE="+storePath,
		"TILLR_ORPHAN_BASE_SHA="+tip,
		"TILLR_ORPHAN_RUN_ID="+runID,
		"TILLR_ORPHAN_ITEM_ID="+itemID,
		"TILLR_ORPHAN_GATE_LOG="+gateLog,
		"TILLR_ORPHAN_GO_PID_FILE="+pidFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting helper: %v", err)
	}
	helperDone := make(chan error, 1)
	go func() { helperDone <- cmd.Wait() }()

	childPID := waitForPIDFile(t, pidFile)
	killPIDCleanup(t, childPID)
	waitForReplayStartedEvent(t, storePath, runID, tip)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("killing helper: %v", err)
	}
	<-helperDone

	if !orphanProcessAlive(childPID) {
		t.Fatalf("expected orphaned Go replay child %d to remain alive after SIGKILL of first loop", childPID)
	}
	replayDir := EphemeralReplayRoot(root, ephemeralDir)
	entries, err := os.ReadDir(replayDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected ephemeral replay entries after SIGKILL of first loop, got %v, err=%v", entries, err)
	}

	qCmd := executable(t, "")
	itemBin := executable(t, `printf '{"kind":"item.sync","payload":{}}\n'`)
	loop2, err := NewLoop(LoopConfig{
		ExitWhenDrained: true,
		Root:            root,
		Store:           storePath,
		LaneRoot:        laneRoot,
		Lanes:           []string{"lane-1"},
		Policy:          minimalDrainPolicy(),
		Steps:           &ProcessSteps{Root: root, LaneRoot: laneRoot, ItemBin: itemBin, ChildEnv: []string{EphemeralDirEnv + "=" + ephemeralDir}},
		Stage:           noopStager{},
		QuestionsCmd:    []string{qCmd},
		Report:          io.Discard,
		Now:             time.Now,
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	if _, err := loop2.Run(ctx); err != nil {
		t.Fatalf("loop2.Run: %v", err)
	}

	waitForProcessDead(t, childPID)

	entriesAfter, err := os.ReadDir(replayDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir(%s): %v", replayDir, err)
	}
	if len(entriesAfter) != 0 {
		t.Fatalf("expected .replay to be empty after second loop startup, got %v", entriesAfter)
	}

	st, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	evs, err := st.Events(context.Background(), 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var ended []BaseReplayEndedPayload
	for _, ev := range evs {
		if ev.Kind == BaseReplayEndedKind {
			var p BaseReplayEndedPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal ended payload: %v", err)
			}
			ended = append(ended, p)
		}
	}
	if len(ended) != 1 {
		t.Fatalf("got %d %s events, want 1: %+v", len(ended), BaseReplayEndedKind, ended)
	}
	if ended[0].RunID != runID || ended[0].BaseSHA != tip || ended[0].Outcome != storelog.BaseReplayOutcomeOwnerLoopGone {
		t.Fatalf("ended payload = %+v, want run=%s base=%s outcome=%s", ended[0], runID, tip, storelog.BaseReplayOutcomeOwnerLoopGone)
	}
}

func TestStartupDoesNotEndCurrentLoopsRunningBaseReplay(t *testing.T) {
	root, tip := committedRoot(t)
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	initEmptyStore(t, storePath)

	pidFile := filepath.Join(tmp, "live.pid")
	releaseFile := filepath.Join(tmp, "release")
	prog := executable(t, fmt.Sprintf(`printf '%%d\n' "$$" > %q
while [ ! -f %q ]; do sleep 0.05; done
`, pidFile, releaseFile))

	ephemeralDir := filepath.Join(tmp, "ephemeral")
	steps := &ProcessSteps{
		Root:          root,
		LaneRoot:      laneRoot,
		ReplayProgram: prog,
		ChildEnv: []string{
			EphemeralDirEnv + "=" + ephemeralDir,
			detachedpool.Tier1MinFreeBytesEnv + "=1",
			detachedpool.Tier1MinFreePctEnv + "=1",
		},
	}
	t.Cleanup(steps.CloseReplayPool)
	loop := &Loop{
		sessionID: "session-current-live",
		cfg: LoopConfig{
			Root:     root,
			LaneRoot: laneRoot,
			Store:    storePath,
			Steps:    steps,
			Report:   io.Discard,
			Now:      time.Now,
		},
	}

	runID := "run-live-current"
	candidate := Candidate{ItemID: "item-live-current", RunID: runID, BaseSHA: tip}
	done := make(chan error, 1)
	go func() {
		_, err := loop.runReplay(context.Background(), steps, candidate, tip, []string{"unit"})
		done <- err
	}()

	childPID := waitForPIDFile(t, pidFile)
	killPIDCleanup(t, childPID)
	waitForReplayStartedEvent(t, storePath, runID, tip)

	loop.reconcileOrphanedBaseReplays(context.Background())

	if !orphanProcessAlive(childPID) {
		t.Fatalf("current loop's running replay process %d was killed by startup step", childPID)
	}
	replayDir := steps.ReplayWorktreeRoot()
	entries, err := os.ReadDir(replayDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("current loop's ephemeral replay worktree was removed by startup step (entries=%v, err=%v)", entries, err)
	}

	st, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	evs, err := st.Events(context.Background(), 0)
	_ = st.Close()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	for _, ev := range evs {
		if ev.Kind == BaseReplayEndedKind {
			t.Fatalf("unexpected %s event while current loop's replay is still running: %+v", BaseReplayEndedKind, ev)
		}
	}

	if err := os.WriteFile(releaseFile, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("runReplay: %v", err)
	}

	st, err = store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	evs, err = st.Events(context.Background(), 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var ended []event.Event
	for _, ev := range evs {
		if ev.Kind == BaseReplayEndedKind {
			ended = append(ended, ev)
		}
	}
	if len(ended) != 1 {
		t.Fatalf("got %d ended events after normal completion, want 1", len(ended))
	}
	var p BaseReplayEndedPayload
	if err := json.Unmarshal(ended[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.Outcome != "green" {
		t.Fatalf("outcome = %q, want green", p.Outcome)
	}
}
